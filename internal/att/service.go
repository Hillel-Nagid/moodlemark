// Package att orchestrates the attendance marking flow: resolve the Moodle,
// obtain the warmest possible session, open the link, verify the attendance
// was actually recorded, and fall back to submitting manual attendance
// controls when opening alone was not enough. Every step is streamed to the
// caller so the sender always knows exactly what happened.
package att

import (
	"context"
	"errors"
	"fmt"
	"time"

	"moodlemark/internal/config"
	"moodlemark/internal/moodle"
	"moodlemark/internal/sessions"
	"moodlemark/internal/store"
)

// Event is one streamed step update (SSE "step" events).
type Event struct {
	Event      string `json:"event"` // always "step"
	Phase      string `json:"phase,omitempty"`
	Status     string `json:"status,omitempty"` // ok|info|warn|error|warm|rewarmed|logged_in
	Message    string `json:"message,omitempty"`
	LatencyMS  int64  `json:"latency_ms,omitempty"`
	HTTPStatus int    `json:"http_status,omitempty"`
	TS         string `json:"ts"`
}

// Result statuses.
const (
	StatusConfirmed = "confirmed"
	StatusTimeout   = "timeout"
	StatusFailed    = "failed"
)

// Result is the final SSE "result" event payload.
type Result struct {
	Status  string `json:"status"` // confirmed|timeout|failed
	Marked  bool   `json:"marked"`
	Method  string `json:"method,omitempty"` // auto|manual
	Detail  string `json:"detail,omitempty"`
	TotalMS int64  `json:"total_ms"`
}

type Emitter func(Event)

type Service struct {
	cfg      config.Config
	store    *store.Store
	key      []byte
	sessions *sessions.Manager
	client   *moodle.Client
}

func New(cfg config.Config, st *store.Store, key []byte, mgr *sessions.Manager, client *moodle.Client) *Service {
	return &Service{cfg: cfg, store: st, key: key, sessions: mgr, client: client}
}

type WarmInfo struct {
	MoodleURL      string `json:"moodle_url"`
	State          string `json:"state"` // warm|rewarmed|logged_in
	LoginLatencyMS int64  `json:"login_latency_ms,omitempty"`
	SessionAgeSec  int64  `json:"session_age_seconds,omitempty"`
	PreparedLogin  bool   `json:"prepared_login"`
}

func (s *Service) Warm(ctx context.Context, u *store.User, moodleURL string) (*WarmInfo, error) {
	m, err := s.store.MatchMoodle(moodleURL)
	if err != nil {
		return nil, fmt.Errorf("no registered moodle matches %q", moodleURL)
	}
	cred, pw, err := s.credential(m.ID, u.ID)
	if err != nil {
		return nil, err
	}
	res, err := s.sessions.Get(ctx, sessions.Key{MoodleID: m.ID, UserID: u.ID}, m.URL, cred.MoodleEmail, pw)
	if err != nil {
		return nil, err
	}
	// Prime the host: keepalive ping + anonymous session with a login token.
	go s.sessions.Prepare(context.Background(), m.URL)
	return &WarmInfo{
		MoodleURL:      m.URL,
		State:          res.State,
		LoginLatencyMS: res.LoginLatency.Milliseconds(),
		SessionAgeSec:  int64(res.SessionAge.Seconds()),
		PreparedLogin:  s.sessions.HasPrepared(m.URL),
	}, nil
}

// WarmOutcome is one Moodle's result of a warm request.
type WarmOutcome struct {
	MoodleURL      string `json:"moodle_url"`
	State          string `json:"state,omitempty"`
	LoginLatencyMS int64  `json:"login_latency_ms,omitempty"`
	SessionAgeSec  int64  `json:"session_age_seconds,omitempty"`
	PreparedLogin  bool   `json:"prepared_login"`
	Error          string `json:"error,omitempty"`
}

// ErrChoiceRequired is returned when the user has credentials on several
// Moodles and the request did not say which one to warm.
var ErrChoiceRequired = errors.New("multiple moodles are registered for this user; moodle_url is required")

