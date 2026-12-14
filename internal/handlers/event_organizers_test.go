package handlers

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
)

// organizerTree answers the Groups the Co-organizer checks look up.
type organizerTree map[string]string

func (t organizerTree) TeamPath(team string) (string, bool) {
	path, ok := t[strings.ToUpper(strings.TrimSpace(team))]
	return path, ok
}

func (organizerTree) SubTeams(string) []string { return nil }

func organizersApp(t *testing.T, ident authn.Identity, svc event.Service) *fiber.App {
	t.Helper()
	app := eventServiceApp(t, ident, svc)
	h := NewEventHandler(svc)
	app.Get("/v1/events/:id/organizers", h.Organizers)
	app.Put("/v1/events/:id/organizers", h.SetOrganizers)
	return app
}

type organizersAnswer struct {
	status int
	body   map[string]any
	raw    string
}

func organizersCall(t *testing.T, app *fiber.App, method, path, body string) organizersAnswer {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	out := organizersAnswer{status: resp.StatusCode, raw: string(raw)}
	_ = json.Unmarshal(raw, &out.body)
	return out
}

// The routes: YK writes a list and reads it back, with the defaults; each
// refusal is 400 event_organizers_invalid naming the field, item and
// reason; a body that is not the list's (a person with choices, an unknown
// field, a bad id) is a plain 400; the Owner team's Leader reads but may not
// write (403); another team's Leader neither; the public Event JSON names
// the co_organizer team alone and the editor's the whole lists.
func TestEventOrganizersRoutes(t *testing.T) {
	t.Parallel()
	store := event.NewMemoryStore()
	svc := event.NewServiceWithOptions(store, authz.NewAuthorizer(authz.DefaultPolicy()), event.ServiceOptions{Teams: organizerTree{
		"WEBLAB": "/UYELER/ARGE/WEBLAB", "ARTLAB": "/UYELER/SANAT/ARTLAB", "GECEKODU": "/UYELER/ORGANIZASYON/GECEKODU",
	}, CoOrganizersWrite: true})
	ykApp := organizersApp(t, yk(), svc)
	created := organizersCall(t, ykApp, fiber.MethodPost, "/v1/events", `{"name":"Hack","location":"YTÜ","ownerTeam":"WEBLAB","endDate":"2026-12-12T18:00:00Z"}`)
	if created.status != fiber.StatusCreated {
		t.Fatalf("create %d %s", created.status, created.raw)
	}
	id, _ := created.body["id"].(string)
	path := "/v1/events/" + id + "/organizers"
	person := uuid.New().String()

	put := organizersCall(t, ykApp, fiber.MethodPut, path,
		`{"teams":[{"code":"ARTLAB"},{"code":"GECEKODU","management":"members","visibility":"helper"}],"people":["`+person+`"]}`)
	if put.status != fiber.StatusOK {
		t.Fatalf("PUT %d %s", put.status, put.raw)
	}
	for _, want := range []string{
		`"ownerTeam":"WEBLAB"`, `"ownerRule":"leaders"`, `"canManage":true`,
		`{"code":"ARTLAB","name":"ARTLAB","management":"leaders","visibility":"co_organizer"}`,
		`{"code":"GECEKODU","name":"GECEKODU","management":"members","visibility":"helper"}`,
		`"id":"` + person + `"`, `"expiresAt":"2027-01-11T18:00:00Z"`,
	} {
		if !strings.Contains(put.raw, want) {
			t.Errorf("PUT answer lacks %s: %s", want, put.raw)
		}
	}
	if get := organizersCall(t, ykApp, fiber.MethodGet, path, ""); get.status != fiber.StatusOK || get.raw != put.raw {
		t.Fatalf("GET %d %s", get.status, get.raw)
	}

	refusals := []struct {
		body, field, reason string
		index               float64
	}{
		{`{"teams":[{"code":"WEBLAB"}]}`, "teams", "owner_team", 0},
		{`{"teams":[{"code":"ARTLAB"},{"code":"NOPE"}]}`, "teams", "unknown_team", 1},
		{`{"teams":[{"code":"YK"}]}`, "teams", "privileged_team", 0},
		{`{"teams":[{"code":"ARTLAB"},{"code":"artlab"}]}`, "teams", "duplicate", 1},
		{`{"teams":[{"code":"ARTLAB","management":"everyone"}]}`, "teams", "invalid_management", 0},
		{`{"teams":[{"code":"ARTLAB","visibility":"public"}]}`, "teams", "invalid_visibility", 0},
		{`{"people":["` + person + `","` + person + `"]}`, "people", "duplicate", 1},
		{`{"people":["00000000-0000-0000-0000-000000000000"]}`, "people", "invalid_person", 0},
	}
	for _, r := range refusals {
		got := organizersCall(t, ykApp, fiber.MethodPut, path, r.body)
		if got.status != fiber.StatusBadRequest || got.body["code"] != "event_organizers_invalid" ||
			got.body["field"] != r.field || got.body["reason"] != r.reason || got.body["index"] != r.index {
			t.Errorf("%s: %d %s", r.body, got.status, got.raw)
		}
	}
	tooMany := `{"teams":[` + strings.TrimSuffix(strings.Repeat(`{"code":"ARTLAB"},`, 11), ",") + `]}`
	if got := organizersCall(t, ykApp, fiber.MethodPut, path, tooMany); got.status != fiber.StatusBadRequest || got.body["reason"] != "too_many" || got.body["index"] != nil {
		t.Errorf("eleven teams: %d %s", got.status, got.raw)
	}
	for _, body := range []string{
		`{"people":[{"id":"` + person + `","management":"leaders"}]}`,
		`{"people":["not-an-id"]}`,
		`{"teams":[{"code":"ARTLAB","role":"x"}]}`,
		`{"teams":[],"owner":"ARTLAB"}`,
		`{"teams":[]}{}`,
		``,
	} {
		if got := organizersCall(t, ykApp, fiber.MethodPut, path, body); got.status != fiber.StatusBadRequest || got.body["code"] == "event_organizers_invalid" {
			t.Errorf("%q: %d %s", body, got.status, got.raw)
		}
	}
	if got := organizersCall(t, ykApp, fiber.MethodGet, path, ""); got.raw != put.raw {
		t.Fatalf("a refused PUT changed the list: %s", got.raw)
	}

	// The Owner team's Leader manages the list (ManageOrganizers); ARTLAB's
	// Leader, a Co-organizer, reads it and may not change it; another
	// team's Leader neither.
	leaderApp := organizersApp(t, weblabLeader(), svc)
	if got := organizersCall(t, leaderApp, fiber.MethodGet, path, ""); got.status != fiber.StatusOK || !strings.Contains(got.raw, `"canManage":true`) {
		t.Errorf("the Owner team's Leader GET: %d %s", got.status, got.raw)
	}
	coApp := organizersApp(t, authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/SANAT/ARTLAB/LIDERLER"}}, svc)
	if got := organizersCall(t, coApp, fiber.MethodPut, path, `{"teams":[]}`); got.status != fiber.StatusForbidden {
		t.Errorf("the Co-organizer's Leader PUT: %d %s", got.status, got.raw)
	}
	if got := organizersCall(t, coApp, fiber.MethodGet, path, ""); got.status != fiber.StatusOK || !strings.Contains(got.raw, `"canManage":false`) {
		t.Errorf("the Co-organizer's Leader GET: %d %s", got.status, got.raw)
	}
	otherApp := organizersApp(t, authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/ARGE/GAMELAB/LIDERLER"}}, svc)
	for _, method := range []string{fiber.MethodGet, fiber.MethodPut} {
		if got := organizersCall(t, otherApp, method, path, `{"teams":[]}`); got.status != fiber.StatusForbidden {
			t.Errorf("another team's Leader %s: %d %s", method, got.status, got.raw)
		}
	}
	if got := organizersCall(t, organizersApp(t, authn.Identity{}, svc), fiber.MethodGet, path, ""); got.status != fiber.StatusUnauthorized {
		t.Errorf("signed out: %d", got.status)
	}
	if got := organizersCall(t, ykApp, fiber.MethodGet, "/v1/events/"+uuid.NewString()+"/organizers", ""); got.status != fiber.StatusNotFound {
		t.Errorf("no Event: %d", got.status)
	}

	// The Event's JSON: the public sees ARTLAB alone; the editor the lists.
	public := organizersCall(t, organizersApp(t, authn.Identity{}, svc), fiber.MethodGet, "/v1/events/"+id, "")
	if public.status != fiber.StatusOK || !strings.Contains(public.raw, `"coOrganizerTeams":["ARTLAB"]`) ||
		strings.Contains(public.raw, "GECEKODU") || strings.Contains(public.raw, person) || strings.Contains(public.raw, "coOrganizers\"") {
		t.Errorf("public Event JSON: %s", public.raw)
	}
	list := organizersCall(t, organizersApp(t, authn.Identity{}, svc), fiber.MethodGet, "/v1/events", "")
	if strings.Contains(list.raw, "GECEKODU") || strings.Contains(list.raw, person) {
		t.Errorf("public list: %s", list.raw)
	}
	editor := organizersCall(t, ykApp, fiber.MethodGet, "/v1/events/"+id, "")
	if !strings.Contains(editor.raw, `"coOrganizers":[`) || !strings.Contains(editor.raw, "GECEKODU") || !strings.Contains(editor.raw, `"coOrganizerIds":["`+person+`"]`) {
		t.Errorf("editor Event JSON: %s", editor.raw)
	}

	// A PUT of the Event that sends the lists changes nothing of them.
	update := organizersCall(t, ykApp, fiber.MethodPatch, "/v1/events/"+id, `{"name":"Hack 2","coOrganizers":[],"coOrganizerIds":[],"coOrganizerTeams":[]}`)
	if update.status != fiber.StatusOK {
		t.Fatalf("PATCH %d %s", update.status, update.raw)
	}
	if got := organizersCall(t, ykApp, fiber.MethodGet, path, ""); got.raw != put.raw {
		t.Fatalf("an Event PATCH changed the list: %s", got.raw)
	}
}

// Off (EVENT_CO_ORGANIZERS_WRITE unset): PUT is 403 co_organizers_disabled,
// even to event:manage; GET answers, with canManage false.
func TestEventOrganizersWritesOff(t *testing.T) {
	t.Parallel()
	svc := event.NewService(event.NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()))
	ykApp := organizersApp(t, yk(), svc)
	created := organizersCall(t, ykApp, fiber.MethodPost, "/v1/events", `{"name":"Hack","location":"YTÜ","ownerTeam":"WEBLAB"}`)
	id, _ := created.body["id"].(string)
	path := "/v1/events/" + id + "/organizers"
	if got := organizersCall(t, ykApp, fiber.MethodPut, path, `{"teams":[]}`); got.status != fiber.StatusForbidden || got.body["code"] != "co_organizers_disabled" {
		t.Fatalf("PUT while off: %d %s", got.status, got.raw)
	}
	if got := organizersCall(t, ykApp, fiber.MethodGet, path, ""); got.status != fiber.StatusOK || !strings.Contains(got.raw, `"canManage":false`) {
		t.Fatalf("GET while off: %d %s", got.status, got.raw)
	}
}

// What stays the Owner team's, end to end: a Co-organizer team's Leader
// edits the Event (200) but deleting it, moving it to another Owner team
// and changing its list are 403 (docs/co-organizers.md).
func TestEventCoOrganizerReservedHTTP(t *testing.T) {
	t.Parallel()
	svc := event.NewServiceWithOptions(event.NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()), event.ServiceOptions{
		Teams: organizerTree{"WEBLAB": "/UYELER/ARGE/WEBLAB", "ARTLAB": "/UYELER/SANAT/ARTLAB"}, CoOrganizersWrite: true,
	})
	ykApp := organizersApp(t, yk(), svc)
	created := organizersCall(t, ykApp, fiber.MethodPost, "/v1/events", `{"name":"Hack","location":"YTÜ","ownerTeam":"ARTLAB","status":"draft"}`)
	id, _ := created.body["id"].(string)
	if got := organizersCall(t, ykApp, fiber.MethodPut, "/v1/events/"+id+"/organizers", `{"teams":[{"code":"WEBLAB"}]}`); got.status != fiber.StatusOK {
		t.Fatalf("PUT %d %s", got.status, got.raw)
	}
	co := organizersApp(t, weblabLeader(), svc)
	if got := organizersCall(t, co, fiber.MethodPatch, "/v1/events/"+id, `{"name":"Hack 2"}`); got.status != fiber.StatusOK {
		t.Fatalf("edit %d %s", got.status, got.raw)
	}
	for name, call := range map[string][3]string{
		"delete":          {fiber.MethodDelete, "/v1/events/" + id, ""},
		"move":            {fiber.MethodPatch, "/v1/events/" + id, `{"ownerTeam":"WEBLAB"}`},
		"change the list": {fiber.MethodPut, "/v1/events/" + id + "/organizers", `{"teams":[]}`},
	} {
		if got := organizersCall(t, co, call[0], call[1], call[2]); got.status != fiber.StatusForbidden {
			t.Errorf("%s: %d %s", name, got.status, got.raw)
		}
	}
}

