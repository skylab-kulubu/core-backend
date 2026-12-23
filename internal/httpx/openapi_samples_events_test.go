package httpx_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/eventmail"
	"github.com/skylab-kulubu/core-backend/internal/handlers"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/ticketimage"
	"github.com/skylab-kulubu/core-backend/internal/ticketpage"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The sample answers of api-belge 08 A: the Events, their feedback, ticket
// image, export and mail list, the theme catalogue and the calendar feed,
// each checked against the document (documentedResponse).

// eventsSampleCall sends method target with token (none when empty), a JSON
// body (none when empty) and headers as name, value pairs, and returns the
// response unread.
func eventsSampleCall(t *testing.T, app *fiber.App, token, method, target, body string, headers ...string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		req.Header.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSON)
	}
	if token != "" {
		req.Header.Set(fiber.HeaderAuthorization, "Bearer "+token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// eventsSampleStatus checks resp against the document's operation and that
// it answered want; it returns the body and the response's headers.
func eventsSampleStatus(t *testing.T, method, path string, resp *http.Response, want int) ([]byte, http.Header) {
	t.Helper()
	body := documentedResponse(t, method, path, resp)
	if resp.StatusCode != want {
		t.Fatalf("%s %s: %d, want %d: %s", method, path, resp.StatusCode, want, body)
	}
	return body, resp.Header
}

// eventsSampleApp is the assembled app over in-memory stores the Events,
// Tickets, ticket image and mail list share, with the feedback routes on
// (sampleFeedback) and SkyNotify not set up.
func eventsSampleApp(t *testing.T) (*fiber.App, *testauth.Bundle) {
	t.Helper()
	keys := testauth.New(t)
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	events := event.NewMemoryStore()
	tickets := ticket.NewMemoryStore()
	users := user.NewMemoryStore()
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	deps.Events = event.NewService(events, az)
	deps.Tickets = ticket.NewService(tickets, events, az, users)
	deps.TicketImages = &ticketimage.Service{Store: &ticketimage.MemoryStore{}, Events: events, Authz: az}
	page := ticketpage.New(tickets, events, users, nil, ticketsSampleRenderer{}, nil, ticketpage.Config{})
	page.Authz = az
	deps.TicketPage = page
	deps.EventMail = eventmail.New(events, tickets, users, nil, az)
	deps.FeedbackInvites = sampleFeedback{}
	deps.FeedbackSender = sampleFeedback{}
	deps.FeedbackReminders = sampleFeedback{}
	return httpx.New(deps), keys
}

func TestOpenAPISampleEvents(t *testing.T) {
	app, keys := eventsSampleApp(t)
	yk := groupToken(t, keys, ykSub, "/UYELER/YK")
	member := groupToken(t, keys, memberSub, "/UYELER/ARGE/GAMELAB")
	start := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)

	created := sendJSON(t, app, yk, fiber.MethodPost, "/v1/events",
		`{"name":"Hack","location":"YTÜ","ownerTeam":"WEBLAB","status":"draft","startDate":"`+start+`"}`)
	if created.status != fiber.StatusCreated {
		t.Fatalf("create %d %v", created.status, created.body)
	}
	id := created.body["id"].(string)
	ev := "/v1/events/" + id
	eventsSampleStatus(t, fiber.MethodPost, "/events", eventsSampleCall(t, app, yk, fiber.MethodPost, "/v1/events",
		`{"name":"Hack 2","location":"YTÜ","ownerTeam":"WEBLAB","startDate":"`+start+`"}`), fiber.StatusCreated)
	eventsSampleStatus(t, fiber.MethodPost, "/events", eventsSampleCall(t, app, yk, fiber.MethodPost, "/v1/events",
		`{"name":"","location":"YTÜ","ownerTeam":"WEBLAB"}`), fiber.StatusBadRequest)
	eventsSampleStatus(t, fiber.MethodPost, "/events", eventsSampleCall(t, app, member, fiber.MethodPost, "/v1/events",
		`{"name":"Hack","location":"YTÜ","ownerTeam":"WEBLAB"}`), fiber.StatusForbidden)

	// Reads: the lists, the detail, the places.
	eventsSampleStatus(t, fiber.MethodGet, "/events", eventsSampleCall(t, app, yk, fiber.MethodGet, "/v1/events?drafts=include", ""), fiber.StatusOK)
	eventsSampleStatus(t, fiber.MethodGet, "/events", eventsSampleCall(t, app, "", fiber.MethodGet, "/v1/events", ""), fiber.StatusOK)
	eventsSampleStatus(t, fiber.MethodGet, "/events", eventsSampleCall(t, app, yk, fiber.MethodGet, "/v1/events?lifecycle=nope", ""), fiber.StatusBadRequest)
	eventsSampleStatus(t, fiber.MethodGet, "/events", eventsSampleCall(t, app, "", fiber.MethodGet, "/v1/events?managed=true", ""), fiber.StatusUnauthorized)
	eventsSampleStatus(t, fiber.MethodGet, "/events/active", eventsSampleCall(t, app, "", fiber.MethodGet, "/v1/events/active", ""), fiber.StatusOK)
	eventsSampleStatus(t, fiber.MethodGet, "/events/places", eventsSampleCall(t, app, yk, fiber.MethodGet, "/v1/events/places?limit=5", ""), fiber.StatusOK)
	eventsSampleStatus(t, fiber.MethodGet, "/events/places", eventsSampleCall(t, app, member, fiber.MethodGet, "/v1/events/places", ""), fiber.StatusForbidden)
	eventsSampleStatus(t, fiber.MethodGet, "/events/{id}", eventsSampleCall(t, app, yk, fiber.MethodGet, ev, ""), fiber.StatusOK)
	eventsSampleStatus(t, fiber.MethodGet, "/events/{id}", eventsSampleCall(t, app, "", fiber.MethodGet, ev, ""), fiber.StatusNotFound)

	// Edits, PUT and PATCH alike.
	eventsSampleStatus(t, fiber.MethodPut, "/events/{id}", eventsSampleCall(t, app, yk, fiber.MethodPut, ev,
		`{"description":"Yeni","capacity":50,"theme":"kurumsal"}`), fiber.StatusOK)
	eventsSampleStatus(t, fiber.MethodPatch, "/events/{id}", eventsSampleCall(t, app, yk, fiber.MethodPatch, ev,
		`{"ticketAccentColor":"#1A2B3C","attendeeNote":"Wi-Fi: misafir"}`), fiber.StatusOK)
	eventsSampleStatus(t, fiber.MethodPatch, "/events/{id}", eventsSampleCall(t, app, yk, fiber.MethodPatch, ev, `{"name":""}`), fiber.StatusBadRequest)

	// The certificate rule and the organizers.
	eventsSampleStatus(t, fiber.MethodGet, "/events/{id}/certificate-rule", eventsSampleCall(t, app, yk, fiber.MethodGet, ev+"/certificate-rule", ""), fiber.StatusOK)
	eventsSampleStatus(t, fiber.MethodPut, "/events/{id}/certificate-rule", eventsSampleCall(t, app, yk, fiber.MethodPut, ev+"/certificate-rule",
		`{"rule":"count","minCount":1,"sessions":[]}`), fiber.StatusOK)
	eventsSampleStatus(t, fiber.MethodGet, "/events/{id}/organizers", eventsSampleCall(t, app, yk, fiber.MethodGet, ev+"/organizers", ""), fiber.StatusOK)
	// EVENT_CO_ORGANIZERS_WRITE is off here.
	eventsSampleStatus(t, fiber.MethodPut, "/events/{id}/organizers", eventsSampleCall(t, app, yk, fiber.MethodPut, ev+"/organizers",
		`{"teams":[],"people":[]}`), fiber.StatusForbidden)

	// The gallery, files and videos: empty changes answer the Event.
	for _, route := range []struct{ method, path, target string }{
		{fiber.MethodPost, "/events/{id}/images", ev + "/images"},
		{fiber.MethodDelete, "/events/{id}/images", ev + "/images"},
		{fiber.MethodPost, "/events/{id}/files", ev + "/files"},
		{fiber.MethodDelete, "/events/{id}/files", ev + "/files"},
		{fiber.MethodPut, "/events/{id}/files/order", ev + "/files/order"},
		{fiber.MethodPost, "/events/{id}/videos", ev + "/videos"},
		{fiber.MethodDelete, "/events/{id}/videos", ev + "/videos"},
		{fiber.MethodPut, "/events/{id}/videos/order", ev + "/videos/order"},
	} {
		eventsSampleStatus(t, route.method, route.path, eventsSampleCall(t, app, yk, route.method, route.target, `[]`), fiber.StatusOK)
	}
	// The draft is no draft to a member who may not see it (ADR 0066).
	eventsSampleStatus(t, fiber.MethodPost, "/events/{id}/files", eventsSampleCall(t, app, member, fiber.MethodPost, ev+"/files", `[]`), fiber.StatusNotFound)
	video := ev + "/videos/" + uuid.NewString() + "/poster"
	eventsSampleStatus(t, fiber.MethodPut, "/events/{id}/videos/{mediaId}/poster", eventsSampleCall(t, app, yk, fiber.MethodPut, video, `{}`), fiber.StatusBadRequest)
	eventsSampleStatus(t, fiber.MethodDelete, "/events/{id}/videos/{mediaId}/poster", eventsSampleCall(t, app, yk, fiber.MethodDelete, video, ""), fiber.StatusNotFound)

	// The ticket image.
	eventsSampleStatus(t, fiber.MethodGet, "/events/{id}/ticket-image", eventsSampleCall(t, app, yk, fiber.MethodGet, ev+"/ticket-image", ""), fiber.StatusOK)
	eventsSampleStatus(t, fiber.MethodPut, "/events/{id}/ticket-image", eventsSampleCall(t, app, yk, fiber.MethodPut, ev+"/ticket-image", `{"source":"auto"}`), fiber.StatusOK)
	eventsSampleStatus(t, fiber.MethodPut, "/events/{id}/ticket-image", eventsSampleCall(t, app, yk, fiber.MethodPut, ev+"/ticket-image", `{"source":"cover"}`), fiber.StatusBadRequest)
	eventsSampleStatus(t, fiber.MethodGet, "/events/{id}/ticket-image",
		eventsSampleCall(t, app, yk, fiber.MethodGet, "/v1/events/"+uuid.NewString()+"/ticket-image", ""), fiber.StatusNotFound)

	// The sample PDF ticket: the Event's editors alone, ten a minute each.
	eventsSampleStatus(t, fiber.MethodPost, "/events/{id}/ticket-preview", eventsSampleCall(t, app, yk, fiber.MethodPost, ev+"/ticket-preview", ""), fiber.StatusOK)
	eventsSampleStatus(t, fiber.MethodPost, "/events/{id}/ticket-preview", eventsSampleCall(t, app, "", fiber.MethodPost, ev+"/ticket-preview", ""), fiber.StatusUnauthorized)
	eventsSampleStatus(t, fiber.MethodPost, "/events/{id}/ticket-preview",
		eventsSampleCall(t, app, yk, fiber.MethodPost, "/v1/events/"+uuid.NewString()+"/ticket-preview", ""), fiber.StatusNotFound)
	for range handlers.TicketPreviewsPerMinute - 2 {
		eventsSampleCall(t, app, yk, fiber.MethodPost, ev+"/ticket-preview", "")
	}
	eventsSampleStatus(t, fiber.MethodPost, "/events/{id}/ticket-preview", eventsSampleCall(t, app, yk, fiber.MethodPost, ev+"/ticket-preview", ""), fiber.StatusTooManyRequests)

	// The status: publish, cancel, undo, unpublish.
	eventsSampleStatus(t, fiber.MethodPost, "/events/{id}/publish", eventsSampleCall(t, app, yk, fiber.MethodPost, ev+"/publish", `{"notifyTicketHolders":false}`), fiber.StatusOK)
	eventsSampleStatus(t, fiber.MethodPost, "/events/{id}/cancel", eventsSampleCall(t, app, yk, fiber.MethodPost, ev+"/cancel", `{"reason":"Hava koşulları"}`), fiber.StatusOK)
	eventsSampleStatus(t, fiber.MethodPost, "/events/{id}/publish", eventsSampleCall(t, app, yk, fiber.MethodPost, ev+"/publish", ""), fiber.StatusConflict)
	eventsSampleStatus(t, fiber.MethodPost, "/events/{id}/uncancel", eventsSampleCall(t, app, yk, fiber.MethodPost, ev+"/uncancel", ""), fiber.StatusOK)
	eventsSampleStatus(t, fiber.MethodPost, "/events/{id}/unpublish", eventsSampleCall(t, app, yk, fiber.MethodPost, ev+"/unpublish", ""), fiber.StatusOK)
	eventsSampleStatus(t, fiber.MethodPost, "/events/{id}/cancel", eventsSampleCall(t, app, yk, fiber.MethodPost, ev+"/cancel", ""), fiber.StatusConflict)
	eventsSampleStatus(t, fiber.MethodPost, "/events/{id}/uncancel", eventsSampleCall(t, app, yk, fiber.MethodPost, ev+"/uncancel", ""), fiber.StatusConflict)

	// The copy: made, then answered again for the same id.
	copyBody := `{"id":"` + uuid.NewString() + `","name":"Hack kopya","startDate":"` + start + `"}`
	eventsSampleStatus(t, fiber.MethodPost, "/events/{id}/copy", eventsSampleCall(t, app, yk, fiber.MethodPost, ev+"/copy", copyBody), fiber.StatusCreated)
	eventsSampleStatus(t, fiber.MethodPost, "/events/{id}/copy", eventsSampleCall(t, app, yk, fiber.MethodPost, ev+"/copy", copyBody), fiber.StatusOK)
	eventsSampleStatus(t, fiber.MethodPost, "/events/{id}/copy", eventsSampleCall(t, app, yk, fiber.MethodPost, ev+"/copy", `{"name":"x"}`), fiber.StatusBadRequest)

	// Feedback, export and the mail list (SkyNotify off).
	eventsSampleStatus(t, fiber.MethodGet, "/events/{id}/feedback", eventsSampleCall(t, app, yk, fiber.MethodGet, ev+"/feedback", ""), fiber.StatusOK)
	eventsSampleStatus(t, fiber.MethodPost, "/events/{id}/feedback/send", eventsSampleCall(t, app, yk, fiber.MethodPost, ev+"/feedback/send", ""), fiber.StatusAccepted)
	eventsSampleStatus(t, fiber.MethodPost, "/events/{id}/feedback/close", eventsSampleCall(t, app, yk, fiber.MethodPost, ev+"/feedback/close", ""), fiber.StatusOK)
	// The Event is a draft again: who may not see it is told it does not
	// exist.
	eventsSampleStatus(t, fiber.MethodPost, "/events/{id}/feedback/close", eventsSampleCall(t, app, member, fiber.MethodPost, ev+"/feedback/close", ""), fiber.StatusNotFound)
	exports := "/v1/events/" + id + "/exports"
	// The file itself needs the Tickets' status store, which only
	// PostgreSQL has: here the refusals.
	eventsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/exports", eventsSampleCall(t, app, yk, fiber.MethodPost,
		"/v1/events/"+uuid.NewString()+"/exports", `{"report":"attendees","format":"csv"}`), fiber.StatusNotFound)
	eventsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/exports",
		eventsSampleCall(t, app, yk, fiber.MethodPost, exports, `{"report":"nope"}`), fiber.StatusBadRequest)
	eventsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/mail-list",
		eventsSampleCall(t, app, yk, fiber.MethodPost, "/v1/events/"+id+"/mail-list", ""), fiber.StatusServiceUnavailable)

	// Delete and restore.
	// A draft again: to a member who may not see it, it does not exist.
	eventsSampleStatus(t, fiber.MethodDelete, "/events/{id}", eventsSampleCall(t, app, member, fiber.MethodDelete, ev, ""), fiber.StatusNotFound)
	eventsSampleStatus(t, fiber.MethodDelete, "/events/{id}", eventsSampleCall(t, app, yk, fiber.MethodDelete, ev, ""), fiber.StatusNoContent)
	eventsSampleStatus(t, fiber.MethodPost, "/events/{id}/restore", eventsSampleCall(t, app, yk, fiber.MethodPost, ev+"/restore", ""), fiber.StatusOK)
}

