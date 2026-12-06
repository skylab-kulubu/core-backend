package httpx_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/ticketpage"
	"github.com/skylab-kulubu/core-backend/internal/ticketqr"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The sample tests of api-belge 08 B: the application, Ticket, door and
// ticket page routes answer as the document says.

// ticketsSampleCall sends method path with token (none when empty) and a
// JSON body (none when empty) and returns the response unread.
func ticketsSampleCall(t *testing.T, app *fiber.App, token, method, path, body string) *http.Response {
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

// ticketsSampleStatus checks resp against the document's operation and
// that it answered want.
func ticketsSampleStatus(t *testing.T, method, path string, resp *http.Response, want int) []byte {
	t.Helper()
	body := documentedResponse(t, method, path, resp)
	if resp.StatusCode != want {
		t.Fatalf("%s %s: %d, want %d: %s", method, path, resp.StatusCode, want, body)
	}
	return body
}

// ticketsSampleID is the id field of a JSON answer.
func ticketsSampleID(t *testing.T, r jsonResponse) string {
	t.Helper()
	id, _ := r.body["id"].(string)
	if id == "" {
		t.Fatalf("no id: %d %v", r.status, r.body)
	}
	return id
}

func TestOpenAPISampleTickets(t *testing.T) {
	keys := testauth.New(t)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	app := httpx.New(deps)
	yk := groupToken(t, keys, ykSub, "/UYELER/YK")
	member := groupToken(t, keys, memberSub, "/UYELER/ARGE/GAMELAB")

	eventID := ticketsSampleID(t, sendJSON(t, app, yk, fiber.MethodPost, "/v1/events", `{"name":"Hack","location":"YTÜ","ownerTeam":"WEBLAB"}`))
	events := "/v1/events/" + eventID

	// Applications: a member's own, twice; a guest the operator adds; a
	// member who may not add one; a person nobody knows.
	applied := ticketsSampleCall(t, app, member, fiber.MethodPost, events+"/applications/me", `{"joinWaitlist":false}`)
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/applications/me", applied, fiber.StatusCreated)
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/applications/me",
		ticketsSampleCall(t, app, member, fiber.MethodPost, events+"/applications/me", ""), fiber.StatusConflict)
	memberTicket := ticketsSampleID(t, sendJSON(t, app, member, fiber.MethodGet, "/v1/tickets/user/"+memberSub+"/event/"+eventID, ""))
	guest := `{"firstName":"Ada","lastName":"Lovelace","email":"ada@example.com","consents":[]}`
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/applications/guest",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, events+"/applications/guest", guest), fiber.StatusCreated)
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/applications/guest",
		ticketsSampleCall(t, app, member, fiber.MethodPost, events+"/applications/guest", guest), fiber.StatusForbidden)
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/applications/guest",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, events+"/applications/guest", `{"firstName":"Ada"}`), fiber.StatusBadRequest)
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/applications/users/{userId}",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, events+"/applications/users/"+uuid.NewString(), ""), fiber.StatusNotFound)
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/applications/users/{userId}",
		ticketsSampleCall(t, app, member, fiber.MethodPost, events+"/applications/users/"+ykSub, ""), fiber.StatusForbidden)

	// The Event's lists.
	ticketsSampleStatus(t, fiber.MethodGet, "/events/{eventId}/assignable-users",
		ticketsSampleCall(t, app, yk, fiber.MethodGet, events+"/assignable-users?q=ad", ""), fiber.StatusOK)
	list := ticketsSampleStatus(t, fiber.MethodGet, "/events/{eventId}/tickets",
		ticketsSampleCall(t, app, yk, fiber.MethodGet, events+"/tickets", ""), fiber.StatusOK)
	if !strings.Contains(string(list), "ada@example.com") {
		t.Fatalf("the Event's Tickets miss the guest: %s", list)
	}
	ticketsSampleStatus(t, fiber.MethodGet, "/events/{eventId}/tickets",
		ticketsSampleCall(t, app, yk, fiber.MethodGet, events+"/tickets?status=all", ""), fiber.StatusOK)
	ticketsSampleStatus(t, fiber.MethodGet, "/events/{eventId}/tickets",
		ticketsSampleCall(t, app, yk, fiber.MethodGet, events+"/tickets?status=gone", ""), fiber.StatusBadRequest)
	ticketsSampleStatus(t, fiber.MethodGet, "/events/{eventId}/tickets",
		ticketsSampleCall(t, app, member, fiber.MethodGet, events+"/tickets", ""), fiber.StatusForbidden)

	// The member's own Tickets, and the lists by holder.
	ticketsSampleStatus(t, fiber.MethodGet, "/tickets/me", ticketsSampleCall(t, app, member, fiber.MethodGet, "/v1/tickets/me?include=waitlisted,cancelled", ""), fiber.StatusOK)
	ticketsSampleStatus(t, fiber.MethodGet, "/tickets/me", ticketsSampleCall(t, app, member, fiber.MethodGet, "/v1/tickets/me?include=gone", ""), fiber.StatusBadRequest)
	ticketsSampleStatus(t, fiber.MethodGet, "/tickets/me", ticketsSampleCall(t, app, "", fiber.MethodGet, "/v1/tickets/me", ""), fiber.StatusUnauthorized)
	ticketsSampleStatus(t, fiber.MethodGet, "/tickets/user/{userId}/event/{eventId}",
		ticketsSampleCall(t, app, member, fiber.MethodGet, "/v1/tickets/user/"+memberSub+"/event/"+eventID, ""), fiber.StatusOK)
	ticketsSampleStatus(t, fiber.MethodGet, "/tickets/{id}", ticketsSampleCall(t, app, member, fiber.MethodGet, "/v1/tickets/"+memberTicket, ""), fiber.StatusOK)
	ticketsSampleStatus(t, fiber.MethodGet, "/tickets/{id}", ticketsSampleCall(t, app, member, fiber.MethodGet, "/v1/tickets/"+uuid.NewString(), ""), fiber.StatusNotFound)
	ticketsSampleStatus(t, fiber.MethodGet, "/tickets", ticketsSampleCall(t, app, member, fiber.MethodGet, "/v1/tickets?userId="+memberSub, ""), fiber.StatusOK)
	byEmail := ticketsSampleCall(t, app, yk, fiber.MethodGet, "/v1/tickets?email=ada@example.com", "")
	if byEmail.Header.Get("Deprecation") == "" {
		t.Fatal("GET /v1/tickets?email= without its Deprecation header")
	}
	ticketsSampleStatus(t, fiber.MethodGet, "/tickets", byEmail, fiber.StatusOK)
	ticketsSampleStatus(t, fiber.MethodGet, "/tickets", ticketsSampleCall(t, app, member, fiber.MethodGet, "/v1/tickets", ""), fiber.StatusBadRequest)
	ticketsSampleStatus(t, fiber.MethodPost, "/tickets/search",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, "/v1/tickets/search", `{"email":"ada@example.com"}`), fiber.StatusOK)
	ticketsSampleStatus(t, fiber.MethodPost, "/tickets/search",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, "/v1/tickets/search", `{"userId":"not an id"}`), fiber.StatusBadRequest)

	// The guest's Ticket: resend and renewal (no mail store here), an
	// operator's cancellation and its taking back, "Öne al" on an active
	// one.
	guestTicket := ticketsSampleID(t, sendJSON(t, app, yk, fiber.MethodPost, events+"/applications/guest", guest))
	tickets := "/v1/tickets/" + guestTicket
	ticketsSampleStatus(t, fiber.MethodPost, "/tickets/{id}/notification",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, tickets+"/notification", ""), fiber.StatusConflict)
	ticketsSampleStatus(t, fiber.MethodPost, "/tickets/{id}/notification",
		ticketsSampleCall(t, app, member, fiber.MethodPost, tickets+"/notification", ""), fiber.StatusForbidden)
	ticketsSampleStatus(t, fiber.MethodPost, "/tickets/{id}/access-key/rotate",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, tickets+"/access-key/rotate?notify=maybe", ""), fiber.StatusBadRequest)
	ticketsSampleStatus(t, fiber.MethodPost, "/tickets/{id}/access-key/rotate",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, tickets+"/access-key/rotate?notify=false", ""), fiber.StatusConflict)
	ticketsSampleStatus(t, fiber.MethodPost, "/tickets/{id}/cancel",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, tickets+"/cancel", `{"reason":"Çift kayıt","notify":false}`), fiber.StatusOK)
	ticketsSampleStatus(t, fiber.MethodPost, "/tickets/{id}/promote",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, tickets+"/promote", ""), fiber.StatusConflict)
	ticketsSampleStatus(t, fiber.MethodPost, "/tickets/{id}/restore",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, tickets+"/restore", ""), fiber.StatusOK)
	ticketsSampleStatus(t, fiber.MethodPost, "/tickets/{id}/promote",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, tickets+"/promote", ""), fiber.StatusOK)
	ticketsSampleStatus(t, fiber.MethodPost, "/tickets/{id}/cancel",
		ticketsSampleCall(t, app, member, fiber.MethodPost, tickets+"/cancel", ""), fiber.StatusNotFound)

	// The attendee import.
	importBody := `{"text":"E-posta,Ad,Soyad\ngrace@example.com,Grace,Hopper\nada@example.com,Ada,Lovelace","sendMail":false}`
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/attendee-imports/preview",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, events+"/attendee-imports/preview", importBody), fiber.StatusOK)
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/attendee-imports",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, events+"/attendee-imports", importBody), fiber.StatusOK)
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/attendee-imports/preview",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, events+"/attendee-imports/preview", `{"text":""}`), fiber.StatusBadRequest)
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/attendee-imports",
		ticketsSampleCall(t, app, member, fiber.MethodPost, events+"/attendee-imports", importBody), fiber.StatusForbidden)

	// A Session's desk check-in of the member's Ticket, and its taking back.
	day := ticketsSampleID(t, sendJSON(t, app, yk, fiber.MethodPost, "/v1/event-days", `{"eventId":"`+eventID+`","name":"Gün 1"}`))
	session := ticketsSampleID(t, sendJSON(t, app, yk, fiber.MethodPost, "/v1/sessions",
		`{"eventDayId":"`+day+`","title":"Açılış","speakerName":"Ada","sessionType":"PRESENTATION"}`))
	checkIn := "/v1/tickets/" + memberTicket + "/sessions/" + session + "/check-in"
	ticketsSampleStatus(t, fiber.MethodPost, "/tickets/{ticketId}/sessions/{sessionId}/check-in",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, checkIn, ""), fiber.StatusCreated)
	ticketsSampleStatus(t, fiber.MethodPost, "/tickets/{ticketId}/sessions/{sessionId}/check-in",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, checkIn, ""), fiber.StatusConflict)
	ticketsSampleStatus(t, fiber.MethodDelete, "/tickets/{ticketId}/sessions/{sessionId}/check-in",
		ticketsSampleCall(t, app, yk, fiber.MethodDelete, checkIn, ""), fiber.StatusNoContent)
	ticketsSampleStatus(t, fiber.MethodDelete, "/tickets/{ticketId}/sessions/{sessionId}/check-in",
		ticketsSampleCall(t, app, yk, fiber.MethodDelete, checkIn, ""), fiber.StatusNotFound)
	ticketsSampleStatus(t, fiber.MethodPost, "/tickets/{ticketId}/sessions/{sessionId}/check-in",
		ticketsSampleCall(t, app, member, fiber.MethodPost, checkIn, ""), fiber.StatusForbidden)
}

