package httpx_test

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/attendancedisplay"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/doorqr"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

const displaysRoute = "/events/{id}/attendance-displays"

type displayEnv struct {
	app            *fiber.App
	keys           *testauth.Bundle
	yk, staff      string
	path           string
	eventID, dayID string
	sessionID      string
	staffID        uuid.UUID
	events         *event.MemoryStore
	store          attendancedisplay.Store
}

// newDisplayEnv is an Event under way with one Session on now, its door
// staff, and the door in qr mode with room for two on a display token.
func newDisplayEnv(t *testing.T) displayEnv {
	t.Helper()
	keys := testauth.New(t)
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	events, users := event.NewMemoryStore(), user.NewMemoryStore()
	gate := doorqr.NewGate([]byte("assembled door qr key, assembled"), doorqr.Config{Mode: doorqr.ModeQR, DisplayMaxUses: 2})
	tickets := ticket.NewService(ticket.NewMemoryStore(), events, az, gate)
	store := attendancedisplay.NewMemoryStore()
	displays := &attendancedisplay.Service{
		Store: store, Events: events, Door: tickets.(ticket.DoorEvents), Gate: gate,
		People: users.Accounts, URL: "https://yildizskylab.com/ekran/{key}", Metrics: &attendancedisplay.Metrics{},
	}
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	deps.Events = event.NewService(events, az)
	deps.Tickets = tickets
	deps.AttendanceDisplays, deps.AttendanceDisplayMetrics = displays, displays.Metrics
	e := displayEnv{app: httpx.New(deps), keys: keys, yk: groupToken(t, keys, ykSub, "/UYELER/YK"), events: events, store: store}

	now := time.Now().UTC().Truncate(time.Second)
	staffID := uuid.New()
	if _, _, err := users.Upsert(t.Context(), user.User{ID: staffID, FirstName: "Ada", LastName: "Lovelace", Email: "ada@example.com"}); err != nil {
		t.Fatal(err)
	}
	ev, err := events.Create(t.Context(), event.Event{
		Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB", Status: event.StatusPublished, DoorStaffIDs: []uuid.UUID{staffID},
		StartDate: new(now.Add(-time.Hour)), EndDate: new(now.Add(3 * time.Hour)),
	})
	if err != nil {
		t.Fatal(err)
	}
	day, err := events.CreateDay(t.Context(), event.Day{EventID: ev.ID, Name: "Gün"})
	if err != nil {
		t.Fatal(err)
	}
	e.staff = groupToken(t, keys, staffID.String(), "/UYELER/ARGE/GAMELAB")
	e.staffID = staffID
	e.eventID, e.dayID = ev.ID.String(), day.ID.String()
	e.path = "/v1/events/" + e.eventID + "/attendance-displays"
	e.sessionID = e.session(t, "Açılış", now.Add(-time.Hour), now.Add(time.Hour))
	return e
}

func (e displayEnv) session(t *testing.T, title string, start, end time.Time) string {
	t.Helper()
	return doorQREnv{app: e.app, yk: e.yk, dayID: e.dayID}.titledSession(t, title, start, end)
}

func (e doorQREnv) titledSession(t *testing.T, title string, start, end time.Time) string {
	t.Helper()
	sess := sendJSON(t, e.app, e.yk, fiber.MethodPost, "/v1/sessions",
		`{"eventDayId":"`+e.dayID+`","title":"`+title+`","speakerName":"Ada","sessionType":"PRESENTATION","startTime":"`+
			start.Format(time.RFC3339)+`","endTime":"`+end.Format(time.RFC3339)+`"}`)
	if sess.status != fiber.StatusCreated {
		t.Fatalf("session %d %v", sess.status, sess.body)
	}
	return sess.body["id"].(string)
}

