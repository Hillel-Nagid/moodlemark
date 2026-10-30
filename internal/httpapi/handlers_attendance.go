package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"moodlemark/internal/att"
	"moodlemark/internal/moodle"
	"moodlemark/internal/store"
)

// handleWarm pre-authenticates the stored Moodle session and primes the
// connection, so the eventual link open is a single round trip. Call it
// before the attendance link is sent.
func (s *Server) handleWarm(w http.ResponseWriter, r *http.Request, u *store.User) {
	var req struct {
		MoodleURL string `json:"moodle_url"`
	}
	if r.ContentLength != 0 {
		if !decodeJSON(w, r, &req) {
			return
		}
	}
	budget := 2*s.cfg.LoginTimeout + 10*time.Second
	ctx, cancel := context.WithTimeout(r.Context(), budget)
	defer cancel()

	// No Moodle given: warm the only registered Moodle, or tell the client
	// to pick one when several are registered.
	if req.MoodleURL == "" {
		outcomes, urls, err := s.att.WarmDefault(ctx, u)
		switch {
		case errors.Is(err, att.ErrChoiceRequired):
			writeJSON(w, http.StatusConflict, map[string]any{
				"error": map[string]string{
					"code":    "moodle_choice_required",
					"message": "multiple moodles are registered; send moodle_url",
				},
				"moodles": urls,
			})
		case err != nil:
			writeErr(w, http.StatusNotFound, "no_moodles", err.Error())
		default:
			writeJSON(w, http.StatusOK, map[string]any{"warmed": outcomes, "count": len(outcomes)})
		}
		return
	}

	info, err := s.att.Warm(ctx, u, req.MoodleURL)
	if err != nil {
		switch {
		case errors.Is(err, moodle.ErrBadCredentials):
			writeErr(w, http.StatusBadGateway, "moodle_bad_credentials", err.Error())
		default:
			if errors.Is(err, store.ErrNotFound) {
				writeErr(w, http.StatusNotFound, "unknown_moodle", err.Error())
				return
			}
			writeErr(w, http.StatusBadGateway, "moodle_error", err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// handleMark receives an attendance link and streams every step over SSE:
// session acquisition, link open, verification, manual fallback and the
// final result, then closes the stream.
func (s *Server) handleMark(w http.ResponseWriter, r *http.Request, u *store.User) {
	var req struct {
		Link string `json:"link"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if !validLink(req.Link) {
		writeErr(w, http.StatusBadRequest, "bad_link", "link must be an http(s) URL")
		return
	}

	sse, ok := newSSE(w)
	if !ok {
		return
	}
	hbCtx, stopHB := context.WithCancel(context.Background())
	defer stopHB()
	go heartbeat(sse, hbCtx.Done())

	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.MarkDeadline)
	defer cancel()

	res := s.att.Mark(ctx, u, req.Link, func(e att.Event) {
		_ = sse.send("step", e)
	})
	stopHB() // stop the heartbeat before the final event
	_ = sse.send("result", res)
	// Returning closes the stream; the keep-alive connection stays pooled.
}
