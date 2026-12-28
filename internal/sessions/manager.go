// Package sessions manages authenticated Moodle sessions with bounded
// active-session keep-alive, singleflight login coalescing, and automatic
// eviction of expired entries and idle transports.
package sessions

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"moodlemark/internal/moodle"
)

// Key identifies one user's session on one user-scoped Moodle connection.
type Key struct {
	MoodleID int64
	UserID   int64
}

// State values for Result.State.
const (
	StateWarm     = "warm"      // verified session reused, no Moodle round trips
	StateRewarmed = "rewarmed"  // existing session re-verified with one cheap /my/ check
	StateLoggedIn = "logged_in" // fresh login was required
)

// Session readiness values exposed to API clients.
const (
	ReadinessReady = "ready"
	ReadinessStale = "stale"
	ReadinessNone  = "none"
)

type Result struct {
	Session      *moodle.Session
	State        string
	WarmedAt     time.Time
	LoginLatency time.Duration
	SessionAge   time.Duration
}

// StatusInfo describes the current cached session state for a Moodle connection.
type StatusInfo struct {
	State         string    // ready|stale|none
	WarmedAt      time.Time // zero when none
	LastError     string
	LastErrorCode string
}

type entry struct {
	sess       *moodle.Session
	warmedAt   time.Time
	verifiedAt time.Time
	expiresAt  time.Time
}

type errInfo struct {
	code string
	msg  string
}

type call struct {
	done chan struct{}
	res  *Result
	err  error
}

type Manager struct {
	client          *moodle.Client
	freshness       time.Duration
	keepAliveWindow time.Duration
	loginTimeout    time.Duration

	mu       sync.Mutex
	entries  map[Key]*entry
	errors   map[Key]errInfo
	inflight map[Key]*call
}

func NewManager(client *moodle.Client, freshness, keepAliveWindow, loginTimeout time.Duration) *Manager {
	if freshness <= 0 {
		freshness = 5 * time.Minute
	}
	if keepAliveWindow <= 0 {
		keepAliveWindow = 90 * time.Minute
	}
	if loginTimeout <= 0 {
		loginTimeout = 15 * time.Second
	}
	return &Manager{
		client:          client,
		freshness:       freshness,
		keepAliveWindow: keepAliveWindow,
		loginTimeout:    loginTimeout,
		entries:         make(map[Key]*entry),
		errors:          make(map[Key]errInfo),
		inflight:        make(map[Key]*call),
	}
}

// Get returns a live Moodle session for key using password authentication.
func (m *Manager) Get(ctx context.Context, key Key, baseURL, moodleEmail, moodlePassword string) (*Result, error) {
	return m.GetWithCookies(ctx, key, baseURL, "password", moodleEmail, moodlePassword, nil, nil)
}

