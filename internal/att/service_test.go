package att_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"moodlemark/internal/att"
	"moodlemark/internal/config"
	"moodlemark/internal/moodle"
	"moodlemark/internal/sessions"
	"moodlemark/internal/store"
)

// fakeMoodle is a realistic-in-shape Moodle double implementing the exact
// flows the client relies on: login page with CSRF token, cookie sessions,
// /my/ liveness, and attendance links (auto-mark, manual form, timeout).
type fakeMoodle struct {
	mu      sync.Mutex
	base    string
	logins  map[string]string          // username -> password
	auth    map[string]time.Time       // auth session cookie -> id
	anon    map[string]string          // anon session cookie -> login token
	tokens  map[string]*fakeAttSession // attendance token -> session
	marks   map[string]map[string]string
	nextID  int
	dropAll bool
}

type fakeAttSession struct {
	expires time.Time
	mode    string
	sesskey string
	ttl     time.Duration
	created time.Time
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
		expires: time.Now().Add(ttl), mode: mode, sesskey: "sk-" + token, ttl: ttl, created: time.Now(),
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

// dropAuthSessions simulates the Moodle server expiring the user's session
// while our warm session cache still holds the cookie.
func (f *fakeMoodle) dropAuthSessions() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = map[string]time.Time{}
}

