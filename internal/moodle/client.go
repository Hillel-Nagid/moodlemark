// Package moodle implements a minimal, latency-conscious Moodle client:
// email+password login with CSRF token handling, cookie sessions over
// keep-alive connections, page classification and generic attendance form
// submission for the manual fallback.
package moodle

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

var (
	loginTokenRe = regexp.MustCompile(`name="logintoken"\s+value="([A-Za-z0-9_\-]+)"`)
	badCredsRe   = regexp.MustCompile(`(?i)invalidlogin|invalid username or password|loginerrormessage|error logging in`)
)

var (
	// ErrLoginFailed is a generic login failure (e.g. unexpected page shape).
	ErrLoginFailed = errors.New("moodle login failed")
	// ErrBadCredentials means the Moodle server rejected email/password.
	ErrBadCredentials = errors.New("moodle rejected the credentials")
	// ErrTokenStale means a pre-fetched login token was rejected and the
	// caller should fall back to a fresh two-round-trip login.
	ErrTokenStale = errors.New("moodle login token went stale")
)

const browserUA = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36 moodlemark/1.0"

// Client owns one shared keep-alive transport per Moodle host, so a warmed
// TCP connection is reused by every session and request for that host.
type Client struct {
	mu         sync.Mutex
	transports map[string]*http.Transport
}

func NewClient() *Client {
	return &Client{transports: make(map[string]*http.Transport)}
}

func (c *Client) transportFor(rawurl string) *http.Transport {
	host := rawurl
	if u, err := url.Parse(rawurl); err == nil && u.Host != "" {
		host = u.Scheme + "://" + u.Host
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.transports[host]
	if !ok {
		t = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			MaxIdleConns:          128,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       5 * time.Minute,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: time.Second,
		}
		c.transports[host] = t
	}
	return t
}

type Response struct {
	StatusCode int
	FinalURL   string
	Body       string
	Latency    time.Duration
}

// Session is a Moodle browser session: a cookie jar plus the shared
// keep-alive transport for its host.
type Session struct {
	BaseURL string
	jar     http.CookieJar
	hc      *http.Client
}

func (c *Client) NewSession(baseURL string) (*Session, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	return &Session{
		BaseURL: baseURL,
		jar:     jar,
		hc: &http.Client{
			Transport: c.transportFor(baseURL),
			Jar:       jar,
		},
	}, nil
}

func (s *Session) Get(ctx context.Context, rawurl string) (*Response, error) {
	return s.do(ctx, http.MethodGet, rawurl, nil, "")
}

func (s *Session) do(ctx context.Context, method, rawurl string, form url.Values, referer string) (*Response, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, rawurl, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", browserUA)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	start := time.Now()
	resp, err := s.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("read response body: %w", err)
	}
	return &Response{
		StatusCode: resp.StatusCode,
		FinalURL:   resp.Request.URL.String(),
		Body:       string(b),
		Latency:    time.Since(start),
	}, nil
}

// IsLoginPage reports whether a response rendered a login form. This covers
// the classic Moodle login page and SSO IdP password pages on other hosts.
func IsLoginPage(r *Response) bool {
	if strings.Contains(r.FinalURL, "/login/index.php") {
		return true
	}
	return strings.Contains(r.Body, `type="password"`)
}

// Login performs the Moodle login: the standard logintoken form when the
// site supports local accounts, or a redirect/form SSO chain (SAML etc.)
// when the login URL leads to an IdP. The returned duration covers the
// whole chain.
func (s *Session) Login(ctx context.Context, email, password string) (time.Duration, error) {
	start := time.Now()
	loginURL := s.BaseURL + "/login/index.php"
	page, err := s.Get(ctx, loginURL)
	if err != nil {
		return 0, fmt.Errorf("fetch login page: %w", err)
	}
	if loginTokenRe.MatchString(page.Body) && strings.Contains(page.Body, `type="password"`) {
		if err := s.loginStandard(ctx, page, loginURL, email, password); err != nil {
			return 0, err
		}
		return time.Since(start), nil
	}
	if err := s.loginSSO(ctx, page, email, password); err != nil {
		return 0, err
	}
	return time.Since(start), nil
}

