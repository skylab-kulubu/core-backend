package event_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
)

// publicReads are the Events the public reads are checked on, by name.
type publicReads struct {
	ids map[string]uuid.UUID
}

func (r publicReads) names(t *testing.T, events []event.Event) []string {
	t.Helper()
	byID := make(map[uuid.UUID]string, len(r.ids))
	for name, id := range r.ids {
		byID[id] = name
	}
	out := make([]string, 0, len(events))
	for _, e := range events {
		name, ok := byID[e.ID]
		if !ok {
			t.Fatalf("an Event the test did not write: %s", e.ID)
		}
		out = append(out, name)
	}
	return out
}

// checkPublicReads writes the same Events to store and checks the past
// list and the calendar feed on it (docs/public-events.md): only published
// and cancelled Events, never a draft or an archived one; the past list the
// ended ones, newest first (by start, by end without one, then by id),
// paged by its cursor; the feed the dated ones not ended or ended within
// 90 days, by start; ?team= the Owner team or a Co-organizer shown
// outside the panel, never a helper team; ?season= the Season's.
// addSeason makes a Season the store can link.
func checkPublicReads(t *testing.T, store event.Store, addSeason func() uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	day := 24 * time.Hour
	at := func(d time.Duration) *time.Time {
		v := now.Add(d)
		return &v
	}
	season, other := addSeason(), uuid.New()
	// The two Events of the same start: the greater id comes first in the
	// past list, last in the feed.
	tieLow, tieHigh := uuid.MustParse("00000000-0000-4000-8000-000000000001"), uuid.MustParse("ffffffff-ffff-4fff-bfff-ffffffffffff")
	r := publicReads{ids: map[string]uuid.UUID{}}
	write := func(name string, e event.Event) event.Event {
		t.Helper()
		e.Name, e.Location = name, "YTÜ"
		if e.Status == "" {
			e.Status = event.StatusPublished
		}
		created, err := store.Create(ctx, e)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		r.ids[name] = created.ID
		return created
	}
	write("web", event.Event{OwnerTeam: "WEBLAB", StartDate: at(-10 * day), EndDate: at(-10*day + 2*time.Hour), SeasonID: &season})
	write("cancelled", event.Event{OwnerTeam: "ARTLAB", StartDate: at(-5 * day), Status: event.StatusCancelled})
	co := write("co", event.Event{OwnerTeam: "YK", StartDate: at(-20 * day), EndDate: at(-20*day + 3*time.Hour)})
	if _, err := store.SetCoOrganizers(ctx, event.CoOrganizersWrite{EventID: co.ID, OwnerTeam: "YK", Teams: []event.CoOrganizerTeam{
		{Code: "WEBLAB", Management: event.ManagementLeaders, Visibility: event.VisibilityCoOrganizer},
		{Code: "GECEKODU", Management: event.ManagementLeaders, Visibility: event.VisibilityHelper},
	}}); err != nil {
		t.Fatal(err)
	}
	write("old", event.Event{OwnerTeam: "WEBLAB", StartDate: at(-200 * day), EndDate: at(-200*day + time.Hour)})
	write("end only", event.Event{EndDate: at(-30 * day)})
	write("tie low", event.Event{ID: tieLow, OwnerTeam: "AIRLAB", StartDate: at(-15 * day)})
	write("tie high", event.Event{ID: tieHigh, OwnerTeam: "AIRLAB", StartDate: at(-15 * day)})
	write("draft", event.Event{OwnerTeam: "WEBLAB", StartDate: at(-3 * day), EndDate: at(-3*day + time.Hour), Status: event.StatusDraft})
	archived := write("archived", event.Event{OwnerTeam: "WEBLAB", StartDate: at(-4 * day), EndDate: at(-4*day + time.Hour)})
	if err := store.Archive(ctx, archived.ID, nil); err != nil {
		t.Fatal(err)
	}
	write("ongoing", event.Event{OwnerTeam: "WEBLAB", StartDate: at(-time.Hour), EndDate: at(time.Hour)})
	write("future", event.Event{OwnerTeam: "WEBLAB", StartDate: at(5 * day), EndDate: at(5*day + 2*time.Hour)})
	write("future cancelled", event.Event{OwnerTeam: "ARTLAB", StartDate: at(10 * day), Status: event.StatusCancelled})
	write("undated", event.Event{OwnerTeam: "WEBLAB"})

	svc := event.NewService(store, authz.NewAuthorizer(authz.DefaultPolicy()))
	pages := func(q event.PastQuery) [][]string {
		t.Helper()
		var out [][]string
		for range 10 {
			page, err := svc.ListPast(ctx, q)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, r.names(t, page.Items))
			if page.Next == "" {
				return out
			}
			if q.Before, err = event.ParsePastCursor(page.Next); err != nil {
				t.Fatal(err)
			}
		}
		t.Fatal("more than 10 pages")
		return nil
	}
	join := func(pages [][]string) string {
		parts := make([]string, len(pages))
		for i, p := range pages {
			parts[i] = strings.Join(p, ", ")
		}
		return strings.Join(parts, " | ")
	}
	for name, c := range map[string]struct {
		q    event.PastQuery
		want string
	}{
		"all":            {event.PastQuery{}, "cancelled, web, tie high, tie low, co, end only, old"},
		"pages of 2":     {event.PastQuery{Limit: 2}, "cancelled, web | tie high, tie low | co, end only | old"},
		"pages of 3":     {event.PastQuery{Limit: 3}, "cancelled, web, tie high | tie low, co, end only | old"},
		"WEBLAB":         {event.PastQuery{Team: "WEBLAB"}, "web, co, old"},
		"WEBLAB, 1 each": {event.PastQuery{Team: "WEBLAB", Limit: 1}, "web | co | old"},
		"a helper team":  {event.PastQuery{Team: "GECEKODU"}, ""},
		"unknown team":   {event.PastQuery{Team: "YOKBOYLE"}, ""},
		"the Season":     {event.PastQuery{SeasonID: &season}, "web"},
		"another Season": {event.PastQuery{SeasonID: &other}, ""},
	} {
		if got := join(pages(c.q)); got != c.want {
			t.Errorf("past, %s: %q, want %q", name, got, c.want)
		}
	}

	// The page answers the public view: a helper team is never named.
	page, err := svc.ListPast(ctx, event.PastQuery{Team: "WEBLAB"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(page.Items)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "GECEKODU") || strings.Contains(string(raw), "coOrganizers\"") {
		t.Fatalf("a helper team or the Co-organizer lists in a public page: %s", raw)
	}
	if got := page.Items[1].CoOrganizerTeams; len(got) != 1 || got[0] != "WEBLAB" {
		t.Fatalf("co: coOrganizerTeams %v", got)
	}

	for name, c := range map[string]struct {
		q    event.CalendarQuery
		want string
	}{
		"all":           {event.CalendarQuery{}, "co, tie low, tie high, web, cancelled, ongoing, future, future cancelled"},
		"WEBLAB":        {event.CalendarQuery{Team: "WEBLAB"}, "co, web, ongoing, future"},
		"a helper team": {event.CalendarQuery{Team: "GECEKODU"}, ""},
		"the Season":    {event.CalendarQuery{SeasonID: &season}, "web"},
	} {
		events, err := svc.ListCalendar(ctx, c.q)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(r.names(t, events), ", "); got != c.want {
			t.Errorf("calendar, %s: %q, want %q", name, got, c.want)
		}
	}
	// Beyond its bound the feed keeps the Events not ended, the nearest
	// first, then the latest ended ones; it is still ordered by start.
	for limit, want := range map[int]string{
		2: "ongoing, future",
		4: "cancelled, ongoing, future, future cancelled",
		5: "web, cancelled, ongoing, future, future cancelled",
	} {
		events, err := store.ListCalendar(ctx, event.CalendarQuery{}, limit)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(r.names(t, events), ", "); got != want {
			t.Errorf("calendar, at most %d: %q, want %q", limit, got, want)
		}
	}
}

func TestPublicReadsMemory(t *testing.T) {
	t.Parallel()
	checkPublicReads(t, event.NewMemoryStore(), uuid.New)
}

// A cursor no page gave out is refused.
func TestPastCursor(t *testing.T) {
	t.Parallel()
	for _, token := range []string{"x", "bm90LWEtY3Vyc29y", "MTIzLm5vdC1hLXV1aWQ", "MTIzLjAwMDAwMDAwLTAwMDAtMDAwMC0wMDAwLTAwMDAwMDAwMDAwMA"} {
		if _, err := event.ParsePastCursor(token); err == nil {
			t.Errorf("%q accepted", token)
		}
	}
}
