// Package httpapi exposes the MoodleMark v2 REST + SSE API, APK update
// metadata, Moodle sharing invite pages, and embedded landing page.
package httpapi

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"moodlemark/internal/att"
	"moodlemark/internal/config"
	"moodlemark/internal/store"
)

//go:embed landing.html
var landingHTML string

//go:embed share_page.html
var sharePageHTML string

//go:embed assets/app-preview-light.png
var appPreviewLightPNG []byte

//go:embed assets/app-preview-dark.png
var appPreviewDarkPNG []byte

const faviconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><defs><linearGradient id="mm_fav_bg" x1="10" y1="0" x2="54" y2="64" gradientUnits="userSpaceOnUse"><stop offset="0%" stop-color="#2274F8"/><stop offset="52%" stop-color="#0B57D0"/><stop offset="100%" stop-color="#073992"/></linearGradient><radialGradient id="mm_fav_glow" cx="22%" cy="16%" r="68%"><stop offset="0%" stop-color="#60A5FA" stop-opacity="0.28"/><stop offset="100%" stop-color="#0B57D0" stop-opacity="0"/></radialGradient><linearGradient id="mm_fav_rim" x1="32" y1="0" x2="32" y2="64" gradientUnits="userSpaceOnUse"><stop offset="0%" stop-color="#FFFFFF" stop-opacity="0.34"/><stop offset="100%" stop-color="#FFFFFF" stop-opacity="0.05"/></linearGradient><linearGradient id="mm_fav_qr" x1="13" y1="13" x2="51" y2="51" gradientUnits="userSpaceOnUse"><stop offset="0%" stop-color="#E0EEFF"/><stop offset="100%" stop-color="#8EC0FF"/></linearGradient><linearGradient id="mm_fav_chk" x1="34" y1="26" x2="36" y2="50" gradientUnits="userSpaceOnUse"><stop offset="0%" stop-color="#FFFFFF"/><stop offset="100%" stop-color="#E5F0FF"/></linearGradient></defs><rect width="64" height="64" rx="15" fill="url(#mm_fav_bg)"/><rect width="64" height="64" rx="15" fill="url(#mm_fav_glow)"/><rect x="13.5" y="13.5" width="15.5" height="15.5" rx="3.4" fill="none" stroke="url(#mm_fav_qr)" stroke-width="4.0"/><rect x="18.6" y="18.6" width="5.3" height="5.3" rx="1.3" fill="#FFFFFF"/><path d="M38.5 13.5 H46.5 A4 4 0 0 1 50.5 17.5 V21.5" fill="none" stroke="url(#mm_fav_qr)" stroke-width="4.0" stroke-linecap="round"/><path d="M13.5 39.5 V46.5 A4 4 0 0 0 17.5 50.5 H20.5" fill="none" stroke="url(#mm_fav_qr)" stroke-width="4.0" stroke-linecap="round"/><path d="M26.5 40.8 L34 48.3 L51 30.3" fill="none" stroke="#05215C" stroke-opacity="0.36" stroke-width="6.4" stroke-linecap="round" stroke-linejoin="round"/><path d="M26.5 38.8 L34 46.3 L51 28.3" fill="none" stroke="url(#mm_fav_chk)" stroke-width="6.4" stroke-linecap="round" stroke-linejoin="round"/><rect x="0.75" y="0.75" width="62.5" height="62.5" rx="14.25" fill="none" stroke="url(#mm_fav_rim)" stroke-width="1.5"/></svg>`

type landingPageData struct {
	Version      string
	PublicURL    string
	Host         string
	RepoURL      string
	APKAvailable bool
	APKSizeBytes int64
	APKSizeHuman string
	APKSHA256    string
	APKUpdatedAt string
}

type cachedAPK struct {
	path        string
	size        int64
	modTime     time.Time
	sha256Hex   string
	versionCode int
	versionName string
}

type Server struct {
	cfg        config.Config
	store      *store.Store
	key        []byte
	att        *att.Service
	inner      *http.ServeMux
	landingT   *template.Template
	sharePageT *template.Template
	authLimit  *rateLimiter
	warmLimit  *rateLimiter
	markLimit  *rateLimiter
	shareLimit *rateLimiter

	apkMu    sync.Mutex
	apkCache cachedAPK

	policyMu    sync.Mutex
	policyCache cachedUpdatePolicy
}

func New(cfg config.Config, st *store.Store, key []byte, svc *att.Service) *Server {
	if cfg.Version == "" {
		cfg.Version = config.AppVersion
	}
	if cfg.RepoURL == "" {
		cfg.RepoURL = config.DefaultRepoURL
	}
	if cfg.ShareInviteTTL <= 0 {
		cfg.ShareInviteTTL = 24 * time.Hour
	}
	s := &Server{
		cfg:        cfg,
		store:      st,
		key:        key,
		att:        svc,
		authLimit:  newRateLimiter(20, 10),
		warmLimit:  newRateLimiter(30, 10),
		markLimit:  newRateLimiter(60, 15),
		shareLimit: newRateLimiter(20, 10),
	}
	if tmpl, err := template.New("landing").Parse(landingHTML); err == nil {
		s.landingT = tmpl
	}
	if tmpl, err := template.New("share_page").Parse(sharePageHTML); err == nil {
		s.sharePageT = tmpl
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /favicon.svg", s.handleFavicon)
	mux.HandleFunc("GET /favicon.ico", s.handleFavicon)
	mux.HandleFunc("GET /.well-known/assetlinks.json", s.handleAssetLinks)
	mux.HandleFunc("GET /share/{token}", s.handleShareLandingPage)
	mux.HandleFunc("GET /assets/app-preview-light.png", s.handleAssetPNG(appPreviewLightPNG))
	mux.HandleFunc("GET /assets/app-preview-dark.png", s.handleAssetPNG(appPreviewDarkPNG))
	mux.HandleFunc("GET /moodlemark.apk", s.handleDownloadAPK)
	mux.HandleFunc("GET /moodlemark-release.apk", s.handleDownloadAPK)
	mux.HandleFunc("GET /download", s.handleDownloadAPK)
	mux.HandleFunc("GET /moodlemark.apk.sha256", s.handleAPKSHA256)
	mux.HandleFunc("GET /api/apk/info", s.handleAPKInfo)

	mux.HandleFunc("POST /api/auth/register", s.limitIP(s.authLimit, s.handleRegister))
	mux.HandleFunc("POST /api/auth/login", s.limitIP(s.authLimit, s.handleLogin))
	mux.HandleFunc("POST /api/auth/logout", s.requireUser(s.handleLogout))

	mux.HandleFunc("GET /api/moodles", s.requireUser(s.handleListMoodles))
	mux.HandleFunc("POST /api/moodles", s.requireUser(s.limitUser(s.warmLimit, s.handleAddMoodle)))
	mux.HandleFunc("PUT /api/moodles/{id}", s.requireUser(s.limitUser(s.warmLimit, s.handleUpdateMoodle)))
	mux.HandleFunc("DELETE /api/moodles/{id}", s.requireUser(s.handleDeleteMoodle))
	mux.HandleFunc("POST /api/moodles/{id}/session", s.requireUser(s.limitUser(s.warmLimit, s.handleImportMoodleSession)))
	mux.HandleFunc("DELETE /api/moodles/{id}/session", s.requireUser(s.handleRevokeMoodleSession))

	mux.HandleFunc("GET /api/moodles/{id}/shares", s.requireUser(s.handleListMoodleShares))
	mux.HandleFunc("POST /api/moodles/{id}/shares/invites", s.requireUser(s.limitUser(s.shareLimit, s.handleCreateShareInvite)))
	mux.HandleFunc("DELETE /api/moodles/{id}/shares/invites/{inviteId}", s.requireUser(s.handleRevokeShareInvite))
	mux.HandleFunc("DELETE /api/moodles/{id}/shares/{userId}", s.requireUser(s.handleRevokeMoodleShare))
	mux.HandleFunc("DELETE /api/moodles/{id}/leave", s.requireUser(s.handleLeaveMoodleShare))
	mux.HandleFunc("POST /api/shares/accept", s.requireUser(s.limitUser(s.shareLimit, s.handleAcceptShare)))

	mux.HandleFunc("POST /api/warm", s.requireUser(s.limitUser(s.warmLimit, s.handleWarm)))
	mux.HandleFunc("POST /api/attendance/mark", s.requireUser(s.limitUser(s.markLimit, s.handleMark)))
	mux.HandleFunc("GET /api/attendance/history", s.requireUser(s.handleHistory))

	s.inner = mux
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.logMiddleware(s.recoverMiddleware(s.securityHeadersMiddleware(s.inner))).ServeHTTP(w, r)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleFavicon(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(faviconSVG))
}

func (s *Server) handleAssetPNG(data []byte) http.HandlerFunc {
	sum := sha256.Sum256(data)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=604800, immutable")
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}
}

func (s *Server) derivePublicURL(r *http.Request) (publicURL, host string) {
	if s.cfg.PublicURL != "" {
		publicURL = strings.TrimRight(s.cfg.PublicURL, "/")
		host = strings.TrimPrefix(strings.TrimPrefix(publicURL, "https://"), "http://")
		if idx := strings.IndexByte(host, '/'); idx >= 0 {
			host = host[:idx]
		}
		return publicURL, host
	}
	host = r.Host
	if host == "" {
		host = "localhost:9623"
	}
	proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if proto != "http" && proto != "https" {
		if r.TLS != nil {
			proto = "https"
		} else {
			proto = "http"
		}
	}
	return proto + "://" + host, host
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	accept := r.Header.Get("Accept")
	if r.URL.Query().Get("format") == "json" ||
		(strings.Contains(accept, "application/json") && !strings.Contains(accept, "text/html")) {
		writeJSON(w, http.StatusOK, map[string]any{
			"service": "moodlemark",
			"version": s.cfg.Version,
			"endpoints": []string{
				"GET    /healthz",
				"GET    /moodlemark.apk",
				"GET    /moodlemark.apk.sha256",
				"GET    /api/apk/info",
				"GET    /share/{token}",
				"POST   /api/auth/register {email,password} -> {token,expires_in,user}",
				"POST   /api/auth/login {email,password} -> {token,expires_in,user}",
				"POST   /api/auth/logout -> 204",
				"GET    /api/moodles -> {moodles:[...]}",
				"POST   /api/moodles {url,name?,moodle_email?,moodle_password?,auth_mode?,cookies?,skip_verify?}",
				"PUT    /api/moodles/{id} {name?,alias?,moodle_email?,moodle_password?,auto_mark?,skip_verify?}",
				"DELETE /api/moodles/{id} -> 204",
				"POST   /api/moodles/{id}/session {cookies,name?,moodle_email?} -> moodle",
				"DELETE /api/moodles/{id}/session -> 204",
				"GET    /api/moodles/{id}/shares -> {shares:[...],invites:[...]}",
				"POST   /api/moodles/{id}/shares/invites -> {id,token,share_url,deep_link,expires_at}",
				"DELETE /api/moodles/{id}/shares/invites/{inviteId} -> 204",
				"DELETE /api/moodles/{id}/shares/{userId} -> 204",
				"DELETE /api/moodles/{id}/leave -> 204",
				"POST   /api/shares/accept {token,alias?} -> moodle",
				"POST   /api/warm {moodle_id?,moodle_url?} -> {warmed:[...]}",
				"POST   /api/attendance/mark {link,moodle_id?} -> SSE stream (step + account_result? + result)",
				"GET    /api/attendance/history?limit=20 -> {marks:[...]}",
			},
		})
		return
	}

	publicURL, host := s.derivePublicURL(r)
	apk, ok := s.getAPKInfo()
	displayVer := s.cfg.Version
	if ok && apk.versionName != "" {
		displayVer = apk.versionName
	}
	data := landingPageData{
		Version:      displayVer,
		PublicURL:    publicURL,
		Host:         host,
		RepoURL:      s.cfg.RepoURL,
		APKAvailable: ok,
	}
	if ok {
		data.APKSizeBytes = apk.size
		data.APKSizeHuman = formatMB(apk.size)
		data.APKSHA256 = apk.sha256Hex
		data.APKUpdatedAt = apk.modTime.UTC().Format("2006-01-02")
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Security-Policy",
		"default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")

	if s.landingT != nil {
		var buf bytes.Buffer
		if err := s.landingT.Execute(&buf, data); err == nil {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(buf.Bytes())
			return
		}
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, landingHTML)
}

func (s *Server) resolveAPKPath() string {
	candidates := []string{
		s.cfg.APKPath,
		"moodlemark-release.apk",
		"/var/lib/moodlemark/moodlemark-release.apk",
		"/usr/local/share/moodlemark/moodlemark-release.apk",
	}
	for _, p := range candidates {
		if p == "" {
			continue
		}
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return s.cfg.APKPath
}

// getAPKInfo returns cached stat, SHA-256, and parsed AndroidManifest version
// metadata for the APK, re-reading only when path, size, or modTime changes.
func (s *Server) getAPKInfo() (cachedAPK, bool) {
	p := s.resolveAPKPath()
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		return cachedAPK{}, false
	}

	s.apkMu.Lock()
	if s.apkCache.path == p && s.apkCache.size == st.Size() && s.apkCache.modTime.Equal(st.ModTime()) && s.apkCache.sha256Hex != "" {
		c := s.apkCache
		s.apkMu.Unlock()
		return c, true
	}
	s.apkMu.Unlock()

	f, err := os.Open(p)
	if err != nil {
		return cachedAPK{}, false
	}
	h := sha256.New()
	_, copyErr := io.Copy(h, f)
	_ = f.Close()
	if copyErr != nil {
		return cachedAPK{}, false
	}
	sumHex := hex.EncodeToString(h.Sum(nil))

	var verCode int
	var verName string
	if meta, merr := ParseAPKManifest(p); merr == nil {
		verCode = meta.VersionCode
		verName = meta.VersionName
	}

	c := cachedAPK{
		path:        p,
		size:        st.Size(),
		modTime:     st.ModTime(),
		sha256Hex:   sumHex,
		versionCode: verCode,
		versionName: verName,
	}
	s.apkMu.Lock()
	s.apkCache = c
	s.apkMu.Unlock()
	return c, true
}

func formatMB(sizeBytes int64) string {
	mb := float64(sizeBytes) / (1024.0 * 1024.0)
	return fmt.Sprintf("%.2f MB", mb)
}

func (s *Server) handleDownloadAPK(w http.ResponseWriter, r *http.Request) {
	apk, ok := s.getAPKInfo()
	if !ok {
		writeErr(w, http.StatusNotFound, "not_found", "APK file not found on server")
		return
	}
	w.Header().Set("Content-Type", "application/vnd.android.package-archive")
	w.Header().Set("Content-Disposition", `attachment; filename="MoodleMark.apk"`)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", `"`+apk.sha256Hex+`"`)
	http.ServeFile(w, r, apk.path)
}

func (s *Server) handleAPKSHA256(w http.ResponseWriter, _ *http.Request) {
	apk, ok := s.getAPKInfo()
	if !ok {
		writeErr(w, http.StatusNotFound, "not_found", "APK file not found on server")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintf(w, "%s  MoodleMark.apk\n", apk.sha256Hex)
}

func (s *Server) handleAPKInfo(w http.ResponseWriter, _ *http.Request) {
	pol := s.getEffectiveUpdatePolicy()
	apk, ok := s.getAPKInfo()
	if !ok {
		verName := s.cfg.Version
		if pol.VersionName != "" {
			verName = pol.VersionName
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"available":        false,
			"version":          verName,
			"version_name":     verName,
			"version_code":     0,
			"min_version_code": pol.MinVersionCode,
			"release_notes":    pol.ReleaseNotes,
		})
		return
	}

	verCode := apk.versionCode
	if verCode <= 0 {
		verCode = s.cfg.VersionCode
	}
	if pol.VersionCode > 0 {
		verCode = pol.VersionCode
	}

	verName := apk.versionName
	if verName == "" {
		verName = s.cfg.Version
	}
	if pol.VersionName != "" {
		verName = pol.VersionName
	}

	w.Header().Set("Cache-Control", "no-cache")
	writeJSON(w, http.StatusOK, map[string]any{
		"available":        true,
		"filename":         "MoodleMark.apk",
		"version":          verName,
		"version_name":     verName,
		"version_code":     verCode,
		"min_version_code": pol.MinVersionCode,
		"release_notes":    pol.ReleaseNotes,
		"download_url":     "/moodlemark.apk",
		"size_bytes":       apk.size,
		"size_human":       formatMB(apk.size),
		"sha256":           apk.sha256Hex,
		"updated_at":       apk.modTime.UTC().Format(time.RFC3339),
	})
}
