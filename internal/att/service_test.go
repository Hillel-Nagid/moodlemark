package att_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"moodlemark/internal/att"
	"moodlemark/internal/config"
	"moodlemark/internal/moodle"
	"moodlemark/internal/sessions"
	"moodlemark/internal/store"
)

type fakeMoodle struct {
	mu       sync.Mutex
	base     string
	logins   map[string]string
	auth     map[string]time.Time
	anon     map[string]string
	tokens   map[string]*fakeAttSession
	marks    map[string]map[string]string
	nextID   int
	markHits atomic.Int32
}

type fakeAttSession struct {
	expires time.Time
	mode    string // auto|manual|password|hebrew_auto|ambiguous
	sesskey string
}

func newFakeMoodle() *fakeMoodle {
	return &fakeMoodle{
		logins: map[string]string{"student@example.com": "Passw0rd!"},
		auth:   map[string]time.Time{},
		anon:   map[string]string{},
		tokens: map[string]*fakeAttSession{},
		marks:  map[string]map[string]string{},
	}
}

func (f *fakeMoodle) addSession(token, mode string, ttl time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens[token] = &fakeAttSession{
		expires: time.Now().Add(ttl), mode: mode, sesskey: "sk-" + token,
	}
	f.marks[token] = map[string]string{}
}

func (f *fakeMoodle) markStatus(token, user string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.marks[token]
	if !ok {
		return "", false
	}
	v, ok := s[user]
	return v, ok
}

func (f *fakeMoodle) markCount(token string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.marks[token])
}

func (f *fakeMoodle) dropAuthSessions() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = map[string]time.Time{}
}

func (f *fakeMoodle) authed(r *http.Request) bool {
	c, err := r.Cookie("FAKESID")
	if err != nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	exp, ok := f.auth[c.Value]
	return ok && time.Now().Before(exp)
}

func (f *fakeMoodle) loginPage(w http.ResponseWriter) {
	f.mu.Lock()
	f.nextID++
	anonID := fmt.Sprintf("anon-%d", f.nextID)
	token := fmt.Sprintf("logintoken-%d", f.nextID)
	f.anon[anonID] = token
	f.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "FAKESID", Value: anonID, Path: "/"})
	fmt.Fprintf(w, `<html><body>
<form action="%s/login/index.php" method="post">
<input type="hidden" name="logintoken" value="%s"/>
<input type="text" name="username"/><input type="password" name="password"/>
<button type="submit">Log in</button></form></body></html>`, f.base, token)
}

