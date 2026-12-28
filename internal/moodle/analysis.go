package moodle

import (
	"regexp"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// Analysis classifies an attendance page response.
type Analysis struct {
	Success          bool   // attendance confirmed as recorded
	AlreadyMarked    bool   // attendance was already recorded previously
	Timeout          bool   // the attendance window is closed / timed out
	NeedsLogin       bool   // session was lost; the login page was rendered
	PasswordRequired bool   // attendance session asks for a student password
	Form             *Form  // candidate manual attendance form, if any
	Summary          string // human-readable classification
}

var alreadyRes = []*regexp.Regexp{
	regexp.MustCompile(`(?i)already\s+(?:been\s+)?(?:recorded|marked|submitted|taken)`),
	regexp.MustCompile(`(?i)attendance\s+(?:was|has\s+been)\s+already\s+(?:recorded|marked|saved)`),
	regexp.MustCompile(`נוכחותך\s+כבר\s+נרשמה`),
	regexp.MustCompile(`הנוכחות\s+כבר\s+נרשמה`),
	regexp.MustCompile(`כבר\s+נרשמ[תה]?\s*(?:למפגש|לשיעור|לנוכחות)?`),
}

// Success is checked before timeout: if the page confirms attendance was
// recorded, that ground truth wins even if the page also mentions expiry.
var successRes = []*regexp.Regexp{
	regexp.MustCompile(`(?i)recorded\s+successfully`),
	regexp.MustCompile(`(?i)attendance\s+(?:has\s+been|was|is)\s+(?:successfully\s+)?(?:recorded|saved|marked|submitted)`),
	regexp.MustCompile(`(?i)your\s+attendance\s+(?:is|was|has\s+been)\s+(?:saved|recorded|marked)`),
	regexp.MustCompile(`(?i)you\s+are\s+now\s+marked\s+present`),
	regexp.MustCompile(`נוכחות(?:ך)?\s+נרשמה(?:\s+בהצלחה)?`),
	regexp.MustCompile(`הנוכחות\s+(?:נרשמה|נשמרה|עודכנה)(?:\s+בהצלחה)?`),
	regexp.MustCompile(`נרשמ[תה]?\s+(?:כנוכח|בהצלחה)`),
}

var timeoutRes = []*regexp.Regexp{
	regexp.MustCompile(`(?i)timed[- ]?out`),
	regexp.MustCompile(`(?i)no\s+longer\s+accepting`),
	regexp.MustCompile(`(?i)no\s+longer\s+open`),
	regexp.MustCompile(`(?i)(?:session|window|period)\s+(?:is\s+)?closed`),
	regexp.MustCompile(`(?i)attendance\s+period\s+(?:is\s+)?over`),
	regexp.MustCompile(`(?i)has\s+expired`),
	regexp.MustCompile(`(?i)(?:link|qr\s*code|session)\s+(?:is\s+|has\s+)?expired`),
	regexp.MustCompile(`פג\s+תוקף`),
	regexp.MustCompile(`פג\s+התוקף`),
	regexp.MustCompile(`חלון\s+הנוכחות\s+(?:נסגר|הסתיים)`),
	regexp.MustCompile(`המפגש\s+סגור`),
	regexp.MustCompile(`לא\s+ניתן\s+לדווח\s+נוכחות`),
}

// Analyze classifies a page body plus the URL it finally landed on.
func Analyze(finalURL, body string) Analysis {
	a := Analysis{}
	switch {
	case matchesAny(body, alreadyRes):
		a.Success = true
		a.AlreadyMarked = true
		a.Summary = "Attendance was already recorded."
	case matchesAny(body, successRes):
		a.Success = true
		a.Summary = "Attendance confirmed on Moodle."
	case matchesAny(body, timeoutRes):
		a.Timeout = true
		a.Summary = "The attendance window has expired."
	}
	if !a.Success && !a.Timeout {
		r := &Response{FinalURL: finalURL, Body: body}
		if IsLoginPage(r) {
			a.NeedsLogin = true
			a.Summary = "Moodle session expired; re-authenticating."
		}
	}
	if !a.Success && !a.Timeout && !a.NeedsLogin {
		if hasAttendancePasswordForm(finalURL, body) {
			a.PasswordRequired = true
			a.Summary = "This attendance session requires a student password."
		}
	}
	if !a.Success && !a.Timeout && !a.NeedsLogin && !a.PasswordRequired {
		if f := CandidateForm(finalURL, body); f != nil {
			a.Form = f
			a.Summary = "Manual attendance form detected."
		}
	}
	return a
}

func hasAttendancePasswordForm(finalURL, body string) bool {
	if !strings.Contains(strings.ToLower(body), "password") && !strings.Contains(body, "סיסמ") {
		return false
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return false
	}
	found := false
	lowerURL := strings.ToLower(finalURL)
	doc.Find("form").EachWithBreak(func(_ int, fm *goquery.Selection) bool {
		action, _ := fm.Attr("action")
		lowerAct := strings.ToLower(action)
		if formSkipRe.MatchString(lowerAct) {
			return true
		}
		isAttContext := strings.Contains(lowerURL, "attendance") || strings.Contains(lowerAct, "attendance")
		fm.Find("input").EachWithBreak(func(_ int, in *goquery.Selection) bool {
			name, _ := in.Attr("name")
			typ := strings.ToLower(attrDefault(in, "type", "text"))
			if isAttendancePasswordName(name) {
				found = true
				return false
			}
			if isAttContext && typ == "password" {
				found = true
				return false
			}
			return true
		})
		return !found
	})
	return found
}

func matchesAny(s string, res []*regexp.Regexp) bool {
	for _, re := range res {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}
