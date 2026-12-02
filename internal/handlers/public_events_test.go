package handlers

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ical/icaltest"
)

// publicEventsFixture writes the Events the public reads are checked on to
// a memory store: an ended one with every person and private field an
// Event can carry (door staff, a Co-organizer person, a helper team, the
// attendee and ticket notes), an ended cancelled one, an ended draft, an
// archived one and one still to come.
type publicEventsFixture struct {
	svc                     event.Service
	ended, cancelled, later uuid.UUID
	// people are the person ids the Events carry, which no public answer
	// may.
	people []uuid.UUID
}

func newPublicEventsFixture(t *testing.T) publicEventsFixture {
	t.Helper()
	ctx := context.Background()
	store := event.NewMemoryStore()
	now := time.Now().UTC()
	at := func(d time.Duration) *time.Time {
		v := now.Add(d)
		return &v
	}
	f := publicEventsFixture{people: []uuid.UUID{uuid.New(), uuid.New()}}
	note, ticketNote := "Wi-Fi şifresi: gizli123", "WhatsApp grubu: gizli-link"
	ended, err := store.Create(ctx, event.Event{
		Name: "Geçmiş Atölye", Location: "YTÜ", OwnerTeam: "WEBLAB",
		StartDate: at(-48 * time.Hour), EndDate: at(-46 * time.Hour),
		DoorStaffIDs: []uuid.UUID{f.people[0]}, AttendeeNote: &note, TicketNote: &ticketNote,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetCoOrganizers(ctx, event.CoOrganizersWrite{EventID: ended.ID, OwnerTeam: "WEBLAB",
		Teams: []event.CoOrganizerTeam{
			{Code: "ARTLAB", Management: event.ManagementLeaders, Visibility: event.VisibilityCoOrganizer},
			{Code: "GECEKODU", Management: event.ManagementLeaders, Visibility: event.VisibilityHelper},
		},
		People: []uuid.UUID{f.people[1]},
	}); err != nil {
		t.Fatal(err)
	}
	cancelled, err := store.Create(ctx, event.Event{Name: "İptal Konferans", Location: "YTÜ", OwnerTeam: "ARTLAB",
		StartDate: at(-72 * time.Hour), Status: event.StatusCancelled, CancelReason: "Hava"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(ctx, event.Event{Name: "Taslak", Location: "YTÜ", OwnerTeam: "WEBLAB",
		StartDate: at(-24 * time.Hour), EndDate: at(-23 * time.Hour), Status: event.StatusDraft}); err != nil {
		t.Fatal(err)
	}
	archived, err := store.Create(ctx, event.Event{Name: "Silinmiş", Location: "YTÜ", OwnerTeam: "WEBLAB",
		StartDate: at(-30 * time.Hour), EndDate: at(-29 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Archive(ctx, archived.ID, nil); err != nil {
		t.Fatal(err)
	}
	later, err := store.Create(ctx, event.Event{Name: "Yaklaşan", Location: "YTÜ", OwnerTeam: "WEBLAB",
		StartDate: at(48 * time.Hour), EndDate: at(50 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	f.svc = event.NewService(store, authz.NewAuthorizer(authz.DefaultPolicy()))
	f.ended, f.cancelled, f.later = ended.ID, cancelled.ID, later.ID
	return f
}

// publicEventsApp serves the Event list and the calendar feed of svc to
// ident (none for signed out).
func publicEventsApp(t *testing.T, ident authn.Identity, svc event.Service) *fiber.App {
	t.Helper()
	app := eventServiceApp(t, ident, svc)
	app.Get("/v1/public/events.ics", NewEventHandler(svc).Calendar)
	return app
}

type publicAnswer struct {
	status int
	header func(string) string
	raw    string
}

func publicGet(t *testing.T, app *fiber.App, path string) publicAnswer {
	t.Helper()
	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, path, nil))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return publicAnswer{status: resp.StatusCode, header: resp.Header.Get, raw: string(raw)}
}

// noPrivateData fails when a public answer carries a person, a helper team,
// the notes or the editors' fields (docs/public-events.md).
func (f publicEventsFixture) noPrivateData(t *testing.T, what, raw string) {
	t.Helper()
	for _, secret := range []string{
		"GECEKODU", "gizli123", "gizli-link", "doorStaffIds", "coOrganizerIds", "\"coOrganizers\"", "attendeeNote",
		"ticketNote", "ticketCount", "waitlistCount", "viewer", "publishedBy", "cancelledBy", "archivedBy",
		f.people[0].String(), f.people[1].String(),
	} {
		if strings.Contains(raw, secret) {
			t.Errorf("%s carries %q", what, secret)
		}
	}
}

// GET /v1/events?period=past (docs/public-events.md): the ended Events
// anyone may see, newest first, a cancelled one with status cancelled,
// never a draft, an archived or a coming one; the same public view to who
// is signed in; cacheable; no person and no helper team. The signed-out
// list without period stays the active Events.
func TestPastEventsList(t *testing.T) {
	t.Parallel()
	f := newPublicEventsFixture(t)
	for _, ident := range []authn.Identity{{}, yk()} {
		got := publicGet(t, publicEventsApp(t, ident, f.svc), "/v1/events?period=past")
		if got.status != fiber.StatusOK || got.header("Cache-Control") != PublicEventsCacheControl {
			t.Fatalf("%d %q %s", got.status, got.header("Cache-Control"), got.raw)
		}
		var page struct {
			Items []map[string]any `json:"items"`
			Next  *string          `json:"next"`
		}
		if err := json.Unmarshal([]byte(got.raw), &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 2 || page.Next != nil ||
			page.Items[0]["id"] != f.ended.String() || page.Items[0]["status"] != "published" ||
			page.Items[1]["id"] != f.cancelled.String() || page.Items[1]["status"] != "cancelled" || page.Items[1]["cancelReason"] != "Hava" {
			t.Fatalf("%s", got.raw)
		}
		first := page.Items[0]
		if first["organizerName"] != "WEBLAB" || first["coOrganizerNames"] != "ARTLAB" || first["location"] != "YTÜ" ||
			first["startDate"] == nil || first["endDate"] == nil || first["active"] != false {
			t.Fatalf("the ended Event: %v", first)
		}
		if teams, _ := first["coOrganizerTeams"].([]any); !slices.Equal(teams, []any{"ARTLAB"}) {
			t.Fatalf("coOrganizerTeams %v", first["coOrganizerTeams"])
		}
		f.noPrivateData(t, "the past list", got.raw)
	}

	public := publicEventsApp(t, authn.Identity{}, f.svc)
	active := publicGet(t, public, "/v1/events")
	var list []map[string]any
	if err := json.Unmarshal([]byte(active.raw), &list); err != nil {
		t.Fatal(err)
	}
	if active.status != fiber.StatusOK || len(list) != 1 || list[0]["id"] != f.later.String() || active.header("Cache-Control") != "" {
		t.Fatalf("the signed-out list changed: %d %q %s", active.status, active.header("Cache-Control"), active.raw)
	}
}

// The past list's filters: an unknown team is an empty page, not 404; a
// helper team names no Event; the panel's filters, a period other than
// past, a Season that is not an id, a cursor no page gave and a limit
// below 1 are 400 event_list_filter_invalid; a limit above 50 is 50.
func TestPastEventsListFilters(t *testing.T) {
	t.Parallel()
	f := newPublicEventsFixture(t)
	app := publicEventsApp(t, authn.Identity{}, f.svc)
	items := func(query string) int {
		t.Helper()
		got := publicGet(t, app, "/v1/events?period=past"+query)
		var page struct {
			Items []any `json:"items"`
		}
		if got.status != fiber.StatusOK || json.Unmarshal([]byte(got.raw), &page) != nil {
			t.Fatalf("%s: %d %s", query, got.status, got.raw)
		}
		return len(page.Items)
	}
	for query, want := range map[string]int{
		"&team=WEBLAB":                1,
		"&team=ARTLAB":                2,
		"&team=GECEKODU":              0,
		"&team=YOKBOYLE":              0,
		"&season=" + uuid.NewString(): 0,
		"&limit=1":                    1,
		"&limit=500":                  2,
		"&lifecycle=current&drafts=exclude&managed=false": 2,
	} {
		if got := items(query); got != want {
			t.Errorf("%s: %d Events, want %d", query, got, want)
		}
	}
	for _, query := range []string{
		"?period=future", "?period=past&managed=true", "?period=past&drafts=include", "?period=past&active=true",
		"?period=past&ownerTeam=WEBLAB", "?period=past&lifecycle=inactive", "?period=past&season=2026",
		"?period=past&before=bozuk", "?period=past&limit=0", "?period=past&limit=on",
	} {
		got := publicGet(t, app, "/v1/events"+query)
		if got.status != fiber.StatusBadRequest || !strings.Contains(got.raw, eventListFilterInvalid) {
			t.Errorf("%s: %d %s", query, got.status, got.raw)
		}
	}
}

// GET /v1/public/events.ics: RFC 5545 with the Events not ended and those
// ended lately, a cancelled one STATUS:CANCELLED, never a draft or an
// archived one, no person and no helper team; cacheable; an unknown team
// a calendar without Events, a Season that is not an id 400.
func TestPublicEventsCalendar(t *testing.T) {
	t.Parallel()
	f := newPublicEventsFixture(t)
	app := publicEventsApp(t, authn.Identity{}, f.svc)
	got := publicGet(t, app, "/v1/public/events.ics")
	if got.status != fiber.StatusOK || got.header("Content-Type") != "text/calendar; charset=utf-8" ||
		got.header("Cache-Control") != PublicEventsCacheControl {
		t.Fatalf("%d %q %q", got.status, got.header("Content-Type"), got.header("Cache-Control"))
	}
	cal, err := icaltest.Parse([]byte(got.raw))
	if err != nil {
		t.Fatalf("%v\n%s", err, got.raw)
	}
	if err := icaltest.Validate(cal); err != nil {
		t.Fatal(err)
	}
	status := map[string]string{}
	for _, ev := range cal.Children("VEVENT") {
		uid, _ := ev.One("UID")
		s, _ := ev.One("STATUS")
		status[uid.Value] = s.Value
	}
	want := map[string]string{
		f.cancelled.String() + "@yildizskylab.com": "CANCELLED",
		f.ended.String() + "@yildizskylab.com":     "CONFIRMED",
		f.later.String() + "@yildizskylab.com":     "CONFIRMED",
	}
	if len(status) != len(want) {
		t.Fatalf("%v", status)
	}
	for uid, s := range want {
		if status[uid] != s {
			t.Errorf("%s: %q, want %q", uid, status[uid], s)
		}
	}
	f.noPrivateData(t, "the calendar", got.raw)
	if strings.Contains(got.raw, "ORGANIZER") || strings.Contains(got.raw, "ATTENDEE") {
		t.Fatal("a person property in the calendar")
	}

	unknown := publicGet(t, app, "/v1/public/events.ics?team=YOKBOYLE")
	if unknown.status != fiber.StatusOK || strings.Contains(unknown.raw, "BEGIN:VEVENT") || strings.Contains(unknown.raw, "YOKBOYLE") {
		t.Fatalf("unknown team: %d %s", unknown.status, unknown.raw)
	}
	weblab := publicGet(t, app, "/v1/public/events.ics?team=WEBLAB")
	if !strings.Contains(weblab.raw, "\r\nX-WR-CALNAME:WEBLAB Etkinlikleri\r\n") {
		t.Fatalf("team=WEBLAB: %s", weblab.raw)
	}
	if bad := publicGet(t, app, "/v1/public/events.ics?season=2026"); bad.status != fiber.StatusBadRequest {
		t.Fatalf("season=2026: %d", bad.status)
	}
}
