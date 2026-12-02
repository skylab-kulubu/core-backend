package event_test

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ical/icaltest"
)

// calendarSample is the sample feed's Events: a club Event with an end,
// a place and a point; a team's cancelled one with a Co-organizer and a
// helper team; one without an end; one without a start (left out).
func calendarSample() []event.Event {
	at := func(s string) *time.Time {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			panic(err)
		}
		return &t
	}
	lat, lng := 41.026567, 28.889795
	created, updated := *at("2026-11-01T09:00:00Z"), *at("2026-11-20T12:30:00Z")
	return []event.Event{
		{
			ID: uuid.MustParse("6f1c2a52-6d1b-4b8e-9a51-2f7f2b9f0a01"), Name: "SKY LAB Tanışma; Kahvaltı, Sohbet",
			Description: "Yeni üyelerle tanışıyoruz.\nHerkes davetli.", Location: "YTÜ Davutpaşa",
			LocationAddress: "Davutpaşa Kampüsü, Esenler", LocationLat: &lat, LocationLng: &lng,
			StartDate: at("2026-12-05T07:00:00Z"), EndDate: at("2026-12-05T10:00:00Z"),
			Status: event.StatusPublished, CreatedAt: created, UpdatedAt: updated,
		},
		{
			ID: uuid.MustParse("6f1c2a52-6d1b-4b8e-9a51-2f7f2b9f0a02"), Name: "Web Atölyesi", OwnerTeam: "WEBLAB",
			Location: "Online", StartDate: at("2026-12-10T16:00:00Z"), EndDate: at("2026-12-10T18:00:00Z"),
			Status: event.StatusCancelled, CancelReason: "Konuşmacı gelemiyor",
			CoOrganizers: []event.CoOrganizerTeam{
				{Code: "ARTLAB", Visibility: event.VisibilityCoOrganizer},
				{Code: "GECEKODU", Visibility: event.VisibilityHelper},
			},
			CreatedAt: created, UpdatedAt: updated,
		},
		{
			ID: uuid.MustParse("6f1c2a52-6d1b-4b8e-9a51-2f7f2b9f0a03"), Name: "Uzun bir başlık:" + strings.Repeat(" İstanbul", 12),
			OwnerTeam: "YK", Location: "Online", StartDate: at("2026-12-20T17:30:00Z"),
			Status: event.StatusPublished, CreatedAt: created, UpdatedAt: updated,
		},
		{
			ID: uuid.MustParse("6f1c2a52-6d1b-4b8e-9a51-2f7f2b9f0a04"), Name: "Tarihsiz", Location: "YTÜ",
			Status: event.StatusPublished, CreatedAt: created, UpdatedAt: updated,
		},
	}
}