// dropAnonSessions invalidates the CSRF login tokens of pre-fetched anonymous
// sessions, like Moodle's GC expiring session files.
func (f *fakeMoodle) dropAnonSessions() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.anon = map[string]string{}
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
			// Moodle redirects back to the login page with an error banner.
			fmt.Fprintf(w, `<html><body><div class="loginerrors">Invalid username or password. Please try again.</div>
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
		fmt.Fprint(w, `<html><body><h1>Dashboard</h1><a href="/login/logout.php">Log out</a></body></html>`)
	})

	mux.HandleFunc("/att/mark", func(w http.ResponseWriter, r *http.Request) {
		if !f.authed(r) {
			http.Redirect(w, r, f.base+"/login/index.php?wantsurl=/att/mark", http.StatusSeeOther)
			return
		}
		token := r.URL.Query().Get("token")
		f.mu.Lock()
		sess, exists := f.tokens[token]
		if !exists {
			f.mu.Unlock()
			fmt.Fprint(w, `<html><body><p>Invalid attendance link.</p></body></html>`)
			return
		}
		if time.Now().After(sess.expires) {
			f.mu.Unlock()
			fmt.Fprint(w, `<html><body><p>This attendance window has timed out and is no longer accepting responses.</p></body></html>`)
			return
		}
		{
			if _, done := f.marks[token]["student@example.com"]; !done {
				if sess.mode == "auto" {
					f.marks[token]["student@example.com"] = "present"
				} else if r.Method == http.MethodPost {
					_ = r.ParseForm()
					if r.FormValue("sesskey") == "" || r.FormValue("status") == "" {
						f.mu.Unlock()
						fmt.Fprint(w, `<html><body><p>Missing form fields</p></body></html>`)
						return
					}
					f.marks[token]["student@example.com"] = r.FormValue("status")
				}
			}
			mode := sess.mode
			f.mu.Unlock()
			switch {
			case mode == "manual" && r.Method != http.MethodPost && !f.markedBy(token):
				fmt.Fprintf(w, `<html><body><p>The attendance window is open. Please submit your attendance.</p>
<form method="post" action="%s/att/mark?token=%s">
<input type="hidden" name="token" value="%s"/>
<input type="hidden" name="sesskey" value="sk-%s"/>
<p><label><input type="radio" name="status" value="present" checked="checked"/> Present</label></p>
<p><label><input type="radio" name="status" value="late"/> Late</label></p>
<button type="submit" name="submit" value="submit">Submit attendance</button></form></body></html>`, f.base, token, token, token)
			default:
				fmt.Fprint(w, `<html><body><p>Your attendance has been recorded successfully. Status: present.</p></body></html>`)
			}
			return
		}
	})

	return mux
}

func (f *fakeMoodle) markedBy(token string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.marks[token]["student@example.com"]
	return ok
}

// --- harness ---

type recorder struct {
	mu  sync.Mutex
	evs []att.Event
}

func (rec *recorder) emit(e att.Event) {
	rec.mu.Lock()
	rec.evs = append(rec.evs, e)
	rec.mu.Unlock()
}

func (rec *recorder) has(phase, status string) bool {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, e := range rec.evs {
		if e.Phase == phase && e.Status == status {
			return true
		}
	}
	return false
}

func (rec *recorder) hasMessage(substr string) bool {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, e := range rec.evs {
		if strings.Contains(strings.ToLower(e.Message), strings.ToLower(substr)) {
			return true
		}
	}
	return false
}

func (rec *recorder) count(phase string) int {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	n := 0
	for _, e := range rec.evs {
		if e.Phase == phase {
			n++
		}
	}
	return n
}

type harness struct {
	svc   *att.Service
	st    *store.Store
	fake  *fakeMoodle
	srv   *httptest.Server
	user  *store.User
	moodl *store.Moodle
	key   []byte
	mgr   *sessions.Manager
}

func newHarness(t *testing.T) *harness {
	return newHarnessFreshness(t, time.Hour)
}

func newHarnessFreshness(t *testing.T, freshness time.Duration) *harness {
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
		SessionFreshness: freshness,
		MarkDeadline:     30 * time.Second,
		LoginTimeout:     5 * time.Second,
		OpenTimeout:      5 * time.Second,
		SubmitTimeout:    5 * time.Second,
	}
	client := moodle.NewClient()
	mgr := sessions.NewManager(client, cfg.SessionFreshness)
	svc := att.New(cfg, st, key, mgr, client)

	uid, err := st.CreateUser("owner@example.com", "xhash")
	if err != nil {
		t.Fatal(err)
	}
	user, _ := st.UserByEmail("owner@example.com")
	m, err := st.UpsertMoodle(srv.URL, "Fake Moodle")
	if err != nil {
		t.Fatal(err)
	}
	enc, _ := store.Encrypt(key, []byte("Passw0rd!"))
	if err := st.UpsertCredential(m.ID, uid, "student@example.com", enc); err != nil {
		t.Fatal(err)
	}

	return &harness{svc: svc, st: st, fake: fake, srv: srv, user: user, moodl: m, key: key, mgr: mgr}
}

func (h *harness) waitPrepared(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !h.mgr.HasPrepared(h.srv.URL) {
		if time.Now().After(deadline) {
			t.Fatal("prepared login was not created by warm")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (h *harness) link(token string) string {
	return h.srv.URL + "/att/mark?token=" + token
}

// --- tests ---

func TestMarkAutoWithWarmSession(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	if _, err := h.svc.Warm(ctx, h.user, h.srv.URL); err != nil {
		t.Fatalf("warm: %v", err)
	}

	h.fake.addSession("tok-auto", "auto", 30*time.Second)
	rec := &recorder{}
	res := h.svc.Mark(ctx, h.user, h.link("tok-auto"), rec.emit)

	if res.Status != att.StatusConfirmed || !res.Marked || res.Method != "auto" {
		t.Fatalf("want confirmed/auto, got %+v", res)
	}
	if !rec.has("session", sessions.StateWarm) {
		t.Errorf("expected warm session reuse, events: %+v", rec.evs)
	}
	if status, ok := h.fake.markStatus("tok-auto", "student@example.com"); !ok || status != "present" {
		t.Errorf("ground truth: student not marked present: %q %v", status, ok)
	}
	if res.TotalMS > 3000 {
		t.Errorf("warm mark took %dms; should be a couple of local round trips", res.TotalMS)
	}

	// Re-marking the same (already recorded) link must still confirm.
	rec2 := &recorder{}
	res2 := h.svc.Mark(ctx, h.user, h.link("tok-auto"), rec2.emit)
	if res2.Status != att.StatusConfirmed {
		t.Fatalf("re-mark should confirm already-recorded, got %+v", res2)
	}
}

func TestMarkColdLoginSucceeds(t *testing.T) {
	h := newHarness(t)
	h.fake.addSession("tok-cold", "auto", 30*time.Second)
	rec := &recorder{}
	res := h.svc.Mark(context.Background(), h.user, h.link("tok-cold"), rec.emit)

	if res.Status != att.StatusConfirmed || res.Method != "auto" {
		t.Fatalf("want confirmed/auto, got %+v", res)
	}
	if !rec.has("session", sessions.StateLoggedIn) {
		t.Errorf("expected fresh login step, events: %+v", rec.evs)
	}
	if _, ok := h.fake.markStatus("tok-cold", "student@example.com"); !ok {
		t.Error("ground truth: student not marked")
	}
}

func TestMarkManualFallback(t *testing.T) {
	h := newHarness(t)
	h.fake.addSession("tok-man", "manual", 30*time.Second)
	rec := &recorder{}
	res := h.svc.Mark(context.Background(), h.user, h.link("tok-man"), rec.emit)

	if res.Status != att.StatusConfirmed || res.Method != "manual" {
		t.Fatalf("want confirmed/manual, got %+v", res)
	}
	// The sender must be alerted that opening alone was not enough.
	if !rec.has("verify", "warn") || !rec.hasMessage("did NOT mark attendance") {
		t.Errorf("expected warning to sender, events: %+v", rec.evs)
	}
	if !rec.has("manual_submit", "ok") {
		t.Errorf("expected manual submit step, events: %+v", rec.evs)
	}
	if status, ok := h.fake.markStatus("tok-man", "student@example.com"); !ok || status != "present" {
		t.Errorf("ground truth: want present, got %q ok=%v", status, ok)
	}
}

func TestMarkTimedOutWindow(t *testing.T) {
	h := newHarness(t)
	h.fake.addSession("tok-exp", "auto", 900*time.Millisecond)
	time.Sleep(1100 * time.Millisecond)

	rec := &recorder{}
	res := h.svc.Mark(context.Background(), h.user, h.link("tok-exp"), rec.emit)

	if res.Status != att.StatusTimeout || res.Marked {
		t.Fatalf("want timeout, got %+v", res)
	}
	if !rec.hasMessage("timed out") {
		t.Errorf("sender must be told about the timeout, events: %+v", rec.evs)
	}
	// It must stop: no manual submit attempts after a timeout.
	if rec.count("manual_submit") != 0 {
		t.Errorf("must not attempt manual submit after timeout, events: %+v", rec.evs)
	}
	if h.fake.markCount("tok-exp") != 0 {
		t.Error("no marks should exist for an expired window")
	}
}

func TestMarkSurvivesSessionLoss(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if _, err := h.svc.Warm(ctx, h.user, h.srv.URL); err != nil {
		t.Fatalf("warm: %v", err)
	}
	h.fake.addSession("tok-drop", "auto", 30*time.Second)

	// The Moodle server expires our session behind our back.
	h.fake.dropAuthSessions()

	rec := &recorder{}
	res := h.svc.Mark(ctx, h.user, h.link("tok-drop"), rec.emit)
	if res.Status != att.StatusConfirmed {
		t.Fatalf("want confirmed after re-login, got %+v", res)
	}
	if !rec.hasMessage("re-authenticating") {
		t.Errorf("expected re-authentication step, events: %+v", rec.evs)
	}
	if _, ok := h.fake.markStatus("tok-drop", "student@example.com"); !ok {
		t.Error("ground truth: student not marked after re-login")
	}
}

func TestMarkRejectsBadCredentials(t *testing.T) {
	h := newHarness(t)
	enc, _ := store.Encrypt(h.key, []byte("WrongPass!"))
	_ = h.st.UpsertCredential(h.moodl.ID, h.user.ID, "student@example.com", enc)

	h.fake.addSession("tok-bad", "auto", 30*time.Second)
	rec := &recorder{}
	res := h.svc.Mark(context.Background(), h.user, h.link("tok-bad"), rec.emit)

	if res.Status != att.StatusFailed {
		t.Fatalf("want failed, got %+v", res)
	}
	if !rec.hasMessage("rejected the stored credentials") {
		t.Errorf("expected clear credential failure, events: %+v", rec.evs)
	}
}

func TestMarkUnknownMoodleLink(t *testing.T) {
	h := newHarness(t)
	rec := &recorder{}
	res := h.svc.Mark(context.Background(), h.user, "http://nowhere.example.com/x", rec.emit)
	if res.Status != att.StatusFailed {
		t.Fatalf("want failed for unknown moodle, got %+v", res)
	}
}

func TestMarkInvalidTokenIsFailure(t *testing.T) {
	h := newHarness(t)
	rec := &recorder{}
	res := h.svc.Mark(context.Background(), h.user, h.link("no-such-token"), rec.emit)
	if res.Status != att.StatusFailed {
		t.Fatalf("want failed for invalid token, got %+v", res)
	}
	if h.fake.markCount("no-such-token") != 0 {
		t.Error("invalid link must not create marks")
	}
}

func TestWarmUnknownMoodle(t *testing.T) {
	h := newHarness(t)
	if _, err := h.svc.Warm(context.Background(), h.user, "http://unknown.example.com"); err == nil {
		t.Fatal("expected error for unknown moodle")
	}
}

func TestWarmDefaultWarmsSingleMoodle(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	outcomes, urls, err := h.svc.WarmDefault(ctx, h.user)
	if err != nil || len(outcomes) != 1 || len(urls) != 1 {
		t.Fatalf("want one warmed moodle, got outcomes=%+v urls=%v err=%v", outcomes, urls, err)
	}
	if outcomes[0].Error != "" || outcomes[0].State == "" {
		t.Errorf("moodle failed to warm: %+v", outcomes[0])
	}
	// A second warm must reuse the session, not re-login.
	outcomes2, _, err := h.svc.WarmDefault(ctx, h.user)
	if err != nil || len(outcomes2) != 1 || outcomes2[0].State != sessions.StateWarm {
		t.Fatalf("second warm should reuse the session: %+v err=%v", outcomes2, err)
	}

	// A user with no credentials anywhere gets a clear error.
	if _, err := h.st.CreateUser("empty@example.com", "hash"); err != nil {
		t.Fatal(err)
	}
	empty, err := h.st.UserByEmail("empty@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.svc.WarmDefault(ctx, empty); err == nil {
		t.Fatal("expected error for credential-less user")
	}
}

func TestWarmDefaultRequiresChoiceForMultipleMoodles(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	// A second fake Moodle with its own credential.
	fake2 := newFakeMoodle()
	srv2 := httptest.NewServer(fake2.handler())
	fake2.base = srv2.URL
	t.Cleanup(srv2.Close)
	m2, err := h.st.UpsertMoodle(srv2.URL, "Second Moodle")
	if err != nil {
		t.Fatal(err)
	}
	enc, _ := store.Encrypt(h.key, []byte("Passw0rd!"))
	if err := h.st.UpsertCredential(m2.ID, h.user.ID, "student@example.com", enc); err != nil {
		t.Fatal(err)
	}

	_, urls, err := h.svc.WarmDefault(ctx, h.user)
	if !errors.Is(err, att.ErrChoiceRequired) {
		t.Fatalf("want ErrChoiceRequired, got %v", err)
	}
	if len(urls) != 2 {
		t.Fatalf("want both moodle urls in the choice list, got %v", urls)
	}
}

// TestMarkRecoversFromStalePreparedLogin reproduces the real incident:
// Moodle expires both the authenticated session and the pre-fetched
// anonymous login session server-side; a naive client then misreads the
// stale-token rejection as "bad credentials". The manager must fall back to
// a fresh login and still mark the student.
func TestMarkRecoversFromStalePreparedLogin(t *testing.T) {
	h := newHarnessFreshness(t, 50*time.Millisecond)
	ctx := context.Background()

	if _, err := h.svc.Warm(ctx, h.user, h.srv.URL); err != nil {
		t.Fatalf("warm: %v", err)
	}
	h.waitPrepared(t)

	// Everything server-side expires, then the warm entry goes stale.
	h.fake.dropAuthSessions()
	h.fake.dropAnonSessions()
	time.Sleep(80 * time.Millisecond)

	h.fake.addSession("tok-stale", "auto", 30*time.Second)
	rec := &recorder{}
	res := h.svc.Mark(ctx, h.user, h.link("tok-stale"), rec.emit)
	if res.Status != att.StatusConfirmed {
		t.Fatalf("want confirmed after stale-prepared recovery, got %+v; events %+v", res, rec.evs)
	}
	if _, ok := h.fake.markStatus("tok-stale", "student@example.com"); !ok {
		t.Error("ground truth: student not marked")
	}
	if rec.hasMessage("rejected the stored credentials") {
		t.Errorf("a stale login token must not be reported as bad credentials, events: %+v", rec.evs)
	}
}

func TestConcurrentMarksSameSession(t *testing.T) {
	h := newHarness(t)
	if _, err := h.svc.Warm(context.Background(), h.user, h.srv.URL); err != nil {
		t.Fatalf("warm: %v", err)
	}
	var wg sync.WaitGroup
	results := make([]att.Result, 4)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			h.fake.addSession(fmt.Sprintf("tok-par-%d", i), "auto", 30*time.Second)
			results[i] = h.svc.Mark(context.Background(), h.user,
				h.link(fmt.Sprintf("tok-par-%d", i)), func(att.Event) {})
		}(i)
	}
	wg.Wait()
	for i, res := range results {
		if res.Status != att.StatusConfirmed {
			t.Errorf("parallel mark %d failed: %+v", i, res)
		}
	}
}
