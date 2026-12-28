package moodle

import (
	"strings"
	"unicode/utf8"

	"github.com/PuerkitoBio/goquery"
)

// VisibleText returns the readable text of a Moodle page, preferring the main
// region so navigation chrome does not bury the attendance message.
func VisibleText(body string, limit int) string {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return truncateRunes(collapseSpace(body), limit)
	}
	doc.Find("script, style, noscript, svg").Remove()
	root := doc.Find("#region-main")
	if root.Length() == 0 {
		root = doc.Find("[role=main]")
	}
	if root.Length() == 0 {
		root = doc.Find("main")
	}
	if root.Length() == 0 {
		root = doc.Find("body")
	}
	if root.Length() == 0 {
		root = doc.Selection
	}
	return truncateRunes(collapseSpace(root.Text()), limit)
}

func collapseSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateRunes(s string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(s) <= limit {
		return s
	}
	r := []rune(s)
	return string(r[:limit]) + "…"
}