func TestOpenAPISampleDoor(t *testing.T) {
	keys := testauth.New(t)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	app := httpx.New(deps)
	yk := groupToken(t, keys, ykSub, "/UYELER/YK")
	member := groupToken(t, keys, memberSub, "/UYELER/ARGE/GAMELAB")

	eventID := ticketsSampleID(t, sendJSON(t, app, yk, fiber.MethodPost, "/v1/events",
		`{"name":"Gece Kodu","location":"YTÜ","ownerTeam":"WEBLAB","entryMode":"venue"}`))
	events := "/v1/events/" + eventID
	if applied := sendJSON(t, app, yk, fiber.MethodPost, events+"/applications/guest",
		`{"firstName":"Ada","lastName":"Lovelace","email":"ada@example.com"}`); applied.status != fiber.StatusCreated {
		t.Fatalf("guest apply %d %v", applied.status, applied.body)
	}
	if applied := sendJSON(t, app, yk, fiber.MethodPost, events+"/applications/me", ""); applied.status != fiber.StatusCreated {
		t.Fatalf("apply %d %v", applied.status, applied.body)
	}

	ticketsSampleStatus(t, fiber.MethodGet, "/door/events", ticketsSampleCall(t, app, yk, fiber.MethodGet, "/v1/door/events", ""), fiber.StatusOK)
	ticketsSampleStatus(t, fiber.MethodGet, "/door/events", ticketsSampleCall(t, app, "", fiber.MethodGet, "/v1/door/events", ""), fiber.StatusUnauthorized)
	ticketsSampleStatus(t, fiber.MethodGet, "/events/{eventId}/door-attendees",
		ticketsSampleCall(t, app, yk, fiber.MethodGet, events+"/door-attendees?q=ada", ""), fiber.StatusOK)
	ticketsSampleStatus(t, fiber.MethodGet, "/events/{eventId}/door-attendees",
		ticketsSampleCall(t, app, member, fiber.MethodGet, events+"/door-attendees?q=ada", ""), fiber.StatusForbidden)

	// The desk: the guest in, then again; the scanner: YK's SkyPass.
	resolved := ticketsSampleCall(t, app, yk, fiber.MethodPost, events+"/entries/resolve", `{"query":"ada@example.com"}`)
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/entries/resolve", resolved, fiber.StatusCreated)
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/entries/resolve",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, events+"/entries/resolve", `{"query":"ada@example.com"}`), fiber.StatusConflict)
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/entries/resolve",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, events+"/entries/resolve", `{}`), fiber.StatusBadRequest)
	pass := sendJSON(t, app, yk, fiber.MethodPost, "/v1/skypass/qr", "")
	passToken, _ := pass.body["token"].(string)
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/entries/scan",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, events+"/entries/scan", `{"token":"`+passToken+`"}`), fiber.StatusCreated)
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/entries/scan",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, events+"/entries/scan", `{"token":"`+passToken+`"}`), fiber.StatusConflict)
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/entries/scan",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, events+"/entries/scan", `{"token":"`+passToken+`","scannedAt":"yesterday"}`), fiber.StatusBadRequest)
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/entries/scan",
		ticketsSampleCall(t, app, member, fiber.MethodPost, events+"/entries/scan", `{"token":"`+passToken+`"}`), fiber.StatusForbidden)

	// What the door wrote.
	ticketsSampleStatus(t, fiber.MethodGet, "/events/{eventId}/entries/summary",
		ticketsSampleCall(t, app, yk, fiber.MethodGet, events+"/entries/summary", ""), fiber.StatusOK)
	var entries []map[string]any
	if err := json.Unmarshal(ticketsSampleStatus(t, fiber.MethodGet, "/events/{eventId}/entries",
		ticketsSampleCall(t, app, yk, fiber.MethodGet, events+"/entries", ""), fiber.StatusOK), &entries); err != nil || len(entries) != 2 {
		t.Fatalf("entries %v %v", entries, err)
	}
	ticketsSampleStatus(t, fiber.MethodGet, "/events/{eventId}/entries",
		ticketsSampleCall(t, app, yk, fiber.MethodGet, events+"/entries?date=yesterday", ""), fiber.StatusBadRequest)
	entryID, _ := entries[0]["id"].(string)
	ticketsSampleStatus(t, fiber.MethodDelete, "/events/{eventId}/entries/{entryId}",
		ticketsSampleCall(t, app, yk, fiber.MethodDelete, events+"/entries/"+entryID, ""), fiber.StatusNoContent)
	ticketsSampleStatus(t, fiber.MethodDelete, "/events/{eventId}/entries/{entryId}",
		ticketsSampleCall(t, app, yk, fiber.MethodDelete, events+"/entries/"+entryID, ""), fiber.StatusNotFound)

	// Walk-in: a new person, then the same e-mail again.
	walkIn := `{"firstName":"Grace","lastName":"Hopper","email":"grace@example.com","grade":"2"}`
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/entries/walk-in",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, events+"/entries/walk-in", walkIn), fiber.StatusCreated)
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/entries/walk-in",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, events+"/entries/walk-in", walkIn), fiber.StatusConflict)
	ticketsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/entries/walk-in",
		ticketsSampleCall(t, app, yk, fiber.MethodPost, events+"/entries/walk-in", `{"firstName":"Grace","lastName":"Hopper","email":"grace"}`), fiber.StatusBadRequest)
}

