package ical_test

import (
	"strings"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/ical"
	"github.com/skylab-kulubu/core-backend/internal/ical/icaltest"
)

// A long line is folded at 75 octets, a continuation's leading space one of
// them, never inside a UTF-8 sequence; unfolded it is the line again.
func TestWriterFoldsAt75Octets(t *testing.T) {
	t.Parallel()
	for name, value := range map[string]string{
		"ascii":    strings.Repeat("a", 300),
		"turkish":  strings.Repeat("ğüşıöç", 40),
		"mixed":    "x" + strings.Repeat("İ", 100) + strings.Repeat("y", 7),
		"exact 75": strings.Repeat("b", 75-len("SUMMARY:")),
		"76":       strings.Repeat("b", 76-len("SUMMARY:")),
	} {
		var w ical.Writer
		w.Begin("VCALENDAR")
		w.Line("VERSION", "2.0")
		w.Line("PRODID", "-//test//TR")
		w.Begin("VEVENT")
		w.Line("UID", "1@test")
		w.Line("DTSTAMP", "20261201T000000Z")
		w.Line("DTSTART", "20261201T100000Z")
		w.Line("SUMMARY", ical.Text(value))
		w.End("VEVENT")
		w.End("VCALENDAR")
		cal, err := icaltest.Parse(w.Bytes())
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, w.Bytes())
		}
		if err := icaltest.Validate(cal); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		summary, _ := cal.Children("VEVENT")[0].One("SUMMARY")
		if summary.Value != value {
			t.Errorf("%s: unfolded %q", name, summary.Value)
		}
	}
}

// TEXT escapes backslash, semicolon, comma and line breaks, and leaves out
// the control characters it cannot carry.
func TestText(t *testing.T) {
	t.Parallel()
	got := ical.Text("a\\b;c,d\r\ne\rf\ng\x00h\x1bi\tj")
	if want := `a\\b\;c\,d\ne\nf\ng` + "hi\tj"; got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	back, err := icaltest.Text(got)
	if err != nil || back != "a\\b;c,d\ne\nf\nghi\tj" {
		t.Fatalf("%q %v", back, err)
	}
}

func TestTimes(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 5, 19, 0, 0, 0, time.FixedZone("+03", 3*60*60))
	if got := ical.UTC(at); got != "20261205T160000Z" {
		t.Errorf("UTC %s", got)
	}
	if got := ical.Local(at); got != "20261205T190000" {
		t.Errorf("Local %s", got)
	}
}

// The test reader refuses what a client could not read.
func TestReaderRefuses(t *testing.T) {
	t.Parallel()
	ok := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\nBEGIN:VEVENT\r\nUID:1\r\nDTSTAMP:20261201T000000Z\r\nDTSTART:20261201T100000Z\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	if cal, err := icaltest.Parse([]byte(ok)); err != nil || icaltest.Validate(cal) != nil {
		t.Fatalf("the sound calendar: %v", err)
	}
	for name, data := range map[string]string{
		"LF line ends":     strings.ReplaceAll(ok, "\r\n", "\n"),
		"long line":        strings.Replace(ok, "UID:1", "UID:"+strings.Repeat("1", 80), 1),
		"unclosed":         strings.TrimSuffix(ok, "END:VCALENDAR\r\n"),
		"floating DTSTART": strings.Replace(ok, "DTSTART:20261201T100000Z", "DTSTART:20261201T100000", 1),
		"unknown TZID":     strings.Replace(ok, "DTSTART:20261201T100000Z", "DTSTART;TZID=Europe/Istanbul:20261201T100000", 1),
		"bad escape":       strings.Replace(ok, "UID:1", `UID:1\x`, 1),
		"no DTSTAMP":       strings.Replace(ok, "DTSTAMP:20261201T000000Z\r\n", "", 1),
		"bad STATUS":       strings.Replace(ok, "UID:1\r\n", "UID:1\r\nSTATUS:DONE\r\n", 1),
	} {
		cal, err := icaltest.Parse([]byte(data))
		if err == nil {
			err = icaltest.Validate(cal)
		}
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
