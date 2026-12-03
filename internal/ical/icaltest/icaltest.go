// Package icaltest reads an iCalendar stream (RFC 5545) strictly, for the
// tests of what core writes: every rule of the content lines (CRLF, the
// 75-octet fold, the grammar of names, parameters and values) and the parts
// of the calendar and event rules a feed must keep. A stream it accepts is
// one a calendar client can read; it is not a full RFC 5545 validator.
package icaltest

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Prop is a content line: its name, parameters and raw value.
type Prop struct {
	Name   string
	Params map[string][]string
	Value  string
}

// Component is a BEGIN/END block: its properties and its components.
type Component struct {
	Name       string
	Props      []Prop
	Components []*Component
}

// All are c's properties named name.
func (c *Component) All(name string) []Prop {
	var out []Prop
	for _, p := range c.Props {
		if p.Name == name {
			out = append(out, p)
		}
	}
	return out
}

// One is c's one property named name, and whether there is exactly one.
func (c *Component) One(name string) (Prop, bool) {
	all := c.All(name)
	if len(all) != 1 {
		return Prop{}, false
	}
	return all[0], true
}

// Children are c's components named name.
func (c *Component) Children(name string) []*Component {
	var out []*Component
	for _, child := range c.Components {
		if child.Name == name {
			out = append(out, child)
		}
	}
	return out
}

var (
	nameRe = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
	// utcRe and localRe are a DATE-TIME in UTC (form 2) and without a
	// zone (forms 1 and 3).
	utcRe   = regexp.MustCompile(`^\d{8}T\d{6}Z$`)
	localRe = regexp.MustCompile(`^\d{8}T\d{6}$`)
	// offsetRe is a UTC-OFFSET.
	offsetRe = regexp.MustCompile(`^[+-]\d{4}(\d{2})?$`)
)

// Parse reads data as one VCALENDAR: CRLF line ends only, no physical line
// over 75 octets, valid UTF-8 without control characters but the tab, the
// content line grammar, BEGIN and END matched, nothing after the calendar.
func Parse(data []byte) (*Component, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("not UTF-8")
	}
	if len(data) == 0 || !bytes.HasSuffix(data, []byte("\r\n")) {
		return nil, errors.New("the stream does not end with CRLF")
	}
	physical := strings.Split(strings.TrimSuffix(string(data), "\r\n"), "\r\n")
	var logical []string
	for i, line := range physical {
		if strings.ContainsAny(line, "\r\n") {
			return nil, fmt.Errorf("line %d: a bare CR or LF", i+1)
		}
		if len(line) > 75 {
			return nil, fmt.Errorf("line %d: %d octets, more than 75", i+1, len(line))
		}
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			if len(logical) == 0 {
				return nil, fmt.Errorf("line %d: a continuation with no line before it", i+1)
			}
			logical[len(logical)-1] += line[1:]
			continue
		}
		logical = append(logical, line)
	}
	var stack []*Component
	var root *Component
	for i, line := range logical {
		prop, err := parseLine(line)
		if err != nil {
			return nil, fmt.Errorf("content line %d: %w", i+1, err)
		}
		switch prop.Name {
		case "BEGIN":
			if root != nil && len(stack) == 0 {
				return nil, errors.New("a component after the calendar")
			}
			c := &Component{Name: prop.Value}
			if len(stack) > 0 {
				parent := stack[len(stack)-1]
				parent.Components = append(parent.Components, c)
			} else {
				root = c
			}
			stack = append(stack, c)
		case "END":
			if len(stack) == 0 || stack[len(stack)-1].Name != prop.Value {
				return nil, fmt.Errorf("content line %d: END:%s does not close the open component", i+1, prop.Value)
			}
			stack = stack[:len(stack)-1]
		default:
			if len(stack) == 0 {
				return nil, fmt.Errorf("content line %d: %s outside a component", i+1, prop.Name)
			}
			top := stack[len(stack)-1]
			top.Props = append(top.Props, prop)
		}
	}
	if len(stack) > 0 {
		return nil, fmt.Errorf("%s is not closed", stack[len(stack)-1].Name)
	}
	if root == nil || root.Name != "VCALENDAR" {
		return nil, errors.New("not a VCALENDAR")
	}
	return root, nil
}

