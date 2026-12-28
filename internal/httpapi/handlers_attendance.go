package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"moodlemark/internal/att"
	"moodlemark/internal/store"
)

// handleWarm pre-authenticates one or all of the user's Moodle connections.
// Always returns 200 {"warmed": [...]} or 404 {"error", "code": "moodle_not_configured"}.
func (s *Server) handleWarm(w http.ResponseWriter, r *http.Request, u *store.User) {
	var req struct {
		MoodleID  int64  `json:"moodle_id"`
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

	if req.MoodleID > 0 {
		m, err := s.store.UserMoodleByID(u.ID, req.MoodleID)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, att.CodeMoodleNotConfigured, "no moodle found with that id")
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", "lookup failed")
			return
		}
		outcome := s.att.WarmOne(ctx, m)
		writeJSON(w, http.StatusOK, map[string]any{"warmed": []att.WarmOutcome{outcome}})
		return
	}

	if strings.TrimSpace(req.MoodleURL) != "" {
		m, err := s.store.MatchUserMoodle(u.ID, req.MoodleURL)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, att.CodeMoodleNotConfigured, "no connected moodle matches that URL")
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", "lookup failed")
			return
		}
		outcome := s.att.WarmOne(ctx, m)
		writeJSON(w, http.StatusOK, map[string]any{"warmed": []att.WarmOutcome{outcome}})
		return
	}

	outcomes, err := s.att.WarmAll(ctx, u)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, att.CodeMoodleNotConfigured, "no moodle accounts are connected yet")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "could not list moodles")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"warmed": outcomes})
}

// handleMark receives an attendance link and streams step + result events over
// SSE. Execution is decoupled from HTTP client cancellation so a momentary
// mobile network blip never aborts an in-flight mark; the outcome is always
// persisted in attendance_marks.
func (s *Server) handleMark(w http.ResponseWriter, r *http.Request, u *store.User) {
	var req struct {
		Link     string `json:"link"`
		MoodleID int64  `json:"moodle_id"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Link = strings.TrimSpace(req.Link)
	if !validLink(req.Link) {
		writeErr(w, http.StatusBadRequest, att.CodeInvalidLink, "link must be an http(s) URL")
		return
	}

	sse, ok := newSSE(w)
	if !ok {
		return
	}
	hbCtx, stopHB := context.WithCancel(context.Background())
	defer stopHB()
	go heartbeat(sse, hbCtx.Done())

	markCtx, cancel := context.WithTimeout(context.Background(), s.cfg.MarkDeadline)
	defer cancel()

	res := s.att.Mark(markCtx, u, req.Link, req.MoodleID, func(e att.StepEvent) {
		_ = sse.send("step", e)
	})
	stopHB()
	_ = sse.send("result", res)
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request, u *store.User) {
	limit := 20
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	marks, err := s.store.ListAttendanceMarks(u.ID, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "could not load attendance history")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"marks": marks})
}