// open makes a link as the door staff and answers its id and its screen's
// path.
func (e displayEnv) open(t *testing.T, body string) (id, current string) {
	t.Helper()
	made := sendJSON(t, e.app, e.staff, fiber.MethodPost, e.path, body)
	address, _ := made.body["url"].(string)
	key, ok := strings.CutPrefix(address, "https://yildizskylab.com/ekran/")
	if made.status != fiber.StatusCreated || !ok || !ticket.ValidAccessKey(key) {
		t.Fatalf("create %d %v", made.status, made.body)
	}
	return made.body["id"].(string), "/v1/attendance-displays/" + key + "/current"
}

// Door staff open a link; the screen shows its QR without a sign-in, and
// the QR takes a member and a guest, up to the attendance cap.
func TestAttendanceDisplayShowsAQRThatChecksIn(t *testing.T) {
	t.Parallel()
	e := newDisplayEnv(t)
	id, current := e.open(t, `{"label":" Perde ","ttlSeconds":180}`)

	shown := sendJSON(t, e.app, "", fiber.MethodGet, current, "")
	if shown.status != fiber.StatusOK || shown.body["state"] != "active" || shown.body["sessionId"] != e.sessionID ||
		shown.body["sessionTitle"] != "Açılış" || shown.body["refreshAfterSeconds"] != float64(45) {
		t.Fatalf("current %d %v", shown.status, shown.body)
	}
	address, _ := shown.body["url"].(string)
	_, token, ok := strings.Cut(address, "dq=")
	if svg, _ := shown.body["svg"].(string); !ok || !strings.HasPrefix(svg, "<svg") {
		t.Fatalf("no QR: %v", shown.body)
	}

	for _, person := range []string{"ada", "grace"} {
		applied := sendJSON(t, e.app, e.yk, fiber.MethodPost, "/v1/events/"+e.eventID+"/applications/guest",
			`{"firstName":"`+person+`","lastName":"L","email":"`+person+`@example.com"}`)
		if applied.status != fiber.StatusCreated && applied.status != fiber.StatusOK {
			t.Fatalf("guest apply %d %v", applied.status, applied.body)
		}
	}
	if applied := sendJSON(t, e.app, e.yk, fiber.MethodPost, "/v1/events/"+e.eventID+"/applications/me", ""); applied.status != fiber.StatusCreated {
		t.Fatalf("apply %d %v", applied.status, applied.body)
	}
	session := "/v1/sessions/" + e.sessionID
	if got := sendJSON(t, e.app, e.yk, fiber.MethodPost, session+"/check-in/me", `{"doorToken":"`+token+`"}`); got.status != fiber.StatusCreated {
		t.Fatalf("member %d %v", got.status, got.body)
	}
	guests := doorQREnv{app: e.app, sessionID: e.sessionID}
	if status, code := guests.guest(t, "", `{"email":"ada@example.com","doorToken":"`+token+`"}`); status != fiber.StatusCreated {
		t.Fatalf("guest %d %s", status, code)
	}
	if status, code := guests.guest(t, "", `{"email":"grace@example.com","doorToken":"`+token+`"}`); status == fiber.StatusCreated {
		t.Fatalf("past the attendance cap: %d %s", status, code)
	}

	// The list tells who made it and that a screen asked; never the address.
	listed := sendJSON(t, e.app, e.staff, fiber.MethodGet, e.path, "")
	items, _ := listed.body["items"].([]any)
	if listed.status != fiber.StatusOK || len(items) != 1 {
		t.Fatalf("list %d %v", listed.status, listed.body)
	}
	item := items[0].(map[string]any)
	if item["id"] != id || item["label"] != "Perde" || item["lastSeenAt"] == nil || item["expiresAt"] == nil || item["url"] != nil ||
		item["createdBy"] != e.staffID.String() || item["createdByName"] != "Ada Lovelace" {
		t.Fatalf("listed %v", item)
	}

	// Taken back: the next ask gets no QR.
	if got := sendJSON(t, e.app, e.staff, fiber.MethodDelete, e.path+"/"+id, ""); got.status != fiber.StatusNoContent {
		t.Fatalf("revoke %d %v", got.status, got.body)
	}
	gone := sendJSON(t, e.app, "", fiber.MethodGet, current, "")
	if gone.status != fiber.StatusOK || gone.body["state"] != "revoked" || gone.body["url"] != nil || gone.body["svg"] != nil || gone.body["sessionId"] != nil {
		t.Fatalf("revoked %d %v", gone.status, gone.body)
	}

	resp, err := testFromInside(e.app, httptest.NewRequest(fiber.MethodGet, "/v1/metrics", nil))
	if err != nil {
		t.Fatal(err)
	}
	text, _ := io.ReadAll(resp.Body)
	for _, want := range []string{"skylab_attendance_display_mints_total 1\n", "skylab_attendance_displays_open 1\n"} {
		if !strings.Contains(string(text), want) {
			t.Errorf("metrics miss %q", want)
		}
	}
}