// WarmDefault implements "warm my Moodle" without naming it: it warms the
// user's only credential-bearing Moodle, and asks the client to choose when
// several are registered. Returns the warmed outcome(s) and the choice list.
func (s *Service) WarmDefault(ctx context.Context, u *store.User) ([]WarmOutcome, []string, error) {
	urls, err := s.credentialMoodleURLs(u)
	if err != nil {
		return nil, nil, err
	}
	switch len(urls) {
	case 0:
		return nil, nil, errors.New("no moodle credentials are registered for this user")
	case 1:
	default:
		return nil, urls, ErrChoiceRequired
	}
	out := make([]WarmOutcome, 0, len(urls))
	for _, url := range urls {
		o := WarmOutcome{MoodleURL: url}
		info, err := s.Warm(ctx, u, url)
		if err != nil {
			o.Error = err.Error()
		} else {
			o.State = info.State
			o.LoginLatencyMS = info.LoginLatencyMS
			o.SessionAgeSec = info.SessionAgeSec
			o.PreparedLogin = info.PreparedLogin
		}
		out = append(out, o)
	}
	return out, urls, nil
}

func (s *Service) credentialMoodleURLs(u *store.User) ([]string, error) {
	ms, err := s.store.ListMoodles()
	if err != nil {
		return nil, err
	}
	var urls []string
	for _, m := range ms {
		if _, err := s.store.CredentialFor(m.ID, u.ID); err == nil {
			urls = append(urls, m.URL)
		}
	}
	return urls, nil
}

// Mark opens the attendance link with the warmest available session and
// verifies the attendance was actually recorded.
func (s *Service) Mark(ctx context.Context, u *store.User, link string, emit Emitter) Result {
	start := time.Now()
	done := func(status, method, detail string) Result {
		return Result{
			Status:  status,
			Marked:  status == StatusConfirmed,
			Method:  method,
			Detail:  detail,
			TotalMS: time.Since(start).Milliseconds(),
		}
	}

	m, err := s.store.MatchMoodle(link)
	if err != nil {
		emit(step("resolve_moodle", "error", "no registered moodle matches the link"))
		return done(StatusFailed, "", "no registered Moodle matches the link")
	}
	emit(step("resolve_moodle", "ok", fmt.Sprintf("link matched moodle %q (%s)", m.Name, m.URL)))

	cred, pw, err := s.credential(m.ID, u.ID)
	if err != nil {
		emit(step("credentials", "error", "no moodle credential stored for this user"))
		return done(StatusFailed, "", err.Error())
	}

	key := sessions.Key{MoodleID: m.ID, UserID: u.ID}
	res, err := s.sessions.Get(ctx, key, m.URL, cred.MoodleEmail, pw)
	if err != nil {
		msg := sessionErrMessage(err)
		emit(step("session", "error", msg))
		return done(StatusFailed, "", msg)
	}
	sessEvt := step("session", res.State, sessionStateMessage(res.State)).withLatency(res.LoginLatency)
	emit(sessEvt)

	sess := res.Session
	const maxOpenAttempts = 3
	for attempt := 1; attempt <= maxOpenAttempts; attempt++ {
		octx, cancel := context.WithTimeout(ctx, s.cfg.OpenTimeout)
		resp, err := openWithRetry(octx, sess, link)
		cancel()
		if err != nil {
			emit(step("open", "error", fmt.Sprintf("opening the link failed: %v", err)))
			return done(StatusFailed, "", "could not open the link: "+err.Error())
		}
		emit(step("open", "ok", fmt.Sprintf("link opened (HTTP %d)", resp.StatusCode)).
			withHTTP(resp.StatusCode).withLatency(resp.Latency))

		a := moodle.Analyze(resp.FinalURL, resp.Body)
		switch {
		case a.Success:
			emit(step("verify", "ok", a.Summary))
			return done(StatusConfirmed, "auto", "attendance confirmed after opening the link")

		case a.Timeout:
			// The window itself says it timed out: inform the sender and stop.
			emit(step("verify", "error", "the attendance window says it has timed out; stopping"))
			return done(StatusTimeout, "", "the attendance window timed out")

		case a.NeedsLogin:
			emit(step("verify", "warn", "moodle session was lost while opening the link; re-authenticating"))
			s.sessions.Invalidate(key)
			rl, err := s.sessions.Get(ctx, key, m.URL, cred.MoodleEmail, pw)
			if err != nil {
				msg := sessionErrMessage(err)
				emit(step("session", "error", msg))
				return done(StatusFailed, "", msg)
			}
			sess = rl.Session
			continue

		case a.Form != nil:
			emit(step("verify", "warn",
				"opening the link did NOT mark attendance; manual attendance controls found on the page"))
			sctx, cancel := context.WithTimeout(ctx, s.cfg.SubmitTimeout)
			outcome, method, detail := s.submitForm(sctx, sess, resp, a.Form, emit)
			cancel()
			switch outcome {
			case StatusConfirmed, StatusTimeout:
				return done(outcome, method, detail)
			case "":
				// submit error already reported; give one more open a chance
				continue
			}
			continue

		default:
			if attempt < maxOpenAttempts {
				emit(step("verify", "info", "page did not clearly confirm attendance; re-opening to double-check"))
				continue
			}
		}
	}
	emit(step("verify", "error", "could not confirm attendance after exhausting all attempts"))
	return done(StatusFailed, "", "could not confirm attendance was marked")
}

