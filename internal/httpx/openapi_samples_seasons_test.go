package httpx_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/formsfeed"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/mapregion"
	"github.com/skylab-kulubu/core-backend/internal/raffle"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
)

// The sample answers of api-belge 08 D: the Seasons, the Event days, an
// Event's raffles and forms, and the map regions, each checked against the
// document (documentedResponse).

// seasonsSampleCall sends method path with token (none when empty) and a
// JSON body (none when empty) and returns the response unread.
func seasonsSampleCall(t *testing.T, app *fiber.App, token, method, path, body string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// seasonsSampleCheck checks resp against the document's operation method
// path, that it answered want, and returns its body read as JSON (nil for
// none).
func seasonsSampleCheck(t *testing.T, method, path string, resp *http.Response, want int) map[string]any {
	t.Helper()
	raw := documentedResponse(t, method, path, resp)
	if resp.StatusCode != want {
		t.Fatalf("%s %s: %d, want %d: %s", method, path, resp.StatusCode, want, raw)
	}
	var body map[string]any
	if len(raw) > 0 && raw[0] == '{' {
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
	}
	return body
}

// seasonsSampleEnv is an app over memory stores with a YK token and a
// published Event of WEBLAB whose application form is formID.
type seasonsSampleEnv struct {
	app     *fiber.App
	keys    *testauth.Bundle
	yk      string
	eventID string
	formID  uuid.UUID
}

// newSeasonsSampleEnv builds the env; with adds services to the deps
// before the app is built, given the Events' store and the authorizer.
func newSeasonsSampleEnv(t *testing.T, with func(deps *httpx.Deps, events *event.MemoryStore, az authz.Authorizer)) seasonsSampleEnv {
	t.Helper()
	keys := testauth.New(t)
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	events := event.NewMemoryStore()
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	deps.Authz = az
	deps.Events = event.NewService(events, az)
	if with != nil {
		with(&deps, events, az)
	}
	app := httpx.New(deps)
	yk := groupToken(t, keys, ykSub, "/UYELER/YK")
	formID := uuid.New()
	created := sendJSON(t, app, yk, fiber.MethodPost, "/v1/events",
		`{"name":"Hack","location":"YTÜ","ownerTeam":"WEBLAB","formUrl":"https://forms.example.com/f/`+formID.String()+`"}`)
	if created.status != fiber.StatusCreated {
		t.Fatalf("event %d %v", created.status, created.body)
	}
	return seasonsSampleEnv{app: app, keys: keys, yk: yk, eventID: created.body["id"].(string), formID: formID}
}

func TestOpenAPISampleSeasons(t *testing.T) {
	e := newSeasonsSampleEnv(t, nil)
	app, yk := e.app, e.yk

	created := seasonsSampleCheck(t, fiber.MethodPost, "/seasons",
		seasonsSampleCall(t, app, yk, fiber.MethodPost, "/v1/seasons", `{"name":"2026-2027","startDate":"2026-09-01T00:00:00Z","active":true}`), fiber.StatusCreated)
	seasonsSampleCheck(t, fiber.MethodPost, "/seasons", seasonsSampleCall(t, app, yk, fiber.MethodPost, "/v1/seasons", `{"name":""}`), fiber.StatusBadRequest)
	id := created["id"].(string)
	season := "/v1/seasons/" + id

	seasonsSampleCheck(t, fiber.MethodGet, "/seasons", seasonsSampleCall(t, app, "", fiber.MethodGet, "/v1/seasons?active=true", ""), fiber.StatusOK)
	seasonsSampleCheck(t, fiber.MethodGet, "/seasons", seasonsSampleCall(t, app, "", fiber.MethodGet, "/v1/seasons?lifecycle=all", ""), fiber.StatusUnauthorized)
	seasonsSampleCheck(t, fiber.MethodGet, "/seasons/{id}", seasonsSampleCall(t, app, "", fiber.MethodGet, season, ""), fiber.StatusOK)
	seasonsSampleCheck(t, fiber.MethodGet, "/seasons/{id}", seasonsSampleCall(t, app, "", fiber.MethodGet, "/v1/seasons/"+uuid.NewString(), ""), fiber.StatusNotFound)
	seasonsSampleCheck(t, fiber.MethodPut, "/seasons/{id}", seasonsSampleCall(t, app, yk, fiber.MethodPut, season, `{"name":"2026-27"}`), fiber.StatusOK)
	seasonsSampleCheck(t, fiber.MethodPatch, "/seasons/{id}", seasonsSampleCall(t, app, yk, fiber.MethodPatch, season, `{"active":false,"endDate":null}`), fiber.StatusOK)
	seasonsSampleCheck(t, fiber.MethodPatch, "/seasons/{id}", seasonsSampleCall(t, app, yk, fiber.MethodPatch, season, `{"active":null}`), fiber.StatusBadRequest)
	member := groupToken(t, e.keys, uuid.NewString(), "/UYELER/ARGE/WEBLAB")
	seasonsSampleCheck(t, fiber.MethodPatch, "/seasons/{id}", seasonsSampleCall(t, app, member, fiber.MethodPatch, season, `{"active":true}`), fiber.StatusForbidden)

	// An Event joins the Season, is listed under it and leaves it.
	assigned := seasonsSampleCheck(t, fiber.MethodPost, "/seasons/{id}/events/{eventId}",
		seasonsSampleCall(t, app, yk, fiber.MethodPost, season+"/events/"+e.eventID, ""), fiber.StatusOK)
	if assigned["id"] != e.eventID {
		t.Fatalf("assigned %v", assigned)
	}
	seasonsSampleCheck(t, fiber.MethodGet, "/seasons/{id}/events", seasonsSampleCall(t, app, "", fiber.MethodGet, season+"/events", ""), fiber.StatusOK)
	seasonsSampleCheck(t, fiber.MethodDelete, "/events/{eventId}/season",
		seasonsSampleCall(t, app, yk, fiber.MethodDelete, "/v1/events/"+e.eventID+"/season", ""), fiber.StatusOK)
	seasonsSampleCheck(t, fiber.MethodDelete, "/events/{eventId}/season",
		seasonsSampleCall(t, app, yk, fiber.MethodDelete, "/v1/events/not-an-id/season", ""), fiber.StatusBadRequest)

	// The archive.
	seasonsSampleCheck(t, fiber.MethodDelete, "/seasons/{id}", seasonsSampleCall(t, app, yk, fiber.MethodDelete, season, ""), fiber.StatusNoContent)
	seasonsSampleCheck(t, fiber.MethodGet, "/seasons", seasonsSampleCall(t, app, yk, fiber.MethodGet, "/v1/seasons?lifecycle=inactive", ""), fiber.StatusOK)
	seasonsSampleCheck(t, fiber.MethodGet, "/seasons", seasonsSampleCall(t, app, member, fiber.MethodGet, "/v1/seasons?lifecycle=all", ""), fiber.StatusForbidden)
	seasonsSampleCheck(t, fiber.MethodPost, "/seasons/{id}/restore", seasonsSampleCall(t, app, yk, fiber.MethodPost, season+"/restore", ""), fiber.StatusOK)
}

func TestOpenAPISampleEventDays(t *testing.T) {
	e := newSeasonsSampleEnv(t, nil)
	app, yk := e.app, e.yk

	day := seasonsSampleCheck(t, fiber.MethodPost, "/event-days", seasonsSampleCall(t, app, yk, fiber.MethodPost, "/v1/event-days",
		`{"eventId":"`+e.eventID+`","name":"1. gün","startDate":"2026-12-10T09:00:00Z","endDate":"2026-12-10T18:00:00Z"}`), fiber.StatusCreated)
	seasonsSampleCheck(t, fiber.MethodPost, "/event-days", seasonsSampleCall(t, app, yk, fiber.MethodPost, "/v1/event-days", `{"name":"gün"}`), fiber.StatusBadRequest)
	dayPath := "/v1/event-days/" + day["id"].(string)
	sendJSON(t, app, yk, fiber.MethodPost, "/v1/sessions",
		`{"eventDayId":"`+day["id"].(string)+`","title":"Açılış","speakerName":"Ayşe","sessionType":"PRESENTATION","startTime":"2026-12-10T09:00:00Z","endTime":"2026-12-10T10:00:00Z"}`)

	seasonsSampleCheck(t, fiber.MethodGet, "/events/{eventId}/days", seasonsSampleCall(t, app, "", fiber.MethodGet, "/v1/events/"+e.eventID+"/days", ""), fiber.StatusOK)
	seasonsSampleCheck(t, fiber.MethodGet, "/events/{eventId}/days", seasonsSampleCall(t, app, "", fiber.MethodGet, "/v1/events/"+e.eventID+"/days?lifecycle=gone", ""), fiber.StatusBadRequest)
	seasonsSampleCheck(t, fiber.MethodGet, "/event-days/{id}", seasonsSampleCall(t, app, "", fiber.MethodGet, dayPath, ""), fiber.StatusOK)
	seasonsSampleCheck(t, fiber.MethodGet, "/event-days/{id}", seasonsSampleCall(t, app, "", fiber.MethodGet, "/v1/event-days/"+uuid.NewString(), ""), fiber.StatusNotFound)
	seasonsSampleCheck(t, fiber.MethodPut, "/event-days/{id}", seasonsSampleCall(t, app, yk, fiber.MethodPut, dayPath, `{"name":"Birinci gün","startDate":"2026-12-10T09:00:00Z"}`), fiber.StatusOK)
	seasonsSampleCheck(t, fiber.MethodGet, "/event-days/{id}/sessions", seasonsSampleCall(t, app, "", fiber.MethodGet, dayPath+"/sessions", ""), fiber.StatusOK)
	current := seasonsSampleCheck(t, fiber.MethodGet, "/event-days/{id}/current-session",
		seasonsSampleCall(t, app, "", fiber.MethodGet, dayPath+"/current-session?at=2026-12-10T09:30:00Z", ""), fiber.StatusOK)
	if current["clockMatch"] != true {
		t.Fatalf("current session %v", current)
	}
	seasonsSampleCheck(t, fiber.MethodGet, "/event-days/{id}/current-session",
		seasonsSampleCall(t, app, "", fiber.MethodGet, dayPath+"/current-session?at=yesterday", ""), fiber.StatusBadRequest)

	member := groupToken(t, e.keys, uuid.NewString(), "/UYELER/ARGE/HAVELSAN")
	seasonsSampleCheck(t, fiber.MethodDelete, "/event-days/{id}", seasonsSampleCall(t, app, member, fiber.MethodDelete, dayPath, ""), fiber.StatusForbidden)
	seasonsSampleCheck(t, fiber.MethodDelete, "/event-days/{id}", seasonsSampleCall(t, app, yk, fiber.MethodDelete, dayPath, ""), fiber.StatusNoContent)
	seasonsSampleCheck(t, fiber.MethodGet, "/events/{eventId}/days",
		seasonsSampleCall(t, app, yk, fiber.MethodGet, "/v1/events/"+e.eventID+"/days?lifecycle=inactive", ""), fiber.StatusOK)
	seasonsSampleCheck(t, fiber.MethodGet, "/event-days/{id}/sessions",
		seasonsSampleCall(t, app, yk, fiber.MethodGet, dayPath+"/sessions?lifecycle=all", ""), fiber.StatusOK)
	seasonsSampleCheck(t, fiber.MethodPost, "/event-days/{id}/restore", seasonsSampleCall(t, app, yk, fiber.MethodPost, dayPath+"/restore", ""), fiber.StatusOK)
}

func TestOpenAPISampleRaffles(t *testing.T) {
	store := raffle.NewMemory()
	e := newSeasonsSampleEnv(t, func(deps *httpx.Deps, events *event.MemoryStore, az authz.Authorizer) {
		deps.Raffles = &raffle.Service{Store: store, Events: events, Authz: az}
	})
	app, yk := e.app, e.yk
	eventID := uuid.MustParse(e.eventID)
	store.SetCandidates(eventID, []raffle.Candidate{
		{TicketID: uuid.New(), TicketType: raffle.TypeGuest, Name: "Ayşe Yılmaz", Email: "ayse@example.com"},
		{TicketID: uuid.New(), TicketType: raffle.TypeGuest, Name: "Mehmet Kaya", Email: "mehmet@example.com"},
		{TicketID: uuid.New(), TicketType: raffle.TypeRegistered, Name: "Ada Lovelace", Email: "ada@example.com"},
	})
	raffles := "/v1/events/" + e.eventID + "/raffles"

	preview := seasonsSampleCheck(t, fiber.MethodPost, "/events/{id}/raffles/preview",
		seasonsSampleCall(t, app, yk, fiber.MethodPost, raffles+"/preview", `{"criteria":{"ticketType":""}}`), fiber.StatusOK)
	if preview["eligible"] != float64(3) {
		t.Fatalf("preview %v", preview)
	}
	seasonsSampleCheck(t, fiber.MethodPost, "/events/{id}/raffles/preview",
		seasonsSampleCall(t, app, yk, fiber.MethodPost, raffles+"/preview", `{"criteria":{"sessionMatch":"some"}}`), fiber.StatusBadRequest)
	seasonsSampleCheck(t, fiber.MethodPost, "/events/{id}/raffles",
		seasonsSampleCall(t, app, yk, fiber.MethodPost, raffles, `{"title":"Kapı ödülü","winners":5}`), fiber.StatusConflict)
	drawn := seasonsSampleCheck(t, fiber.MethodPost, "/events/{id}/raffles",
		seasonsSampleCall(t, app, yk, fiber.MethodPost, raffles, `{"title":"Kapı ödülü","winners":1,"alternates":1}`), fiber.StatusCreated)
	raffle := raffles + "/" + drawn["id"].(string)

	seasonsSampleCheck(t, fiber.MethodGet, "/events/{id}/raffles", seasonsSampleCall(t, app, yk, fiber.MethodGet, raffles, ""), fiber.StatusOK)
	seasonsSampleCheck(t, fiber.MethodGet, "/events/{id}/raffles/{raffleId}", seasonsSampleCall(t, app, yk, fiber.MethodGet, raffle, ""), fiber.StatusOK)
	seasonsSampleCheck(t, fiber.MethodGet, "/events/{id}/raffles/{raffleId}", seasonsSampleCall(t, app, yk, fiber.MethodGet, raffles+"/x", ""), fiber.StatusBadRequest)
	seasonsSampleCheck(t, fiber.MethodGet, "/events/{id}/raffles/{raffleId}", seasonsSampleCall(t, app, yk, fiber.MethodGet, raffles+"/"+uuid.NewString(), ""), fiber.StatusNotFound)
	seasonsSampleCheck(t, fiber.MethodGet, "/events/{id}/raffles/{raffleId}/verification",
		seasonsSampleCall(t, app, yk, fiber.MethodGet, raffle+"/verification", ""), fiber.StatusOK)
	seasonsSampleCheck(t, fiber.MethodPost, "/events/{id}/raffles/{raffleId}/forfeits",
		seasonsSampleCall(t, app, yk, fiber.MethodPost, raffle+"/forfeits", `{"position":1,"reason":"Salonda değildi"}`), fiber.StatusOK)
	seasonsSampleCheck(t, fiber.MethodPost, "/events/{id}/raffles/{raffleId}/forfeits",
		seasonsSampleCall(t, app, yk, fiber.MethodPost, raffle+"/forfeits", `{"position":1,"reason":"Yine yok"}`), fiber.StatusConflict)
	member := groupToken(t, e.keys, uuid.NewString(), "/UYELER/ARGE/HAVELSAN")
	seasonsSampleCheck(t, fiber.MethodGet, "/events/{id}/raffles", seasonsSampleCall(t, app, member, fiber.MethodGet, raffles, ""), fiber.StatusForbidden)
}

// seasonsSampleForms is Forms' form read in the forms samples: the form
// with one question of each identity field, yk its owner.
type seasonsSampleForms struct{ form formsfeed.Form }

func (f seasonsSampleForms) Form(context.Context, uuid.UUID) (formsfeed.Form, error) {
	return f.form, nil
}

func TestOpenAPISampleEventForms(t *testing.T) {
	e := newSeasonsSampleEnv(t, func(deps *httpx.Deps, events *event.MemoryStore, az authz.Authorizer) {
		forms := seasonsSampleForms{form: formsfeed.Form{
			Title: "Başvuru formu",
			Questions: []formsfeed.Question{
				{ID: "q1", Type: "short_text", Question: "Adınız", Identity: "firstName"},
				{ID: "q2", Type: "short_text", Question: "Soyadınız", Identity: "lastName"},
				{ID: "q3", Type: "short_text", Question: "E-posta", InputType: "email", Identity: "email"},
			},
			Collaborators: []formsfeed.Collaborator{{UserID: uuid.MustParse(ykSub), Role: formsfeed.RoleOwner}},
			AccessListed:  true,
		}}
		deps.FormMappings = &formsfeed.Mappings{Events: events, Authz: az, Forms: forms, On: true}
		deps.FormBackfills = &formsfeed.Backfills{Events: events, Authz: az}
		deps.FormRespondents = &formsfeed.Respondents{Events: events, Authz: az}
	})
	app, yk := e.app, e.yk
	forms := "/v1/events/" + e.eventID + "/forms/" + e.formID.String()

	questions := seasonsSampleCheck(t, fiber.MethodGet, "/events/{id}/forms/{formId}/questions",
		seasonsSampleCall(t, app, yk, fiber.MethodGet, forms+"/questions", ""), fiber.StatusOK)
	if suggestion, _ := questions["suggestion"].(map[string]any); suggestion["email"] != "q3" {
		t.Fatalf("questions %v", questions)
	}
	seasonsSampleCheck(t, fiber.MethodGet, "/events/{id}/forms/{formId}/questions",
		seasonsSampleCall(t, app, yk, fiber.MethodGet, "/v1/events/"+e.eventID+"/forms/"+uuid.NewString()+"/questions", ""), fiber.StatusNotFound)
	seasonsSampleCheck(t, fiber.MethodPut, "/events/{id}/forms/{formId}/mapping",
		seasonsSampleCall(t, app, yk, fiber.MethodPut, forms+"/mapping", `{"email":"q3"}`), fiber.StatusBadRequest)
	seasonsSampleCheck(t, fiber.MethodPut, "/events/{id}/forms/{formId}/mapping",
		seasonsSampleCall(t, app, yk, fiber.MethodPut, forms+"/mapping", `{"fullName":"q9","email":"q3"}`), fiber.StatusUnprocessableEntity)

	// The backfill with Forms' integration off.
	seasonsSampleCheck(t, fiber.MethodPost, "/events/{id}/forms/{formId}/backfill",
		seasonsSampleCall(t, app, yk, fiber.MethodPost, forms+"/backfill", ""), fiber.StatusServiceUnavailable)

	// The respondents: refusals decided before their store is read.
	respondents := "/v1/events/" + e.eventID + "/respondents"
	seasonsSampleCheck(t, fiber.MethodGet, "/events/{id}/respondents",
		seasonsSampleCall(t, app, yk, fiber.MethodGet, respondents+"?limit=500", ""), fiber.StatusBadRequest)
	seasonsSampleCheck(t, fiber.MethodPost, "/events/{id}/respondents/tickets/preview",
		seasonsSampleCall(t, app, yk, fiber.MethodPost, respondents+"/tickets/preview", `{}`), fiber.StatusBadRequest)
	seasonsSampleCheck(t, fiber.MethodPost, "/events/{id}/respondents/tickets",
		seasonsSampleCall(t, app, yk, fiber.MethodPost, "/v1/events/"+uuid.NewString()+"/respondents/tickets", `{"all":true}`), fiber.StatusNotFound)
}

func TestOpenAPISampleMapRegions(t *testing.T) {
	keys := testauth.New(t)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	// No store: every answer below is decided before the service reads one.
	deps.MapRegions = &mapregion.Service{Authz: deps.Authz}
	app := httpx.New(deps)
	admin := groupToken(t, keys, uuid.NewString(), "/ADMIN")
	member := groupToken(t, keys, uuid.NewString(), "/UYELER/ARGE/WEBLAB")

	body := seasonsSampleCheck(t, fiber.MethodPost, "/map-regions",
		seasonsSampleCall(t, app, admin, fiber.MethodPost, "/v1/map-regions", `{"name":"Kampüs","bbox":[28.88,41.02]}`), fiber.StatusBadRequest)
	if body["code"] != "map_region_invalid" {
		t.Fatalf("invalid region %v", body)
	}
	seasonsSampleCheck(t, fiber.MethodPost, "/map-regions",
		seasonsSampleCall(t, app, member, fiber.MethodPost, "/v1/map-regions", `{"name":"Kampüs","bbox":[28.88,41.02,28.9,41.03]}`), fiber.StatusForbidden)
	seasonsSampleCheck(t, fiber.MethodGet, "/map-regions", seasonsSampleCall(t, app, "", fiber.MethodGet, "/v1/map-regions", ""), fiber.StatusUnauthorized)
	seasonsSampleCheck(t, fiber.MethodPost, "/map-regions/{id}/retry",
		seasonsSampleCall(t, app, admin, fiber.MethodPost, "/v1/map-regions/x/retry", ""), fiber.StatusNotFound)
	seasonsSampleCheck(t, fiber.MethodPost, "/map-regions/{id}/retire",
		seasonsSampleCall(t, app, member, fiber.MethodPost, "/v1/map-regions/"+uuid.NewString()+"/retire", ""), fiber.StatusForbidden)
}
