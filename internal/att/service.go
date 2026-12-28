// Package att orchestrates Moodle connection verification, session warming,
// attendance link marking, and persistent attendance history.
package att

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"time"

	"moodlemark/internal/config"
	"moodlemark/internal/moodle"
	"moodlemark/internal/sessions"
	"moodlemark/internal/store"
)

// Result statuses.
const (
	StatusConfirmed = "confirmed"
	StatusTimeout   = "timeout"
	StatusFailed    = "failed"
)

// Typed result / error codes shared with API clients.
const (
	CodeConfirmed             = "confirmed"
	CodeAlreadyMarked         = "already_marked"
	CodeWindowExpired         = "window_expired"
	CodeBadCredentials        = "bad_credentials"
	CodeMFARequired           = "mfa_required"
	CodeCaptchaRequired       = "captcha_required"
	CodeBrowserSignInRequired = "browser_signin_required"
	CodePasswordRequired      = "password_required"
	CodeMoodleNotConfigured   = "moodle_not_configured"
	CodeMoodleUnreachable     = "moodle_unreachable"
	CodeUnconfirmedPage       = "unconfirmed_page"
	CodeInvalidLink           = "invalid_link"
)

// Marking methods.
const (
	MethodAuto    = "auto"
	MethodForm    = "form"
	MethodAlready = "already"
)

// StepEvent is emitted over SSE ("event: step") during marking.
type StepEvent struct {
	Step   string `json:"step"`
	Detail string `json:"detail"`
}

// Result is the final SSE "event: result" payload and persisted mark summary.
type Result struct {
	ID         int64  `json:"id"`
	MoodleID   int64  `json:"moodle_id"`
	MoodleName string `json:"moodle_name"`
	Status     string `json:"status"` // confirmed|timeout|failed
	Code       string `json:"code"`
	Method     string `json:"method"` // auto|form|already|""
	Detail     string `json:"detail"`
	DurationMS int64  `json:"duration_ms"`
	CreatedAt  string `json:"created_at"`
}

// MoodleView is the user-scoped Moodle JSON representation enriched with live
// session readiness.
type MoodleView struct {
	ID              int64  `json:"id"`
	URL             string `json:"url"`
	Name            string `json:"name"`
	MoodleEmail     string `json:"moodle_email"`
	AuthMode        string `json:"auth_mode"` // password|browser
	HasSavedSession bool   `json:"has_saved_session"`
	SessionState    string `json:"session_state"` // ready|stale|none
	WarmedAt        string `json:"warmed_at"`
	LastError       string `json:"last_error"`
	LastErrorCode   string `json:"last_error_code"`
}

// WarmOutcome describes the result of warming one Moodle connection.
type WarmOutcome struct {
	ID           int64  `json:"id"`
	URL          string `json:"url"`
	Name         string `json:"name"`
	SessionState string `json:"session_state"`
	WarmedAt     string `json:"warmed_at"`
	Reused       bool   `json:"reused"`
	DurationMS   int64  `json:"duration_ms"`
	Error        string `json:"error"`
	Code         string `json:"code"`
}

type Emitter func(StepEvent)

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

func (s *Service) ValidateTargetURL(rawURL string) error {
	return s.client.ValidateURL(rawURL)
}

// VerifyCredentials performs a live Moodle login using the supplied credentials
// and returns the authenticated session so callers can cache it directly.
func (s *Service) VerifyCredentials(ctx context.Context, baseURL, email, password string) (*moodle.Session, error) {
	sess, err := s.client.NewSession(baseURL)
	if err != nil {
		slog.Warn("moodle verify credentials: session init failed", "base_url", baseURL, "err", err)
		return nil, err
	}
	lctx, cancel := context.WithTimeout(ctx, s.cfg.LoginTimeout)
	defer cancel()
	if _, err := sess.Login(lctx, email, password); err != nil {
		return nil, err
	}
	return sess, nil
}

