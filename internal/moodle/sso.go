package moodle

// SSO login support: drives redirect/form-based single sign-on chains
// (SAML/SimpleSAMLphp, Shibboleth-style) that university Moodles use.
// Detects CAPTCHA gates, OTP-only IdP pages, and 2-step MFA/OTP challenges
// (including tabbed IdPs like HUJI that keep the password form in an inactive
// tab), returning structured LoginError diagnostics and logging failures cleanly.

import (
	"context"
	"errors"
	"log/slog"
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
	HasCaptcha  bool
}

// hasCaptchaGate reports whether the page embeds a CAPTCHA / anti-bot widget
// (Google reCAPTCHA, hCaptcha, Cloudflare Turnstile, or HUJI's captcha-gated buttons).
func hasCaptchaGate(body string) bool {
	lower := strings.ToLower(body)
	for _, marker := range []string{
		"g-recaptcha",
		"recaptcha/api.js",
		"hujicc-captcha-btn",
		"h-captcha",
		"hcaptcha.com/1/api.js",
		"cf-turnstile",
		"challenges.cloudflare.com/turnstile",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func formHasCaptcha(fm *goquery.Selection, pageBody string) bool {
	if fm.Find(`.g-recaptcha, .h-captcha, .cf-turnstile, .hujicc-captcha-btn, [data-sitekey]`).Length() > 0 {
		return true
	}
	// Some pages bind invisible reCAPTCHA via script to a form without data-sitekey on the form itself.
	if hasCaptchaGate(pageBody) {
		if fm.Find(`button[type="submit"], input[type="submit"]`).FilterFunction(func(_ int, s *goquery.Selection) bool {
			cls, _ := s.Attr("class")
			_, hasKey := s.Attr("data-sitekey")
			return hasKey || strings.Contains(strings.ToLower(cls), "captcha")
		}).Length() > 0 {
			return true
		}
	}
	return false
}

// extractPageError extracts the first meaningful alert/error message rendered
// by Moodle or an SSO IdP (capped to 240 chars) for traceable logs and UI hints.
func extractPageError(body string) string {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return ""
	}
	selectors := []string{
		"#loginerrormessage",
		".loginerrors .alert",
		".loginerrors",
		".hujicc-error",
		".alert-danger",
		".alert-error",
		".errorbox",
		"[role='alert']",
		".errormessage",
		".error-message",
	}
	for _, sel := range selectors {
		var found string
		doc.Find(sel).EachWithBreak(func(_ int, s *goquery.Selection) bool {
			// Skip hidden/empty template alerts.
			if cls, _ := s.Attr("class"); strings.Contains(strings.ToLower(cls), "d-none") {
				return true
			}
			if style, _ := s.Attr("style"); strings.Contains(strings.ToLower(strings.ReplaceAll(style, " ", "")), "display:none") {
				return true
			}
			txt := strings.Join(strings.Fields(s.Text()), " ")
			if txt == "" {
				return true
			}
			found = txt
			return false
		})
		if found != "" {
			if len(found) > 240 {
				return found[:240]
			}
			return found
		}
	}
	return ""
}

func countForms(body string) int {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return 0
	}
	return doc.Find("form").Length()
}

func buildLoginError(cause error, stage string, r *Response) *LoginError {
	le := &LoginError{
		Cause: cause,
		Stage: stage,
	}
	if r != nil {
		le.FinalURL = scrubURL(r.FinalURL)
		le.StatusCode = r.StatusCode
		le.PageError = extractPageError(r.Body)
		le.HasCaptcha = hasCaptchaGate(r.Body)
		le.HasOTP = findActiveOTPSign(r.FinalURL, r.Body)
		le.FormsFound = countForms(r.Body)
		le.BodyExcerpt = strings.TrimSpace(VisibleText(r.Body, 220))
	}
	return le
}

