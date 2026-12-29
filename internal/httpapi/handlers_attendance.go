package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"moodlemark/internal/att"
	"moodlemark/internal/store"
)

// handleWarm pre-authenticates one or all of the user's accessible (owned + shared)
// Moodle connections. Always returns 200 {"warmed": [...]} or 404 moodle_not_configured.
func (s *Server) handleWarm(w http.ResponseWriter, r *http.Request, u *store.User) {
	reqID := requestIDFrom(r.Context())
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
		am, err := s.store.AccessibleMoodleByID(u.ID, req.MoodleID)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, att.CodeMoodleNotConfigured, "no moodle found with that id")
			return
		}
		if err != nil {
			slog.Error("warm: lookup by id failed", "req_id", reqID, "user_id", u.ID, "moodle_id", req.MoodleID, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal", "lookup failed")
			return
		}
		outcome := s.att.WarmAccessible(ctx, am)
		writeJSON(w, http.StatusOK, map[string]any{"warmed": []att.WarmOutcome{outcome}})
		return
	}

	if strings.TrimSpace(req.MoodleURL) != "" {
		matched, err := s.store.MatchAccessibleMoodles(u.ID, req.MoodleURL)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, att.CodeMoodleNotConfigured, "no connected moodle matches that URL")
			return
		}
		if err != nil {
			slog.Error("warm: lookup by url failed", "req_id", reqID, "user_id", u.ID, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal", "lookup failed")
			return
		}
		outcomes := make([]att.WarmOutcome, 0, len(matched))
		for i := range matched {
			outcomes = append(outcomes, s.att.WarmAccessible(ctx, &matched[i]))
		}
		writeJSON(w, http.StatusOK, map[string]any{"warmed": outcomes})
		return
	}

	outcomes, err := s.att.WarmAll(ctx, u)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, att.CodeMoodleNotConfigured, "no moodle accounts are connected yet")
		return
	}
	if err != nil {
		slog.Error("warm: list moodles failed", "req_id", reqID, "user_id", u.ID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "could not list moodles")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"warmed": outcomes})
}

// handleMark receives an attendance link and streams step, account_result (for
// multi-account marks), and final result events over SSE. Execution is decoupled
// from HTTP client cancellation so a momentary mobile network blip never aborts
// an in-flight mark; every outcome is persisted in attendance_marks.
func (s *Server) handleMark(w http.ResponseWriter, r *http.Request, u *store.User) {
	reqID := requestIDFrom(r.Context())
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
		slog.Warn("mark: response writer does not support SSE streaming", "req_id", reqID, "user_id", u.ID)
		return
	}
	hbCtx, stopHB := context.WithCancel(context.Background())
	defer stopHB()
	go heartbeat(sse, hbCtx.Done())

	markCtx, cancel := context.WithTimeout(context.Background(), s.cfg.MarkDeadline)
	defer cancel()

	res := s.att.MarkWithCallbacks(
		markCtx,
		u,
		req.Link,
		req.MoodleID,
		func(e att.StepEvent) {
			if err := sse.send("step", e); err != nil {
				slog.Warn("sse step write failed", "req_id", reqID, "user_id", u.ID, "step", e.Step, "err", err)
			}
		},
		func(acctRes att.Result) {
			if err := sse.send("account_result", acctRes); err != nil {
				slog.Warn("sse account_result write failed", "req_id", reqID, "user_id", u.ID, "moodle_id", acctRes.MoodleID, "err", err)
			}
		},
	)
	stopHB()
	if err := sse.send("result", res); err != nil {
		slog.Warn("sse result write failed", "req_id", reqID, "user_id", u.ID, "code", res.Code, "err", err)
	}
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
		slog.Error("load attendance history failed", "req_id", requestIDFrom(r.Context()), "user_id", u.ID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "could not load attendance history")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"marks": marks})
}