// VerifyCookies validates browser-captured cookies against baseURL (checking
// /my/ and following SAML relays if an IdP cookie is present) and returns the
// live session with any refreshed cookies.
func (s *Service) VerifyCookies(ctx context.Context, baseURL string, cookies []moodle.StoredCookie) (*moodle.Session, error) {
	if len(cookies) == 0 {
		return nil, moodle.ErrBrowserSessionExpired
	}
	for _, c := range cookies {
		if strings.TrimSpace(c.Origin) != "" {
			if err := s.client.ValidateURL(c.Origin); err != nil {
				slog.Warn("moodle verify cookies: rejected cookie origin", "base_url", baseURL, "origin", c.Origin, "err", err)
				return nil, err
			}
		}
	}
	sess, err := s.client.NewSessionWithCookies(baseURL, cookies)
	if err != nil {
		slog.Warn("moodle verify cookies: session init failed", "base_url", baseURL, "err", err)
		return nil, err
	}
	lctx, cancel := context.WithTimeout(ctx, s.cfg.LoginTimeout)
	defer cancel()
	if _, err := sess.TryReloginFromCookies(lctx); err != nil {
		cnt, names := sess.CookieSummary()
		slog.Warn("moodle verify cookies failed",
			"base_url", baseURL, "cookie_count", cnt, "cookie_names", names, "err", err)
		return nil, err
	}
	return sess, nil
}

// EncryptCookies marshals and AES-GCM encrypts a session's cookie jar for storage.
func (s *Service) EncryptCookies(cookies []moodle.StoredCookie) ([]byte, error) {
	if len(cookies) == 0 {
		return nil, nil
	}
	raw, err := moodle.MarshalCookies(cookies)
	if err != nil {
		return nil, err
	}
	return store.Encrypt(s.key, raw)
}

func (s *Service) PutVerifiedSession(userID, moodleID int64, sess *moodle.Session) {
	s.sessions.Put(sessions.Key{MoodleID: moodleID, UserID: userID}, sess)
}

func (s *Service) InvalidateSession(userID, moodleID int64) {
	s.sessions.Invalidate(sessions.Key{MoodleID: moodleID, UserID: userID})
}

func (s *Service) InvalidateUser(userID int64) {
	s.sessions.InvalidateUser(userID)
}

func (s *Service) MoodleView(m *store.UserMoodle) MoodleView {
	st := s.sessions.Status(sessions.Key{MoodleID: m.ID, UserID: m.UserID})
	warmedAt := ""
	if !st.WarmedAt.IsZero() {
		warmedAt = st.WarmedAt.UTC().Format(time.RFC3339)
	}
	authMode := m.AuthMode
	if authMode == "" {
		authMode = store.AuthModePassword
	}
	return MoodleView{
		ID:              m.ID,
		URL:             m.URL,
		Name:            m.Name,
		MoodleEmail:     m.MoodleEmail,
		AuthMode:        authMode,
		HasSavedSession: len(m.CookiesEnc) > 0,
		SessionState:    st.State,
		WarmedAt:        warmedAt,
		LastError:       st.LastError,
		LastErrorCode:   st.LastErrorCode,
	}
}

func (s *Service) getSession(ctx context.Context, m *store.UserMoodle) (*sessions.Result, error) {
	var pw string
	if m.AuthMode != store.AuthModeBrowser && len(m.PasswordEnc) > 0 {
		dec, err := s.decryptPassword(m)
		if err != nil {
			slog.Error("moodle password decrypt failed",
				"user_id", m.UserID, "moodle_id", m.ID, "moodle_url", m.URL, "err", err)
			return nil, fmt.Errorf("decrypt stored password: %w", err)
		}
		pw = dec
	}
	persisted := s.decryptCookies(m)
	key := sessions.Key{MoodleID: m.ID, UserID: m.UserID}
	return s.sessions.GetWithCookies(ctx, key, m.URL, m.AuthMode, m.MoodleEmail, pw, persisted, func(updated []moodle.StoredCookie) {
		s.persistCookies(m, updated)
	})
}