// Who may show a door QR makes and revokes links; DK reads them; a member
// does neither; another Event's link is not there.
func TestAttendanceDisplayAuthority(t *testing.T) {
	t.Parallel()
	e := newDisplayEnv(t)
	id, _ := e.open(t, `{"label":"Perde"}`)
	lead := groupToken(t, e.keys, uuid.NewString(), "/UYELER/ARGE/WEBLAB/LIDERLER")
	dk := groupToken(t, e.keys, uuid.NewString(), "/UYELER/DK")
	member := groupToken(t, e.keys, memberSub, "/UYELER/ARGE/WEBLAB")
	for name, tc := range map[string]struct {
		token              string
		make, list, revoke int
	}{
		"yk":     {e.yk, fiber.StatusCreated, fiber.StatusOK, fiber.StatusNoContent},
		"staff":  {e.staff, fiber.StatusCreated, fiber.StatusOK, fiber.StatusNoContent},
		"leader": {lead, fiber.StatusCreated, fiber.StatusOK, fiber.StatusNoContent},
		"dk":     {dk, fiber.StatusForbidden, fiber.StatusOK, fiber.StatusForbidden},
		"member": {member, fiber.StatusForbidden, fiber.StatusForbidden, fiber.StatusForbidden},
		"nobody": {"", fiber.StatusUnauthorized, fiber.StatusUnauthorized, fiber.StatusUnauthorized},
	} {
		if got := sendJSON(t, e.app, tc.token, fiber.MethodPost, e.path, `{"label":"Salon"}`); got.status != tc.make {
			t.Errorf("%s make: %d %v, want %d", name, got.status, got.body, tc.make)
		}
		if got := sendJSON(t, e.app, tc.token, fiber.MethodGet, e.path, ""); got.status != tc.list {
			t.Errorf("%s list: %d, want %d", name, got.status, tc.list)
		}
		if got := sendJSON(t, e.app, tc.token, fiber.MethodDelete, e.path+"/"+id, ""); got.status != tc.revoke {
			t.Errorf("%s revoke: %d, want %d", name, got.status, tc.revoke)
		}
	}
	other := newDisplayEnv(t)
	if got := sendJSON(t, other.app, groupToken(t, other.keys, ykSub, "/UYELER/YK"), fiber.MethodDelete, other.path+"/"+id, ""); got.status != fiber.StatusNotFound {
		t.Errorf("another event's link: %d", got.status)
	}
}

// Two halls at once: the clock link asks for a pick, the pinned one shows
// its hall's QR.
func TestAttendanceDisplayOverlapNeedsAPinnedLink(t *testing.T) {
	t.Parallel()
	e := newDisplayEnv(t)
	now := time.Now().UTC()
	hall := e.session(t, "Salon B", now.Add(-time.Minute), now.Add(time.Hour))
	_, clock := e.open(t, `{"label":"Saat"}`)
	_, pinned := e.open(t, `{"label":"Salon B","sessionId":"`+hall+`"}`)
	if got := sendJSON(t, e.app, "", fiber.MethodGet, clock, ""); got.body["state"] != "overlap_pick_needed" || got.body["url"] != nil {
		t.Fatalf("clock %v", got.body)
	}
	if got := sendJSON(t, e.app, "", fiber.MethodGet, pinned, ""); got.body["state"] != "active" || got.body["sessionId"] != hall {
		t.Fatalf("pinned %v", got.body)
	}
}

