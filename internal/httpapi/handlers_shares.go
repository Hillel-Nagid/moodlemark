package httpapi

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"moodlemark/internal/att"
	"moodlemark/internal/auth"
	"moodlemark/internal/store"
)

type sharePageData struct {
	Status       string
	Token        string
	DeepLink     template.URL
	ExpiresAt    string
	APKAvailable bool
	Version      string
}

func newShareToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// extractShareToken accepts a raw invite token, a moodlemark://share/<token>
// deep link, or an https://<host>/share/<token> URL.
func extractShareToken(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "moodlemark://share/") {
		tok := trimmed[len("moodlemark://share/"):]
		if idx := strings.IndexAny(tok, "?#/"); idx >= 0 {
			tok = tok[:idx]
		}
		return strings.TrimSpace(tok)
	}
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		if u, err := url.Parse(trimmed); err == nil {
			parts := strings.Split(strings.Trim(u.Path, "/"), "/")
			for i := 0; i < len(parts)-1; i++ {
				if strings.EqualFold(parts[i], "share") && parts[i+1] != "" {
					return strings.TrimSpace(parts[i+1])
				}
			}
		}
	}
	if strings.ContainsAny(trimmed, " \t\r\n/") {
		return ""
	}
	return trimmed
}

func (s *Server) handleCreateShareInvite(w http.ResponseWriter, r *http.Request, u *store.User) {
	reqID := requestIDFrom(r.Context())
	m := s.ownerMoodleFromPath(w, r, u)
	if m == nil {
		return
	}
	rawToken, err := newShareToken()
	if err != nil {
		slog.Error("share invite: token generation failed", "req_id", reqID, "user_id", u.ID, "moodle_id", m.ID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "could not generate share link")
		return
	}
	inv, err := s.store.CreateShareInvite(u.ID, m.ID, auth.HashToken(rawToken), s.cfg.ShareInviteTTL)
	if err != nil {
		slog.Error("share invite: store create failed", "req_id", reqID, "user_id", u.ID, "moodle_id", m.ID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "could not create share invite")
		return
	}
	publicURL, _ := s.derivePublicURL(r)
	shareURL := publicURL + "/share/" + rawToken
	deepLink := "moodlemark://share/" + rawToken
	slog.Info("moodle share invite created",
		"req_id", reqID, "user_id", u.ID, "moodle_id", m.ID, "invite_id", inv.ID, "expires_at", inv.ExpiresAt)
	writeJSON(w, http.StatusCreated, map[string]any{
		"id":         inv.ID,
		"moodle_id":  inv.MoodleID,
		"token":      rawToken,
		"share_url":  shareURL,
		"deep_link":  deepLink,
		"created_at": inv.CreatedAt,
		"expires_at": inv.ExpiresAt,
	})
}

func (s *Server) handleListMoodleShares(w http.ResponseWriter, r *http.Request, u *store.User) {
	m := s.ownerMoodleFromPath(w, r, u)
	if m == nil {
		return
	}
	shares, invites, err := s.store.ListMoodleShares(u.ID, m.ID)
	if err != nil {
		slog.Error("list moodle shares failed", "req_id", requestIDFrom(r.Context()), "user_id", u.ID, "moodle_id", m.ID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "could not load shares")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"shares":  shares,
		"invites": invites,
	})
}