// WarmOne warms a single user-scoped Moodle connection.
func (s *Service) WarmOne(ctx context.Context, m *store.UserMoodle) WarmOutcome {
	start := time.Now()
	out := WarmOutcome{
		ID:           m.ID,
		URL:          m.URL,
		Name:         m.Name,
		SessionState: sessions.ReadinessNone,
	}
	key := sessions.Key{MoodleID: m.ID, UserID: m.UserID}
	if m.AuthMode != store.AuthModeBrowser && len(m.PasswordEnc) > 0 {
		if _, err := s.decryptPassword(m); err != nil {
			slog.Error("warm: decrypt moodle password failed",
				"user_id", m.UserID, "moodle_id", m.ID, "moodle_url", m.URL, "err", err)
			out.Error = "Stored Moodle password could not be decrypted; please re-enter your credentials."
			out.Code = CodeBadCredentials
			out.DurationMS = time.Since(start).Milliseconds()
			s.sessions.SetError(key, out.Code, out.Error)
			return out
		}
	}
	res, err := s.getSession(ctx, m)
	out.DurationMS = time.Since(start).Milliseconds()
	if err != nil {
		code, msg := ClassifyLoginError(err)
		slog.Warn("warm failed",
			"user_id", m.UserID, "moodle_id", m.ID, "moodle_url", m.URL,
			"auth_mode", m.AuthMode, "code", code, "msg", msg,
			"dur_ms", out.DurationMS, "err", err)
		out.Error = msg
		out.Code = code
		s.sessions.SetError(key, code, msg)
		return out
	}
	out.SessionState = sessions.ReadinessReady
	out.WarmedAt = res.WarmedAt.UTC().Format(time.RFC3339)
	out.Reused = res.State == sessions.StateWarm || res.State == sessions.StateRewarmed
	return out
}

// WarmAll warms every Moodle connection belonging to u.
func (s *Service) WarmAll(ctx context.Context, u *store.User) ([]WarmOutcome, error) {
	ms, err := s.store.ListUserMoodles(u.ID)
	if err != nil {
		return nil, err
	}
	if len(ms) == 0 {
		return nil, store.ErrNotFound
	}
	out := make([]WarmOutcome, 0, len(ms))
	for i := range ms {
		out = append(out, s.WarmOne(ctx, &ms[i]))
	}
	return out, nil
}

