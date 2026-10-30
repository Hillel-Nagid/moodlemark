package moodle

import "regexp"

// Analysis classifies an attendance page response.
type Analysis struct {
	Success    bool   // attendance confirmed as recorded
	Timeout    bool   // the attendance window is closed / timed out
	NeedsLogin bool   // session was lost; the login page was rendered
	Form       *Form  // candidate manual attendance form, if any
	Summary    string // human-readable classification
}

// Success is checked first: if the page says attendance was recorded, that
// is the ground truth we care about even if the page also mentions expiry.
var successRes = []*regexp.Regexp{
	regexp.MustCompile(`(?i)recorded\s+successfully`),
	regexp.MustCompile(`(?i)attendance\s+(?:has\s+been|was|is)\s+(?:successfully\s+)?recorded`),
	regexp.MustCompile(`(?i)already\s+(?:been\s+)?recorded`),
	regexp.MustCompile(`(?i)attendance\s+(?:has\s+been|was)\s+marked`),
	regexp.MustCompile(`(?i)your\s+attendance\s+(?:is|was|has\s+been)\s+saved`),
	regexp.MustCompile(`(?i)you\s+are\s+now\s+marked\s+present`),
}

var timeoutRes = []*regexp.Regexp{
	regexp.MustCompile(`(?i)timed[- ]?out`),
	regexp.MustCompile(`(?i)no\s+longer\s+accepting`),
	regexp.MustCompile(`(?i)no\s+longer\s+open`),
	regexp.MustCompile(`(?i)(?:session|window|period)\s+(?:is\s+)?closed`),
	regexp.MustCompile(`(?i)attendance\s+period\s+(?:is\s+)?over`),
	regexp.MustCompile(`(?i)has\s+expired`),
}

// Analyze classifies a page body plus the URL it finally landed on.
func Analyze(finalURL, body string) Analysis {
	a := Analysis{}
	switch {
	case matchesAny(body, successRes):
		a.Success = true
		a.Summary = "attendance recorded confirmation found on the page"
	case matchesAny(body, timeoutRes):
		a.Timeout = true
		a.Summary = "the attendance window is closed / timed out"
	}
	if !a.Success && !a.Timeout {
		r := &Response{FinalURL: finalURL, Body: body}
		if IsLoginPage(r) {
			a.NeedsLogin = true
			a.Summary = "moodle session lost; login page returned"
		}
	}
	if !a.Success && !a.Timeout && !a.NeedsLogin {
		if f := CandidateForm(finalURL, body); f != nil {
			a.Form = f
			a.Summary = "page shows a manual attendance form"
		}
	}
	return a
}

func matchesAny(s string, res []*regexp.Regexp) bool {
	for _, re := range res {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}
