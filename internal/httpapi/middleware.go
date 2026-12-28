package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"moodlemark/internal/auth"
	"moodlemark/internal/store"
)

type ctxKey int

const (
	userKey  ctxKey = 1
	reqIDKey ctxKey = 2
	recKey   ctxKey = 3
)

func newReqID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func requestIDFrom(ctx context.Context) string {
	if v, ok := ctx.Value(reqIDKey).(string); ok {
		return v
	}
	return ""
}

func extractBearerToken(r *http.Request) string {
	hdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(hdr) < 7 || !strings.EqualFold(hdr[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(hdr[7:])
}

// requireUser authenticates the request strictly via Authorization: Bearer <token>.
func (s *Server) requireUser(next func(http.ResponseWriter, *http.Request, *store.User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := extractBearerToken(r)
		if token == "" {
			writeErr(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
			return
		}
		u, err := s.store.UserByToken(auth.HashToken(token))
		if err != nil {
			slog.Warn("auth token rejected",
				"req_id", requestIDFrom(r.Context()), "path", r.URL.Path, "client_ip", clientIP(r), "err", err)
			writeErr(w, http.StatusUnauthorized, "unauthorized", "invalid or expired token")
			return
		}
		if rec, ok := r.Context().Value(recKey).(*statusRecorder); ok {
			rec.userID = u.ID
		}
		next(w, r.WithContext(context.WithValue(r.Context(), userKey, u)), u)
	}
}

func (s *Server) limitIP(lim *rateLimiter, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.cfg.DisableRateLimit && lim != nil && !lim.allow(clientIP(r)) {
			slog.Warn("ip rate limit exceeded",
				"req_id", requestIDFrom(r.Context()), "path", r.URL.Path, "client_ip", clientIP(r))
			w.Header().Set("Retry-After", "5")
			writeErr(w, http.StatusTooManyRequests, "rate_limited", "too many requests; please wait a moment")
			return
		}
		next(w, r)
	}
}

func (s *Server) limitUser(lim *rateLimiter, next func(http.ResponseWriter, *http.Request, *store.User)) func(http.ResponseWriter, *http.Request, *store.User) {
	return func(w http.ResponseWriter, r *http.Request, u *store.User) {
		if !s.cfg.DisableRateLimit && lim != nil && !lim.allow("u:"+strconv.FormatInt(u.ID, 10)) {
			slog.Warn("user rate limit exceeded",
				"req_id", requestIDFrom(r.Context()), "user_id", u.ID, "path", r.URL.Path)
			w.Header().Set("Retry-After", "5")
			writeErr(w, http.StatusTooManyRequests, "rate_limited", "too many requests; please wait a moment")
			return
		}
		next(w, r, u)
	}
}

func clientIP(r *http.Request) string {
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		if first, _, ok := strings.Cut(xff, ","); ok {
			return strings.TrimSpace(first)
		}
		return xff
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}

type statusRecorder struct {
	http.ResponseWriter
	status  int
	userID  int64
	errCode string
	errMsg  string
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) recordError(code, msg string) {
	r.errCode = code
	r.errMsg = msg
}

// Flush keeps the SSE writer working through the middleware wrapper.
func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *Server) securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("panic recovered",
					"req_id", requestIDFrom(r.Context()),
					"method", r.Method,
					"path", r.URL.Path,
					"panic", rec,
					"stack", string(debug.Stack()))
				writeErr(w, http.StatusInternalServerError, "internal", "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) logMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		reqID := newReqID()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		w.Header().Set("X-Request-Id", reqID)

		ctx := context.WithValue(r.Context(), reqIDKey, reqID)
		ctx = context.WithValue(ctx, recKey, rec)
		next.ServeHTTP(rec, r.WithContext(ctx))

		durMS := time.Since(start).Milliseconds()
		attrs := []any{
			"req_id", reqID,
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"dur_ms", durMS,
		}
		if rec.userID > 0 {
			attrs = append(attrs, "user_id", rec.userID)
		}
		if rec.status >= 400 {
			attrs = append(attrs, "client_ip", clientIP(r))
			if rec.errCode != "" {
				attrs = append(attrs, "error_code", rec.errCode)
			}
			if rec.errMsg != "" {
				attrs = append(attrs, "error_msg", rec.errMsg)
			}
		}
		switch {
		case rec.status >= 500:
			slog.Error("request failed", attrs...)
		case rec.status >= 400:
			slog.Warn("request error", attrs...)
		default:
			slog.Info("request", attrs...)
		}
	})
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	if rec, ok := w.(*statusRecorder); ok {
		rec.recordError(code, msg)
	}
	writeJSON(w, status, map[string]string{
		"error": msg,
		"code":  code,
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		slog.Warn("invalid json request body",
			"req_id", requestIDFrom(r.Context()), "path", r.URL.Path, "err", err)
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body: "+err.Error())
		return false
	}
	return true
}
