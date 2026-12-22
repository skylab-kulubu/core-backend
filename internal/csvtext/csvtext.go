// Package csvtext writes a text into a CSV cell so that a spreadsheet keeps
// it as that text, and reads such a cell back.
package csvtext

import (
	"regexp"
	"strings"
	"unicode"
)

const month = `(oca(k)?|şub(at)?|mar(t|ch)?|nis(an)?|may(is)?|haz(iran)?|tem(muz)?|ağu(stos)?|eyl(ül)?|eki(m)?|kas(im)?|ara(lik)?` +
	`|jan(uary)?|feb(ruary)?|apr(il)?|jun(e)?|jul(y)?|aug(ust)?|sep(tember)?|oct(ober)?|nov(ember)?|dec(ember)?)`

var (
	// numeric is digits with what dates, times, fractions and numbers are
	// written with: 5.1.10, 3/4, 12-11, 10:30, 007, 1.234,5, %50.
	numeric = regexp.MustCompile(`^[(%₺$€]?\s*\d[\d\s.,:/()%₺$€-]*$`)
	// scientific is 1E5.
	scientific = regexp.MustCompile(`(?i)^\d+([.,]\d+)?e[+-]?\d+$`)
	// monthDate is a month's name beside a day or a year: 3 Mart, Kasım 2026.
	// It is asked of the text with every i alike (sameI): KASIM, NİSAN.
	sameI     = strings.NewReplacer("I", "i", "İ", "i", "ı", "i")
	monthDate = regexp.MustCompile(`(?i)^(\d{1,4}[\s./-]*` + month + `([\s./-]*\d{1,4})?|` + month + `[\s./-]*\d{1,4}([\s.,/-]+\d{1,4})?)$`)
)

// Escape keeps a spreadsheet from reading s as something else. A leading
// apostrophe goes before a text that starts with = + - @ (their full-width
// forms too), after any blanks, or with a tab or a line break, a formula
// (OWASP's CSV injection advice), and before one Excel would turn into a
// date or a number: on a Turkish system 5.1.10 becomes 05.01.2010 and a
// phone loses its first zero.
func Escape(s string) string {
	if s == "" {
		return s
	}
	bare := strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
	if strings.ContainsAny(s[:1], "\t\r\n") || strings.IndexAny(bare, "=+-@＝＋－＠") == 0 ||
		numeric.MatchString(bare) || scientific.MatchString(bare) || monthDate.MatchString(sameI.Replace(bare)) {
		return "'" + s
	}
	return s
}

// Unescape takes off the apostrophe Escape put before s. Any other one stays:
// it is the text's own ('Ali).
func Unescape(s string) string {
	if rest, ok := strings.CutPrefix(s, "'"); ok && Escape(rest) == s {
		return rest
	}
	return s
}