// The projector, OBS and a preview share a link: twenty asks a minute, the
// next one refused, another link's screen not.
func TestAttendanceDisplayIsBudgetedPerLink(t *testing.T) {
	t.Parallel()
	e := newDisplayEnv(t)
	_, first := e.open(t, `{"label":"Bir"}`)
	_, second := e.open(t, `{"label":"İki"}`)
	for i := range 20 {
		if got := sendJSON(t, e.app, "", fiber.MethodGet, first, ""); got.status != fiber.StatusOK {
			t.Fatalf("ask %d: %d", i+1, got.status)
		}
	}
	if got := sendJSON(t, e.app, "", fiber.MethodGet, first, ""); got.status != fiber.StatusTooManyRequests || got.body["code"] != "attendance_display_rate_limited" {
		t.Fatalf("past the budget %d %v", got.status, got.body)
	}
	if got := sendJSON(t, e.app, "", fiber.MethodGet, second, ""); got.status != fiber.StatusOK {
		t.Fatalf("another link %d", got.status)
	}
}

// A link is taken back whatever became of its Event, by who may work the
// door; no new one is made there.
func TestAttendanceDisplayIsRevokedInAClosedEvent(t *testing.T) {
	t.Parallel()
	e := newDisplayEnv(t)
	ctx, now := t.Context(), time.Now().UTC()
	dk := groupToken(t, e.keys, uuid.NewString(), "/UYELER/DK")
	for name, tc := range map[string]struct {
		status  event.Status
		end     time.Time
		archive bool
		reason  string
	}{
		"draft":     {event.StatusDraft, now.Add(time.Hour), false, "event_not_published"},
		"cancelled": {event.StatusCancelled, now.Add(time.Hour), false, "event_cancelled"},
		"ended":     {event.StatusPublished, now.Add(-72 * time.Hour), false, "event_ended"},
		"archived":  {event.StatusPublished, now.Add(time.Hour), true, "event_archived"},
	} {
		ev, err := e.events.Create(ctx, event.Event{
			Name: name, Location: "YTÜ", OwnerTeam: "WEBLAB", Status: tc.status, DoorStaffIDs: []uuid.UUID{e.staffID},
			StartDate: new(tc.end.Add(-2 * time.Hour)), EndDate: &tc.end,
		})
		if err != nil {
			t.Fatal(err)
		}
		if tc.archive {
			if err := e.events.Archive(ctx, ev.ID, nil); err != nil {
				t.Fatal(err)
			}
		}
		// Made while the Event was open.
		digest := attendancedisplay.Digest(name)
		link, err := e.store.Insert(ctx, attendancedisplay.Display{ID: uuid.New(), EventID: ev.ID, Label: "Perde", TTL: time.Minute}, digest)
		if err != nil {
			t.Fatal(err)
		}
		path := "/v1/events/" + ev.ID.String() + "/attendance-displays"
		if got := sendJSON(t, e.app, e.yk, fiber.MethodPost, path, `{"label":"Yeni"}`); got.status != fiber.StatusForbidden ||
			got.body["code"] != "event_closed" || got.body["reason"] != tc.reason {
			t.Errorf("%s make: %d %v", name, got.status, got.body)
		}
		if got := sendJSON(t, e.app, dk, fiber.MethodDelete, path+"/"+link.ID.String(), ""); got.status != fiber.StatusForbidden {
			t.Errorf("%s revoke by DK: %d %v", name, got.status, got.body)
		}
		token := e.staff
		if tc.status == event.StatusDraft {
			token = e.yk // a draft is not there for its door staff
		}
		if got := sendJSON(t, e.app, token, fiber.MethodDelete, path+"/"+link.ID.String(), ""); got.status != fiber.StatusNoContent {
			t.Errorf("%s revoke: %d %v", name, got.status, got.body)
		}
		if after, err := e.store.ByKey(ctx, digest); err != nil || after.RevokedAt == nil {
			t.Errorf("%s: not revoked: %+v %v", name, after, err)
		}
	}
}

