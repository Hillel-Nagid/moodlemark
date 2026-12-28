package httpapi_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"moodlemark/internal/att"
	"moodlemark/internal/config"
	"moodlemark/internal/httpapi"
	"moodlemark/internal/moodle"
	"moodlemark/internal/sessions"
	"moodlemark/internal/store"
)

func newMockMoodle(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/login/index.php", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			fmt.Fprint(w, `<html><body><form method="post" action="/login/index.php">
<input type="hidden" name="logintoken" value="tok1"/>
<input type="text" name="username"/><input type="password" name="password"/>
<button type="submit">Log in</button></form></body></html>`)
			return
		}
		_ = r.ParseForm()
		if r.FormValue("username") == "student@uni.edu" && r.FormValue("password") == "Secret1!" {
			http.SetCookie(w, &http.Cookie{Name: "MoodleSession", Value: "valid-sid", Path: "/"})
			http.Redirect(w, r, "/my/", http.StatusSeeOther)
			return
		}
		fmt.Fprint(w, `<html><body><div class="loginerrors">Invalid username or password.</div>
<form method="post" action="/login/index.php"><input type="password" name="password"/></form></body></html>`)
	})
	mux.HandleFunc("/my/", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("MoodleSession"); err != nil || c.Value != "valid-sid" {
			http.Redirect(w, r, "/login/index.php", http.StatusSeeOther)
			return
		}
		fmt.Fprint(w, `<html><body>Dashboard</body></html>`)
	})
	mux.HandleFunc("/att/mark", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("MoodleSession"); err != nil || c.Value != "valid-sid" {
			http.Redirect(w, r, "/login/index.php", http.StatusSeeOther)
			return
		}
		switch r.URL.Query().Get("token") {
		case "ok":
			fmt.Fprint(w, `<html><body><p>Your attendance has been recorded successfully.</p></body></html>`)
		case "expired":
			fmt.Fprint(w, `<html><body><p>This attendance window has timed out.</p></body></html>`)
		default:
			fmt.Fprint(w, `<html><body><div id="region-main"><p>Unknown link.</p></div></body></html>`)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func newTestServer(t *testing.T, disableRateLimit bool) (*httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	key, err := store.LoadOrCreateKey(filepath.Join(dir, "test.key"))
	if err != nil {
		t.Fatal(err)
	}
	apkFile := filepath.Join(dir, "moodlemark-release.apk")
	if err := os.WriteFile(apkFile, []byte("fake-apk-binary-contents"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		APKPath:             apkFile,
		PublicURL:           "https://mark.example.test",
		Version:             "2.0.0-test",
		SessionFreshness:    time.Hour,
		KeepAliveWindow:     2 * time.Hour,
		MarkDeadline:        30 * time.Second,
		LoginTimeout:        5 * time.Second,
		OpenTimeout:         5 * time.Second,
		SubmitTimeout:       5 * time.Second,
		TokenTTL:            24 * time.Hour,
		AllowPrivateMoodles: true,
		DisableRateLimit:    disableRateLimit,
	}
	client := moodle.NewClientWithConfig(moodle.ClientConfig{AllowPrivate: true})
	mgr := sessions.NewManager(client, cfg.SessionFreshness, cfg.KeepAliveWindow, cfg.LoginTimeout)
	svc := att.New(cfg, st, key, mgr, client)
	api := httpapi.New(cfg, st, key, svc)
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	return srv, apkFile
}

func doJSON(t *testing.T, srv *httptest.Server, method, path, token string, body any) (int, map[string]any, http.Header) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, srv.URL+path, &buf)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return resp.StatusCode, out, resp.Header
}

func TestV2EndToEndFlow(t *testing.T) {
	srv, _ := newTestServer(t, true)
	moodleSrv := newMockMoodle(t)

	// 1. Register returns token directly (1-step signup).
	code, reg, hdr := doJSON(t, srv, "POST", "/api/auth/register", "", map[string]string{
		"email":    "alice@example.com",
		"password": "Password123!",
	})
	if code != http.StatusCreated {
		t.Fatalf("register = %d %+v", code, reg)
	}
	if hdr.Get("X-Content-Type-Options") != "nosniff" || hdr.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("missing security headers: %v", hdr)
	}
	token, _ := reg["token"].(string)
	if token == "" {
		t.Fatalf("register must return bearer token, got %+v", reg)
	}

	// Query-string ?access_token= must be rejected.
	code, _, _ = doJSON(t, srv, "GET", "/api/moodles?access_token="+token, "", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("query-param token must return 401, got %d", code)
	}

	// Warm with 0 moodles -> 404 moodle_not_configured.
	code, errResp, _ := doJSON(t, srv, "POST", "/api/warm", token, nil)
	if code != http.StatusNotFound || errResp["code"] != att.CodeMoodleNotConfigured {
		t.Fatalf("warm empty = %d %+v", code, errResp)
	}

	// 2. Adding a Moodle with wrong credentials returns 422 {error, code} and does NOT save.
	code, badResp, _ := doJSON(t, srv, "POST", "/api/moodles", token, map[string]any{
		"url":             moodleSrv.URL,
		"moodle_email":    "student@uni.edu",
		"moodle_password": "wrong",
	})
	if code != http.StatusUnprocessableEntity || badResp["code"] != att.CodeBadCredentials {
		t.Fatalf("bad creds add = %d %+v", code, badResp)
	}
	_, emptyList, _ := doJSON(t, srv, "GET", "/api/moodles", token, nil)
	if arr, _ := emptyList["moodles"].([]any); len(arr) != 0 {
		t.Fatalf("failed verification must not persist moodle: %+v", emptyList)
	}

	// 3. Adding with valid credentials verifies & warms in 1 call.
	code, mResp, _ := doJSON(t, srv, "POST", "/api/moodles", token, map[string]any{
		"url":             moodleSrv.URL,
		"moodle_email":    "student@uni.edu",
		"moodle_password": "Secret1!",
	})
	if code != http.StatusCreated || mResp["session_state"] != "ready" || mResp["warmed_at"] == "" {
		t.Fatalf("add valid moodle = %d %+v", code, mResp)
	}
	mID := int64(mResp["id"].(float64))
	idStr := strconv.FormatInt(mID, 10)

	// Another user must NOT see Alice's Moodle.
	_, bobReg, _ := doJSON(t, srv, "POST", "/api/auth/register", "", map[string]string{
		"email":    "bob@example.com",
		"password": "Password123!",
	})
	bobToken := bobReg["token"].(string)
	_, bobList, _ := doJSON(t, srv, "GET", "/api/moodles", bobToken, nil)
	if arr, _ := bobList["moodles"].([]any); len(arr) != 0 {
		t.Fatalf("bob should not see alice's moodles: %+v", bobList)
	}

	// 4. PUT updates name cleanly, and rejects bad password without clobbering.
	code, upd, _ := doJSON(t, srv, "PUT", "/api/moodles/"+idStr, token, map[string]any{
		"name": "HUJI CS",
	})
	if code != http.StatusOK || upd["name"] != "HUJI CS" || upd["session_state"] != "ready" {
		t.Fatalf("put name = %d %+v", code, upd)
	}
	code, badUpd, _ := doJSON(t, srv, "PUT", "/api/moodles/"+idStr, token, map[string]any{
		"moodle_password": "still-wrong",
	})
	if code != http.StatusUnprocessableEntity || badUpd["code"] != att.CodeBadCredentials {
		t.Fatalf("put bad password = %d %+v", code, badUpd)
	}

	// 5. Unified POST /api/warm returns {warmed: [...]}.
	code, warmResp, _ := doJSON(t, srv, "POST", "/api/warm", token, nil)
	if code != http.StatusOK {
		t.Fatalf("warm = %d %+v", code, warmResp)
	}
	warmed := warmResp["warmed"].([]any)
	if len(warmed) != 1 || warmed[0].(map[string]any)["reused"] != true {
		t.Fatalf("expected reused warm outcome, got %+v", warmResp)
	}

	// 6. SSE mark + persistent history.
	bodyBytes, _ := json.Marshal(map[string]any{"link": moodleSrv.URL + "/att/mark?token=ok"})
	req, _ := http.NewRequest("POST", srv.URL+"/api/attendance/mark", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("expected SSE, got %q", resp.Header.Get("Content-Type"))
	}
	var gotResult att.Result
	var stepCount int
	sc := bufio.NewScanner(resp.Body)
	curEvent := ""
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "event:") {
			curEvent = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if curEvent == "step" {
				stepCount++
			} else if curEvent == "result" {
				if err := json.Unmarshal([]byte(payload), &gotResult); err != nil {
					t.Fatalf("unmarshal result: %v", err)
				}
			}
		}
	}
	if stepCount == 0 || gotResult.Status != att.StatusConfirmed || gotResult.Code != att.CodeConfirmed || gotResult.ID == 0 {
		t.Fatalf("unexpected SSE mark outcome: steps=%d result=%+v", stepCount, gotResult)
	}

	code, histResp, _ := doJSON(t, srv, "GET", "/api/attendance/history?limit=10", token, nil)
	if code != http.StatusOK {
		t.Fatalf("history = %d %+v", code, histResp)
	}
	marks := histResp["marks"].([]any)
	if len(marks) != 1 || marks[0].(map[string]any)["code"] != att.CodeConfirmed {
		t.Fatalf("unexpected history: %+v", histResp)
	}

	// 7. Revoke session -> 204, session_state becomes "none".
	code, _, _ = doJSON(t, srv, "DELETE", "/api/moodles/"+idStr+"/session", token, nil)
	if code != http.StatusNoContent {
		t.Fatalf("revoke session = %d", code)
	}
	_, afterRevoke, _ := doJSON(t, srv, "GET", "/api/moodles", token, nil)
	if afterRevoke["moodles"].([]any)[0].(map[string]any)["session_state"] != "none" {
		t.Fatalf("expected session_state=none after revoke, got %+v", afterRevoke)
	}

	// 8. Delete Moodle -> 204.
	code, _, _ = doJSON(t, srv, "DELETE", "/api/moodles/"+idStr, token, nil)
	if code != http.StatusNoContent {
		t.Fatalf("delete moodle = %d", code)
	}

	// 9. Logout -> 204 and token invalidated.
	code, _, _ = doJSON(t, srv, "POST", "/api/auth/logout", token, nil)
	if code != http.StatusNoContent {
		t.Fatalf("logout = %d", code)
	}
	code, _, _ = doJSON(t, srv, "GET", "/api/moodles", token, nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", code)
	}
}

func TestLandingAPKAndFaviconEndpoints(t *testing.T) {
	srv, _ := newTestServer(t, true)

	// APK info + SHA256 endpoint.
	code, info, _ := doJSON(t, srv, "GET", "/api/apk/info", "", nil)
	if code != http.StatusOK || info["available"] != true || info["version"] != "2.0.0-test" || info["sha256"] == "" {
		t.Fatalf("apk info = %d %+v", code, info)
	}
	sha := info["sha256"].(string)

	resp, err := http.Get(srv.URL + "/moodlemark.apk.sha256")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(string(raw), sha+"  MoodleMark.apk") {
		t.Fatalf("sha256 endpoint = %d %q", resp.StatusCode, string(raw))
	}

	// Favicon (/favicon.svg and /favicon.ico serve the Finder Mark SVG).
	for _, favPath := range []string{"/favicon.svg", "/favicon.ico"} {
		resp, err = http.Get(srv.URL + favPath)
		if err != nil {
			t.Fatal(err)
		}
		favBody, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		favStr := string(favBody)
		if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "image/svg+xml") {
			t.Fatalf("%s = %d %q", favPath, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		if !strings.HasPrefix(favStr, "<svg ") || !strings.HasSuffix(favStr, "</svg>") ||
			!strings.Contains(favStr, `id="mm_fav_bg"`) ||
			!strings.Contains(favStr, `id="mm_fav_qr"`) ||
			!strings.Contains(favStr, `id="mm_fav_chk"`) {
			t.Fatalf("%s missing expected Finder Mark SVG markup: %q", favPath, favStr)
		}
	}

	// Embedded real Android app screenshots (light + dark).
	pngMagic := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	for _, assetPath := range []string{"/assets/app-preview-light.png", "/assets/app-preview-dark.png"} {
		resp, err = http.Get(srv.URL + assetPath)
		if err != nil {
			t.Fatal(err)
		}
		imgBytes, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/png" {
			t.Fatalf("%s = %d ct=%q", assetPath, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		if !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") || resp.Header.Get("ETag") == "" {
			t.Fatalf("%s missing immutable cache/etag headers: %v", assetPath, resp.Header)
		}
		if !bytes.HasPrefix(imgBytes, pngMagic) || len(imgBytes) < 10_000 {
			t.Fatalf("%s invalid png payload (%d bytes)", assetPath, len(imgBytes))
		}
		req, _ := http.NewRequest(http.MethodGet, srv.URL+assetPath, nil)
		req.Header.Set("If-None-Match", resp.Header.Get("ETag"))
		resp304, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp304.Body.Close()
		if resp304.StatusCode != http.StatusNotModified {
			t.Fatalf("%s If-None-Match = %d, want 304", assetPath, resp304.StatusCode)
		}
	}

	// Landing HTML renders 200 with CSP header and template fields substituted.
	resp, err = http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	landingBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	htmlStr := string(landingBody)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatalf("landing = %d csp=%q", resp.StatusCode, resp.Header.Get("Content-Security-Policy"))
	}
	if strings.Contains(htmlStr, "{{") || !strings.Contains(htmlStr, "2.0.0-test") || !strings.Contains(htmlStr, "mark.example.test") || !strings.Contains(htmlStr, sha) {
		t.Fatalf("landing template did not substitute expected fields cleanly")
	}
	if !strings.Contains(htmlStr, "/assets/app-preview-light.png") || !strings.Contains(htmlStr, "/assets/app-preview-dark.png") {
		t.Fatalf("landing HTML must embed real light and dark app screenshots")
	}
	if strings.Contains(htmlStr, "phone-statusbar") || strings.Contains(htmlStr, "app-scan-btn") {
		t.Fatalf("landing HTML still contains fake CSS phone mockup markup")
	}
	if strings.Contains(htmlStr, "status-pill") || strings.Contains(htmlStr, "statusPill") || strings.Contains(htmlStr, "/healthz") {
		t.Fatalf("landing HTML should not contain removed online status indicator or /healthz polling")
	}
	if !strings.Contains(htmlStr, `id="mm_brand_bg"`) || !strings.Contains(htmlStr, `id="mm_brand_qr"`) || strings.Contains(htmlStr, `M20 6L9 17l-5-5`) {
		t.Fatalf("landing HTML must render the Finder Mark brand SVG instead of the old checkmark")
	}

	// /healthz endpoint remains available for infrastructure healthchecks.
	code, health, _ := doJSON(t, srv, "GET", "/healthz", "", nil)
	if code != http.StatusOK || health["status"] != "ok" {
		t.Fatalf("healthz = %d %+v", code, health)
	}

	// JSON overview.
	code, idx, _ := doJSON(t, srv, "GET", "/?format=json", "", nil)
	if code != http.StatusOK || idx["version"] != "2.0.0-test" {
		t.Fatalf("json index = %d %+v", code, idx)
	}
}

func TestRateLimitingOnAuth(t *testing.T) {
	srv, _ := newTestServer(t, false)
	got429 := false
	for i := 0; i < 15; i++ {
		code, resp, _ := doJSON(t, srv, "POST", "/api/auth/login", "", map[string]string{
			"email":    "nobody@example.com",
			"password": "Password123!",
		})
		if code == http.StatusTooManyRequests && resp["code"] == "rate_limited" {
			got429 = true
			break
		}
	}
	if !got429 {
		t.Fatal("expected 429 rate_limited after burst of auth requests")
	}
}

func TestBrowserAuthSessionAndCookiePersistence(t *testing.T) {
	srv, _ := newTestServer(t, true)
	moodleSrv := newMockMoodle(t)

	_, reg, _ := doJSON(t, srv, "POST", "/api/auth/register", "", map[string]string{
		"email":    "huji@example.com",
		"password": "Password123!",
	})
	token := reg["token"].(string)

	// 1. Reject invalid browser cookies with browser_signin_required.
	code, bad, _ := doJSON(t, srv, "POST", "/api/moodles", token, map[string]any{
		"url":       moodleSrv.URL,
		"name":      "HUJI Moodle",
		"auth_mode": "browser",
		"cookies": []map[string]any{
			{"origin": moodleSrv.URL, "name": "MoodleSession", "value": "invalid-cookie"},
		},
	})
	if code != http.StatusUnprocessableEntity || bad["code"] != att.CodeBrowserSignInRequired {
		t.Fatalf("expected 422 browser_signin_required for invalid cookie, got %d %+v", code, bad)
	}

	// 2. Connect Moodle in browser mode with valid MoodleSession cookie (no password!).
	code, created, _ := doJSON(t, srv, "POST", "/api/moodles", token, map[string]any{
		"url":       moodleSrv.URL,
		"name":      "HUJI Moodle",
		"auth_mode": "browser",
		"cookies": []map[string]any{
			{"origin": moodleSrv.URL, "name": "MoodleSession", "value": "valid-sid"},
		},
	})
	if code != http.StatusCreated || created["auth_mode"] != "browser" || created["session_state"] != "ready" || created["has_saved_session"] != true {
		t.Fatalf("browser connect = %d %+v", code, created)
	}
	idStr := fmt.Sprintf("%.0f", created["id"].(float64))

	// 3. Updating display name works without password.
	code, upd, _ := doJSON(t, srv, "PUT", "/api/moodles/"+idStr, token, map[string]any{
		"name": "HUJI 2026-27",
	})
	if code != http.StatusOK || upd["name"] != "HUJI 2026-27" || upd["auth_mode"] != "browser" {
		t.Fatalf("update browser moodle name = %d %+v", code, upd)
	}

	// 4. Warm succeeds using live/persisted cookies.
	code, warmResp, _ := doJSON(t, srv, "POST", "/api/warm", token, map[string]any{"moodle_id": created["id"]})
	if code != http.StatusOK {
		t.Fatalf("warm browser moodle = %d %+v", code, warmResp)
	}
	warmed := warmResp["warmed"].([]any)
	if len(warmed) != 1 || warmed[0].(map[string]any)["session_state"] != "ready" {
		t.Fatalf("expected ready browser session, got %+v", warmResp)
	}

	// 5. Revoking session clears persisted cookies, so warm returns browser_signin_required.
	code, _, _ = doJSON(t, srv, "DELETE", "/api/moodles/"+idStr+"/session", token, nil)
	if code != http.StatusNoContent {
		t.Fatalf("revoke = %d", code)
	}
	code, warmAfterRevoke, _ := doJSON(t, srv, "POST", "/api/warm", token, map[string]any{"moodle_id": created["id"]})
	if code != http.StatusOK {
		t.Fatalf("warm after revoke = %d %+v", code, warmAfterRevoke)
	}
	w0 := warmAfterRevoke["warmed"].([]any)[0].(map[string]any)
	if w0["code"] != att.CodeBrowserSignInRequired {
		t.Fatalf("expected browser_signin_required after session clear, got %+v", w0)
	}

	// 6. Re-importing fresh browser cookies via POST /api/moodles/{id}/session restores ready state!
	code, imported, _ := doJSON(t, srv, "POST", "/api/moodles/"+idStr+"/session", token, map[string]any{
		"cookies": []map[string]any{
			{"origin": moodleSrv.URL, "name": "MoodleSession", "value": "valid-sid"},
		},
	})
	if code != http.StatusOK || imported["session_state"] != "ready" || imported["has_saved_session"] != true {
		t.Fatalf("import session = %d %+v", code, imported)
	}
}