// A Co-organizer person's PATCH that clears the end of their own rights is
// 403 co_organizer_person_dates; another field is written.
func TestEventCoOrganizerPersonDatesHTTP(t *testing.T) {
	t.Parallel()
	svc := event.NewServiceWithOptions(event.NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()), event.ServiceOptions{CoOrganizersWrite: true})
	ykApp := organizersApp(t, yk(), svc)
	created := organizersCall(t, ykApp, fiber.MethodPost, "/v1/events", `{"name":"Hack","location":"YTÜ","ownerTeam":"WEBLAB","startDate":"2026-12-12T10:00:00Z","endDate":"2026-12-12T18:00:00Z"}`)
	id, _ := created.body["id"].(string)
	person := uuid.New()
	if got := organizersCall(t, ykApp, fiber.MethodPut, "/v1/events/"+id+"/organizers", `{"people":["`+person.String()+`"]}`); got.status != fiber.StatusOK {
		t.Fatalf("PUT %d %s", got.status, got.raw)
	}
	personApp := organizersApp(t, authn.Identity{ID: person}, svc)
	for _, body := range []string{`{"endDate":null}`, `{"endDate":"2026-12-20T18:00:00Z"}`} {
		if got := organizersCall(t, personApp, fiber.MethodPatch, "/v1/events/"+id, body); got.status != fiber.StatusForbidden || got.body["code"] != "co_organizer_person_dates" {
			t.Errorf("%s: %d %s", body, got.status, got.raw)
		}
	}
	if got := organizersCall(t, personApp, fiber.MethodPatch, "/v1/events/"+id, `{"name":"Hack 2"}`); got.status != fiber.StatusOK {
		t.Errorf("a name: %d %s", got.status, got.raw)
	}
	// An Event with a start alone: clearing it is 403 too.
	if got := organizersCall(t, ykApp, fiber.MethodPatch, "/v1/events/"+id, `{"endDate":null}`); got.status != fiber.StatusOK {
		t.Fatalf("YK clears the end: %d %s", got.status, got.raw)
	}
	if got := organizersCall(t, personApp, fiber.MethodPatch, "/v1/events/"+id, `{"startDate":null}`); got.status != fiber.StatusForbidden || got.body["code"] != "co_organizer_person_dates" {
		t.Errorf("startDate null: %d %s", got.status, got.raw)
	}
}

