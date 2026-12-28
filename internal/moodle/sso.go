package moodle

// SSO login support: drives redirect/form-based single sign-on chains
// (SAML/SimpleSAMLphp, Shibboleth-style) that university Moodles use.
// Detects both OTP-only IdP pages and 2-step MFA/OTP challenges after password
// submission, returning ErrNeedsOTP cleanly.

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

var (
	// ErrNeedsOTP means the IdP requires an OTP/MFA code and cannot proceed with email+password alone.
	ErrNeedsOTP = errors.New("moodle login requires an OTP/MFA verification code")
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
			if looksLikeOTPAttr(name) || looksLikeOTPAttr(title) {
				otpHint = true
			}
		})
		if pwCount == 0 {
			return
		}
		if passField == "" {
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

func looksLikeOTPAttr(s string) bool {
	l := strings.ToLower(strings.TrimSpace(s))
	if l == "" {
		return false
	}
	for _, kw := range []string{"otp", "totp", "mfa", "2fa", "one-time-code", "o_password", "verification_code", "authcode", "smscode", "sms_code", "passcode"} {
		if strings.Contains(l, kw) {
			return true
		}
	}
	return false
}

// findOTPSign reports whether the page presents an OTP/MFA challenge without a
// usable username+password credentials form (covers both OTP-only IdP pages
// and 2-step MFA prompts rendered after password submission).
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
		fm.Find("input").Each(func(_ int, in *goquery.Selection) {
			typ := strings.ToLower(attrDefault(in, "type", "text"))
			if typ == "hidden" || typ == "submit" || typ == "button" {
				return
			}
			name, _ := in.Attr("name")
			id, _ := in.Attr("id")
			title, _ := in.Attr("title")
			placeholder, _ := in.Attr("placeholder")
			autocomplete, _ := in.Attr("autocomplete")

			if typ == "password" && strings.EqualFold(name, "password") {
				passOK = true
			}
			if looksLikeOTPAttr(name) || looksLikeOTPAttr(id) || looksLikeOTPAttr(title) ||
				looksLikeOTPAttr(placeholder) || looksLikeOTPAttr(autocomplete) {
				otpish = true
			}
		})
		if passOK {
			credsSeen = true
		} else if otpish {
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
// hops back into Moodle.
func (s *Session) loginSSO(ctx context.Context, page *Response, email, password string) error {
	f := findSSOCredsForm(page.FinalURL, page.Body)
	if f == nil {
		if findOTPSign(page.FinalURL, page.Body) {
			return ErrNeedsOTP
		}
		// Follow any immediate relay (e.g. reused IdP session).
		resp := page
		for hop := 0; hop < 8; hop++ {
			action, values, ok := findRelayForm(resp.FinalURL, resp.Body)
			if !ok {
				break
			}
			var err error
			resp, err = s.do(ctx, http.MethodPost, action, values, resp.FinalURL)
			if err != nil {
				return err
			}
			if findOTPSign(resp.FinalURL, resp.Body) {
				return ErrNeedsOTP
			}
		}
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
	// 2-step MFA/OTP prompt right after password submission.
	if findOTPSign(resp.FinalURL, resp.Body) {
		return ErrNeedsOTP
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
		if findOTPSign(resp.FinalURL, resp.Body) {
			return ErrNeedsOTP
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
func (s *Session) loginStandard(ctx context.Context, loginToken, loginURL, email, password string) error {
	form := url.Values{}
	if loginToken != "" {
		form.Set("logintoken", loginToken)
	}
	form.Set("username", email)
	form.Set("password", password)
	resp, err := s.do(ctx, http.MethodPost, loginURL, form, loginURL)
	if err != nil {
		return err
	}
	if findOTPSign(resp.FinalURL, resp.Body) {
		return ErrNeedsOTP
	}
	return assertLoginOK(resp)
}
