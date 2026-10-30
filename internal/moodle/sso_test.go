package moodle

// Tests for SSO login chains against a HUJI-like rig: a Moodle SP that
// redirects to a SimpleSAMLphp-style IdP whose login page offers three
// forms (send-code, email+password, ID+OTP), a SAML POST relay back into
// the SP, and IdP session reuse for subsequent logins.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type ssoRig struct {
	moodle *httptest.Server
	idp    *httptest.Server

	mu       sync.Mutex
	sessions map[string]bool // moodle session cookie -> valid
	idpAuth  map[string]bool // idp session cookie -> authenticated
	nextID   int
}

func newSSORig(t *testing.T) *ssoRig {
	t.Helper()
	r := &ssoRig{
		sessions: map[string]bool{},
		idpAuth:  map[string]bool{},
	}

	// IdP: SimpleSAMLphp-style login + relay.
	r.idp = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/simplesaml/loginuserpass.php":
			if req.Method == http.MethodPost {
				_ = req.ParseForm()
				if req.FormValue("username") == "hillel@example.com" && req.FormValue("password") == "Secret1!" &&
					req.FormValue("type") == "moodle 2026-2027" && req.FormValue("lang") == "en" {
					r.mu.Lock()
					r.nextID++
					sid := fmt.Sprintf("idp-%d", r.nextID)
					r.idpAuth[sid] = true
					r.mu.Unlock()
					http.SetCookie(w, &http.Cookie{Name: "IDPSESS", Value: sid, Path: "/"})
					writeRelayForm(w, r.moodle.URL+"/auth/saml2/sp/saml2-acs.php", r.moodle.URL+"/my/")
					return
				}
				// Wrong credentials: re-render the login page (error omitted).
				writeIdpLoginPage(w, req.URL.String())
				return
			}
			// GET: an authenticated IdP session goes straight to the relay.
			if c, err := req.Cookie("IDPSESS"); err == nil {
				r.mu.Lock()
				auth := r.idpAuth[c.Value]
				r.mu.Unlock()
				if auth {
					writeRelayForm(w, r.moodle.URL+"/auth/saml2/sp/saml2-acs.php", r.moodle.URL+"/my/")
					return
				}
			}
			writeIdpLoginPage(w, req.URL.String())

		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(r.idp.Close)

	// Moodle SP.
	r.moodle = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/login/index.php":
			if r.sessionOK(req) {
				http.Redirect(w, req, r.moodle.URL+"/my/", http.StatusSeeOther)
				return
			}
			http.Redirect(w, req,
				r.idp.URL+"/simplesaml/loginuserpass.php?AuthState=abc123",
				http.StatusSeeOther)

		case "/my/":
			if !r.sessionOK(req) {
				http.Redirect(w, req, r.moodle.URL+"/login/index.php?wantsurl=/my/", http.StatusSeeOther)
				return
			}
			fmt.Fprint(w, `<html><body><h1>Dashboard</h1><a href="/login/logout.php">Log out</a></body></html>`)

		case "/auth/saml2/sp/saml2-acs.php":
			_ = req.ParseForm()
			if req.FormValue("SAMLResponse") == "" {
				http.Error(w, "bad saml", http.StatusForbidden)
				return
			}
			r.mu.Lock()
			r.nextID++
			sid := fmt.Sprintf("moodlesess-%d", r.nextID)
			r.sessions[sid] = true
			r.mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "MoodleSession", Value: sid, Path: "/"})
			http.Redirect(w, req, r.moodle.URL+"/my/", http.StatusSeeOther)

		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(r.moodle.Close)

	return r
}

func (r *ssoRig) sessionOK(req *http.Request) bool {
	c, err := req.Cookie("MoodleSession")
	if err != nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sessions[c.Value]
}