func (f *fakeMoodle) handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/login/index.php", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			if f.authed(r) {
				http.Redirect(w, r, f.base+"/my/", http.StatusSeeOther)
				return
			}
			f.loginPage(w)
			return
		}
		_ = r.ParseForm()
		user := r.FormValue("username")
		pass := r.FormValue("password")
		lt := r.FormValue("logintoken")
		f.mu.Lock()
		c, _ := r.Cookie("FAKESID")
		anonOK := c != nil && f.anon[c.Value] == lt
		f.mu.Unlock()
		want, known := f.logins[user]
		if !known || want != pass || !anonOK {
			fmt.Fprintf(w, `<html><body><div class="loginerrors">Invalid username or password.</div>
<form action="%s/login/index.php" method="post">
<input type="hidden" name="logintoken" value="x"/><input type="password" name="password"/>
</form></body></html>`, f.base)
			return
		}
		f.mu.Lock()
		f.nextID++
		sid := fmt.Sprintf("sid-%d", f.nextID)
		f.auth[sid] = time.Now().Add(1 * time.Hour)
		f.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "FAKESID", Value: sid, Path: "/"})
		http.Redirect(w, r, f.base+"/my/", http.StatusSeeOther)
	})

	mux.HandleFunc("/my/", func(w http.ResponseWriter, r *http.Request) {
		if !f.authed(r) {
			http.Redirect(w, r, f.base+"/login/index.php?wantsurl=/my/", http.StatusSeeOther)
			return
		}
		fmt.Fprint(w, `<html><body><h1>Dashboard</h1></body></html>`)
	})

	mux.HandleFunc("/att/mark", func(w http.ResponseWriter, r *http.Request) {
		f.markHits.Add(1)
		if !f.authed(r) {
			http.Redirect(w, r, f.base+"/login/index.php?wantsurl=/att/mark", http.StatusSeeOther)
			return
		}
		token := r.URL.Query().Get("token")
		f.mu.Lock()
		sess, exists := f.tokens[token]
		if !exists {
			f.mu.Unlock()
			fmt.Fprint(w, `<html><body><div id="region-main"><p>Invalid attendance link.</p></div></body></html>`)
			return
		}
		if time.Now().After(sess.expires) {
			f.mu.Unlock()
			fmt.Fprint(w, `<html><body><p>This attendance window has timed out and is no longer accepting responses.</p></body></html>`)
			return
		}
		if _, done := f.marks[token]["student@example.com"]; done {
			f.mu.Unlock()
			fmt.Fprint(w, `<html><body><p>Your attendance has already been recorded.</p></body></html>`)
			return
		}
		switch sess.mode {
		case "auto":
			f.marks[token]["student@example.com"] = "present"
			f.mu.Unlock()
			fmt.Fprint(w, `<html><body><p>Your attendance has been recorded successfully. Status: present.</p></body></html>`)
		case "hebrew_auto":
			f.marks[token]["student@example.com"] = "present"
			f.mu.Unlock()
			fmt.Fprint(w, `<html><body><div id="region-main"><p>נוכחותך נרשמה בהצלחה</p></div></body></html>`)
		case "password":
			f.mu.Unlock()
			fmt.Fprintf(w, `<html><body><form method="post" action="%s/mod/attendance/attendance.php">
<input type="password" name="studentpassword"/><button type="submit">Submit</button></form></body></html>`, f.base)
		case "manual":
			if r.Method == http.MethodPost {
				_ = r.ParseForm()
				f.marks[token]["student@example.com"] = r.FormValue("status")
				f.mu.Unlock()
				fmt.Fprint(w, `<html><body><p>Your attendance has been recorded successfully.</p></body></html>`)
				return
			}
			f.mu.Unlock()
			fmt.Fprintf(w, `<html><body><p>The attendance window is open.</p>
<form method="post" action="%s/att/mark?token=%s">
<input type="hidden" name="token" value="%s"/>
<input type="hidden" name="sesskey" value="sk-%s"/>
<p><label><input type="radio" name="status" value="present" checked="checked"/> Present</label></p>
<p><label><input type="radio" name="status" value="late"/> Late</label></p>
<button type="submit" name="submit" value="submit">Submit attendance</button></form></body></html>`, f.base, token, token, token)
		default:
			f.mu.Unlock()
			fmt.Fprint(w, `<html><body><div id="region-main"><p>Nothing to mark right now.</p></div></body></html>`)
		}
	})

	return mux
}

type harness struct {
	svc    *att.Service
	st     *store.Store
	fake   *fakeMoodle
	srv    *httptest.Server
	user   *store.User
	moodle *store.UserMoodle
	key    []byte
	mgr    *sessions.Manager
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	fake := newFakeMoodle()
	srv := httptest.NewServer(fake.handler())
	fake.base = srv.URL
	t.Cleanup(srv.Close)

	st, err := store.Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	key, _ := store.LoadOrCreateKey(t.TempDir() + "/k.key")

	cfg := config.Config{
		SessionFreshness:    time.Hour,
		KeepAliveWindow:     2 * time.Hour,
		MarkDeadline:        30 * time.Second,
		LoginTimeout:        5 * time.Second,
		OpenTimeout:         5 * time.Second,
		SubmitTimeout:       5 * time.Second,
		AllowPrivateMoodles: true,
	}
	client := moodle.NewClientWithConfig(moodle.ClientConfig{AllowPrivate: true})
	mgr := sessions.NewManager(client, cfg.SessionFreshness, cfg.KeepAliveWindow, cfg.LoginTimeout)
	svc := att.New(cfg, st, key, mgr, client)

	uid, err := st.CreateUser("owner@example.com", "xhash")
	if err != nil {
		t.Fatal(err)
	}
	user, _ := st.UserByEmail("owner@example.com")
	enc, _ := store.Encrypt(key, []byte("Passw0rd!"))
	m, _, err := st.UpsertUserMoodle(uid, srv.URL, "Fake Moodle", "student@example.com", enc)
	if err != nil {
		t.Fatal(err)
	}
	return &harness{svc: svc, st: st, fake: fake, srv: srv, user: user, moodle: m, key: key, mgr: mgr}
}

func (h *harness) link(token string) string {
	return h.srv.URL + "/att/mark?token=" + token
}

