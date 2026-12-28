// Package moodle implements a reliable, SSRF-safe Moodle HTTP client:
// classic logintoken and SAML/SSO login flows, cookie sessions over pooled
// keep-alive transports, multilingual page classification, and manual
// attendance form submission.
package moodle

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
)

var (
	badCredsRe = regexp.MustCompile(`(?i)invalidlogin|invalid username or password|loginerrormessage|error logging in|שם משתמש או סיסמה שגויים|התחברות שגויה`)
)

var (
	// ErrLoginFailed is a generic login failure (e.g. unexpected page shape).
	ErrLoginFailed = errors.New("moodle login failed")
	// ErrBadCredentials means the Moodle server rejected email/password.
	ErrBadCredentials = errors.New("moodle rejected the credentials")
	// ErrCaptchaRequired means the login page is protected by a CAPTCHA/anti-bot gate.
	ErrCaptchaRequired = errors.New("moodle login is protected by CAPTCHA and requires browser sign-in")
	// ErrBrowserSessionExpired means a browser-authenticated session expired and must be refreshed interactively.
	ErrBrowserSessionExpired = errors.New("browser moodle session expired and requires signing in again")
	// ErrPrivateAddress means the target host resolves to a blocked local/private IP.
	ErrPrivateAddress = errors.New("moodle target host is a private or local network address")
)

// LoginError wraps a sentinel login failure with structured diagnostics for
// server-side logging and clearer student-facing error reporting. It never
// stores passwords, tokens, or raw cookie values.
type LoginError struct {
	Cause       error
	Stage       string
	FinalURL    string
	StatusCode  int
	PageError   string
	HasCaptcha  bool
	HasOTP      bool
	FormsFound  int
	BodyExcerpt string
}

func (e *LoginError) Error() string {
	if e == nil {
		return ""
	}
	if e.PageError != "" {
		return fmt.Sprintf("%s (%s)", e.Cause.Error(), e.PageError)
	}
	return e.Cause.Error()
}

func (e *LoginError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// scrubURL strips query parameters and fragments from URLs before logging so
// sensitive tokens/AuthState values are never written to logs.
func scrubURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return raw
	}
	u.RawQuery = ""
	u.Fragment = ""
	u.User = nil
	return u.String()
}

const browserUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

var cgnatNet = mustCIDR("100.64.0.0/10")

func mustCIDR(s string) *net.IPNet {
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	return n
}

// ClientConfig configures security and networking behavior for Client.
type ClientConfig struct {
	AllowPrivate bool // allow loopback/RFC1918/link-local targets (dev/tests only)
}

// Client owns one shared keep-alive transport per Moodle origin, with SSRF IP
// filtering on every dial.
type Client struct {
	allowPrivate bool
	mu           sync.Mutex
	transports   map[string]*http.Transport
}

func NewClient() *Client {
	return NewClientWithConfig(ClientConfig{})
}

func NewClientWithConfig(cfg ClientConfig) *Client {
	return &Client{
		allowPrivate: cfg.AllowPrivate,
		transports:   make(map[string]*http.Transport),
	}
}

// ValidateURL checks that rawurl is an http(s) URL and, unless AllowPrivate is
// enabled, rejects obvious local/private literal hosts before making requests.
func (c *Client) ValidateURL(rawurl string) error {
	u, err := url.Parse(strings.TrimSpace(rawurl))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("invalid URL %q", rawurl)
	}
	if c.allowPrivate {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return ErrPrivateAddress
	}
	if ip := net.ParseIP(host); ip != nil && isBlockedIP(ip) {
		return ErrPrivateAddress
	}
	return nil
}

func isBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	if cgnatNet.Contains(ip) {
		return true
	}
	return false
}

func (c *Client) safeDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	if c.allowPrivate {
		return dialer.DialContext(ctx, network, addr)
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no IP addresses resolved for %q", host)
	}
	for _, ip := range ips {
		if isBlockedIP(ip.IP) {
			return nil, ErrPrivateAddress
		}
	}
	var lastErr error
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func originKey(rawurl string) string {
	if u, err := url.Parse(rawurl); err == nil && u.Host != "" {
		return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
	}
	return strings.ToLower(strings.TrimSpace(rawurl))
}

func (c *Client) transportFor(rawurl string) *http.Transport {
	host := originKey(rawurl)
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.transports[host]
	if !ok {
		t = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           c.safeDialContext,
			MaxIdleConns:          128,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       3 * time.Minute,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: time.Second,
		}
		c.transports[host] = t
	}
	return t
}

// PruneTransports closes idle connections and removes transports whose origin
// is not present in activeOrigins.
func (c *Client) PruneTransports(activeOrigins map[string]struct{}) {
	c.mu.Lock()
	var stale []*http.Transport
	for host, t := range c.transports {
		if _, ok := activeOrigins[host]; !ok {
			stale = append(stale, t)
			delete(c.transports, host)
		}
	}
	c.mu.Unlock()
	for _, t := range stale {
		t.CloseIdleConnections()
	}
}

