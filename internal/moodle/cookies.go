package moodle

import (
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// StoredCookie represents one serializable cookie scoped to an origin so a
// session's entire cookie jar (Moodle + SSO IdP + trusted-device cookies) can
// be encrypted at rest and restored across restarts.
type StoredCookie struct {
	Origin   string    `json:"origin"`
	Name     string    `json:"name"`
	Value    string    `json:"value"`
	Domain   string    `json:"domain,omitempty"`
	Path     string    `json:"path,omitempty"`
	Expires  time.Time `json:"expires,omitempty"`
	Secure   bool      `json:"secure,omitempty"`
	HttpOnly bool      `json:"http_only,omitempty"`
}

type cookieKey struct {
	origin string
	domain string
	path   string
	name   string
}

// PersistentJar wraps net/http/cookiejar.Jar while tracking every non-expired
// cookie set across all origins so the jar can be exported and rehydrated.
type PersistentJar struct {
	inner   *cookiejar.Jar
	mu      sync.Mutex
	tracked map[cookieKey]StoredCookie
}

// NewPersistentJar creates a new empty PersistentJar.
func NewPersistentJar() (*PersistentJar, error) {
	inner, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	return &PersistentJar{
		inner:   inner,
		tracked: make(map[cookieKey]StoredCookie),
	}, nil
}

// SetCookies implements http.CookieJar.
func (j *PersistentJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	if u == nil || len(cookies) == 0 {
		return
	}
	j.inner.SetCookies(u, cookies)

	origin := originKey(u.String())
	now := time.Now().UTC()

	j.mu.Lock()
	defer j.mu.Unlock()
	for _, c := range cookies {
		if c == nil || strings.TrimSpace(c.Name) == "" {
			continue
		}
		dom := strings.ToLower(strings.TrimSpace(c.Domain))
		if dom == "" {
			dom = strings.ToLower(u.Hostname())
		}
		path := strings.TrimSpace(c.Path)
		if path == "" {
			path = "/"
		}
		k := cookieKey{
			origin: origin,
			domain: dom,
			path:   path,
			name:   c.Name,
		}
		expired := c.MaxAge < 0 || (!c.Expires.IsZero() && !c.Expires.After(now))
		if expired {
			delete(j.tracked, k)
			continue
		}
		exp := c.Expires.UTC()
		if exp.IsZero() && c.MaxAge > 0 {
			exp = now.Add(time.Duration(c.MaxAge) * time.Second)
		}
		j.tracked[k] = StoredCookie{
			Origin:   origin,
			Name:     c.Name,
			Value:    c.Value,
			Domain:   strings.TrimSpace(c.Domain),
			Path:     path,
			Expires:  exp,
			Secure:   c.Secure,
			HttpOnly: c.HttpOnly,
		}
	}
}

// Cookies implements http.CookieJar.
func (j *PersistentJar) Cookies(u *url.URL) []*http.Cookie {
	if u == nil {
		return nil
	}
	return j.inner.Cookies(u)
}

// Import loads serialized cookies into the jar, skipping invalid or expired ones.
func (j *PersistentJar) Import(cookies []StoredCookie) int {
	now := time.Now().UTC()
	imported := 0
	for _, sc := range cookies {
		name := strings.TrimSpace(sc.Name)
		if name == "" {
			continue
		}
		if !sc.Expires.IsZero() && !sc.Expires.After(now) {
			continue
		}
		rawOrigin := strings.TrimSpace(sc.Origin)
		if rawOrigin == "" && sc.Domain != "" {
			rawOrigin = "https://" + strings.TrimLeft(sc.Domain, ".")
		}
		u, err := url.Parse(rawOrigin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			continue
		}
		path := strings.TrimSpace(sc.Path)
		if path == "" {
			path = "/"
		}
		hc := &http.Cookie{
			Name:     name,
			Value:    sc.Value,
			Domain:   strings.TrimSpace(sc.Domain),
			Path:     path,
			Expires:  sc.Expires,
			Secure:   sc.Secure,
			HttpOnly: sc.HttpOnly,
		}
		j.SetCookies(u, []*http.Cookie{hc})
		imported++
	}
	return imported
}

// Export returns a deterministic snapshot of all non-expired cookies currently
// held by the jar across all origins.
func (j *PersistentJar) Export() []StoredCookie {
	now := time.Now().UTC()
	j.mu.Lock()
	defer j.mu.Unlock()

	out := make([]StoredCookie, 0, len(j.tracked))
	for k, sc := range j.tracked {
		if !sc.Expires.IsZero() && !sc.Expires.After(now) {
			delete(j.tracked, k)
			continue
		}
		out = append(out, sc)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Origin != out[j].Origin {
			return out[i].Origin < out[j].Origin
		}
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Summary returns safe, non-secret metadata (cookie count and "host:name" list)
// suitable for structured server logs. Cookie values are never included.
func (j *PersistentJar) Summary() (int, []string) {
	cookies := j.Export()
	names := make([]string, 0, len(cookies))
	for _, c := range cookies {
		host := c.Origin
		if u, err := url.Parse(c.Origin); err == nil && u.Hostname() != "" {
			host = u.Hostname()
		}
		names = append(names, host+":"+c.Name)
	}
	return len(cookies), names
}

// MarshalCookies encodes cookies to JSON for encryption at rest.
func MarshalCookies(cookies []StoredCookie) ([]byte, error) {
	return json.Marshal(cookies)
}

// UnmarshalCookies decodes cookies from JSON.
func UnmarshalCookies(data []byte) ([]StoredCookie, error) {
	if len(data) == 0 {
		return nil, nil
	}
	var out []StoredCookie
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}