func TestMarkAutoWarmAndAlreadyMarked(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	w := h.svc.WarmOne(ctx, h.moodle)
	if w.Error != "" || w.SessionState != sessions.ReadinessReady {
		t.Fatalf("warm failed: %+v", w)
	}

	h.fake.addSession("tok-auto", "auto", 30*time.Second)
	res := h.svc.Mark(ctx, h.user, h.link("tok-auto"), 0, nil)
	if res.Status != att.StatusConfirmed || res.Code != att.CodeConfirmed || res.Method != att.MethodAuto || res.ID == 0 {
		t.Fatalf("want confirmed/auto, got %+v", res)
	}
	if status, ok := h.fake.markStatus("tok-auto", "student@example.com"); !ok || status != "present" {
		t.Fatalf("student not marked present: %q %v", status, ok)
	}

	// Second open -> already_marked.
	res2 := h.svc.Mark(ctx, h.user, h.link("tok-auto"), 0, nil)
	if res2.Status != att.StatusConfirmed || res2.Code != att.CodeAlreadyMarked || res2.Method != att.MethodAlready {
		t.Fatalf("want already_marked, got %+v", res2)
	}

	// Verify both marks persisted to attendance_marks history.
	hist, err := h.st.ListAttendanceMarks(h.user.ID, 10)
	if err != nil || len(hist) != 2 {
		t.Fatalf("want 2 history marks, got %+v err %v", hist, err)
	}
}

func TestMarkManualHebrewTimeoutPasswordAndNoBlindRetries(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	// Manual form fallback.
	h.fake.addSession("tok-man", "manual", 30*time.Second)
	res := h.svc.Mark(ctx, h.user, h.link("tok-man"), 0, nil)
	if res.Status != att.StatusConfirmed || res.Code != att.CodeConfirmed || res.Method != att.MethodForm {
		t.Fatalf("want confirmed/form, got %+v", res)
	}

	// Hebrew auto confirmation.
	h.fake.addSession("tok-he", "hebrew_auto", 30*time.Second)
	res = h.svc.Mark(ctx, h.user, h.link("tok-he"), 0, nil)
	if res.Status != att.StatusConfirmed || res.Code != att.CodeConfirmed {
		t.Fatalf("want Hebrew confirmed, got %+v", res)
	}

	// Student password required.
	h.fake.addSession("tok-pw", "password", 30*time.Second)
	hitsBefore := h.fake.markHits.Load()
	res = h.svc.Mark(ctx, h.user, h.link("tok-pw"), 0, nil)
	if res.Status != att.StatusFailed || res.Code != att.CodePasswordRequired {
		t.Fatalf("want password_required, got %+v", res)
	}
	if h.fake.markHits.Load()-hitsBefore != 1 {
		t.Fatalf("must not retry on password_required; hits=%d", h.fake.markHits.Load()-hitsBefore)
	}

	// Expired window.
	h.fake.addSession("tok-exp", "auto", 20*time.Millisecond)
	time.Sleep(40 * time.Millisecond)
	res = h.svc.Mark(ctx, h.user, h.link("tok-exp"), 0, nil)
	if res.Status != att.StatusTimeout || res.Code != att.CodeWindowExpired {
		t.Fatalf("want timeout/window_expired, got %+v", res)
	}
	if h.fake.markCount("tok-exp") != 0 {
		t.Fatal("expired link must not record mark")
	}

	// Unconfirmed page includes VisibleText excerpt and does NOT loop 3x.
	hitsBefore = h.fake.markHits.Load()
	res = h.svc.Mark(ctx, h.user, h.link("nonexistent"), 0, nil)
	if res.Status != att.StatusFailed || res.Code != att.CodeUnconfirmedPage {
		t.Fatalf("want unconfirmed_page, got %+v", res)
	}
	if !strings.Contains(res.Detail, "Invalid attendance link.") {
		t.Fatalf("expected VisibleText excerpt in detail, got %q", res.Detail)
	}
	if got := h.fake.markHits.Load() - hitsBefore; got != 1 {
		t.Fatalf("expected single open without blind retries on unconfirmed page, got %d hits", got)
	}
}

func TestMarkSurvivesSessionLossAndBadCreds(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	h.svc.WarmOne(ctx, h.moodle)
	h.fake.dropAuthSessions()
	h.fake.addSession("tok-reauth", "auto", 30*time.Second)
	res := h.svc.Mark(ctx, h.user, h.link("tok-reauth"), 0, nil)
	if res.Status != att.StatusConfirmed || res.Code != att.CodeConfirmed {
		t.Fatalf("want confirmed after re-auth, got %+v", res)
	}

	// Update credentials to bad password and invalidate session.
	badEnc, _ := store.Encrypt(h.key, []byte("WrongPass!"))
	_, _ = h.st.UpdateUserMoodle(h.user.ID, h.moodle.ID, h.moodle.Name, h.moodle.MoodleEmail, badEnc)
	h.svc.InvalidateSession(h.user.ID, h.moodle.ID)
	h.fake.addSession("tok-bad", "auto", 30*time.Second)
	res = h.svc.Mark(ctx, h.user, h.link("tok-bad"), 0, nil)
	if res.Status != att.StatusFailed || res.Code != att.CodeBadCredentials {
		t.Fatalf("want bad_credentials, got %+v", res)
	}
}