// submitForm posts the manual attendance form, classifying the outcome.
// Returns ("", "", "") when the caller should re-open the link and retry.
func (s *Service) submitForm(ctx context.Context, sess *moodle.Session, page *moodle.Response, f *moodle.Form, emit Emitter) (outcome, method, detail string) {
	sub, err := sess.Submit(ctx, page.FinalURL, f)
	if err != nil {
		emit(step("manual_submit", "warn", fmt.Sprintf("manual submit failed (%v); retrying once", err)))
		sub, err = sess.Submit(ctx, page.FinalURL, f)
		if err != nil {
			emit(step("manual_submit", "error", fmt.Sprintf("manual submit failed again: %v", err)))
			return
		}
	}
	emit(step("manual_submit", "ok", fmt.Sprintf("manual attendance form submitted (HTTP %d)", sub.StatusCode)).
		withHTTP(sub.StatusCode).withLatency(sub.Latency))

	a := moodle.Analyze(sub.FinalURL, sub.Body)
	switch {
	case a.Success:
		emit(step("verify", "ok", a.Summary))
		return StatusConfirmed, "manual", "attendance confirmed by submitting the manual attendance form"
	case a.Timeout:
		emit(step("verify", "error", "the attendance window says it has timed out; stopping"))
		return StatusTimeout, "", "the attendance window timed out"
	case a.NeedsLogin:
		emit(step("verify", "warn", "session lost during manual submit"))
		return
	default:
		emit(step("verify", "info", "manual submit response unclear; re-opening the link"))
		return
	}
}

func (s *Service) credential(moodleID, userID int64) (*store.Credential, string, error) {
	cred, err := s.store.CredentialFor(moodleID, userID)
	if err != nil {
		return nil, "", errors.New("no moodle credential stored for this user on that moodle")
	}
	pw, err := store.Decrypt(s.key, cred.PasswordEnc)
	if err != nil {
		return nil, "", errors.New("stored credential decryption failed")
	}
	return cred, string(pw), nil
}

// openWithRetry retries a single time on transient network errors; a reset
// connection only costs a fresh handshake, not the attendance window.
func openWithRetry(ctx context.Context, sess *moodle.Session, link string) (*moodle.Response, error) {
	resp, err := sess.Get(ctx, link)
	if err != nil {
		resp, err = sess.Get(ctx, link)
	}
	return resp, err
}

func sessionErrMessage(err error) string {
	switch {
	case errors.Is(err, moodle.ErrBadCredentials):
		return "moodle rejected the stored credentials"
	case errors.Is(err, moodle.ErrNeedsOTP):
		return "moodle login requires an OTP/MFA code; cannot log in with email+password only"
	case errors.Is(err, moodle.ErrLoginFailed):
		return "moodle login failed"
	default:
		return err.Error()
	}
}

func sessionStateMessage(state string) string {
	switch state {
	case sessions.StateWarm:
		return "warm session reused (no login round trips)"
	case sessions.StateRewarmed:
		return "existing session re-verified"
	case sessions.StateLoggedIn:
		return "fresh login performed"
	default:
		return state
	}
}

func step(phase, status, msg string) Event {
	return Event{Event: "step", Phase: phase, Status: status, Message: msg, TS: nowRFC()}
}

func (e Event) withLatency(d time.Duration) Event {
	e.LatencyMS = d.Milliseconds()
	return e
}

func (e Event) withHTTP(code int) Event {
	e.HTTPStatus = code
	return e
}

func nowRFC() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}
