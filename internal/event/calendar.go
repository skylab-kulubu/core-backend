package event

import (
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // the Events' local times are Istanbul's whatever the image carries.

	"github.com/skylab-kulubu/core-backend/internal/ical"
	"github.com/skylab-kulubu/core-backend/internal/organizer"
)

// The calendar feed (GET /v1/public/events.ics, docs/public-events.md): the
// Events anyone may see, as iCalendar (RFC 5545).

const (
	// CalendarPastWindow is how long after its end an Event stays in the
	// feed: a subscriber's calendar keeps the recent past.
	CalendarPastWindow = 90 * 24 * time.Hour
	// CalendarMax bounds the Events of one feed.
	CalendarMax = 1000
	// CalendarTimeZone is the zone of the feed's local times.
	CalendarTimeZone = "Europe/Istanbul"
	// calendarUIDDomain makes an Event's UID globally unique (RFC 5545
	// section 3.8.4.7): its id at the club's domain.
	calendarUIDDomain = "yildizskylab.com"
	// calendarOffset is Istanbul's offset, the one the VTIMEZONE below
	// defines: +03:00 all year since 7 September 2016. A time Go's zone data
	// places at another offset (a rule change the VTIMEZONE does not know)
	// is written in UTC instead.
	calendarOffset = 3 * 60 * 60
)

// calendarCancelledPrefix starts a cancelled Event's SUMMARY.
const calendarCancelledPrefix = "İPTAL: "

// calendarZone is the VTIMEZONE of CalendarTimeZone: one STANDARD part at
// +03:00 from its last change on, enough for a feed that reaches back
// CalendarPastWindow.
var calendarZone = [][2]string{
	{"BEGIN", "VTIMEZONE"},
	{"TZID", CalendarTimeZone},
	{"BEGIN", "STANDARD"},
	{"DTSTART", "20160907T000000"},
	{"TZOFFSETFROM", "+0300"},
	{"TZOFFSETTO", "+0300"},
	{"TZNAME", "+03"},
	{"END", "STANDARD"},
	{"END", "VTIMEZONE"},
}

// calendarClubName is the feed's name for the whole club.
const calendarClubName = "SKY LAB Etkinlikleri"

// CalendarName is the feed's name, as calendar clients show it: the club's,
// or for ?team= a known team's as the site names it ("WEBLAB · Web
// Geliştirme Etkinlikleri", organizer.Name). A code is known when it has a
// Turkish name or one of the feed's Events names it (Owner team or
// Co-organizer shown outside the panel); any other ?team= (unknown, a
// helper team) gets the club's name: the query string is never written
// into the feed. A club team (YK, DK, ADMIN) is the club.
func CalendarName(team string, events []Event) string {
	team = strings.TrimSpace(team)
	if team == "" || organizer.Club(team) || !knownTeam(team, events) {
		return calendarClubName
	}
	return organizer.Name(team) + " Etkinlikleri"
}

// knownTeam reports whether core knows the Team code team: a Turkish name
// for it (organizer.Name says more than the code), or an Event of events
// naming it outside the panel.
func knownTeam(team string, events []Event) bool {
	if organizer.Name(team) != team {
		return true
	}
	for _, e := range events {
		if e.OwnerTeam == team || slices.Contains(PublicCoOrganizerTeams(e), team) {
			return true
		}
	}
	return false
}

// Calendar writes the Events as an iCalendar stream: one VEVENT each that
// has a start, in the order given. It carries what a public answer carries
// and never a person: no ORGANIZER, no ATTENDEE, no contact.
func Calendar(events []Event, name string) []byte {
	loc, err := time.LoadLocation(CalendarTimeZone)
	if err != nil {
		// time/tzdata is linked in: only a broken build gets here, and UTC
		// is still a correct time.
		loc = nil
	}
	var w ical.Writer
	w.Begin("VCALENDAR")
	w.Line("VERSION", "2.0")
	w.Line("PRODID", "-//SKY LAB//core-backend//TR")
	w.Line("CALSCALE", "GREGORIAN")
	w.Line("NAME", ical.Text(name))
	w.Line("X-WR-CALNAME", ical.Text(name))
	w.Line("X-WR-TIMEZONE", CalendarTimeZone)
	w.Line("REFRESH-INTERVAL;VALUE=DURATION", "PT1H")
	w.Line("X-PUBLISHED-TTL", "PT1H")
	for _, line := range calendarZone {
		w.Line(line[0], line[1])
	}
	for _, e := range events {
		if e.StartDate == nil {
			continue
		}
		writeCalendarEvent(&w, e, loc)
	}
	w.End("VCALENDAR")
	return w.Bytes()
}