// parseLine reads a content line: name *(";" param) ":" value.
func parseLine(line string) (Prop, error) {
	i := strings.IndexAny(line, ";:")
	if i <= 0 {
		return Prop{}, errors.New("no name")
	}
	p := Prop{Name: strings.ToUpper(line[:i]), Params: map[string][]string{}}
	if !nameRe.MatchString(p.Name) {
		return Prop{}, fmt.Errorf("name %q", p.Name)
	}
	rest := line[i:]
	for strings.HasPrefix(rest, ";") {
		rest = rest[1:]
		eq := strings.IndexByte(rest, '=')
		if eq <= 0 || !nameRe.MatchString(rest[:eq]) {
			return Prop{}, fmt.Errorf("%s: a parameter without a name", p.Name)
		}
		param := strings.ToUpper(rest[:eq])
		rest = rest[eq+1:]
		for {
			var value string
			if strings.HasPrefix(rest, `"`) {
				end := strings.IndexByte(rest[1:], '"')
				if end < 0 {
					return Prop{}, fmt.Errorf("%s: an unclosed quoted parameter", p.Name)
				}
				value, rest = rest[1:1+end], rest[2+end:]
			} else {
				end := strings.IndexAny(rest, ";:,\"")
				if end < 0 {
					return Prop{}, fmt.Errorf("%s: no value", p.Name)
				}
				value, rest = rest[:end], rest[end:]
			}
			p.Params[param] = append(p.Params[param], value)
			if !strings.HasPrefix(rest, ",") {
				break
			}
			rest = rest[1:]
		}
	}
	if !strings.HasPrefix(rest, ":") {
		return Prop{}, fmt.Errorf("%s: no value", p.Name)
	}
	p.Value = rest[1:]
	for _, r := range p.Value {
		if (r < 0x20 && r != '\t') || r == 0x7f {
			return Prop{}, fmt.Errorf("%s: a control character in the value", p.Name)
		}
	}
	return p, nil
}

// Text unescapes a TEXT value: an escape other than \\ \; \, \n and \N,
// or a bare backslash at the end, is an error.
func Text(value string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c != '\\' {
			b.WriteByte(c)
			continue
		}
		if i+1 == len(value) {
			return "", errors.New("a backslash at the end")
		}
		i++
		switch value[i] {
		case '\\', ';', ',':
			b.WriteByte(value[i])
		case 'n', 'N':
			b.WriteByte('\n')
		default:
			return "", fmt.Errorf("the escape \\%c", value[i])
		}
	}
	return b.String(), nil
}

// textProps are the TEXT properties of a VEVENT that Validate unescapes.
var textProps = []string{"SUMMARY", "DESCRIPTION", "LOCATION", "UID"}