type Response struct {
	StatusCode int
	FinalURL   string
	Body       string
	Latency    time.Duration
}

// Session is a Moodle browser session: a persistent cookie jar plus the shared
// keep-alive transport for its host.
type Session struct {
	BaseURL string
	Origin  string
	jar     *PersistentJar
	hc      *http.Client
	client  *Client
}

func (c *Client) NewSession(baseURL string) (*Session, error) {
	return c.NewSessionWithCookies(baseURL, nil)
}

// NewSessionWithCookies creates a Moodle session pre-seeded with persisted cookies.
func (c *Client) NewSessionWithCookies(baseURL string, cookies []StoredCookie) (*Session, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if err := c.ValidateURL(baseURL); err != nil {
		return nil, err
	}
	jar, err := NewPersistentJar()
	if err != nil {
		return nil, err
	}
	if len(cookies) > 0 {
		jar.Import(cookies)
	}
	return &Session{
		BaseURL: baseURL,
		Origin:  originKey(baseURL),
		jar:     jar,
		client:  c,
		hc: &http.Client{
			Transport: c.transportFor(baseURL),
			Jar:       jar,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 10 {
					return errors.New("stopped after 10 redirects")
				}
				if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
					return fmt.Errorf("unsupported redirect scheme %q", req.URL.Scheme)
				}
				return c.ValidateURL(req.URL.String())
			},
		},
	}, nil
}

// ExportCookies returns a snapshot of all non-expired cookies held by this session.
func (s *Session) ExportCookies() []StoredCookie {
	if s == nil || s.jar == nil {
		return nil
	}
	return s.jar.Export()
}

// CookieSummary returns safe cookie metadata (count and host:name list) for logging.
func (s *Session) CookieSummary() (int, []string) {
	if s == nil || s.jar == nil {
		return 0, nil
	}
	return s.jar.Summary()
}

func (s *Session) Get(ctx context.Context, rawurl string) (*Response, error) {
	return s.do(ctx, http.MethodGet, rawurl, nil, "")
}

func (s *Session) do(ctx context.Context, method, rawurl string, form url.Values, referer string) (*Response, error) {
	if err := s.client.ValidateURL(rawurl); err != nil {
		return nil, err
	}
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
	req.Header.Set("Accept-Language", "en-US,en;q=0.9,he;q=0.8")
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

// isAttendancePasswordName reports whether an input name belongs to a Moodle
// mod_attendance student password prompt rather than a Moodle/SSO login form.
func isAttendancePasswordName(name string) bool {
	l := strings.ToLower(strings.TrimSpace(name))
	return strings.Contains(l, "studentpassword") ||
		strings.Contains(l, "attpassword") ||
		strings.Contains(l, "sessionpassword")
}

// IsLoginPage reports whether a response rendered a Moodle or SSO IdP login
// page. Unlike a naive `type="password"` substring check, it avoids mistaking
// attendance session password inputs (`studentpassword`) for a lost session.
func IsLoginPage(r *Response) bool {
	lowerURL := strings.ToLower(r.FinalURL)
	for _, marker := range []string{
		"/login/index.php",
		"/simplesaml/",
		"/idp/",
		"/adfs/",
		"/cas/login",
		"/shibboleth",
	} {
		if strings.Contains(lowerURL, marker) {
			return true
		}
	}
	if !strings.Contains(strings.ToLower(r.Body), "password") {
		return false
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(r.Body))
	if err != nil {
		return false
	}
	isLogin := false
	doc.Find("form").EachWithBreak(func(_ int, fm *goquery.Selection) bool {
		pwInputs := fm.Find(`input[type="password"]`)
		if pwInputs.Length() == 0 {
			return true
		}
		hasNonAttendancePW := false
		pwInputs.Each(func(_ int, in *goquery.Selection) {
			name, _ := in.Attr("name")
			if !isAttendancePasswordName(name) {
				hasNonAttendancePW = true
			}
		})
		if !hasNonAttendancePW {
			return true
		}
		action, _ := fm.Attr("action")
		lowerAct := strings.ToLower(action)
		if strings.Contains(lowerAct, "login") || strings.Contains(lowerAct, "sso") ||
			strings.Contains(lowerAct, "saml") || strings.Contains(lowerAct, "idp") ||
			strings.Contains(lowerAct, "auth") {
			isLogin = true
			return false
		}
		// A form with both a username/email input and a non-attendance password input.
		hasUserInput := false
		fm.Find("input").Each(func(_ int, in *goquery.Selection) {
			typ := strings.ToLower(attrDefault(in, "type", "text"))
			name, _ := in.Attr("name")
			if name == "" {
				return
			}
			switch typ {
			case "text", "email", "tel":
				l := strings.ToLower(name)
				if l != "lang" && l != "type" && !strings.Contains(l, "studentpassword") {
					hasUserInput = true
				}
			}
		})
		if hasUserInput {
			isLogin = true
			return false
		}
		return true
	})
	return isLogin
}

// extractLoginToken parses the Moodle CSRF logintoken using goquery so
// attribute order and quoting differences never break login.
func extractLoginToken(body string) (string, bool) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return "", false
	}
	var token string
	doc.Find(`input[name="logintoken"]`).EachWithBreak(func(_ int, in *goquery.Selection) bool {
		if v, ok := in.Attr("value"); ok && strings.TrimSpace(v) != "" {
			token = strings.TrimSpace(v)
			return false
		}
		return true
	})
	return token, token != ""
}

