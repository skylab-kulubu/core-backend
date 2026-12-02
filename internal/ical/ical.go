// Package ical writes iCalendar (RFC 5545): content lines ended by CRLF and
// folded at 75 octets, TEXT values escaped, dates in UTC or as a local time
// of a named zone. It writes what core's calendar feed needs
// (docs/public-events.md), not the whole of the format.
package ical

import (
	"bytes"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxLineOctets is the longest a content line may be, its CRLF left out
// (RFC 5545 section 3.1); a longer one is folded.
const MaxLineOctets = 75

// Writer collects the content lines of an iCalendar stream.
type Writer struct {
	buf bytes.Buffer
}

// Line writes one content line: name (with its parameters, as
// "DTSTART;TZID=Europe/Istanbul") and value, which the caller escaped
// already when it is TEXT (Text). It is folded when longer than
// MaxLineOctets.
func (w *Writer) Line(name, value string) {
	fold(&w.buf, name+":"+value)
}

// Begin and End open and close a component (VCALENDAR, VEVENT, ...).
func (w *Writer) Begin(component string) { w.Line("BEGIN", component) }
func (w *Writer) End(component string)   { w.Line("END", component) }

// Bytes is the stream written so far.
func (w *Writer) Bytes() []byte { return w.buf.Bytes() }

// fold writes line to buf as RFC 5545 section 3.1 folds it: at most
// MaxLineOctets octets a physical line, each continuation started by one
// space (which counts), never inside a UTF-8 sequence, each ended by CRLF.
func fold(buf *bytes.Buffer, line string) {
	limit := MaxLineOctets
	for len(line) > limit {
		cut := limit
		for cut > 0 && !utf8.RuneStart(line[cut]) {
			cut--
		}
		buf.WriteString(line[:cut])
		buf.WriteString("\r\n ")
		line = line[cut:]
		// A continuation's leading space is one of its octets.
		limit = MaxLineOctets - 1
	}
	buf.WriteString(line)
	buf.WriteString("\r\n")
}

// Text escapes s as a TEXT value (RFC 5545 section 3.3.11): backslash,
// semicolon and comma escaped, each line break (CRLF, CR or LF) as \n, and
// the other control characters but the tab left out, which TEXT cannot
// carry.
func Text(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == ';':
			b.WriteString(`\;`)
		case r == ',':
			b.WriteString(`\,`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f || r == utf8.RuneError:
			// Not TEXT: left out.
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// UTC is t as a DATE-TIME in UTC (form 2): 20261205T160000Z.
func UTC(t time.Time) string {
	return t.UTC().Format("20060102T150405Z")
}

// Local is t as a DATE-TIME of its own location without the zone (form 1
// or, with a TZID parameter, form 3): 20261205T190000.
func Local(t time.Time) string {
	return t.Format("20060102T150405")
}
