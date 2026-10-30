// Package sessions manages pre-authenticated Moodle sessions ("warm"
// sessions) so an attendance link can be opened within a single round trip.
// It also primes anonymous login sessions and keeps TCP connections hot.
package sessions

import (
	"context"
	"sync"
	"time"

	"moodlemark/internal/moodle"
)

// Key identifies one user's session on one Moodle instance.
type Key struct {
	MoodleID int64
	UserID   int64
}

// State values for Result.State.
const (
	StateWarm     = "warm"      // verified session reused, no Moodle round trips
	StateRewarmed = "rewarmed"  // existing session re-verified with one cheap request
	StateLoggedIn = "logged_in" // fresh login was required
)

type Result struct {
	Session      *moodle.Session
	State        string
	LoginLatency time.Duration
	SessionAge   time.Duration
}

type entry struct {
	sess       *moodle.Session
	loggedInAt time.Time
	verifiedAt time.Time
}

type call struct {
	wg  sync.WaitGroup
	res *Result
	err error
}

type Manager struct {
	client      *moodle.Client
	freshness   time.Duration
	preparedTTL time.Duration

	mu       sync.Mutex
	entries  map[Key]*entry
	prepared map[string]*moodle.PreparedLogin
	inflight map[Key]*call
}

func NewManager(client *moodle.Client, freshness time.Duration) *Manager {
	return &Manager{
		client:      client,
		freshness:   freshness,
		preparedTTL: 10 * time.Minute,
		entries:     make(map[Key]*entry),
		prepared:    make(map[string]*moodle.PreparedLogin),
		inflight:    make(map[Key]*call),
	}
}

// Get returns a live Moodle session for the key, logging in if needed.
// Concurrent calls for the same key are coalesced into a single login.
func (m *Manager) Get(ctx context.Context, key Key, baseURL, moodleEmail, moodlePassword string) (*Result, error) {
	m.mu.Lock()
	if c, ok := m.inflight[key]; ok {
		m.mu.Unlock()
		c.wg.Wait()
		return c.res, c.err
	}
	c := &call{}
	c.wg.Add(1)
	m.inflight[key] = c
	m.mu.Unlock()

	res, err := m.get(ctx, key, baseURL, moodleEmail, moodlePassword)
	c.res, c.err = res, err

	m.mu.Lock()
	delete(m.inflight, key)
	m.mu.Unlock()
	c.wg.Done()
	return res, err
}

func (m *Manager) get(ctx context.Context, key Key, baseURL, email, password string) (*Result, error) {
	if e, ok := m.lookup(key); ok && time.Since(e.verifiedAt) < m.freshness {
		return &Result{Session: e.sess, State: StateWarm, SessionAge: time.Since(e.loggedInAt)}, nil
	}
	if e, ok := m.lookup(key); ok {
		alive, err := e.sess.IsAlive(ctx)
		if err == nil && alive {
			m.touch(key)
			return &Result{Session: e.sess, State: StateRewarmed, SessionAge: time.Since(e.loggedInAt)}, nil
		}
		// Dead session or probe failure: fall through and re-login.
	}
	sess, lat, err := m.login(ctx, baseURL, email, password)
	if err != nil {
		return nil, err
	}
	m.put(key, sess)
	// Re-prime a prepared login in the background for the next cold login.
	go m.Prepare(context.Background(), baseURL)
	return &Result{Session: sess, State: StateLoggedIn, LoginLatency: lat}, nil
}

// login attempts a prepared (single round trip) login first, then falls back
// to the standard two-round-trip login. Moodle answers a stale login token
// with the same "invalid login" page as genuinely bad credentials, so any
// prepared-login failure must be retried with a fresh token before the
// credentials are declared rejected.
func (m *Manager) login(ctx context.Context, baseURL, email, password string) (*moodle.Session, time.Duration, error) {
	if p := m.takePrepared(baseURL); p != nil {
		sess, lat, err := m.client.LoginPrepared(ctx, p, email, password)
		if err == nil {
			return sess, lat, nil
		}
		// Stale token or transient error: fall through to a fresh login.
	}
	sess, err := m.client.NewSession(baseURL)
	if err != nil {
		return nil, 0, err
	}
	lat, err := sess.Login(ctx, email, password)
	if err != nil {
		return nil, 0, err
	}
	return sess, lat, nil
}

// Prepare pings the host to keep TCP connections hot and stores an anonymous
// session with a fresh login token, halving the cost of a future cold login.
func (m *Manager) Prepare(ctx context.Context, baseURL string) {
	_ = m.client.Ping(ctx, baseURL)
	p, err := m.client.PrepareLogin(ctx, baseURL)
	if err != nil {
		return
	}
	m.mu.Lock()
	m.prepared[baseURL] = p
	m.mu.Unlock()
}

// HasPrepared reports whether a prepared login exists for the base URL.
func (m *Manager) HasPrepared(baseURL string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.prepared[baseURL]
	return ok && p.Age() <= m.preparedTTL
}

func (m *Manager) takePrepared(baseURL string) *moodle.PreparedLogin {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.prepared[baseURL]
	if !ok || p.Age() > m.preparedTTL {
		delete(m.prepared, baseURL)
		return nil
	}
	delete(m.prepared, baseURL)
	return p
}

func (m *Manager) lookup(key Key) (*entry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[key]
	return e, ok
}

func (m *Manager) put(key Key, sess *moodle.Session) {
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries[key] = &entry{sess: sess, loggedInAt: now, verifiedAt: now}
}

func (m *Manager) touch(key Key) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.entries[key]; ok {
		e.verifiedAt = time.Now()
	}
}

// Invalidate drops the cached session so the next Get performs a fresh login.
func (m *Manager) Invalidate(key Key) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.entries, key)
}

// Hosts lists every Moodle base URL the manager currently cares about
// (warm sessions plus prepared logins), used by the keepalive pinger.
func (m *Manager) Hosts() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	set := make(map[string]struct{}, len(m.entries)+len(m.prepared))
	for _, e := range m.entries {
		set[e.sess.BaseURL] = struct{}{}
	}
	for h, p := range m.prepared {
		if p.Age() <= m.preparedTTL {
			set[h] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for h := range set {
		out = append(out, h)
	}
	return out
}