func writeCalendarEvent(w *ical.Writer, e Event, loc *time.Location) {
	w.Begin("VEVENT")
	w.Line("UID", ical.Text(e.ID.String()+"@"+calendarUIDDomain))
	// Without a METHOD, DTSTAMP is when the Event was last changed (RFC 5545
	// section 3.8.7.2): the feed is the same bytes until an Event changes,
	// which its ETag relies on.
	stamp := e.UpdatedAt
	if stamp.IsZero() {
		stamp = e.CreatedAt
	}
	w.Line("DTSTAMP", ical.UTC(stamp))
	start := *e.StartDate
	writeCalendarTime(w, "DTSTART", start, loc)
	// An Event without an end ends at its start (RFC 5545 section 3.6.1):
	// core's "a day after its start" only says when it is over.
	if e.EndDate != nil && e.EndDate.After(start) {
		writeCalendarTime(w, "DTEND", *e.EndDate, loc)
	}
	// A cancelled Event says so in its title too: not every client shows
	// STATUS:CANCELLED.
	summary := e.Name
	if e.Status == StatusCancelled {
		summary = calendarCancelledPrefix + summary
	}
	w.Line("SUMMARY", ical.Text(summary))
	if description := calendarDescription(e); description != "" {
		w.Line("DESCRIPTION", ical.Text(description))
	}
	if location := calendarLocation(e); location != "" {
		w.Line("LOCATION", ical.Text(location))
	}
	if e.LocationLat != nil && e.LocationLng != nil {
		w.Line("GEO", strconv.FormatFloat(*e.LocationLat, 'f', 6, 64)+";"+strconv.FormatFloat(*e.LocationLng, 'f', 6, 64))
	}
	status := "CONFIRMED"
	if e.Status == StatusCancelled {
		status = "CANCELLED"
	}
	w.Line("STATUS", status)
	if !e.CreatedAt.IsZero() {
		w.Line("CREATED", ical.UTC(e.CreatedAt))
	}
	if !e.UpdatedAt.IsZero() {
		w.Line("LAST-MODIFIED", ical.UTC(e.UpdatedAt))
	}
	w.End("VEVENT")
}

// writeCalendarTime writes t as Istanbul's local time with its TZID, or in
// UTC when Go places it at another offset than the VTIMEZONE's.
func writeCalendarTime(w *ical.Writer, name string, t time.Time, loc *time.Location) {
	if loc != nil {
		local := t.In(loc)
		if _, offset := local.Zone(); offset == calendarOffset {
			w.Line(name+";TZID="+CalendarTimeZone, ical.Local(local))
			return
		}
	}
	w.Line(name, ical.UTC(t))
}

// calendarDescription is the Event's description, its cancellation first
// and its organizers last, as the site names them (organizer.Name and
// CoNames: never a helper team).
func calendarDescription(e Event) string {
	parts := make([]string, 0, 4)
	if e.Status == StatusCancelled {
		cancelled := "İptal edildi."
		if reason := strings.TrimSpace(e.CancelReason); reason != "" {
			cancelled = "İptal edildi: " + reason
		}
		parts = append(parts, cancelled)
	}
	if description := strings.TrimSpace(e.Description); description != "" {
		parts = append(parts, description)
	}
	organizers := "Düzenleyen: " + organizer.Name(e.OwnerTeam)
	if co := organizer.CoNames(PublicCoOrganizerTeams(e)); co != "" {
		organizers += "\nOrtak düzenleyen: " + co
	}
	parts = append(parts, organizers)
	return strings.Join(parts, "\n\n")
}

// calendarLocation is the place's name and its address.
func calendarLocation(e Event) string {
	name, address := strings.TrimSpace(e.Location), strings.TrimSpace(e.LocationAddress)
	switch {
	case name == "":
		return address
	case address == "" || strings.EqualFold(name, address):
		return name
	default:
		return name + ", " + address
	}
}
