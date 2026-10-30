package httpapi

import (
	"errors"
	"net/http"
	"strconv"

	"moodlemark/internal/auth"
	"moodlemark/internal/store"
)

func (s *Server) handleAddMoodle(w http.ResponseWriter, r *http.Request, _ *store.User) {
	var req struct {
		URL  string `json:"url"`
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	m, err := s.store.UpsertMoodle(req.URL, req.Name)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_url", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

func (s *Server) handleListMoodles(w http.ResponseWriter, _ *http.Request, u *store.User) {
	ms, err := s.store.ListMoodles()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "could not list moodles")
		return
	}
	type item struct {
		ID             int64  `json:"id"`
		URL            string `json:"url"`
		Name           string `json:"name"`
		HasCredentials bool   `json:"has_credentials"`
	}
	out := make([]item, 0, len(ms))
	for _, m := range ms {
		_, err := s.store.CredentialFor(m.ID, u.ID)
		out = append(out, item{ID: m.ID, URL: m.URL, Name: m.Name, HasCredentials: err == nil})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) moodleFromPath(w http.ResponseWriter, r *http.Request) *store.Moodle {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_id", "moodle id must be an integer")
		return nil
	}
	m, err := s.store.MoodleByID(id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not_found", "no moodle with that id")
		return nil
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "lookup failed")
		return nil
	}
	return m
}

func (s *Server) handlePutCredential(w http.ResponseWriter, r *http.Request, u *store.User) {
	m := s.moodleFromPath(w, r)
	if m == nil {
		return
	}
	var req struct {
		MoodleEmail    string `json:"moodle_email"`
		MoodlePassword string `json:"moodle_password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := auth.ValidateEmail(req.MoodleEmail); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_moodle_email", err.Error())
		return
	}
	if req.MoodlePassword == "" {
		writeErr(w, http.StatusBadRequest, "invalid_moodle_password", "moodle password must not be empty")
		return
	}
	enc, err := store.Encrypt(s.key, []byte(req.MoodlePassword))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "encryption failed")
		return
	}
	if err := s.store.UpsertCredential(m.ID, u.ID, req.MoodleEmail, enc); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "could not store credential")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"moodle_id":    m.ID,
		"user_id":      u.ID,
		"moodle_email": req.MoodleEmail,
		"stored":       true,
	})
}

func (s *Server) handleGetCredential(w http.ResponseWriter, r *http.Request, u *store.User) {
	m := s.moodleFromPath(w, r)
	if m == nil {
		return
	}
	c, err := s.store.CredentialFor(m.ID, u.ID)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not_found", "no credential stored for this user on that moodle")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "lookup failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"moodle_id":    c.MoodleID,
		"moodle_email": c.MoodleEmail,
		"created_at":   c.CreatedAt,
	})
}