func logLoginError(baseURL string, le *LoginError) {
	if le == nil {
		return
	}
	slog.Warn("moodle login failed",
		"base_url", baseURL,
		"stage", le.Stage,
		"cause", le.Cause.Error(),
		"final_url", le.FinalURL,
		"http_status", le.StatusCode,
		"page_error", le.PageError,
		"has_captcha", le.HasCaptcha,
		"has_otp", le.HasOTP,
		"forms_found", le.FormsFound,
		"body_excerpt", le.BodyExcerpt,
	)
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
			Action:     absoluteURL(pageURL, action),
			Hidden:     map[string]string{},
			UserField:  userField,
			PassField:  passField,
			HasCaptcha: formHasCaptcha(fm, body),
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
	for _, kw := range []string{
		"otp", "totp", "mfa", "2fa", "one-time-code", "o_password",
		"verification_code", "authcode", "smscode", "sms_code", "sms-code",
		"sms_verify", "sms-verify", "passcode",
	} {
		if strings.Contains(l, kw) {
			return true
		}
	}
	return false
}

// findActiveOTPSign detects BOTH:
//  1. Active 2FA/SMS verification panes rendered inside tabbed IdPs (like HUJI's
//     hujicc module, which forces #hujicc-sms active via data-hujicc-force-tab
//     and renders #hujicc-form-sms-verify / #hujicc-sms-code while keeping
//     #hujicc-form-password in an inactive tab).
//  2. Standalone OTP/MFA challenge pages without a usable password form.
func findActiveOTPSign(pageURL, body string) bool {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return false
	}

	// 1. Check explicit forced/active 2FA/SMS-verify forms (even if a password
	//    form still exists in an inactive tab).
	if tabs := doc.Find("#hujicc-tabs"); tabs.Length() > 0 {
		if forced, ok := tabs.Attr("data-hujicc-force-tab"); ok && strings.TrimSpace(forced) != "" {
			fl := strings.ToLower(strings.TrimSpace(forced))
			if strings.Contains(fl, "sms") || strings.Contains(fl, "otp") || strings.Contains(fl, "mfa") || strings.Contains(fl, "2fa") {
				return true
			}
		}
	}
	if doc.Find(`#hujicc-form-sms-verify, #hujicc-sms-code, input[name="formAction"][value="sms_verify"]`).Length() > 0 {
		return true
	}

	// Check if an explicitly active Bootstrap/tabbed pane contains an OTP verify form
	// (while NOT being a password form).
	activeOTPPane := false
	doc.Find(".tab-pane.active form, .tab-pane.show form").Each(func(_ int, fm *goquery.Selection) {
		if isOTPVerifyForm(fm) {
			activeOTPPane = true
		}
	})
	if activeOTPPane {
		return true
	}

	// 2. Fallback: classic check — page has an OTP/MFA form and no password form.
	return findOTPSign(pageURL, body)
}

