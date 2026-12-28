package moodle

import "testing"

const chrome = `<html><head><title>Test Moodle</title></head><body>
<nav><form action="http://moodle.test/search/search.php" method="get">
<input type="text" name="q"/><button type="submit">Search</button></form>
<a href="http://moodle.test/my/">Dashboard</a> <a href="http://moodle.test/login/logout.php">Log out</a></nav>`

func page(inner string) string {
	return chrome + inner + `</body></html>`
}

func TestAnalyzeSuccessAndAlreadyMarked(t *testing.T) {
	for _, body := range []string{
		page(`<p class="quickatt-success">Your attendance has been recorded successfully. Status: present.</p>`),
		page(`<div class="alert-success">Your attendance has been saved.</div>`),
		page(`<div id="region-main"><p>נוכחותך נרשמה בהצלחה</p></div>`),
		page(`<div id="region-main"><p>הנוכחות נשמרה בהצלחה</p></div>`),
	} {
		a := Analyze("http://moodle.test/local/quickatt/mark.php?token=x", body)
		if !a.Success || a.AlreadyMarked {
			t.Errorf("want fresh success, got %+v for %q", a, body)
		}
	}

	for _, body := range []string{
		page(`<p>Your attendance has already been recorded. No further action is needed.</p>`),
		page(`<div id="region-main"><p>נוכחותך כבר נרשמה למפגש זה</p></div>`),
	} {
		a := Analyze("http://moodle.test/local/quickatt/mark.php?token=x", body)
		if !a.Success || !a.AlreadyMarked {
			t.Errorf("want already marked, got %+v for %q", a, body)
		}
	}
}

func TestAnalyzeTimeoutEnglishAndHebrew(t *testing.T) {
	for _, body := range []string{
		page(`<p class="quickatt-timeout">This attendance window has timed out and is no longer accepting responses.</p>`),
		page(`<p>This session is closed.</p>`),
		page(`<div id="region-main"><p>פג תוקף קישור הנוכחות</p></div>`),
		page(`<div id="region-main"><p>חלון הנוכחות נסגר</p></div>`),
	} {
		a := Analyze("http://moodle.test/mod/attendance/attendance.php?sessid=1", body)
		if !a.Timeout || a.Success || a.Form != nil {
			t.Fatalf("want timeout, got %+v for %q", a, body)
		}
	}
}

func TestAnalyzeLoginPage(t *testing.T) {
	a := Analyze("http://moodle.test/login/index.php",
		`<form action="http://moodle.test/login/index.php" method="post">
<input type="hidden" name="logintoken" value="ABC123"/>
<input type="text" name="username"/><input type="password" name="password"/>
<button type="submit">Log in</button></form>`)
	if !a.NeedsLogin {
		t.Fatalf("want needs-login, got %+v", a)
	}
}

func TestAnalyzeAttendanceStudentPasswordNotLoginPage(t *testing.T) {
	body := page(`<form method="post" action="http://moodle.test/mod/attendance/attendance.php">
<input type="hidden" name="sessid" value="99"/>
<input type="hidden" name="sesskey" value="sk"/>
<label for="id_studentpassword">Password</label>
<input type="password" name="studentpassword" id="id_studentpassword"/>
<button type="submit">Submit attendance</button>
</form>`)
	a := Analyze("http://moodle.test/mod/attendance/attendance.php?sessid=99", body)
	if a.NeedsLogin {
		t.Fatalf("studentpassword form must NOT be classified as NeedsLogin: %+v", a)
	}
	if !a.PasswordRequired {
		t.Fatalf("want PasswordRequired=true, got %+v", a)
	}
	if a.Form != nil {
		t.Fatalf("must not offer password-gated form for blank auto-submit: %+v", a)
	}
}

func TestAnalyzeManualFormEnglishAndHebrew(t *testing.T) {
	body := page(`<form method="post" action="http://moodle.test/local/quickatt/mark.php?token=t1">
<input type="hidden" name="token" value="t1"/>
<input type="hidden" name="sesskey" value="sk123"/>
<p><label><input type="radio" name="status" value="present" checked="checked"/> Present</label></p>
<p><label><input type="radio" name="status" value="late"/> Late</label></p>
<button type="submit" name="submit" value="submit">Submit attendance</button>
</form>`)
	a := Analyze("http://moodle.test/local/quickatt/mark.php?token=t1", body)
	if a.Success || a.Timeout || a.NeedsLogin || a.Form == nil {
		t.Fatalf("expected manual form, got %+v", a)
	}
	v := a.Form.Values()
	if v.Get("token") != "t1" || v.Get("sesskey") != "sk123" || v.Get("status") != "present" || v.Get("submit") != "submit" {
		t.Errorf("unexpected form values: %v", v)
	}

	heBody := page(`<form method="post" action="http://moodle.test/mod/attendance/attendance.php">
<input type="hidden" name="sesskey" value="sk"/>
<p><label><input type="radio" name="status" value="2" checked="checked"/> איחור</label></p>
<p><label><input type="radio" name="status" value="1"/> נוכח</label></p>
<button type="submit" name="submitbutton" value="1">שמור שינויים</button>
</form>`)
	ha := Analyze("http://moodle.test/mod/attendance/attendance.php", heBody)
	if ha.Form == nil {
		t.Fatalf("expected Hebrew manual form, got %+v", ha)
	}
	if got := ha.Form.Values().Get("status"); got != "1" {
		t.Errorf("want Hebrew present radio (1), got %q", got)
	}
}

func TestAnalyzeNoCandidateOnPlainHeader(t *testing.T) {
	a := Analyze("http://moodle.test/course/view.php?id=1", page(`<h1>Course 1</h1>`))
	if a.Success || a.Timeout || a.NeedsLogin || a.PasswordRequired || a.Form != nil {
		t.Fatalf("expected ambiguous page, got %+v", a)
	}
}

func TestExtractLoginTokenAttributeOrder(t *testing.T) {
	tok, ok := extractLoginToken(`<form><input value="XYZ_987" type="hidden" name="logintoken"></form>`)
	if !ok || tok != "XYZ_987" {
		t.Fatalf("got %q ok=%v, want XYZ_987", tok, ok)
	}
}

func TestSSRFValidateURL(t *testing.T) {
	strict := NewClient()
	for _, blocked := range []string{
		"http://127.0.0.1:9622",
		"http://localhost:9622",
		"http://169.254.169.254/latest/meta-data",
		"http://10.0.0.5/moodle",
		"http://192.168.1.10/moodle",
		"http://[::1]/moodle",
	} {
		if err := strict.ValidateURL(blocked); err == nil {
			t.Errorf("expected SSRF block for %s", blocked)
		}
	}
	if err := strict.ValidateURL("https://moodle.huji.ac.il"); err != nil {
		t.Errorf("public moodle URL rejected: %v", err)
	}

	dev := NewClientWithConfig(ClientConfig{AllowPrivate: true})
	if err := dev.ValidateURL("http://127.0.0.1:9622"); err != nil {
		t.Errorf("dev client should allow loopback: %v", err)
	}
}
