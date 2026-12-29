package httpapi

import (
	"errors"
	"log/slog"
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

func (s *Server) handleListMoodles(w http.ResponseWriter, r *http.Request, u *store.User) {
	ms, err := s.store.ListAccessibleMoodles(u.ID)
	if err != nil {
		slog.Error("list moodles failed", "req_id", requestIDFrom(r.Context()), "user_id", u.ID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "could not list moodles")
		return
	}
	out := make([]att.MoodleView, 0, len(ms))
	for i := range ms {
		out = append(out, s.att.AccessibleMoodleView(&ms[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"moodles": out})
}

func (s *Server) handleAddMoodle(w http.ResponseWriter, r *http.Request, u *store.User) {
	reqID := requestIDFrom(r.Context())
	var req struct {
		URL            string                `json:"url"`
		Name           string                `json:"name"`
		MoodleEmail    string                `json:"moodle_email"`
		MoodlePassword string                `json:"moodle_password"`
		AuthMode       string                `json:"auth_mode"` // "password" (default) | "browser"
		Cookies        []moodle.StoredCookie `json:"cookies"`
		SkipVerify     bool                  `json:"skip_verify"`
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

	isBrowser := strings.EqualFold(strings.TrimSpace(req.AuthMode), store.AuthModeBrowser) ||
		(len(req.Cookies) > 0 && req.MoodlePassword == "")

	if isBrowser {
		if len(req.Cookies) == 0 {
			writeErr(w, http.StatusBadRequest, att.CodeBrowserSignInRequired, "browser sign-in did not capture any Moodle cookies")
			return
		}
		verifiedSess, err := s.att.VerifyCookies(r.Context(), norm, req.Cookies)
		if err != nil {
			code, msg := att.ClassifyLoginError(err)
			slog.Warn("add browser moodle verification failed",
				"req_id", reqID, "user_id", u.ID, "moodle_url", norm,
				"cookie_count", len(req.Cookies), "code", code, "err", err)
			writeErr(w, http.StatusUnprocessableEntity, code, msg)
			return
		}
		cookiesEnc, err := s.att.EncryptCookies(verifiedSess.ExportCookies())
		if err != nil {
			slog.Error("add browser moodle: encrypt cookies failed",
				"req_id", reqID, "user_id", u.ID, "moodle_url", norm, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal", "cookie encryption failed")
			return
		}
		moodleEmail := strings.TrimSpace(req.MoodleEmail)
		m, created, err := s.store.UpsertUserMoodleWithAuth(u.ID, norm, req.Name, moodleEmail, store.AuthModeBrowser, []byte{}, cookiesEnc)
		if err != nil {
			slog.Error("add browser moodle: store upsert failed",
				"req_id", reqID, "user_id", u.ID, "moodle_url", norm, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal", "could not save moodle connection")
			return
		}
		s.att.PutVerifiedSession(u.ID, m.ID, verifiedSess)
		cnt, names := verifiedSess.CookieSummary()
		slog.Info("browser moodle connected",
			"req_id", reqID, "user_id", u.ID, "moodle_id", m.ID, "moodle_url", norm,
			"cookie_count", cnt, "cookie_names", names)

		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		writeJSON(w, status, s.att.MoodleView(m))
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
	var cookiesEnc []byte
	if !req.SkipVerify {
		sess, err := s.att.VerifyCredentials(r.Context(), norm, moodleEmail, req.MoodlePassword)
		if err != nil {
			code, msg := att.ClassifyLoginError(err)
			slog.Warn("add moodle credential verification failed",
				"req_id", reqID, "user_id", u.ID, "moodle_url", norm,
				"code", code, "err", err)
			writeErr(w, http.StatusUnprocessableEntity, code, msg)
			return
		}
		verifiedSess = sess
		if encC, cerr := s.att.EncryptCookies(sess.ExportCookies()); cerr == nil {
			cookiesEnc = encC
		}
	}

	enc, err := store.Encrypt(s.key, []byte(req.MoodlePassword))
	if err != nil {
		slog.Error("add moodle: password encryption failed",
			"req_id", reqID, "user_id", u.ID, "moodle_url", norm, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "encryption failed")
		return
	}
	m, created, err := s.store.UpsertUserMoodleWithAuth(u.ID, norm, req.Name, moodleEmail, store.AuthModePassword, enc, cookiesEnc)
	if err != nil {
		slog.Error("add moodle: store upsert failed",
			"req_id", reqID, "user_id", u.ID, "moodle_url", norm, "err", err)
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

func (s *Server) accessibleMoodleFromPath(w http.ResponseWriter, r *http.Request, u *store.User) *store.AccessibleMoodle {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "bad_id", "moodle id must be a positive integer")
		return nil
	}
	am, err := s.store.AccessibleMoodleByID(u.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, att.CodeMoodleNotConfigured, "no moodle found with that id")
		return nil
	}
	if err != nil {
		slog.Error("moodle lookup failed", "req_id", requestIDFrom(r.Context()), "user_id", u.ID, "moodle_id", id, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "lookup failed")
		return nil
	}
	return am
}

func (s *Server) ownerMoodleFromPath(w http.ResponseWriter, r *http.Request, u *store.User) *store.UserMoodle {
	am := s.accessibleMoodleFromPath(w, r, u)
	if am == nil {
		return nil
	}
	if !am.IsOwner {
		writeErr(w, http.StatusForbidden, "forbidden", "only the Moodle owner can perform this action")
		return nil
	}
	return &am.Moodle
}

func (s *Server) handleImportMoodleSession(w http.ResponseWriter, r *http.Request, u *store.User) {
	reqID := requestIDFrom(r.Context())
	am := s.accessibleMoodleFromPath(w, r, u)
	if am == nil {
		return
	}
	existing := &am.Moodle

	var req struct {
		Name        *string               `json:"name"`
		MoodleEmail *string               `json:"moodle_email"`
		Cookies     []moodle.StoredCookie `json:"cookies"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.Cookies) == 0 {
		writeErr(w, http.StatusBadRequest, att.CodeBrowserSignInRequired, "browser sign-in did not capture any Moodle cookies")
		return
	}

	verifiedSess, err := s.att.VerifyCookies(r.Context(), existing.URL, req.Cookies)
	if err != nil {
		code, msg := att.ClassifyLoginError(err)
		slog.Warn("import moodle browser session failed",
			"req_id", reqID, "user_id", u.ID, "moodle_id", existing.ID,
			"moodle_url", existing.URL, "cookie_count", len(req.Cookies),
			"code", code, "err", err)
		writeErr(w, http.StatusUnprocessableEntity, code, msg)
		return
	}
	cookiesEnc, err := s.att.EncryptCookies(verifiedSess.ExportCookies())
	if err != nil {
		slog.Error("import moodle session: encrypt cookies failed",
			"req_id", reqID, "user_id", u.ID, "moodle_id", existing.ID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "cookie encryption failed")
		return
	}

	if am.IsOwner {
		name := existing.Name
		if req.Name != nil && strings.TrimSpace(*req.Name) != "" {
			name = strings.TrimSpace(*req.Name)
		}
		email := existing.MoodleEmail
		if req.MoodleEmail != nil {
			email = strings.TrimSpace(*req.MoodleEmail)
		}
		if _, err := s.store.UpdateUserMoodleBrowserSession(existing.UserID, existing.ID, name, email, cookiesEnc); err != nil {
			slog.Error("import moodle session: store update failed",
				"req_id", reqID, "user_id", u.ID, "moodle_id", existing.ID, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal", "could not save moodle session")
			return
		}
	} else {
		// Linked recipient refreshing browser cookies on a shared Moodle:
		// preserve the owner's auth_mode and stored encrypted password intact.
		if err := s.store.UpdateMoodleCookiesByID(existing.ID, cookiesEnc); err != nil {
			slog.Error("import shared moodle session: store update failed",
				"req_id", reqID, "user_id", u.ID, "owner_id", existing.UserID, "moodle_id", existing.ID, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal", "could not save moodle session")
			return
		}
	}

	s.att.PutVerifiedSession(existing.UserID, existing.ID, verifiedSess)
	cnt, names := verifiedSess.CookieSummary()
	slog.Info("moodle browser session imported",
		"req_id", reqID, "user_id", u.ID, "owner_id", existing.UserID, "is_owner", am.IsOwner,
		"moodle_id", existing.ID, "moodle_url", existing.URL, "cookie_count", cnt, "cookie_names", names)

	reloaded, err := s.store.AccessibleMoodleByID(u.ID, existing.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "could not reload moodle")
		return
	}
	writeJSON(w, http.StatusOK, s.att.AccessibleMoodleView(reloaded))
}

func (s *Server) handleUpdateMoodle(w http.ResponseWriter, r *http.Request, u *store.User) {
	reqID := requestIDFrom(r.Context())
	am := s.accessibleMoodleFromPath(w, r, u)
	if am == nil {
		return
	}
	existing := &am.Moodle

	var req struct {
		Name           *string `json:"name"`
		Alias          *string `json:"alias"`
		MoodleEmail    *string `json:"moodle_email"`
		MoodlePassword *string `json:"moodle_password"`
		AutoMark       *bool   `json:"auto_mark"`
		SkipVerify     bool    `json:"skip_verify"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}

	// Linked recipient can only update their own local display label (alias) and auto_mark toggle.
	if !am.IsOwner {
		if req.MoodleEmail != nil || (req.MoodlePassword != nil && *req.MoodlePassword != "") {
			writeErr(w, http.StatusForbidden, "forbidden", "only the Moodle owner can edit Moodle credentials")
			return
		}
		aliasPtr := req.Alias
		if aliasPtr == nil {
			aliasPtr = req.Name
		}
		updated, err := s.store.UpdateSharedMoodlePreferences(u.ID, existing.ID, aliasPtr, req.AutoMark)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, att.CodeMoodleNotConfigured, "no moodle found with that id")
			return
		}
		if err != nil {
			slog.Error("update shared moodle preferences failed",
				"req_id", reqID, "user_id", u.ID, "moodle_id", existing.ID, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal", "could not update shared moodle")
			return
		}
		writeJSON(w, http.StatusOK, s.att.AccessibleMoodleView(updated))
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

	// Browser-authenticated Moodle with only metadata/auto_mark update (no password supplied).
	if existing.AuthMode == store.AuthModeBrowser && (req.MoodlePassword == nil || *req.MoodlePassword == "") {
		email := existing.MoodleEmail
		if req.MoodleEmail != nil {
			email = strings.TrimSpace(*req.MoodleEmail)
		}
		if _, err := s.store.UpdateUserMoodleMetadata(u.ID, existing.ID, name, email); errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, att.CodeMoodleNotConfigured, "no moodle found with that id")
			return
		} else if err != nil {
			slog.Error("update browser moodle metadata failed",
				"req_id", reqID, "user_id", u.ID, "moodle_id", existing.ID, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal", "could not update moodle")
			return
		}
		if req.AutoMark != nil {
			if err := s.store.UpdateOwnerMoodleAutoMark(u.ID, existing.ID, *req.AutoMark); err != nil {
				slog.Error("update browser moodle auto_mark failed",
					"req_id", reqID, "user_id", u.ID, "moodle_id", existing.ID, "err", err)
				writeErr(w, http.StatusInternalServerError, "internal", "could not update auto_mark")
				return
			}
		}
		reloaded, err := s.store.AccessibleMoodleByID(u.ID, existing.ID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", "could not reload moodle")
			return
		}
		writeJSON(w, http.StatusOK, s.att.AccessibleMoodleView(reloaded))
		return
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

	if !credsChanged {
		// Metadata and/or auto_mark update only on password-mode Moodle: preserve cookies and session!
		if _, err := s.store.UpdateUserMoodleMetadata(u.ID, existing.ID, name, email); errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, att.CodeMoodleNotConfigured, "no moodle found with that id")
			return
		} else if err != nil {
			slog.Error("update moodle metadata failed",
				"req_id", reqID, "user_id", u.ID, "moodle_id", existing.ID, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal", "could not update moodle")
			return
		}
		if req.AutoMark != nil {
			if err := s.store.UpdateOwnerMoodleAutoMark(u.ID, existing.ID, *req.AutoMark); err != nil {
				slog.Error("update moodle auto_mark failed",
					"req_id", reqID, "user_id", u.ID, "moodle_id", existing.ID, "err", err)
				writeErr(w, http.StatusInternalServerError, "internal", "could not update auto_mark")
				return
			}
		}
		reloaded, err := s.store.AccessibleMoodleByID(u.ID, existing.ID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", "could not reload moodle")
			return
		}
		writeJSON(w, http.StatusOK, s.att.AccessibleMoodleView(reloaded))
		return
	}

	var verifiedSess *moodle.Session
	if plainPW == "" {
		dec, err := store.Decrypt(s.key, existing.PasswordEnc)
		if err != nil {
			slog.Warn("update moodle: decrypt existing password failed",
				"req_id", reqID, "user_id", u.ID, "moodle_id", existing.ID, "err", err)
			writeErr(w, http.StatusBadRequest, "invalid_moodle_password", "please re-enter your Moodle password")
			return
		}
		plainPW = string(dec)
	}
	if !req.SkipVerify {
		sess, err := s.att.VerifyCredentials(r.Context(), existing.URL, email, plainPW)
		if err != nil {
			code, msg := att.ClassifyLoginError(err)
			slog.Warn("update moodle credential verification failed",
				"req_id", reqID, "user_id", u.ID, "moodle_id", existing.ID,
				"moodle_url", existing.URL, "code", code, "err", err)
			writeErr(w, http.StatusUnprocessableEntity, code, msg)
			return
		}
		verifiedSess = sess
	}
	enc, err := store.Encrypt(s.key, []byte(plainPW))
	if err != nil {
		slog.Error("update moodle: encryption failed",
			"req_id", reqID, "user_id", u.ID, "moodle_id", existing.ID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "encryption failed")
		return
	}
	pwEnc = enc

	updated, err := s.store.UpdateUserMoodle(u.ID, existing.ID, name, email, pwEnc)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, att.CodeMoodleNotConfigured, "no moodle found with that id")
		return
	}
	if err != nil {
		slog.Error("update moodle failed",
			"req_id", reqID, "user_id", u.ID, "moodle_id", existing.ID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "could not update moodle")
		return
	}
	if req.AutoMark != nil {
		_ = s.store.UpdateOwnerMoodleAutoMark(u.ID, updated.ID, *req.AutoMark)
	}

	if verifiedSess != nil {
		s.att.PutVerifiedSession(u.ID, updated.ID, verifiedSess)
		if encC, cerr := s.att.EncryptCookies(verifiedSess.ExportCookies()); cerr == nil && len(encC) > 0 {
			_ = s.store.UpdateUserMoodleCookies(u.ID, updated.ID, encC)
		}
	} else {
		s.att.InvalidateSession(u.ID, updated.ID)
	}

	reloaded, err := s.store.AccessibleMoodleByID(u.ID, updated.ID)
	if err != nil {
		writeJSON(w, http.StatusOK, s.att.MoodleView(updated))
		return
	}
	writeJSON(w, http.StatusOK, s.att.AccessibleMoodleView(reloaded))
}

func (s *Server) handleDeleteMoodle(w http.ResponseWriter, r *http.Request, u *store.User) {
	m := s.ownerMoodleFromPath(w, r, u)
	if m == nil {
		return
	}
	if err := s.store.DeleteUserMoodle(u.ID, m.ID); errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, att.CodeMoodleNotConfigured, "no moodle found with that id")
		return
	} else if err != nil {
		slog.Error("delete moodle failed", "req_id", requestIDFrom(r.Context()), "user_id", u.ID, "moodle_id", m.ID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "could not delete moodle")
		return
	}
	s.att.InvalidateSession(u.ID, m.ID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRevokeMoodleSession(w http.ResponseWriter, r *http.Request, u *store.User) {
	m := s.ownerMoodleFromPath(w, r, u)
	if m == nil {
		return
	}
	s.att.InvalidateSession(u.ID, m.ID)
	if err := s.store.ClearUserMoodleCookies(u.ID, m.ID); err != nil {
		slog.Error("clear moodle cookies failed",
			"req_id", requestIDFrom(r.Context()), "user_id", u.ID, "moodle_id", m.ID, "err", err)
	}
	w.WriteHeader(http.StatusNoContent)
}
