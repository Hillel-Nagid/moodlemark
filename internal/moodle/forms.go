package moodle

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

type Radio struct {
	Name    string
	Value   string
	Label   string
	Checked bool
}

// Form is a parsed HTML form prepared for submission.
type Form struct {
	Method      string // post|get
	Action      string // absolute URL
	Hidden      map[string]string
	RadioGroups map[string][]Radio
	Selects     map[string]string
	SubmitName  string
	SubmitValue string
}

var (
	formButtonRe = regexp.MustCompile(`(?i)submit|attendance|present|save|שמור|שלח|אישור|נוכחות|נוכח|דווח`)
	formSkipRe   = regexp.MustCompile(`(?i)login|logout|search|enrol|forgot`)
	presentRe    = regexp.MustCompile(`(?i)present|נוכח|נוכחת`)
)

// CandidateForm scans the page for a form that looks like a manual
// attendance submission, skipping login, search, enrollment, and password forms.
// The best-scoring candidate is returned; nil when none is found.
func CandidateForm(pageURL, body string) *Form {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return nil
	}
	type scored struct {
		form  *Form
		score int
	}
	var cands []scored
	doc.Find("form").Each(func(_ int, fm *goquery.Selection) {
		action, _ := fm.Attr("action")
		method := strings.ToLower(attrDefault(fm, "method", "get"))
		abs := absoluteURL(pageURL, action)
		if formSkipRe.MatchString(strings.ToLower(abs)) {
			return
		}
		if fm.Find(`input[type="password"]`).Length() > 0 {
			return
		}
		f := &Form{
			Method:      method,
			Action:      abs,
			Hidden:      map[string]string{},
			RadioGroups: map[string][]Radio{},
			Selects:     map[string]string{},
		}
		fm.Find("input").Each(func(_ int, in *goquery.Selection) {
			typ := strings.ToLower(attrDefault(in, "type", "text"))
			name, _ := in.Attr("name")
			if name == "" {
				return
			}
			val, _ := in.Attr("value")
			switch typ {
			case "hidden":
				f.Hidden[name] = val
			case "radio":
				label := strings.TrimSpace(in.Closest("label").Text())
				if label == "" {
					if id, ok := in.Attr("id"); ok && id != "" {
						label = strings.TrimSpace(fm.Find(`label[for="` + id + `"]`).Text())
					}
				}
				if label == "" {
					label, _ = in.Attr("aria-label")
				}
				_, checked := in.Attr("checked")
				f.RadioGroups[name] = append(f.RadioGroups[name],
					Radio{Name: name, Value: val, Label: label, Checked: checked})
			}
		})
		fm.Find("select").Each(func(_ int, sel *goquery.Selection) {
			name, _ := sel.Attr("name")
			if name == "" {
				return
			}
			opt := sel.Find("option").First()
			val, _ := opt.Attr("value")
			if val == "" {
				val = strings.TrimSpace(opt.Text())
			}
			f.Selects[name] = val
		})
		score := 0
		if strings.Contains(strings.ToLower(abs), "attendance") {
			score += 3
		}
		fm.Find("button, input[type=submit]").Each(func(_ int, b *goquery.Selection) {
			text := strings.TrimSpace(b.Text())
			if text == "" {
				text, _ = b.Attr("value")
			}
			if formButtonRe.MatchString(text) {
				score += 2
				if f.SubmitName == "" {
					if n, ok := b.Attr("name"); ok && n != "" {
						f.SubmitName = n
						f.SubmitValue, _ = b.Attr("value")
					}
				}
			}
		})
		if len(f.RadioGroups) > 0 {
			score++
		}
		if score >= 2 {
			cands = append(cands, scored{form: f, score: score})
		}
	})
	best := -1
	var bestForm *Form
	for _, c := range cands {
		if c.score > best {
			best = c.score
			bestForm = c.form
		}
	}
	return bestForm
}

// Values renders the form fields for submission, preferring the "present"
// status among radio choices.
func (f *Form) Values() url.Values {
	v := url.Values{}
	for k, val := range f.Hidden {
		v.Set(k, val)
	}
	for name, radios := range f.RadioGroups {
		if r := pickRadio(radios); r != nil {
			v.Set(name, r.Value)
		}
	}
	for k, val := range f.Selects {
		v.Set(k, val)
	}
	if f.SubmitName != "" {
		v.Set(f.SubmitName, f.SubmitValue)
	}
	return v
}

func pickRadio(radios []Radio) *Radio {
	for i := range radios {
		if presentRe.MatchString(radios[i].Label) || presentRe.MatchString(radios[i].Value) {
			return &radios[i]
		}
	}
	for i := range radios {
		if radios[i].Checked {
			return &radios[i]
		}
	}
	if len(radios) > 0 {
		return &radios[0]
	}
	return nil
}

func absoluteURL(base, action string) string {
	action = strings.TrimSpace(action)
	if action == "" {
		return base
	}
	b, err := url.Parse(base)
	if err != nil {
		return action
	}
	a, err := url.Parse(action)
	if err != nil {
		return action
	}
	return b.ResolveReference(a).String()
}

func attrDefault(s *goquery.Selection, name, def string) string {
	if v, ok := s.Attr(name); ok && strings.TrimSpace(v) != "" {
		return v
	}
	return def
}