// GetWithCookies returns a live Moodle session for key, coalescing concurrent
// callers via singleflight. It reuses warm in-memory sessions first, then
// attempts to rehydrate and refresh persisted cookies (including silent SAML
// relay via IdP cookies), and falls back to password login only when authMode
// is "password" and a password is available.
func (m *Manager) GetWithCookies(
	ctx context.Context,
	key Key,
	baseURL, authMode, moodleEmail, moodlePassword string,
	persistedCookies []moodle.StoredCookie,
	onCookiesUpdated func([]moodle.StoredCookie),
) (*Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	if c, ok := m.inflight[key]; ok {
		m.mu.Unlock()
		select {
		case <-c.done:
			return c.res, c.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	c := &call{done: make(chan struct{})}
	m.inflight[key] = c
	m.mu.Unlock()

	go func() {
		lctx, cancel := context.WithTimeout(context.Background(), m.loginTimeout)
		res, err := m.get(lctx, key, baseURL, authMode, moodleEmail, moodlePassword, persistedCookies, onCookiesUpdated)
		cancel()

		c.res, c.err = res, err
		m.mu.Lock()
		delete(m.inflight, key)
		m.mu.Unlock()
		close(c.done)
	}()

	select {
	case <-c.done:
		return c.res, c.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (m *Manager) get(
	ctx context.Context,
	key Key,
	baseURL, authMode, email, password string,
	persistedCookies []moodle.StoredCookie,
	onCookiesUpdated func([]moodle.StoredCookie),
) (*Result, error) {
	now := time.Now()
	if e, ok := m.lookup(key); ok && now.Before(e.expiresAt) {
		if now.Sub(e.verifiedAt) < m.freshness {
			m.extendWindow(key)
			return &Result{
				Session:    e.sess,
				State:      StateWarm,
				WarmedAt:   e.warmedAt,
				SessionAge: time.Since(e.warmedAt),
			}, nil
		}
		alive, err := e.sess.IsAlive(ctx)
		if err == nil && alive {
			m.touch(key)
			if onCookiesUpdated != nil {
				onCookiesUpdated(e.sess.ExportCookies())
			}
			return &Result{
				Session:    e.sess,
				State:      StateRewarmed,
				WarmedAt:   e.warmedAt,
				SessionAge: time.Since(e.warmedAt),
			}, nil
		}
		slog.Warn("cached moodle session no longer alive; refreshing",
			"user_id", key.UserID, "moodle_id", key.MoodleID, "base_url", baseURL, "auth_mode", authMode, "err", err)
		if len(persistedCookies) == 0 {
			persistedCookies = e.sess.ExportCookies()
		}
	}

	sess, err := m.client.NewSessionWithCookies(baseURL, persistedCookies)
	if err != nil {
		return nil, err
	}

	// If we have persisted cookies (from browser sign-in or an earlier login),
	// try to reuse or silently SAML-relay them before attempting password login.
	if len(persistedCookies) > 0 {
		lat, rerr := sess.TryReloginFromCookies(ctx)
		if rerr == nil {
			warmedAt := m.Put(key, sess)
			if onCookiesUpdated != nil {
				onCookiesUpdated(sess.ExportCookies())
			}
			return &Result{
				Session:      sess,
				State:        StateRewarmed,
				WarmedAt:     warmedAt,
				LoginLatency: lat,
			}, nil
		}
		cnt, names := sess.CookieSummary()
		slog.Warn("persisted moodle cookies could not re-authenticate",
			"user_id", key.UserID, "moodle_id", key.MoodleID, "base_url", baseURL,
			"auth_mode", authMode, "cookie_count", cnt, "cookie_names", names, "err", rerr)
		if authMode == "browser" || password == "" {
			return nil, rerr
		}
	} else if authMode == "browser" {
		slog.Warn("browser moodle has no saved session cookies",
			"user_id", key.UserID, "moodle_id", key.MoodleID, "base_url", baseURL)
		return nil, moodle.ErrBrowserSessionExpired
	}

	lat, err := sess.Login(ctx, email, password)
	if err != nil {
		return nil, err
	}
	warmedAt := m.Put(key, sess)
	if onCookiesUpdated != nil {
		onCookiesUpdated(sess.ExportCookies())
	}
	return &Result{
		Session:      sess,
		State:        StateLoggedIn,
		WarmedAt:     warmedAt,
		LoginLatency: lat,
	}, nil
}

// Put stores an already-authenticated session as warm and resets its keep-alive window.
func (m *Manager) Put(key Key, sess *moodle.Session) time.Time {
	now := time.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries[key] = &entry{
		sess:       sess,
		warmedAt:   now,
		verifiedAt: now,
		expiresAt:  now.Add(m.keepAliveWindow),
	}
	delete(m.errors, key)
	return now
}

// SetError records the latest warm/login error for a connection so status calls can surface it.
func (m *Manager) SetError(key Key, code, msg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if code == "" && msg == "" {
		delete(m.errors, key)
		return
	}
	m.errors[key] = errInfo{code: code, msg: msg}
}

// Status reports the current readiness of a user's Moodle connection without making network calls.
func (m *Manager) Status(key Key) StatusInfo {
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	ei := m.errors[key]
	e, ok := m.entries[key]
	if !ok || !now.Before(e.expiresAt) {
		return StatusInfo{
			State:         ReadinessNone,
			LastError:     ei.msg,
			LastErrorCode: ei.code,
		}
	}
	state := ReadinessReady
	if now.Sub(e.verifiedAt) >= m.freshness {
		state = ReadinessStale
	}
	return StatusInfo{
		State:         state,
		WarmedAt:      e.warmedAt,
		LastError:     ei.msg,
		LastErrorCode: ei.code,
	}
}

func (m *Manager) lookup(key Key) (*entry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[key]
	if !ok {
		return nil, false
	}
	cp := *e
	return &cp, true
}

func (m *Manager) touch(key Key) {
	now := time.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.entries[key]; ok {
		e.verifiedAt = now
		e.expiresAt = now.Add(m.keepAliveWindow)
	}
	delete(m.errors, key)
}

func (m *Manager) extendWindow(key Key) {
	now := time.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.entries[key]; ok {
		e.expiresAt = now.Add(m.keepAliveWindow)
	}
}

// Invalidate drops one cached session and clears its stored error state.
func (m *Manager) Invalidate(key Key) {
	m.mu.Lock()
	delete(m.entries, key)
	delete(m.errors, key)
	m.mu.Unlock()
}

// InvalidateUser drops all cached sessions and errors for a user (e.g. on logout).
func (m *Manager) InvalidateUser(userID int64) {
	m.mu.Lock()
	for k := range m.entries {
		if k.UserID == userID {
			delete(m.entries, k)
		}
	}
	for k := range m.errors {
		if k.UserID == userID {
			delete(m.errors, k)
		}
	}
	m.mu.Unlock()
}

// StartKeepAlive runs bounded active-session maintenance until ctx is canceled:
// - Evicts sessions past their keepAliveWindow and prunes unused HTTP transports.
// - Gently refreshes active sessions approaching freshness expiry with a single /my/ check.
func (m *Manager) StartKeepAlive(ctx context.Context) {
	interval := m.freshness / 2
	if interval > 2*time.Minute {
		interval = 2 * time.Minute
	}
	if interval < 50*time.Millisecond {
		interval = 50 * time.Millisecond
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.MaintainOnce(ctx)
		}
	}
}

// MaintainOnce runs a single eviction and keep-alive pass.
func (m *Manager) MaintainOnce(ctx context.Context) {
	now := time.Now()
	refreshAfter := (m.freshness * 3) / 4
	type probe struct {
		key  Key
		sess *moodle.Session
	}
	var toProbe []probe
	activeOrigins := make(map[string]struct{})

	m.mu.Lock()
	for k, e := range m.entries {
		if !now.Before(e.expiresAt) {
			delete(m.entries, k)
			continue
		}
		activeOrigins[e.sess.Origin] = struct{}{}
		if now.Sub(e.verifiedAt) >= refreshAfter {
			toProbe = append(toProbe, probe{key: k, sess: e.sess})
		}
	}
	m.mu.Unlock()

	for _, p := range toProbe {
		if ctx.Err() != nil {
			return
		}
		pctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		alive, err := p.sess.IsAlive(pctx)
		cancel()
		m.mu.Lock()
		cur, stillThere := m.entries[p.key]
		if stillThere && cur.sess == p.sess {
			if err == nil && alive {
				cur.verifiedAt = time.Now().UTC()
			} else if err == nil && !alive {
				slog.Warn("keep-alive moodle session expired; evicting",
					"user_id", p.key.UserID, "moodle_id", p.key.MoodleID, "base_url", p.sess.BaseURL)
				delete(m.entries, p.key)
			} else if err != nil {
				slog.Warn("keep-alive moodle probe error",
					"user_id", p.key.UserID, "moodle_id", p.key.MoodleID, "base_url", p.sess.BaseURL, "err", err)
			}
		}
		m.mu.Unlock()
	}

	m.client.PruneTransports(activeOrigins)
}