// Login performs Moodle authentication: classic logintoken form when present,
// or an SSO/SAML form/relay chain when /login/index.php leads to an IdP.
func (s *Session) Login(ctx context.Context, email, password string) (time.Duration, error) {
	start := time.Now()
	loginURL := s.BaseURL + "/login/index.php"
	page, err := s.Get(ctx, loginURL)
	if err != nil {
		slog.Warn("moodle login page fetch failed",
			"base_url", s.BaseURL, "login_url", loginURL, "err", err)
		return 0, fmt.Errorf("fetch login page: %w", err)
	}
	// Some university Moodles redirect the root URL to a year subpath (e.g.
	// https://moodle.huji.ac.il/ -> /2026-27/) while returning 404/500 on
	// root /login/index.php. Follow the root once if /login/index.php errored.
	if page.StatusCode >= 400 {
		slog.Warn("moodle /login/index.php returned error status; probing base url",
			"base_url", s.BaseURL, "status", page.StatusCode, "final_url", scrubURL(page.FinalURL))
		if rootPage, rerr := s.Get(ctx, s.BaseURL+"/"); rerr == nil && rootPage.StatusCode < 400 {
			if IsLoginPage(rootPage) {
				page = rootPage
			} else if resolved := deriveMoodleLoginURL(rootPage.FinalURL); resolved != "" && resolved != loginURL {
				if p2, err2 := s.Get(ctx, resolved); err2 == nil && p2.StatusCode < 400 {
					page = p2
					loginURL = resolved
				}
			}
		}
	}
	if page.StatusCode >= 400 {
		le := buildLoginError(ErrLoginFailed, "fetch_login", page)
		logLoginError(s.BaseURL, le)
		return 0, le
	}
	if !IsLoginPage(page) {
		// Might already have redirected into an authenticated session.
		if alive, err := s.IsAlive(ctx); err == nil && alive {
			return time.Since(start), nil
		}
	}
	if tok, ok := extractLoginToken(page.Body); ok && strings.Contains(strings.ToLower(page.Body), `type="password"`) {
		if err := s.loginStandard(ctx, tok, page.FinalURL, email, password); err != nil {
			return 0, err
		}
		return time.Since(start), nil
	}
	if err := s.loginSSO(ctx, page, email, password); err != nil {
		return 0, err
	}
	return time.Since(start), nil
}

// TryReloginFromCookies attempts to establish or refresh a Moodle session using
// ONLY the cookies already in the jar (MoodleSession, IdP session, or SAML
// auto-relay) without posting credentials.
func (s *Session) TryReloginFromCookies(ctx context.Context) (time.Duration, error) {
	start := time.Now()
	if alive, err := s.IsAlive(ctx); err == nil && alive {
		return time.Since(start), nil
	}
	page, err := s.Get(ctx, s.BaseURL+"/login/index.php")
	if err != nil {
		return 0, fmt.Errorf("fetch login page for cookie refresh: %w", err)
	}
	if page.StatusCode >= 400 {
		if rootPage, rerr := s.Get(ctx, s.BaseURL+"/"); rerr == nil && rootPage.StatusCode < 400 {
			page = rootPage
		}
	}
	resp := page
	for hop := 0; hop < 8; hop++ {
		action, values, ok := findRelayForm(resp.FinalURL, resp.Body)
		if !ok {
			break
		}
		resp, err = s.do(ctx, http.MethodPost, action, values, resp.FinalURL)
		if err != nil {
			return 0, err
		}
	}
	if alive, err := s.IsAlive(ctx); err == nil && alive {
		return time.Since(start), nil
	}
	le := buildLoginError(ErrBrowserSessionExpired, "cookie_refresh", resp)
	logLoginError(s.BaseURL, le)
	return 0, le
}

func deriveMoodleLoginURL(finalURL string) string {
	u, err := url.Parse(strings.TrimSpace(finalURL))
	if err != nil || u.Host == "" {
		return ""
	}
	p := strings.TrimRight(u.Path, "/")
	for _, suffix := range []string{"/login/index.php", "/my", "/index.php"} {
		if strings.HasSuffix(strings.ToLower(p), suffix) {
			p = p[:len(p)-len(suffix)]
			break
		}
	}
	u.Path = p + "/login/index.php"
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

func assertLoginOK(r *Response) error {
	if !IsLoginPage(r) {
		return nil
	}
	if badCredsRe.MatchString(r.Body) {
		return buildLoginError(ErrBadCredentials, "standard_post", r)
	}
	return buildLoginError(ErrLoginFailed, "standard_post", r)
}

// IsAlive verifies the session is still authenticated by loading /my/.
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