func assertLoginOK(r *Response) error {
	if !IsLoginPage(r) {
		return nil
	}
	if badCredsRe.MatchString(r.Body) {
		return ErrBadCredentials
	}
	return ErrLoginFailed
}

// PreparedLogin is a pre-fetched anonymous Moodle session holding a valid
// CSRF login token, so a cold login costs one round trip instead of two.
type PreparedLogin struct {
	session   *Session
	token     string
	fetchedAt time.Time
}

func (p *PreparedLogin) Age() time.Duration { return time.Since(p.fetchedAt) }

// PrepareLogin fetches the login page and harvests the CSRF token up front.
func (c *Client) PrepareLogin(ctx context.Context, baseURL string) (*PreparedLogin, error) {
	sess, err := c.NewSession(baseURL)
	if err != nil {
		return nil, err
	}
	page, err := sess.Get(ctx, strings.TrimRight(baseURL, "/")+"/login/index.php")
	if err != nil {
		return nil, err
	}
	m := loginTokenRe.FindStringSubmatch(page.Body)
	if m == nil {
		return nil, errors.New("login page has no logintoken")
	}
	return &PreparedLogin{session: sess, token: m[1], fetchedAt: time.Now()}, nil
}

// LoginPrepared consumes the prepared session: credentials are POSTed over
// the anonymous session's cookies and on success that same session is
// authenticated, so it is returned as the live session.
func (c *Client) LoginPrepared(ctx context.Context, p *PreparedLogin, email, password string) (*Session, time.Duration, error) {
	loginURL := p.session.BaseURL + "/login/index.php"
	form := url.Values{}
	form.Set("logintoken", p.token)
	form.Set("username", email)
	form.Set("password", password)
	resp, err := p.session.do(ctx, http.MethodPost, loginURL, form, loginURL)
	if err != nil {
		return nil, 0, fmt.Errorf("post credentials: %w", err)
	}
	if !IsLoginPage(resp) {
		return p.session, resp.Latency, nil
	}
	if badCredsRe.MatchString(resp.Body) {
		return nil, 0, ErrBadCredentials
	}
	return nil, 0, ErrTokenStale
}

// IsAlive verifies the session is still authenticated by loading the
// dashboard; Moodle redirects anonymous sessions to the login page.
func (s *Session) IsAlive(ctx context.Context) (bool, error) {
	resp, err := s.Get(ctx, s.BaseURL+"/my/")
	if err != nil {
		return false, err
	}
	if IsLoginPage(resp) {
		return false, nil
	}
	return resp.StatusCode >= 200 && resp.StatusCode < 400, nil
}

// Submit posts a parsed form (manual attendance fallback).
func (s *Session) Submit(ctx context.Context, pageURL string, f *Form) (*Response, error) {
	if strings.EqualFold(f.Method, "get") {
		u, err := url.Parse(f.Action)
		if err != nil {
			return nil, err
		}
		q := u.Query()
		for k, vs := range f.Values() {
			for _, v := range vs {
				q.Add(k, v)
			}
		}
		u.RawQuery = q.Encode()
		return s.Get(ctx, u.String())
	}
	return s.do(ctx, http.MethodPost, f.Action, f.Values(), pageURL)
}

// Ping issues a tiny anonymous request through the shared transport to keep
// a hot connection in the pool for the next attendance open.
func (c *Client) Ping(ctx context.Context, baseURL string) error {
	hc := &http.Client{Transport: c.transportFor(baseURL)}
	ctxPing, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctxPing, http.MethodGet,
		strings.TrimRight(baseURL, "/")+"/login/index.php", nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", browserUA)
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	return nil
}