// Mark opens link with the warmest available session, submits a manual
// attendance form if needed, verifies ground-truth confirmation, and ALWAYS
// persists the outcome to attendance_marks.
func (s *Service) Mark(ctx context.Context, u *store.User, link string, moodleID int64, emit Emitter) Result {
	start := time.Now()
	if emit == nil {
		emit = func(StepEvent) {}
	}

	var matched *store.UserMoodle
	persist := func(status, code, method, detail string) Result {
		var mid int64
		var mname string
		if matched != nil {
			mid = matched.ID
			mname = matched.Name
		}
		dur := time.Since(start).Milliseconds()
		rec := &store.AttendanceMark{
			UserID:     u.ID,
			MoodleID:   mid,
			MoodleName: mname,
			Link:       link,
			Status:     status,
			Code:       code,
			Method:     method,
			Detail:     detail,
			DurationMS: dur,
		}
		saved, err := s.store.InsertAttendanceMark(rec)
		if err != nil {
			slog.Error("persist attendance mark failed",
				"user_id", u.ID, "moodle_id", mid, "status", status, "code", code, "err", err)
		}
		if status == StatusConfirmed {
			slog.Info("attendance mark completed",
				"user_id", u.ID, "moodle_id", mid, "moodle_name", mname,
				"status", status, "code", code, "method", method, "dur_ms", dur)
		} else {
			slog.Warn("attendance mark did not confirm",
				"user_id", u.ID, "moodle_id", mid, "moodle_name", mname,
				"status", status, "code", code, "method", method, "detail", detail, "dur_ms", dur)
		}
		res := Result{
			MoodleID:   mid,
			MoodleName: mname,
			Status:     status,
			Code:       code,
			Method:     method,
			Detail:     detail,
			DurationMS: dur,
			CreatedAt:  time.Now().UTC().Format(time.RFC3339),
		}
		if err == nil && saved != nil {
			res.ID = saved.ID
			res.CreatedAt = saved.CreatedAt
		}
		return res
	}

	if err := s.client.ValidateURL(link); err != nil {
		code, msg := ClassifyLoginError(err)
		if code != CodeInvalidLink {
			code = CodeInvalidLink
			msg = "The scanned link is not a valid Moodle URL."
		}
		emit(StepEvent{Step: "validate", Detail: msg})
		return persist(StatusFailed, code, "", msg)
	}

	var err error
	if moodleID > 0 {
		matched, err = s.store.UserMoodleByID(u.ID, moodleID)
	} else {
		matched, err = s.store.MatchUserMoodle(u.ID, link)
	}
	if err != nil {
		slog.Warn("mark: link did not match any connected moodle",
			"user_id", u.ID, "moodle_id", moodleID, "err", err)
		msg := "This link does not match any of your connected Moodle accounts."
		emit(StepEvent{Step: "resolve", Detail: msg})
		return persist(StatusFailed, CodeMoodleNotConfigured, "", msg)
	}
	emit(StepEvent{Step: "resolve", Detail: fmt.Sprintf("Matched %s.", matched.Name)})

	if matched.AuthMode != store.AuthModeBrowser && len(matched.PasswordEnc) > 0 {
		if _, err := s.decryptPassword(matched); err != nil {
			slog.Error("mark: decrypt moodle password failed",
				"user_id", u.ID, "moodle_id", matched.ID, "err", err)
			msg := "Stored Moodle credentials could not be decrypted; please update your login."
			emit(StepEvent{Step: "session", Detail: msg})
			return persist(StatusFailed, CodeBadCredentials, "", msg)
		}
	}

	key := sessions.Key{MoodleID: matched.ID, UserID: u.ID}
	emit(StepEvent{Step: "session", Detail: "Checking Moodle session…"})
	res, err := s.getSession(ctx, matched)
	if err != nil {
		code, msg := ClassifyLoginError(err)
		slog.Warn("mark: session acquisition failed",
			"user_id", u.ID, "moodle_id", matched.ID, "auth_mode", matched.AuthMode,
			"code", code, "err", err)
		s.sessions.SetError(key, code, msg)
		emit(StepEvent{Step: "session", Detail: msg})
		return persist(StatusFailed, code, "", msg)
	}
	switch res.State {
	case sessions.StateWarm:
		emit(StepEvent{Step: "session", Detail: "Using ready Moodle session."})
	case sessions.StateRewarmed:
		emit(StepEvent{Step: "session", Detail: "Session verified."})
	default:
		emit(StepEvent{Step: "session", Detail: "Signed into Moodle."})
	}

	sess := res.Session
	reloggedIn := false

	for {
		emit(StepEvent{Step: "open", Detail: "Opening attendance link…"})
		octx, cancel := context.WithTimeout(ctx, s.cfg.OpenTimeout)
		resp, err := openWithRetry(octx, sess, link)
		cancel()
		if err != nil {
			code, msg := classifyNetworkError(err, "Could not open the attendance link.")
			slog.Warn("mark: open attendance link failed",
				"user_id", u.ID, "moodle_id", matched.ID, "code", code, "err", err)
			emit(StepEvent{Step: "open", Detail: msg})
			return persist(StatusFailed, code, "", msg)
		}

		a := moodle.Analyze(resp.FinalURL, resp.Body)
		switch {
		case a.AlreadyMarked:
			emit(StepEvent{Step: "verify", Detail: a.Summary})
			return persist(StatusConfirmed, CodeAlreadyMarked, MethodAlready, "Your attendance was already recorded.")

		case a.Success:
			emit(StepEvent{Step: "verify", Detail: a.Summary})
			return persist(StatusConfirmed, CodeConfirmed, MethodAuto, "Attendance confirmed on Moodle.")

		case a.Timeout:
			emit(StepEvent{Step: "verify", Detail: a.Summary})
			return persist(StatusTimeout, CodeWindowExpired, "", "The attendance window has expired.")

		case a.PasswordRequired:
			emit(StepEvent{Step: "verify", Detail: a.Summary})
			return persist(StatusFailed, CodePasswordRequired, "", "This attendance session requires a student password set by the instructor.")

		case a.NeedsLogin:
			if reloggedIn {
				code := CodeBadCredentials
				msg := "Moodle kept redirecting to the login page; please check your credentials."
				if matched.AuthMode == store.AuthModeBrowser {
					code = CodeBrowserSignInRequired
					msg = "Your browser Moodle session expired. Sign in again with browser."
				}
				emit(StepEvent{Step: "verify", Detail: msg})
				return persist(StatusFailed, code, "", msg)
			}
			reloggedIn = true
			emit(StepEvent{Step: "reauth", Detail: "Moodle session expired; signing in again…"})
			s.sessions.Invalidate(key)
			rl, err := s.getSession(ctx, matched)
			if err != nil {
				code, msg := ClassifyLoginError(err)
				slog.Warn("mark: reauth failed",
					"user_id", u.ID, "moodle_id", matched.ID, "auth_mode", matched.AuthMode,
					"code", code, "err", err)
				s.sessions.SetError(key, code, msg)
				emit(StepEvent{Step: "reauth", Detail: msg})
				return persist(StatusFailed, code, "", msg)
			}
			sess = rl.Session
			continue

		case a.Form != nil:
			emit(StepEvent{Step: "form", Detail: "Submitting manual attendance form…"})
			sctx, cancel := context.WithTimeout(ctx, s.cfg.SubmitTimeout)
			sub, err := submitWithRetry(sctx, sess, resp.FinalURL, a.Form)
			cancel()
			if err != nil {
				code, msg := classifyNetworkError(err, "Could not submit the attendance form.")
				slog.Warn("mark: submit manual attendance form failed",
					"user_id", u.ID, "moodle_id", matched.ID, "code", code, "err", err)
				emit(StepEvent{Step: "form", Detail: msg})
				return persist(StatusFailed, code, "", msg)
			}
			sa := moodle.Analyze(sub.FinalURL, sub.Body)
			switch {
			case sa.AlreadyMarked:
				emit(StepEvent{Step: "verify", Detail: sa.Summary})
				return persist(StatusConfirmed, CodeAlreadyMarked, MethodAlready, "Your attendance was already recorded.")
			case sa.Success:
				emit(StepEvent{Step: "verify", Detail: sa.Summary})
				return persist(StatusConfirmed, CodeConfirmed, MethodForm, "Attendance confirmed after submitting the attendance form.")
			case sa.Timeout:
				emit(StepEvent{Step: "verify", Detail: sa.Summary})
				return persist(StatusTimeout, CodeWindowExpired, "", "The attendance window has expired.")
			case sa.PasswordRequired:
				emit(StepEvent{Step: "verify", Detail: sa.Summary})
				return persist(StatusFailed, CodePasswordRequired, "", "This attendance session requires a student password set by the instructor.")
			case sa.NeedsLogin && !reloggedIn:
				reloggedIn = true
				emit(StepEvent{Step: "reauth", Detail: "Moodle session expired during submit; signing in again…"})
				s.sessions.Invalidate(key)
				rl, err := s.getSession(ctx, matched)
				if err != nil {
					code, msg := ClassifyLoginError(err)
					slog.Warn("mark: reauth during submit failed",
						"user_id", u.ID, "moodle_id", matched.ID, "auth_mode", matched.AuthMode,
						"code", code, "err", err)
					s.sessions.SetError(key, code, msg)
					emit(StepEvent{Step: "reauth", Detail: msg})
					return persist(StatusFailed, code, "", msg)
				}
				sess = rl.Session
				continue
			default:
				msg := unconfirmedDetail(sub.Body)
				slog.Warn("mark: unconfirmed page after form submit",
					"user_id", u.ID, "moodle_id", matched.ID, "http_status", sub.StatusCode, "detail", msg)
				emit(StepEvent{Step: "verify", Detail: msg})
				return persist(StatusFailed, CodeUnconfirmedPage, "", msg)
			}

		default:
			msg := unconfirmedDetail(resp.Body)
			slog.Warn("mark: unconfirmed page after open",
				"user_id", u.ID, "moodle_id", matched.ID, "http_status", resp.StatusCode, "detail", msg)
			emit(StepEvent{Step: "verify", Detail: msg})
			return persist(StatusFailed, CodeUnconfirmedPage, "", msg)
		}
	}
}