// The sites' public reads: the ended Events and the calendar feed, each
// with its ETag, and the theme catalogue.
func TestOpenAPISampleEventsPublic(t *testing.T) {
	app, keys := eventsSampleApp(t)
	yk := groupToken(t, keys, ykSub, "/UYELER/YK")
	past := time.Now().Add(-72 * time.Hour).UTC()
	ended := sendJSON(t, app, yk, fiber.MethodPost, "/v1/events", `{"name":"Geçen","location":"YTÜ","ownerTeam":"WEBLAB","startDate":"`+
		past.Format(time.RFC3339)+`","endDate":"`+past.Add(2*time.Hour).Format(time.RFC3339)+`"}`)
	if ended.status != fiber.StatusCreated {
		t.Fatalf("create %d %v", ended.status, ended.body)
	}

	page, header := eventsSampleStatus(t, fiber.MethodGet, "/events", eventsSampleCall(t, app, "", fiber.MethodGet, "/v1/events?period=past&limit=5", ""), fiber.StatusOK)
	if !strings.Contains(string(page), `"items"`) || header.Get(fiber.HeaderETag) == "" {
		t.Fatalf("past page %s, ETag %q", page, header.Get(fiber.HeaderETag))
	}
	eventsSampleStatus(t, fiber.MethodGet, "/events", eventsSampleCall(t, app, "", fiber.MethodGet, "/v1/events?period=past&limit=5", "",
		fiber.HeaderIfNoneMatch, header.Get(fiber.HeaderETag)), fiber.StatusNotModified)
	eventsSampleStatus(t, fiber.MethodGet, "/events", eventsSampleCall(t, app, "", fiber.MethodGet, "/v1/events?period=past&season=nope", ""), fiber.StatusBadRequest)

	feed, header := eventsSampleStatus(t, fiber.MethodGet, "/public/events.ics", eventsSampleCall(t, app, "", fiber.MethodGet, "/v1/public/events.ics?team=WEBLAB", ""), fiber.StatusOK)
	if !strings.HasPrefix(string(feed), "BEGIN:VCALENDAR") {
		t.Fatalf("feed %q", feed)
	}
	eventsSampleStatus(t, fiber.MethodGet, "/public/events.ics", eventsSampleCall(t, app, "", fiber.MethodGet, "/v1/public/events.ics?team=WEBLAB", "",
		fiber.HeaderIfNoneMatch, header.Get(fiber.HeaderETag)), fiber.StatusNotModified)
	eventsSampleStatus(t, fiber.MethodGet, "/public/events.ics", eventsSampleCall(t, app, "", fiber.MethodGet, "/v1/public/events.ics?season=nope", ""), fiber.StatusBadRequest)

	eventsSampleStatus(t, fiber.MethodGet, "/event-themes", eventsSampleCall(t, app, "", fiber.MethodGet, "/v1/event-themes", ""), fiber.StatusOK)
	eventsSampleStatus(t, fiber.MethodGet, "/event-themes", eventsSampleCall(t, app, "bozuk", fiber.MethodGet, "/v1/event-themes", ""), fiber.StatusUnauthorized)
}
