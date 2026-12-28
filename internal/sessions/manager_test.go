package sessions

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"moodlemark/internal/moodle"
)

func newTestMoodleServer(t *testing.T, loginDelay time.Duration) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var logins atomic.Int32
	var probes atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/index.php":
			if r.Method == http.MethodGet {
				fmt.Fprint(w, `<html><body><form method="post" action="/login/index.php">
<input type="hidden" name="logintoken" value="tok1"/>
<input type="text" name="username"/><input type="password" name="password"/>
<button type="submit">Log in</button></form></body></html>`)
				return
			}
			if loginDelay > 0 {
				time.Sleep(loginDelay)
			}
			logins.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "MoodleSession", Value: "sid1", Path: "/"})
			http.Redirect(w, r, "/my/", http.StatusSeeOther)
		case "/my/":
			c, err := r.Cookie("MoodleSession")
			if err != nil || c.Value != "sid1" {
				http.Redirect(w, r, "/login/index.php", http.StatusSeeOther)
				return
			}
			probes.Add(1)
			fmt.Fprint(w, `<html><body>Dashboard</body></html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &logins, &probes
}

func TestStatusInvalidateAndUserLogout(t *testing.T) {
	client := moodle.NewClientWithConfig(moodle.ClientConfig{AllowPrivate: true})
	mgr := NewManager(client, time.Hour, 2*time.Hour, 5*time.Second)

	sess, err := client.NewSession("http://127.0.0.1:9999")
	if err != nil {
		t.Fatal(err)
	}
	k1 := Key{MoodleID: 1, UserID: 10}
	k2 := Key{MoodleID: 2, UserID: 10}
	kOther := Key{MoodleID: 3, UserID: 20}

	mgr.Put(k1, sess)
	mgr.Put(k2, sess)
	mgr.Put(kOther, sess)

	if st := mgr.Status(k1); st.State != ReadinessReady || st.WarmedAt.IsZero() {
		t.Fatalf("expected ready status, got %+v", st)
	}
	mgr.Invalidate(k1)
	if st := mgr.Status(k1); st.State != ReadinessNone {
		t.Fatalf("expected none after Invalidate, got %+v", st)
	}
	mgr.InvalidateUser(10)
	if st := mgr.Status(k2); st.State != ReadinessNone {
		t.Fatalf("expected none after InvalidateUser, got %+v", st)
	}
	if st := mgr.Status(kOther); st.State != ReadinessReady {
		t.Fatalf("other user's session should be untouched, got %+v", st)
	}
}

func TestSingleflightCallerCancelDoesNotPoisonPeer(t *testing.T) {
	srv, logins, _ := newTestMoodleServer(t, 120*time.Millisecond)
	client := moodle.NewClientWithConfig(moodle.ClientConfig{AllowPrivate: true})
	mgr := NewManager(client, time.Hour, 2*time.Hour, 5*time.Second)
	key := Key{MoodleID: 1, UserID: 1}

	ctxA, cancelA := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancelA()

	var wg sync.WaitGroup
	var errA, errB error
	var resB *Result

	wg.Add(2)
	go func() {
		defer wg.Done()
		_, errA = mgr.Get(ctxA, key, srv.URL, "u@example.com", "pw")
	}()
	go func() {
		defer wg.Done()
		time.Sleep(10 * time.Millisecond)
		resB, errB = mgr.Get(context.Background(), key, srv.URL, "u@example.com", "pw")
	}()
	wg.Wait()

	if errA == nil {
		t.Fatalf("expected caller A to fail on its own timeout")
	}
	if errB != nil || resB == nil || resB.Session == nil {
		t.Fatalf("caller B must succeed despite caller A canceling: res=%+v err=%v", resB, errB)
	}
	if got := logins.Load(); got != 1 {
		t.Fatalf("expected 1 coalesced login, got %d", got)
	}
}

func TestBoundedKeepAliveRefreshesAndEvicts(t *testing.T) {
	srv, _, probes := newTestMoodleServer(t, 0)
	client := moodle.NewClientWithConfig(moodle.ClientConfig{AllowPrivate: true})
	mgr := NewManager(client, 60*time.Millisecond, 180*time.Millisecond, 5*time.Second)
	key := Key{MoodleID: 1, UserID: 1}

	if _, err := mgr.Get(context.Background(), key, srv.URL, "u@example.com", "pw"); err != nil {
		t.Fatalf("initial get: %v", err)
	}
	before := probes.Load()

	// Wait past 3/4 of freshness -> MaintainOnce should probe /my/ and refresh verifiedAt.
	time.Sleep(50 * time.Millisecond)
	mgr.MaintainOnce(context.Background())
	if probes.Load() <= before {
		t.Fatalf("expected MaintainOnce to probe /my/ to keep session fresh")
	}
	if st := mgr.Status(key); st.State != ReadinessReady {
		t.Fatalf("expected session still ready after keep-alive touch, got %+v", st)
	}

	// Wait past keepAliveWindow -> MaintainOnce must evict the entry cleanly.
	time.Sleep(160 * time.Millisecond)
	mgr.MaintainOnce(context.Background())
	if st := mgr.Status(key); st.State != ReadinessNone {
		t.Fatalf("expected evicted session past keepAliveWindow, got %+v", st)
	}
}
