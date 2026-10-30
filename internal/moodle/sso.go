package moodle

// SSO login support: drives redirect/form-based single sign-on chains
// (SAML/SimpleSAMLphp, Shibboleth-style) that real university Moodles use.
// The flow: the Moodle login URL redirects to an IdP login page; we post the
// stored email+password to the IdP's credentials form (choosing the real
// password form, not OTP-only variants), then follow hidden-field relay
// forms (SAML POST binding) back into the Moodle SP, which establishes the
// MoodleSession cookie in our jar.

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

var (
	// ErrNeedsOTP means the login page only offers OTP/MFA entry.
	ErrNeedsOTP = errors.New("moodle login requires an OTP code (MFA); cannot proceed with password only")
)

type ssoCredsForm struct {
	Action      string
	Hidden      map[string]string
	UserField   string
	PassField   string
	SubmitName  string
	SubmitValue string
}

// findSSOCredsForm locates the email+password form on an IdP login page,
// ignoring OTP-only and "send code" variants.
func findSSOCredsForm(pageURL, body string) *ssoCredsForm {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return nil
	}
	var best *ssoCredsForm
	bestScore := 0
	doc.Find("form").Each(func(_ int, fm *goquery.Selection) {
		passField := ""
		pwCount := 0
		otpHint := false
		fm.Find(`input[type="password"]`).Each(func(_ int, in *goquery.Selection) {
			name, _ := in.Attr("name")
			title, _ := in.Attr("title")
			pwCount++
			if strings.EqualFold(name, "password") {
				passField = name
			}
			if strings.Contains(strings.ToLower(title), "otp") {
				otpHint = true
			}
			if l := strings.ToLower(name); strings.Contains(l, "otp") {
				otpHint = true
			}
		})
		if pwCount == 0 {
			return
		}
		if passField == "" {
			// No field named "password". An OTP-titled field means this is
			// an OTP/MFA entry form, not a credentials form.
			if otpHint {
				return
			}
			fm.Find(`input[type="password"]`).Each(func(_ int, in *goquery.Selection) {
				if passField != "" {
					return
				}
				name, _ := in.Attr("name")
				if name != "" {
					passField = name
				}
			})
		}
		if passField == "" {
			return
		}
		userField := ""
		fm.Find("input").Each(func(_ int, in *goquery.Selection) {
			if userField != "" {
				return
			}
			typ := strings.ToLower(attrDefault(in, "type", "text"))
			name, _ := in.Attr("name")
			if name == "" {
				return
			}
			switch typ {
			case "text", "email", "tel":
				if l := strings.ToLower(name); l != "lang" && l != "type" {
					userField = name
				}
			}
		})
		if userField == "" || passField == "" {
			return
		}
		action, _ := fm.Attr("action")
		f := &ssoCredsForm{
			Action:    absoluteURL(pageURL, action),
			Hidden:    map[string]string{},
			UserField: userField,
			PassField: passField,
		}
		fm.Find(`input[type="hidden"]`).Each(func(_ int, in *goquery.Selection) {
			name, _ := in.Attr("name")
			if name == "" {
				return
			}
			val, _ := in.Attr("value")
			f.Hidden[name] = val
		})
		fm.Find(`button, input[type=submit]`).Each(func(_ int, b *goquery.Selection) {
			if f.SubmitName != "" {
				return
			}
			if n, ok := b.Attr("name"); ok && n != "" {
				f.SubmitName = n
				f.SubmitValue, _ = b.Attr("value")
			}
		})
		if score := 2 + len(f.Hidden); score > bestScore {
			best = f
			bestScore = score
		}
	})
	return best
}