func (s *Service) decryptPassword(m *store.UserMoodle) (string, error) {
	pw, err := store.Decrypt(s.key, m.PasswordEnc)
	if err != nil {
		return "", err
	}
	return string(pw), nil
}

func (s *Service) decryptCookies(m *store.UserMoodle) []moodle.StoredCookie {
	if len(m.CookiesEnc) == 0 {
		return nil
	}
	raw, err := store.Decrypt(s.key, m.CookiesEnc)
	if err != nil {
		slog.Warn("decrypt moodle cookies failed",
			"user_id", m.UserID, "moodle_id", m.ID, "err", err)
		return nil
	}
	cookies, err := moodle.UnmarshalCookies(raw)
	if err != nil {
		slog.Warn("unmarshal moodle cookies failed",
			"user_id", m.UserID, "moodle_id", m.ID, "err", err)
		return nil
	}
	return cookies
}

func (s *Service) persistCookies(m *store.UserMoodle, cookies []moodle.StoredCookie) {
	if len(cookies) == 0 {
		return
	}
	enc, err := s.EncryptCookies(cookies)
	if err != nil {
		slog.Error("encrypt updated moodle cookies failed",
			"user_id", m.UserID, "moodle_id", m.ID, "err", err)
		return
	}
	if err := s.store.UpdateUserMoodleCookies(m.UserID, m.ID, enc); err != nil {
		slog.Error("persist updated moodle cookies failed",
			"user_id", m.UserID, "moodle_id", m.ID, "err", err)
	}
}

