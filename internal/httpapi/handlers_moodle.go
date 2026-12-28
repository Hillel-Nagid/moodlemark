package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"moodlemark/internal/att"
	"moodlemark/internal/moodle"
	"moodlemark/internal/store"
)

func validateMoodleLogin(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" || len(v) > 254 || strings.ContainsAny(v, "\r\n\t") {
		return "", errors.New("moodle username or email is required")
	}
	return v, nil
}

func (s *Server) handleListMoodles(w http.ResponseWriter, _ *http.Request, u *store.User) {
	ms, err := s.store.ListUserMoodles(u.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "could not list moodles")
		return
	}
	out := make([]att.MoodleView, 0, len(ms))
	for i := range ms {
		out = append(out, s.att.MoodleView(&ms[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"moodles": out})
}

func (s *Server) handleAddMoodle(w http.ResponseWriter, r *http.Request, u *store.User) {
	var req struct {
		URL            string `json:"url"`
		Name           string `json:"name"`
		MoodleEmail    string `json:"moodle_email"`
		MoodlePassword string `json:"moodle_password"`
		SkipVerify     bool   `json:"skip_verify"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	norm, err := store.NormalizeURL(req.URL)
	if err != nil {
		writeErr(w, http.StatusBadRequest, att.CodeInvalidLink, err.Error())
		return
	}
	if err := s.att.ValidateTargetURL(norm); err != nil {
		writeErr(w, http.StatusBadRequest, att.CodeInvalidLink, "that Moodle URL points to a restricted local or private address")
		return
	}
	moodleEmail, err := validateMoodleLogin(req.MoodleEmail)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_moodle_email", err.Error())
		return
	}
	if req.MoodlePassword == "" {
		writeErr(w, http.StatusBadRequest, "invalid_moodle_password", "moodle password must not be empty")
		return
	}

	var verifiedSess *moodle.Session
	if !req.SkipVerify {
		sess, err := s.att.VerifyCredentials(r.Context(), norm, moodleEmail, req.MoodlePassword)
		if err != nil {
			code, msg := att.ClassifyLoginError(err)
			writeErr(w, http.StatusUnprocessableEntity, code, msg)
			return
		}
		verifiedSess = sess
	}

	enc, err := store.Encrypt(s.key, []byte(req.MoodlePassword))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "encryption failed")
		return
	}
	m, created, err := s.store.UpsertUserMoodle(u.ID, norm, req.Name, moodleEmail, enc)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "could not save moodle connection")
		return
	}
	if verifiedSess != nil {
		s.att.PutVerifiedSession(u.ID, m.ID, verifiedSess)
	} else {
		s.att.InvalidateSession(u.ID, m.ID)
	}

	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, s.att.MoodleView(m))
}

func (s *Server) userMoodleFromPath(w http.ResponseWriter, r *http.Request, u *store.User) *store.UserMoodle {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "bad_id", "moodle id must be a positive integer")
		return nil
	}
	m, err := s.store.UserMoodleByID(u.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, att.CodeMoodleNotConfigured, "no moodle found with that id")
		return nil
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "lookup failed")
		return nil
	}
	return m
}

func (s *Server) handleUpdateMoodle(w http.ResponseWriter, r *http.Request, u *store.User) {
	existing := s.userMoodleFromPath(w, r, u)
	if existing == nil {
		return
	}
	var req struct {
		Name           *string `json:"name"`
		MoodleEmail    *string `json:"moodle_email"`
		MoodlePassword *string `json:"moodle_password"`
		SkipVerify     bool    `json:"skip_verify"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}

	name := existing.Name
	if req.Name != nil {
		trimmed := strings.TrimSpace(*req.Name)
		if trimmed == "" {
			name = store.DefaultMoodleName(existing.URL)
		} else {
			name = trimmed
		}
	}

	email := existing.MoodleEmail
	credsChanged := false
	if req.MoodleEmail != nil {
		v, err := validateMoodleLogin(*req.MoodleEmail)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid_moodle_email", err.Error())
			return
		}
		if v != email {
			email = v
			credsChanged = true
		}
	}

	pwEnc := existing.PasswordEnc
	var plainPW string
	if req.MoodlePassword != nil && *req.MoodlePassword != "" {
		plainPW = *req.MoodlePassword
		credsChanged = true
	}

	var verifiedSess *moodle.Session
	if credsChanged {
		if plainPW == "" {
			dec, err := store.Decrypt(s.key, existing.PasswordEnc)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "invalid_moodle_password", "please re-enter your Moodle password")
				return
			}
			plainPW = string(dec)
		}
		if !req.SkipVerify {
			sess, err := s.att.VerifyCredentials(r.Context(), existing.URL, email, plainPW)
			if err != nil {
				code, msg := att.ClassifyLoginError(err)
				writeErr(w, http.StatusUnprocessableEntity, code, msg)
				return
			}
			verifiedSess = sess
		}
		enc, err := store.Encrypt(s.key, []byte(plainPW))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", "encryption failed")
			return
		}
		pwEnc = enc
	}

	updated, err := s.store.UpdateUserMoodle(u.ID, existing.ID, name, email, pwEnc)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, att.CodeMoodleNotConfigured, "no moodle found with that id")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "could not update moodle")
		return
	}

	if credsChanged {
		if verifiedSess != nil {
			s.att.PutVerifiedSession(u.ID, updated.ID, verifiedSess)
		} else {
			s.att.InvalidateSession(u.ID, updated.ID)
		}
	}

	writeJSON(w, http.StatusOK, s.att.MoodleView(updated))
}

func (s *Server) handleDeleteMoodle(w http.ResponseWriter, r *http.Request, u *store.User) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "bad_id", "moodle id must be a positive integer")
		return
	}
	if err := s.store.DeleteUserMoodle(u.ID, id); errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, att.CodeMoodleNotConfigured, "no moodle found with that id")
		return
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "could not delete moodle")
		return
	}
	s.att.InvalidateSession(u.ID, id)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRevokeMoodleSession(w http.ResponseWriter, r *http.Request, u *store.User) {
	m := s.userMoodleFromPath(w, r, u)
	if m == nil {
		return
	}
	s.att.InvalidateSession(u.ID, m.ID)
	w.WriteHeader(http.StatusNoContent)
}