// A Session without both times cannot be pinned: its QR would never close.
func TestAttendanceDisplayPinnedSessionNeedsTimes(t *testing.T) {
	t.Parallel()
	e := newDisplayEnv(t)
	for name, times := range map[string]string{
		"no times": "", "no end": `,"startTime":"` + time.Now().UTC().Format(time.RFC3339) + `"`,
	} {
		sess := sendJSON(t, e.app, e.yk, fiber.MethodPost, "/v1/sessions",
			`{"eventDayId":"`+e.dayID+`","title":"Saatsiz","speakerName":"Ada","sessionType":"PRESENTATION"`+times+`}`)
		if sess.status != fiber.StatusCreated {
			t.Fatalf("%s: session %d %v", name, sess.status, sess.body)
		}
		got := sendJSON(t, e.app, e.staff, fiber.MethodPost, e.path, `{"label":"Salon","sessionId":"`+sess.body["id"].(string)+`"}`)
		if got.status != fiber.StatusBadRequest || got.body["code"] != "session_times_required" {
			t.Errorf("%s: %d %v", name, got.status, got.body)
		}
	}
}

func TestOpenAPISampleAttendanceDisplays(t *testing.T) {
	e := newDisplayEnv(t)
	id, current := e.open(t, `{"label":"Perde"}`)
	call := func(token, method, path, body string, want int, route string) {
		t.Helper()
		resp := ticketsSampleCall(t, e.app, token, method, path, body)
		if strings.HasSuffix(route, "/current") {
			if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Referrer-Policy") != "no-referrer" {
				t.Errorf("%s headers %v", route, resp.Header)
			}
		}
		ticketsSampleStatus(t, method, route, resp, want)
	}
	call(e.staff, fiber.MethodPost, e.path, `{"label":"Salon","sessionId":"`+e.sessionID+`","ttlSeconds":120}`, fiber.StatusCreated, displaysRoute)
	call(e.staff, fiber.MethodPost, e.path, `{"label":"","sessionId":"`+uuid.NewString()+`","ttlSeconds":30}`, fiber.StatusBadRequest, displaysRoute)
	call(e.staff, fiber.MethodGet, e.path, "", fiber.StatusOK, displaysRoute)
	const screen = "/attendance-displays/{displayKey}/current"
	call("", fiber.MethodGet, current, "", fiber.StatusOK, screen)
	call("", fiber.MethodGet, "/v1/attendance-displays/ABCDEFGHIJKLMNOPQRSTUVWXYZ/current", "", fiber.StatusNotFound, screen)
	call("", fiber.MethodGet, "/v1/attendance-displays/kisa/current", "", fiber.StatusNotFound, screen)
	call(e.staff, fiber.MethodDelete, e.path+"/"+id, "", fiber.StatusNoContent, displaysRoute+"/{displayId}")
	call(e.staff, fiber.MethodDelete, e.path+"/"+uuid.NewString(), "", fiber.StatusNotFound, displaysRoute+"/{displayId}")

	// An Event without a date takes no link.
	undated := sendJSON(t, e.app, e.yk, fiber.MethodPost, "/v1/events", `{"name":"Tarihsiz","location":"YTÜ","ownerTeam":"WEBLAB"}`)
	path := "/v1/events/" + ticketsSampleID(t, undated) + "/attendance-displays"
	if got := sendJSON(t, e.app, e.yk, fiber.MethodPost, path, `{"label":"Perde"}`); got.status != fiber.StatusBadRequest || got.body["code"] != "event_dates_required" {
		t.Fatalf("undated %d %v", got.status, got.body)
	}
}
