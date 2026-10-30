// Package httpapi exposes the REST + SSE API of the service.
package httpapi

import (
	"net/http"

	"moodlemark/internal/att"
	"moodlemark/internal/config"
	"moodlemark/internal/store"
)

type Server struct {
	cfg   config.Config
	store *store.Store
	key   []byte
	att   *att.Service
	inner *http.ServeMux
}

func New(cfg config.Config, st *store.Store, key []byte, svc *att.Service) *Server {
	s := &Server{cfg: cfg, store: st, key: key, att: svc}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("POST /api/auth/register", s.handleRegister)
	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/auth/logout", s.requireUser(s.handleLogout))
	mux.HandleFunc("GET /api/moodles", s.requireUser(s.handleListMoodles))
	mux.HandleFunc("POST /api/moodles", s.requireUser(s.handleAddMoodle))
	mux.HandleFunc("POST /api/moodles/{id}/credentials", s.requireUser(s.handlePutCredential))
	mux.HandleFunc("GET /api/moodles/{id}/credentials", s.requireUser(s.handleGetCredential))
	mux.HandleFunc("POST /api/warm", s.requireUser(s.handleWarm))
	mux.HandleFunc("POST /api/attendance/mark", s.requireUser(s.handleMark))

	s.inner = mux
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.logMiddleware(s.recoverMiddleware(s.inner)).ServeHTTP(w, r)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleIndex(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"service": "moodlemark",
		"endpoints": []string{
			"POST /api/auth/register {email,password}",
			"POST /api/auth/login {email,password} -> {token}",
			"POST /api/auth/logout",
			"GET  /api/moodles",
			"POST /api/moodles {url,name}",
			"POST /api/moodles/{id}/credentials {moodle_email,moodle_password}",
			"GET  /api/moodles/{id}/credentials",
			"POST /api/warm {moodle_url}",
			"POST /api/attendance/mark {link} -> SSE stream of steps + result",
		},
	})
}
