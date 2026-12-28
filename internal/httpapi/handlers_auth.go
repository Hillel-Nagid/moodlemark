package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"moodlemark/internal/auth"
	"moodlemark/internal/store"
)

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if err := auth.ValidateEmail(email); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_email", err.Error())
		return
	}
	if err := auth.ValidatePassword(req.Password); err != nil {
		writeErr(w, http.StatusBadRequest, "weak_password", err.Error())
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "hashing failed")
		return
	}
	id, err := s.store.CreateUser(email, hash)
	if errors.Is(err, store.ErrEmailTaken) {
		writeErr(w, http.StatusConflict, "email_taken", "this email is already registered")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "could not create user")
		return
	}
	token, err := auth.NewToken()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "token generation failed")
		return
	}
	if err := s.store.CreateToken(id, auth.HashToken(token), s.cfg.TokenTTL); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "could not persist token")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"token":      token,
		"token_type": "bearer",
		"expires_in": int(s.cfg.TokenTTL.Seconds()),
		"user":       map[string]any{"id": id, "email": email},
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	u, err := s.store.UserByEmail(email)
	if err != nil || !auth.CheckPassword(u.PasswordHash, req.Password) {
		writeErr(w, http.StatusUnauthorized, "invalid_credentials", "invalid email or password")
		return
	}
	token, err := auth.NewToken()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "token generation failed")
		return
	}
	if err := s.store.CreateToken(u.ID, auth.HashToken(token), s.cfg.TokenTTL); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "could not persist token")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token":      token,
		"token_type": "bearer",
		"expires_in": int(s.cfg.TokenTTL.Seconds()),
		"user":       map[string]any{"id": u.ID, "email": u.Email},
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request, u *store.User) {
	if token := extractBearerToken(r); token != "" {
		_ = s.store.DeleteToken(auth.HashToken(token))
	}
	s.att.InvalidateUser(u.ID)
	w.WriteHeader(http.StatusNoContent)
}