// ticketsSampleRenderer draws every PDF as a few bytes.
type ticketsSampleRenderer struct{}

func (ticketsSampleRenderer) TaggedPDF(context.Context, string, string) ([]byte, error) {
	return []byte("%PDF-1.7 bilet"), nil
}

// ticketsSampleEntries answers the page's check-ins: none yet, on an
// Event a week ahead.
type ticketsSampleEntries struct{ ev event.Event }

func (e ticketsSampleEntries) PageCheckIns(context.Context, string) (ticket.PageCheckIns, error) {
	return ticket.PageCheckIns{Held: true, Event: e.ev}, nil
}

func TestOpenAPISampleTicketPage(t *testing.T) {
	passKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer := ticketqr.NewSigner(ticketqr.DeriveKey(passKey), ticketqr.Config{})
	store, events, users := ticket.NewMemoryStore(), event.NewMemoryStore(), user.NewMemoryStore()
	start := time.Now().Add(7 * 24 * time.Hour).Truncate(time.Hour)
	end := start.Add(8 * time.Hour)
	ev, err := events.Create(t.Context(), event.Event{Name: "Yapay Zeka Kampı", Location: "YTÜ Davutpaşa", OwnerTeam: "AILAB", StartDate: &start, EndDate: &end})
	if err != nil {
		t.Fatal(err)
	}
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	lead := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/AILAB/LIDERLER"}}
	applied, err := ticket.NewService(store, events, az, users, signer).ApplyGuest(t.Context(), lead, ev.ID, ticket.GuestInfo{
		FirstName: "Elif", LastName: "Yılmaz", Email: "elif@example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	page := ticketpage.New(store, events, users, signer, ticketsSampleRenderer{}, nil, ticketpage.Config{
		Page: ticket.PageConfig{Grace: ticket.DefaultPageGrace}, APIOrigin: "https://api.example.test",
	})
	page.Entries = ticketsSampleEntries{ev: ev}
	deps := memoryDeps()
	deps.TicketPage = page
	app := httpx.New(deps)
	key := "/v1/public/tickets/" + applied.Ticket.AccessKey

	ticketsSampleStatus(t, fiber.MethodGet, "/public/tickets/{key}", ticketsSampleCall(t, app, "", fiber.MethodGet, key, ""), fiber.StatusOK)
	ticketsSampleStatus(t, fiber.MethodGet, "/public/tickets/{key}",
		ticketsSampleCall(t, app, "", fiber.MethodGet, "/v1/public/tickets/ABCDEFGHIJKLMNOPQRSTUVWXYZ", ""), fiber.StatusNotFound)
	if png := ticketsSampleStatus(t, fiber.MethodGet, "/public/tickets/{key}/qr.png",
		ticketsSampleCall(t, app, "", fiber.MethodGet, key+"/qr.png", ""), fiber.StatusOK); !strings.HasPrefix(string(png), "\x89PNG") {
		t.Fatal("qr.png is not a PNG")
	}
	if pdf := ticketsSampleStatus(t, fiber.MethodGet, "/public/tickets/{key}/pdf",
		ticketsSampleCall(t, app, "", fiber.MethodGet, key+"/pdf", ""), fiber.StatusOK); !strings.HasPrefix(string(pdf), "%PDF") {
		t.Fatal("pdf is not a PDF")
	}
	ticketsSampleStatus(t, fiber.MethodGet, "/public/tickets/{key}/check-ins",
		ticketsSampleCall(t, app, "", fiber.MethodGet, key+"/check-ins", ""), fiber.StatusOK)
	ticketsSampleStatus(t, fiber.MethodPost, "/public/tickets/{key}/cancel",
		ticketsSampleCall(t, app, "", fiber.MethodPost, key+"/cancel", ""), fiber.StatusOK)
	// A cancelled Ticket has no QR and no PDF.
	ticketsSampleStatus(t, fiber.MethodGet, "/public/tickets/{key}/qr.png",
		ticketsSampleCall(t, app, "", fiber.MethodGet, key+"/qr.png", ""), fiber.StatusGone)
	ticketsSampleStatus(t, fiber.MethodGet, "/public/tickets/{key}/pdf",
		ticketsSampleCall(t, app, "", fiber.MethodGet, key+"/pdf", ""), fiber.StatusGone)
}