// findOTPSign reports whether the page's only password-style forms are
// OTP/MFA entry forms (no password+username combination exists).
func findOTPSign(pageURL, body string) bool {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return false
	}
	otpSeen := false
	credsSeen := false
	doc.Find("form").Each(func(_ int, fm *goquery.Selection) {
		passOK := false
		otpish := false
		userField := false
		fm.Find(`input[type="password"]`).Each(func(_ int, in *goquery.Selection) {
			name, _ := in.Attr("name")
			title, _ := in.Attr("title")
			if strings.EqualFold(name, "password") {
				passOK = true
			}
			if strings.Contains(strings.ToLower(title), "otp") || strings.Contains(strings.ToLower(name), "otp") {
				otpish = true
			}
		})
		fm.Find("input").Each(func(_ int, in *goquery.Selection) {
			typ := strings.ToLower(attrDefault(in, "type", "text"))
			name, _ := in.Attr("name")
			if (typ == "text" || typ == "email" || typ == "tel") && name != "" && !strings.EqualFold(name, "lang") && !strings.EqualFold(name, "type") {
				userField = true
			}
		})
		if passOK {
			credsSeen = true
		} else if otpish && userField {
			otpSeen = true
		}
	})
	return otpSeen && !credsSeen
}

// findRelayForm returns the POST target and hidden values of a hidden-only
// relay form (SAML POST binding auto-submit form).
func findRelayForm(pageURL, body string) (action string, values url.Values, ok bool) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return "", nil, false
	}
	found := false
	doc.Find("form").EachWithBreak(func(_ int, fm *goquery.Selection) bool {
		inputs := fm.Find("input")
		if inputs.Length() == 0 {
			return true
		}
		hiddenCount := 0
		valid := true
		inputs.Each(func(_ int, in *goquery.Selection) {
			switch strings.ToLower(attrDefault(in, "type", "text")) {
			case "hidden":
				hiddenCount++
			case "submit":
			default:
				valid = false
			}
		})
		if !valid || hiddenCount == 0 {
			return true
		}
		vals := url.Values{}
		inputs.Each(func(_ int, in *goquery.Selection) {
			if strings.ToLower(attrDefault(in, "type", "text")) != "hidden" {
				return
			}
			name, _ := in.Attr("name")
			if name == "" {
				return
			}
			v, _ := in.Attr("value")
			vals.Add(name, v)
		})
		a, _ := fm.Attr("action")
		action = absoluteURL(pageURL, a)
		values = vals
		found = true
		return false
	})
	return action, values, found
}

// loginSSO posts credentials to the IdP form found on page and follows relay
// hops back into Moodle. Returns the final response of the chain.
func (s *Session) loginSSO(ctx context.Context, page *Response, email, password string) error {
	f := findSSOCredsForm(page.FinalURL, page.Body)
	if f == nil {
		if findOTPSign(page.FinalURL, page.Body) {
			return ErrNeedsOTP
		}
		// Maybe an IdP session carried us straight through.
		if alive, err := s.IsAlive(ctx); err == nil && alive {
			return nil
		}
		return errors.New("no usable credentials form on the login page")
	}
	form := url.Values{}
	for k, v := range f.Hidden {
		form.Set(k, v)
	}
	form.Set(f.UserField, email)
	form.Set(f.PassField, password)
	if f.SubmitName != "" {
		form.Set(f.SubmitName, f.SubmitValue)
	}
	resp, err := s.do(ctx, http.MethodPost, f.Action, form, page.FinalURL)
	if err != nil {
		return err
	}
	// Wrong credentials: the IdP re-renders the login form.
	if findSSOCredsForm(resp.FinalURL, resp.Body) != nil {
		return ErrBadCredentials
	}
	// Follow hidden-field relays (SAML POST binding) back into Moodle.
	for hop := 0; hop < 8; hop++ {
		action, values, ok := findRelayForm(resp.FinalURL, resp.Body)
		if !ok {
			break
		}
		resp, err = s.do(ctx, http.MethodPost, action, values, resp.FinalURL)
		if err != nil {
			return err
		}
	}
	alive, err := s.IsAlive(ctx)
	if err != nil {
		return err
	}
	if !alive {
		return ErrLoginFailed
	}
	return nil
}

// loginStandard performs the classic Moodle login (logintoken + credentials
// posted to /login/index.php).
func (s *Session) loginStandard(ctx context.Context, page *Response, loginURL, email, password string) error {
	form := url.Values{}
	if m := loginTokenRe.FindStringSubmatch(page.Body); m != nil {
		form.Set("logintoken", m[1])
	}
	form.Set("username", email)
	form.Set("password", password)
	resp, err := s.do(ctx, http.MethodPost, loginURL, form, loginURL)
	if err != nil {
		return err
	}
	return assertLoginOK(resp)
}
