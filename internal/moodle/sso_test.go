package moodle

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
	sessions map[string]bool
	idpAuth  map[string]bool
	nextID   int
}

func newSSORig(t *testing.T) *ssoRig {
	t.Helper()
	r := &ssoRig{
		sessions: map[string]bool{},
		idpAuth:  map[string]bool{},
	}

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
				writeIdpLoginPage(w, req.URL.String())
				return
			}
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

func newTestClient() *Client {
	return NewClientWithConfig(ClientConfig{AllowPrivate: true})
}

func TestLoginSSOFullChain(t *testing.T) {
	r := newSSORig(t)
	c := newTestClient()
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
	resp, err := sess.Get(ctx, r.moodle.URL+"/my/")
	if err != nil || !strings.Contains(resp.Body, "Dashboard") {
		t.Fatalf("authenticated page open failed: %v", err)
	}
}

func TestLoginSSOWrongPassword(t *testing.T) {
	r := newSSORig(t)
	c := newTestClient()
	sess, _ := c.NewSession(r.moodle.URL)
	_, err := sess.Login(context.Background(), "hillel@example.com", "wrong")
	if err != ErrBadCredentials {
		t.Fatalf("want ErrBadCredentials, got %v", err)
	}
}

func TestLoginSSOReusesIdPSession(t *testing.T) {
	r := newSSORig(t)
	c := newTestClient()
	ctx := context.Background()
	sess, _ := c.NewSession(r.moodle.URL)
	if _, err := sess.Login(ctx, "hillel@example.com", "Secret1!"); err != nil {
		t.Fatalf("first login: %v", err)
	}

	r.mu.Lock()
	r.sessions = map[string]bool{}
	r.mu.Unlock()

	// Re-login with the same jar should ride the IdP session straight through the relay.
	if _, err := sess.Login(ctx, "hillel@example.com", "Secret1!"); err != nil {
		t.Fatalf("re-login via idp session: %v", err)
	}
	alive, _ := sess.IsAlive(ctx)
	if !alive {
		t.Fatal("session must be alive")
	}
}

func TestLoginSSOOTPOnlyFailsCleanly(t *testing.T) {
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

	c := newTestClient()
	sess, _ := c.NewSession(moodle.URL)
	if _, err := sess.Login(context.Background(), "hillel@example.com", "Secret1!"); err != ErrNeedsOTP {
		t.Fatalf("want ErrNeedsOTP, got %v", err)
	}
}

func TestLoginSSOTwoStepMFADetectedAfterPasswordPost(t *testing.T) {
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost {
			fmt.Fprint(w, `<html><body>
<form method="post" action="/verify">
<input type="text" name="totp_code" autocomplete="one-time-code" placeholder="6-digit OTP"/>
<button type="submit">Verify</button></form></body></html>`)
			return
		}
		fmt.Fprint(w, `<html><body>
<form method="post" action="/login">
<input type="email" name="username"/>
<input type="password" name="password"/>
<button type="submit">Sign in</button></form></body></html>`)
	}))
	defer idp.Close()
	moodle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, idp.URL+"/login", http.StatusSeeOther)
	}))
	defer moodle.Close()

	c := newTestClient()
	sess, _ := c.NewSession(moodle.URL)
	if _, err := sess.Login(context.Background(), "user@example.com", "Secret1!"); err != ErrNeedsOTP {
		t.Fatalf("want ErrNeedsOTP on 2-step MFA, got %v", err)
	}
}