func (s *Server) handleRevokeShareInvite(w http.ResponseWriter, r *http.Request, u *store.User) {
	m := s.ownerMoodleFromPath(w, r, u)
	if m == nil {
		return
	}
	invID, err := strconv.ParseInt(r.PathValue("inviteId"), 10, 64)
	if err != nil || invID <= 0 {
		writeErr(w, http.StatusBadRequest, "bad_id", "invite id must be a positive integer")
		return
	}
	if err := s.store.RevokeShareInvite(u.ID, m.ID, invID); errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not_found", "share invite not found")
		return
	} else if err != nil {
		slog.Error("revoke share invite failed", "req_id", requestIDFrom(r.Context()), "user_id", u.ID, "moodle_id", m.ID, "invite_id", invID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "could not revoke invite")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRevokeMoodleShare(w http.ResponseWriter, r *http.Request, u *store.User) {
	m := s.ownerMoodleFromPath(w, r, u)
	if m == nil {
		return
	}
	recipientID, err := strconv.ParseInt(r.PathValue("userId"), 10, 64)
	if err != nil || recipientID <= 0 {
		writeErr(w, http.StatusBadRequest, "bad_id", "user id must be a positive integer")
		return
	}
	if err := s.store.RevokeMoodleShare(u.ID, m.ID, recipientID); errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not_found", "shared user not found")
		return
	} else if err != nil {
		slog.Error("revoke moodle share failed", "req_id", requestIDFrom(r.Context()), "user_id", u.ID, "moodle_id", m.ID, "recipient_id", recipientID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "could not revoke share")
		return
	}
	slog.Info("moodle share revoked",
		"req_id", requestIDFrom(r.Context()), "owner_id", u.ID, "moodle_id", m.ID, "recipient_id", recipientID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleLeaveMoodleShare(w http.ResponseWriter, r *http.Request, u *store.User) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "bad_id", "moodle id must be a positive integer")
		return
	}
	if err := s.store.LeaveMoodleShare(u.ID, id); errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, att.CodeMoodleNotConfigured, "no shared moodle found with that id")
		return
	} else if err != nil {
		slog.Error("leave moodle share failed", "req_id", requestIDFrom(r.Context()), "user_id", u.ID, "moodle_id", id, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "could not leave shared moodle")
		return
	}
	slog.Info("user left shared moodle",
		"req_id", requestIDFrom(r.Context()), "user_id", u.ID, "moodle_id", id)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAcceptShare(w http.ResponseWriter, r *http.Request, u *store.User) {
	reqID := requestIDFrom(r.Context())
	var req struct {
		Token string `json:"token"`
		Alias string `json:"alias"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	rawToken := extractShareToken(req.Token)
	if rawToken == "" || len(rawToken) < 16 || len(rawToken) > 128 {
		writeErr(w, http.StatusBadRequest, "invite_invalid", "invalid share invite code or link")
		return
	}
	am, err := s.store.RedeemShareInvite(u.ID, auth.HashToken(rawToken), req.Alias)
	switch {
	case errors.Is(err, store.ErrInviteInvalid):
		writeErr(w, http.StatusNotFound, "invite_invalid", "this share link is invalid, expired, or revoked")
		return
	case errors.Is(err, store.ErrInviteAlreadyRedeemed):
		writeErr(w, http.StatusConflict, "invite_already_used", "this share link has already been used")
		return
	case errors.Is(err, store.ErrSelfShare):
		writeErr(w, http.StatusBadRequest, "self_share", "you cannot accept your own share link")
		return
	case errors.Is(err, store.ErrAlreadyShared):
		writeErr(w, http.StatusConflict, "already_shared", "this Moodle account is already linked to your account")
		return
	case err != nil:
		slog.Error("accept share invite failed", "req_id", reqID, "user_id", u.ID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "could not accept share invite")
		return
	}
	slog.Info("moodle share accepted",
		"req_id", reqID, "recipient_id", u.ID, "moodle_id", am.Moodle.ID, "owner_id", am.Moodle.UserID)
	writeJSON(w, http.StatusOK, s.att.AccessibleMoodleView(am))
}

func (s *Server) handleShareLandingPage(w http.ResponseWriter, r *http.Request) {
	rawToken := extractShareToken(r.PathValue("token"))
	status := "not_found"
	expiresAt := ""
	if rawToken != "" && len(rawToken) >= 16 && len(rawToken) <= 128 {
		st, exp, err := s.store.ShareInviteStatus(auth.HashToken(rawToken))
		if err == nil {
			status = st
			if !exp.IsZero() {
				expiresAt = exp.UTC().Format("2006-01-02 15:04 UTC")
			}
		}
	}

	apk, apkOK := s.getAPKInfo()
	version := s.cfg.Version
	if apkOK && apk.versionName != "" {
		version = apk.versionName
	}

	data := sharePageData{
		Status:       status,
		Token:        rawToken,
		DeepLink:     template.URL("moodlemark://share/" + url.PathEscape(rawToken)),
		ExpiresAt:    expiresAt,
		APKAvailable: apkOK,
		Version:      version,
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy",
		"default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")

	if s.sharePageT != nil {
		var buf bytes.Buffer
		if err := s.sharePageT.Execute(&buf, data); err == nil {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(buf.Bytes())
			return
		}
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(sharePageHTML))
}

// handleAssetLinks serves Android Digital Asset Links when ANDROID_APP_CERT_SHA256
// is configured so https://<host>/share/{token} can open directly in MoodleMark.
func (s *Server) handleAssetLinks(w http.ResponseWriter, _ *http.Request) {
	raw := strings.TrimSpace(s.cfg.AndroidAppCertSHA256)
	if raw == "" {
		writeErr(w, http.StatusNotFound, "not_found", "assetlinks not configured")
		return
	}
	parts := strings.Split(raw, ",")
	fps := make([]string, 0, len(parts))
	for _, p := range parts {
		if fp := strings.TrimSpace(p); fp != "" {
			fps = append(fps, strings.ToUpper(fp))
		}
	}
	if len(fps) == 0 {
		writeErr(w, http.StatusNotFound, "not_found", "assetlinks not configured")
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=3600")
	writeJSON(w, http.StatusOK, []map[string]any{
		{
			"relation": []string{"delegate_permission/common.handle_all_urls"},
			"target": map[string]any{
				"namespace":                "android_app",
				"package_name":             "com.moodlemark.app",
				"sha256_cert_fingerprints": fps,
			},
		},
	})
}