// Validate checks the calendar rules a feed must keep: VERSION 2.0 and a
// PRODID, at least one component; each VTIMEZONE a TZID and STANDARD or
// DAYLIGHT parts with their DTSTART and offsets; each VEVENT one UID, one
// DTSTAMP in UTC, one DTSTART, at most one DTEND after its start, a known
// STATUS, a GEO of two numbers, TEXT values well escaped, and every TZID it
// names defined by a VTIMEZONE. UIDs are unique.
func Validate(cal *Component) error {
	if v, ok := cal.One("VERSION"); !ok || v.Value != "2.0" {
		return errors.New("VERSION is not 2.0 once")
	}
	if _, ok := cal.One("PRODID"); !ok {
		return errors.New("PRODID is not there once")
	}
	if len(cal.Components) == 0 {
		return errors.New("a calendar without a component")
	}
	zones := map[string]bool{}
	for _, tz := range cal.Children("VTIMEZONE") {
		id, ok := tz.One("TZID")
		if !ok || id.Value == "" {
			return errors.New("a VTIMEZONE without its TZID")
		}
		parts := append(tz.Children("STANDARD"), tz.Children("DAYLIGHT")...)
		if len(parts) == 0 {
			return fmt.Errorf("VTIMEZONE %s without STANDARD or DAYLIGHT", id.Value)
		}
		for _, part := range parts {
			start, ok := part.One("DTSTART")
			if !ok || !localRe.MatchString(start.Value) {
				return fmt.Errorf("VTIMEZONE %s: DTSTART %q", id.Value, start.Value)
			}
			for _, name := range []string{"TZOFFSETFROM", "TZOFFSETTO"} {
				offset, ok := part.One(name)
				if !ok || !offsetRe.MatchString(offset.Value) {
					return fmt.Errorf("VTIMEZONE %s: %s %q", id.Value, name, offset.Value)
				}
			}
		}
		zones[id.Value] = true
	}
	uids := map[string]bool{}
	for _, ev := range cal.Children("VEVENT") {
		uid, ok := ev.One("UID")
		if !ok || uid.Value == "" {
			return errors.New("a VEVENT without one UID")
		}
		if uids[uid.Value] {
			return fmt.Errorf("UID %s twice", uid.Value)
		}
		uids[uid.Value] = true
		stamp, ok := ev.One("DTSTAMP")
		if !ok || !utcRe.MatchString(stamp.Value) {
			return fmt.Errorf("%s: DTSTAMP is not one UTC DATE-TIME", uid.Value)
		}
		startProp, ok := ev.One("DTSTART")
		if !ok {
			return fmt.Errorf("%s: no single DTSTART", uid.Value)
		}
		start, err := dateTime(startProp, zones)
		if err != nil {
			return fmt.Errorf("%s: DTSTART: %w", uid.Value, err)
		}
		switch ends := ev.All("DTEND"); len(ends) {
		case 0:
		case 1:
			end, err := dateTime(ends[0], zones)
			if err != nil {
				return fmt.Errorf("%s: DTEND: %w", uid.Value, err)
			}
			if !end.After(start) {
				return fmt.Errorf("%s: DTEND is not after DTSTART", uid.Value)
			}
		default:
			return fmt.Errorf("%s: DTEND twice", uid.Value)
		}
		if status := ev.All("STATUS"); len(status) > 1 {
			return fmt.Errorf("%s: STATUS twice", uid.Value)
		} else if len(status) == 1 {
			switch status[0].Value {
			case "TENTATIVE", "CONFIRMED", "CANCELLED":
			default:
				return fmt.Errorf("%s: STATUS %q", uid.Value, status[0].Value)
			}
		}
		if geo := ev.All("GEO"); len(geo) > 0 {
			lat, lng, ok := strings.Cut(geo[0].Value, ";")
			_, errLat := strconv.ParseFloat(lat, 64)
			_, errLng := strconv.ParseFloat(lng, 64)
			if len(geo) > 1 || !ok || errLat != nil || errLng != nil {
				return fmt.Errorf("%s: GEO %q", uid.Value, geo[0].Value)
			}
		}
		for _, name := range textProps {
			for _, p := range ev.All(name) {
				if _, err := Text(p.Value); err != nil {
					return fmt.Errorf("%s: %s: %w", uid.Value, name, err)
				}
			}
		}
		for _, name := range []string{"CREATED", "LAST-MODIFIED"} {
			for _, p := range ev.All(name) {
				if !utcRe.MatchString(p.Value) {
					return fmt.Errorf("%s: %s %q is not UTC", uid.Value, name, p.Value)
				}
			}
		}
	}
	return nil
}

// dateTime reads a DATE-TIME property: UTC, or a local time of the
// VTIMEZONE its TZID names (read here as Europe/Istanbul's fixed +03:00,
// the only zone core writes). A floating time is refused: a feed's times
// must say where they are.
func dateTime(p Prop, zones map[string]bool) (time.Time, error) {
	if utcRe.MatchString(p.Value) {
		if len(p.Params["TZID"]) > 0 {
			return time.Time{}, errors.New("UTC with a TZID")
		}
		return time.Parse("20060102T150405Z", p.Value)
	}
	tzid := p.Params["TZID"]
	if !localRe.MatchString(p.Value) || len(tzid) != 1 {
		return time.Time{}, fmt.Errorf("%q is neither UTC nor a local time with one TZID", p.Value)
	}
	if !zones[tzid[0]] {
		return time.Time{}, fmt.Errorf("TZID %s has no VTIMEZONE", tzid[0])
	}
	return time.ParseInLocation("20060102T150405", p.Value, time.FixedZone(tzid[0], 3*60*60))
}