func isOTPVerifyForm(fm *goquery.Selection) bool {
	id, _ := fm.Attr("id")
	name, _ := fm.Attr("name")
	if looksLikeOTPAttr(id) || looksLikeOTPAttr(name) {
		// Distinguish "sms_verify" from initial "sms_request" (which asks for ID+email, not a code).
		if strings.Contains(strings.ToLower(id+name), "sms-request") || strings.Contains(strings.ToLower(id+name), "sms_request") {
			return false
		}
	}
	hasPassword := false
	hasOTPInput := false
	fm.Find("input").Each(func(_ int, in *goquery.Selection) {
		typ := strings.ToLower(attrDefault(in, "type", "text"))
		inName, _ := in.Attr("name")
		inID, _ := in.Attr("id")
		inVal, _ := in.Attr("value")
		if typ == "hidden" {
			if strings.EqualFold(inName, "formAction") && strings.EqualFold(inVal, "sms_verify") {
				hasOTPInput = true
			}
			return
		}
		if typ == "submit" || typ == "button" {
			return
		}
		if typ == "password" && strings.EqualFold(inName, "password") {
			hasPassword = true
			return
		}
		title, _ := in.Attr("title")
		placeholder, _ := in.Attr("placeholder")
		autocomplete, _ := in.Attr("autocomplete")
		if looksLikeOTPAttr(inName) || looksLikeOTPAttr(inID) || looksLikeOTPAttr(title) ||
			looksLikeOTPAttr(placeholder) || looksLikeOTPAttr(autocomplete) {
			hasOTPInput = true
		}
	})
	return hasOTPInput && !hasPassword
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
		if findActiveOTPSign(page.FinalURL, page.Body) {
			le := buildLoginError(ErrNeedsOTP, "sso_page", page)
			logLoginError(s.BaseURL, le)
			return le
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
				slog.Warn("moodle sso relay failed",
					"base_url", s.BaseURL, "hop", hop, "action", scrubURL(action), "err", err)
				return err
			}
			if findActiveOTPSign(resp.FinalURL, resp.Body) {
				le := buildLoginError(ErrNeedsOTP, "sso_relay", resp)
				logLoginError(s.BaseURL, le)
				return le
			}
		}
		if alive, err := s.IsAlive(ctx); err == nil && alive {
			return nil
		}
		if hasCaptchaGate(resp.Body) {
			le := buildLoginError(ErrCaptchaRequired, "sso_page", resp)
			logLoginError(s.BaseURL, le)
			return le
		}
		le := buildLoginError(ErrLoginFailed, "sso_no_creds_form", resp)
		logLoginError(s.BaseURL, le)
		return le
	}

	// Do not attempt to bypass CAPTCHA-gated login forms; report clearly so
	// the user can complete sign-in interactively in the in-app browser.
	if f.HasCaptcha {
		le := buildLoginError(ErrCaptchaRequired, "sso_captcha_gate", page)
		logLoginError(s.BaseURL, le)
		return le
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
		slog.Warn("moodle sso post failed",
			"base_url", s.BaseURL, "action", scrubURL(f.Action), "err", err)
		return err
	}

	// 1. Check active 2-step MFA/OTP prompt FIRST — tabbed IdPs (like HUJI)
	//    can render an active SMS-verify pane while keeping the password form
	//    in an inactive tab.
	if findActiveOTPSign(resp.FinalURL, resp.Body) {
		le := buildLoginError(ErrNeedsOTP, "sso_post", resp)
		logLoginError(s.BaseURL, le)
		return le
	}

	// 2. Check CAPTCHA gate on the response before assuming bad credentials.
	if hasCaptchaGate(resp.Body) && !badCredsRe.MatchString(resp.Body) {
		le := buildLoginError(ErrCaptchaRequired, "sso_post", resp)
		logLoginError(s.BaseURL, le)
		return le
	}

	// 3. Re-rendered credentials form: wrong credentials or IdP validation error.
	if findSSOCredsForm(resp.FinalURL, resp.Body) != nil {
		le := buildLoginError(ErrBadCredentials, "sso_post", resp)
		logLoginError(s.BaseURL, le)
		return le
	}

	// 4. Follow hidden-field relays (SAML POST binding) back into Moodle.
	for hop := 0; hop < 8; hop++ {
		action, values, ok := findRelayForm(resp.FinalURL, resp.Body)
		if !ok {
			break
		}
		resp, err = s.do(ctx, http.MethodPost, action, values, resp.FinalURL)
		if err != nil {
			slog.Warn("moodle sso post-auth relay failed",
				"base_url", s.BaseURL, "hop", hop, "action", scrubURL(action), "err", err)
			return err
		}
		if findActiveOTPSign(resp.FinalURL, resp.Body) {
			le := buildLoginError(ErrNeedsOTP, "sso_relay", resp)
			logLoginError(s.BaseURL, le)
			return le
		}
	}
	alive, err := s.IsAlive(ctx)
	if err != nil {
		slog.Warn("moodle session liveness check failed after sso",
			"base_url", s.BaseURL, "final_url", scrubURL(resp.FinalURL), "err", err)
		return err
	}
	if !alive {
		le := buildLoginError(ErrLoginFailed, "sso_verify_alive", resp)
		logLoginError(s.BaseURL, le)
		return le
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
		slog.Warn("moodle standard login post failed",
			"base_url", s.BaseURL, "login_url", scrubURL(loginURL), "err", err)
		return err
	}
	if findActiveOTPSign(resp.FinalURL, resp.Body) {
		le := buildLoginError(ErrNeedsOTP, "standard_post", resp)
		logLoginError(s.BaseURL, le)
		return le
	}
	if err := assertLoginOK(resp); err != nil {
		if le, ok := err.(*LoginError); ok {
			logLoginError(s.BaseURL, le)
		}
		return err
	}
	return nil
}
