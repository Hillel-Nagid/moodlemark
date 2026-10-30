package moodle

import "testing"

const chrome = `<html><head><title>Test Moodle</title></head><body>
<nav><form action="http://moodle.test/search/search.php" method="get">
<input type="text" name="q"/><button type="submit">Search</button></form>
<a href="http://moodle.test/my/">Dashboard</a> <a href="http://moodle.test/login/logout.php">Log out</a></nav>`

func page(inner string) string {
	return chrome + inner + `</body></html>`
}

func TestAnalyzeSuccess(t *testing.T) {
	for _, body := range []string{
		page(`<p class="quickatt-success">Your attendance has been recorded successfully. Status: present.</p>`),
		page(`<p>Your attendance has already been recorded. No further action is needed.</p>`),
		page(`<div class="alert-success">Your attendance has been saved.</div>`),
	} {
		a := Analyze("http://moodle.test/local/quickatt/mark.php?token=x", body)
		if !a.Success {
			t.Errorf("want success, got %+v for %q", a, body)
		}
	}
}

func TestAnalyzeTimeout(t *testing.T) {
	a := Analyze("http://moodle.test/local/quickatt/mark.php?token=x",
		page(`<p class="quickatt-timeout">This attendance window has timed out and is no longer accepting responses.</p>`))
	if !a.Timeout || a.Success || a.Form != nil {
		t.Fatalf("want timeout, got %+v", a)
	}
	a = Analyze("http://moodle.test/mod/attendance/attendance.php?sessid=1",
		page(`<p>This session is closed.</p>`))
	if !a.Timeout {
		t.Fatalf("want timeout for closed session, got %+v", a)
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

func TestAnalyzeManualForm(t *testing.T) {
	body := page(`<form method="post" action="http://moodle.test/local/quickatt/mark.php?token=t1">
<input type="hidden" name="token" value="t1"/>
<input type="hidden" name="sesskey" value="sk123"/>
<p><label><input type="radio" name="status" value="present" checked="checked"/> Present</label></p>
<p><label><input type="radio" name="status" value="late"/> Late</label></p>
<button type="submit" name="submit" value="submit">Submit attendance</button>
</form>`)
	a := Analyze("http://moodle.test/local/quickatt/mark.php?token=t1", body)
	if a.Success || a.Timeout || a.NeedsLogin {
		t.Fatalf("expected manual form, got %+v", a)
	}
	if a.Form == nil {
		t.Fatalf("want candidate form, got none")
	}
	v := a.Form.Values()
	if v.Get("token") != "t1" || v.Get("sesskey") != "sk123" {
		t.Errorf("hidden fields not carried: %v", v)
	}
	if v.Get("status") != "present" {
		t.Errorf("want present status picked, got %q", v.Get("status"))
	}
	if v.Get("submit") != "submit" {
		t.Errorf("submit button not carried: %v", v)
	}
	if a.Form.Method != "post" {
		t.Errorf("want post, got %s", a.Form.Method)
	}
}

func TestAnalyzeLateCheckedPicksPresent(t *testing.T) {
	body := page(`<form method="post" action="http://moodle.test/mod/attendance/attendance.php">
<input type="hidden" name="sesskey" value="sk"/>
<p><label><input type="radio" name="status" value="late" checked="checked"/> Late</label></p>
<p><label><input type="radio" name="status" value="present"/> Present</label></p>
<input type="submit" name="save" value="Save changes"/>
</form>`)
	a := Analyze("http://moodle.test/mod/attendance/attendance.php", body)
	if a.Form == nil {
		t.Fatal("want form")
	}
	if got := a.Form.Values().Get("status"); got != "present" {
		t.Errorf("prefer present over checked late, got %q", got)
	}
}

func TestAnalyzeNoCandidateOnPlainHeader(t *testing.T) {
	a := Analyze("http://moodle.test/course/view.php?id=1", page(`<h1>Course 1</h1>`))
	if a.Success || a.Timeout || a.NeedsLogin || a.Form != nil {
		t.Fatalf("expected ambiguous page, got %+v", a)
	}
}
