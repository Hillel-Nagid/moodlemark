package moodle

import "testing"

func TestVisibleTextPrefersMainRegion(t *testing.T) {
	body := `<html><body>
<nav>Dashboard Courses Log out</nav>
<div id="region-main"><p>Your attendance has been recorded successfully. Status: present.</p></div>
<script>var secret = "ignore me";</script>
</body></html>`
	got := VisibleText(body, 200)
	if got != "Your attendance has been recorded successfully. Status: present." {
		t.Fatalf("got %q", got)
	}
}

func TestVisibleTextTruncatesRunes(t *testing.T) {
	body := `<html><body><p>נוכחות נרשמה בהצלחה</p></body></html>`
	got := VisibleText(body, 4)
	if got != "נוכח…" {
		t.Fatalf("got %q", got)
	}
}