// writeIdpLoginPage mirrors the real HUJI IdP: three forms.
func writeIdpLoginPage(w http.ResponseWriter, action string) {
	fmt.Fprintf(w, `<html><body>
<form name="f1" id="f1" method="post" action="%s">
<input type="text" name="tz9" pattern="[0-9]{9}"/>
<input type="email" name="email"/>
<input type="hidden" name="type" value="moodle 2026-2027"/>
<input type="hidden" name="lang" value="en"/>
<button type="submit">Send code</button></form>
<form name="f3" id="f3" method="post" action="%s">
<input type="email" name="username"/>
<input type="password" name="password"/>
<input type="hidden" name="type" value="moodle 2026-2027"/>
<input type="hidden" name="lang" value="en"/>
<button type="submit">Enter</button></form>
<form name="f5" id="f5" method="post" action="%s">
<input type="text" name="username" pattern="[0-9]{9}"/>
<input type="password" name="o_password" pattern=".{10}" title="OTP code"/>
<input type="hidden" name="type" value="moodle 2026-2027"/>
<input type="hidden" name="lang" value="en"/>
<button type="submit">Enter</button></form>
</body></html>`, action, action, action)
}

func writeRelayForm(w http.ResponseWriter, acs, relayState string) {
	fmt.Fprintf(w, `<html><body onload="document.forms[0].submit()">
<form method="post" action="%s">
<input type="hidden" name="SAMLResponse" value="PHNhbWxSZXNwb25zZQ=="/>
<input type="hidden" name="RelayState" value="%s"/>
<input type="submit" value="Continue"/></form>
</body></html>`, acs, relayState)
}

func TestLoginSSOFullChain(t *testing.T) {
	r := newSSORig(t)
	c := NewClient()
	sess, err := c.NewSession(r.moodle.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := sess.Login(ctx, "hillel@example.com", "Secret1!"); err != nil {
		t.Fatalf("SSO login: %v", err)
	}
	alive, err := sess.IsAlive(ctx)
	if err != nil || !alive {
		t.Fatalf("session must be alive after SSO, alive=%v err=%v", alive, err)
	}
	// Opening a page through the same session works (the mark path).
	resp, err := sess.Get(ctx, r.moodle.URL+"/my/")
	if err != nil || !strings.Contains(resp.Body, "Dashboard") {
		t.Fatalf("authenticated page open failed: %v", err)
	}
}

func TestLoginSSOWrongPassword(t *testing.T) {
	r := newSSORig(t)
	c := NewClient()
	sess, _ := c.NewSession(r.moodle.URL)
	_, err := sess.Login(context.Background(), "hillel@example.com", "wrong")
	if err != ErrBadCredentials {
		t.Fatalf("want ErrBadCredentials, got %v", err)
	}
}

func TestLoginSSOReusesIdPSession(t *testing.T) {
	r := newSSORig(t)
	c := NewClient()
	ctx := context.Background()
	sess, _ := c.NewSession(r.moodle.URL)
	if _, err := sess.Login(ctx, "hillel@example.com", "Secret1!"); err != nil {
		t.Fatalf("first login: %v", err)
	}

	// The Moodle session expires server-side, but the IdP session cookie is
	// still in the jar: the next login must ride the SSO session instead of
	// posting credentials again.
	r.mu.Lock()
	r.sessions = map[string]bool{}
	r.mu.Unlock()

	sess2, _ := c.NewSession(r.moodle.URL)
	if _, err := sess2.Login(ctx, "hillel@example.com", "Secret1!"); err != nil {
		t.Fatalf("re-login via idp session: %v", err)
	}
	alive, _ := sess2.IsAlive(ctx)
	if !alive {
		t.Fatal("session must be alive")
	}
}

func TestLoginSSOOTPOnlyFailsCleanly(t *testing.T) {
	// An IdP that only offers OTP entry must produce ErrNeedsOTP.
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `<html><body>
<form method="post" action="">
<input type="text" name="username" pattern="[0-9]{9}"/>
<input type="password" name="o_password" title="OTP code"/>
<input type="hidden" name="type" value="moodle"/>
<button type="submit">Enter</button></form></body></html>`)
	}))
	defer idp.Close()
	moodle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, idp.URL+"/login", http.StatusSeeOther)
	}))
	defer moodle.Close()

	c := NewClient()
	sess, _ := c.NewSession(moodle.URL)
	if _, err := sess.Login(context.Background(), "hillel@example.com", "Secret1!"); err != ErrNeedsOTP {
		t.Fatalf("want ErrNeedsOTP, got %v", err)
	}
}