func unconfirmedDetail(body string) string {
	excerpt := strings.TrimSpace(moodle.VisibleText(body, 180))
	if excerpt == "" {
		return "Moodle did not confirm attendance on the returned page."
	}
	return "Could not confirm attendance. Moodle returned: " + excerpt
}

func openWithRetry(ctx context.Context, sess *moodle.Session, link string) (*moodle.Response, error) {
	resp, err := sess.Get(ctx, link)
	if err != nil && ctx.Err() == nil && !errors.Is(err, moodle.ErrPrivateAddress) {
		resp, err = sess.Get(ctx, link)
	}
	return resp, err
}

func submitWithRetry(ctx context.Context, sess *moodle.Session, pageURL string, f *moodle.Form) (*moodle.Response, error) {
	resp, err := sess.Submit(ctx, pageURL, f)
	if err != nil && ctx.Err() == nil && !errors.Is(err, moodle.ErrPrivateAddress) {
		resp, err = sess.Submit(ctx, pageURL, f)
	}
	return resp, err
}

// ClassifyLoginError maps Moodle client errors to typed v2 error codes and
// student-friendly messages (including extracted IdP error banner details when present).
func ClassifyLoginError(err error) (code string, msg string) {
	var le *moodle.LoginError
	pageErr := ""
	if errors.As(err, &le) && le != nil {
		pageErr = strings.TrimSpace(le.PageError)
	}
	switch {
	case errors.Is(err, moodle.ErrCaptchaRequired):
		return CodeCaptchaRequired, "This Moodle login is protected by CAPTCHA. Sign in with browser instead."
	case errors.Is(err, moodle.ErrNeedsOTP):
		return CodeMFARequired, "This Moodle requires a one-time MFA/OTP code. Sign in with browser instead."
	case errors.Is(err, moodle.ErrBrowserSessionExpired):
		return CodeBrowserSignInRequired, "Your browser Moodle session expired. Sign in again with browser."
	case errors.Is(err, moodle.ErrBadCredentials):
		if pageErr != "" {
			return CodeBadCredentials, "Moodle rejected your username or password: " + pageErr
		}
		return CodeBadCredentials, "Moodle rejected your username or password."
	case errors.Is(err, moodle.ErrPrivateAddress):
		return CodeInvalidLink, "That Moodle URL points to a restricted local or private network address."
	case errors.Is(err, moodle.ErrLoginFailed):
		if pageErr != "" {
			return CodeBadCredentials, "Moodle login did not succeed: " + pageErr
		}
		return CodeBadCredentials, "Moodle login did not succeed; please check your URL and credentials."
	default:
		return classifyNetworkError(err, "Could not reach the Moodle server.")
	}
}

func classifyNetworkError(err error, fallback string) (string, string) {
	if errors.Is(err, moodle.ErrPrivateAddress) {
		return CodeInvalidLink, "That link points to a restricted local or private network address."
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return CodeMoodleUnreachable, "The Moodle server timed out before responding."
	}
	return CodeMoodleUnreachable, fallback
}