// An Owner team that is no Team is 400 event_owner_team_invalid naming why,
// as a Co-organizer team is refused.
func TestEventOwnerTeamRefusal(t *testing.T) {
	t.Parallel()
	svc := event.NewServiceWithOptions(event.NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()), event.ServiceOptions{Teams: organizerTree{
		"WEBLAB": "/UYELER/ARGE/WEBLAB", "BASKAN": "/UYELER/YK/BASKAN", "LIDERLER": "/UYELER/ARGE/WEBLAB/LIDERLER",
	}})
	app := organizersApp(t, yk(), svc)
	for owner, reason := range map[string]string{"BASKAN": "privileged_team", "LIDERLER": "unknown_team"} {
		got := organizersCall(t, app, fiber.MethodPost, "/v1/events", `{"name":"Hack","location":"YTÜ","ownerTeam":"`+owner+`"}`)
		if got.status != fiber.StatusBadRequest || got.body["code"] != "event_owner_team_invalid" || got.body["reason"] != reason {
			t.Fatalf("%s: %d %s", owner, got.status, got.raw)
		}
	}
	if got := organizersCall(t, app, fiber.MethodPost, "/v1/events", `{"name":"Hack","location":"YTÜ","ownerTeam":"weblab"}`); got.status != fiber.StatusCreated || got.body["ownerTeam"] != "WEBLAB" {
		t.Fatalf("WEBLAB: %d %s", got.status, got.raw)
	}
}

// unreadTree is a Group tree that could not be read.
type unreadTree struct{}

func (unreadTree) TeamPath(string) (string, bool) { return "", false }
func (unreadTree) SubTeams(string) []string       { return nil }
func (unreadTree) Readable() bool                 { return false }

// Groups that cannot be read are 503 directory_unavailable, try again in 30
// seconds: not a refusal of the team.
func TestEventOwnerTeamUnreadable(t *testing.T) {
	t.Parallel()
	svc := event.NewServiceWithOptions(event.NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()), event.ServiceOptions{Teams: unreadTree{}})
	app := organizersApp(t, yk(), svc)
	req := httptest.NewRequest(fiber.MethodPost, "/v1/events", strings.NewReader(`{"name":"Hack","location":"YTÜ","ownerTeam":"WEBLAB"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != fiber.StatusServiceUnavailable || !strings.Contains(string(raw), `"directory_unavailable"`) || resp.Header.Get(fiber.HeaderRetryAfter) != "30" {
		t.Fatalf("%d %s %q", resp.StatusCode, raw, resp.Header.Get(fiber.HeaderRetryAfter))
	}
}