// The feed (docs/public-events.md) reads as RFC 5545 (testdata/
// public-events.ics is the sample the docs show): CRLF lines folded at 75
// octets, Istanbul's local times with their VTIMEZONE, a cancelled Event
// STATUS:CANCELLED, no Event without a start, and never a person or a
// helper team.
func TestCalendarFeed(t *testing.T) {
	t.Parallel()
	feed := event.Calendar(calendarSample(), event.CalendarName("", nil))
	cal, err := icaltest.Parse(feed)
	if err != nil {
		t.Fatalf("%v\n%s", err, feed)
	}
	if err := icaltest.Validate(cal); err != nil {
		t.Fatal(err)
	}
	sample, err := os.ReadFile("testdata/public-events.ics")
	if err != nil {
		t.Fatal(err)
	}
	// The sample is kept with LF line ends; the feed's are CRLF, which
	// Parse checked.
	if got := bytes.ReplaceAll(feed, []byte("\r\n"), []byte("\n")); !bytes.Equal(got, sample) {
		t.Fatalf("the feed is not the sample:\n%s", got)
	}
	if strings.Contains(string(feed), "GECEKODU") || strings.Contains(string(feed), "ORGANIZER") || strings.Contains(string(feed), "ATTENDEE") {
		t.Fatal("a helper team or a person in the feed")
	}
	events := cal.Children("VEVENT")
	if len(events) != 3 {
		t.Fatalf("%d VEVENTs, want 3 (no undated one)", len(events))
	}
	want := []struct {
		uid, start, end, status string
	}{
		{"6f1c2a52-6d1b-4b8e-9a51-2f7f2b9f0a01@yildizskylab.com", "20261205T100000", "20261205T130000", "CONFIRMED"},
		{"6f1c2a52-6d1b-4b8e-9a51-2f7f2b9f0a02@yildizskylab.com", "20261210T190000", "20261210T210000", "CANCELLED"},
		{"6f1c2a52-6d1b-4b8e-9a51-2f7f2b9f0a03@yildizskylab.com", "20261220T203000", "", "CONFIRMED"},
	}
	for i, ev := range events {
		uid, _ := ev.One("UID")
		start, _ := ev.One("DTSTART")
		status, _ := ev.One("STATUS")
		end := ""
		if p, ok := ev.One("DTEND"); ok {
			end = p.Value
			if p.Params["TZID"][0] != "Europe/Istanbul" {
				t.Errorf("%s: DTEND %v", uid.Value, p.Params)
			}
		}
		if uid.Value != want[i].uid || start.Value != want[i].start || start.Params["TZID"][0] != "Europe/Istanbul" ||
			end != want[i].end || status.Value != want[i].status {
			t.Errorf("VEVENT %d: %s %s %v %s %s", i, uid.Value, start.Value, start.Params, end, status.Value)
		}
	}
	description, _ := events[1].One("DESCRIPTION")
	text, err := icaltest.Text(description.Value)
	if err != nil || text != "İptal edildi: Konuşmacı gelemiyor\n\nDüzenleyen: WEBLAB\nOrtak düzenleyen: ARTLAB" {
		t.Fatalf("description %q %v", text, err)
	}
	for i, want := range []string{"SKY LAB Tanışma; Kahvaltı, Sohbet", "İPTAL: Web Atölyesi"} {
		summary, _ := events[i].One("SUMMARY")
		if text, _ := icaltest.Text(summary.Value); text != want {
			t.Fatalf("summary %q, want %q", text, want)
		}
	}
	if geo, _ := events[0].One("GEO"); geo.Value != "41.026567;28.889795" {
		t.Fatalf("geo %q", geo.Value)
	}
	if name, _ := cal.One("X-WR-CALNAME"); name.Value != "SKY LAB Etkinlikleri" {
		t.Fatalf("name %q", name.Value)
	}
}

// A feed without an Event is still a calendar: its VTIMEZONE is its
// component.
func TestCalendarFeedEmpty(t *testing.T) {
	t.Parallel()
	feed := event.Calendar(nil, event.CalendarName("YOKBOYLEEKIP", nil))
	cal, err := icaltest.Parse(feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := icaltest.Validate(cal); err != nil {
		t.Fatal(err)
	}
	if len(cal.Children("VEVENT")) != 0 || len(cal.Children("VTIMEZONE")) != 1 {
		t.Fatalf("%s", feed)
	}
	if name, _ := cal.One("X-WR-CALNAME"); name.Value != "SKY LAB Etkinlikleri" {
		t.Fatalf("name %q", name.Value)
	}
}

// The feed's name names a team only when core knows its code (an Event of
// the feed names it outside the panel, or it has a Turkish name): any other
// ?team= is never written into the feed.
func TestCalendarName(t *testing.T) {
	t.Parallel()
	sample := calendarSample()
	for team, want := range map[string]string{
		"":                    "SKY LAB Etkinlikleri",
		"WEBLAB":              "WEBLAB Etkinlikleri",
		" ARTLAB ":            "ARTLAB Etkinlikleri",
		"YK":                  "SKY LAB Etkinlikleri",
		"GECEKODU":            "SKY LAB Etkinlikleri",
		"YOKBOYLE":            "SKY LAB Etkinlikleri",
		"<b>Sahte</b>\r\nX:1": "SKY LAB Etkinlikleri",
	} {
		if got := event.CalendarName(team, sample); got != want {
			t.Errorf("%q: %q, want %q", team, got, want)
		}
	}
}
