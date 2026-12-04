package httpx_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The sample tests of api-belge 10 A: the certificate routes answer as
// the document says.

// certificatesSampleCall sends method target with token (none when empty)
// and a JSON body (none when empty) and returns the response unread.
func certificatesSampleCall(t *testing.T, app *fiber.App, token, method, target, body string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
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

// certificatesSampleStatus checks resp against the document's operation
// method path and that it answered want.
func certificatesSampleStatus(t *testing.T, method, path string, resp *http.Response, want int) []byte {
	t.Helper()
	body := documentedResponse(t, method, path, resp)
	if resp.StatusCode != want {
		t.Fatalf("%s %s: %d, want %d: %s", method, path, resp.StatusCode, want, body)
	}
	return body
}

// certificatesSampleSerial is the seeded certificate's serial.
const certificatesSampleSerial = "75E614C7A33C08CB5C04804D6C24F9E7"

// certificatesSampleApp is the assembled app whose certificate service
// shares its Event and Ticket stores with the test, and that store.
func certificatesSampleApp(t *testing.T) (*fiber.App, *testauth.Bundle, *certificate.MemoryStore, *ticket.MemoryStore) {
	t.Helper()
	keys := testauth.New(t)
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	events := event.NewMemoryStore()
	tickets := ticket.NewMemoryStore()
	users := user.NewMemoryStore()
	store := certificate.NewMemoryStore()
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	deps.Events = event.NewService(events, az)
	deps.Tickets = ticket.NewService(tickets, events, az, users)
	deps.Certificates = certificate.NewService(store, tickets, events, users, az, nil, nil, "https://api.example.test")
	return httpx.New(deps), keys, store, tickets
}

// certificatesSampleSeed writes a guest Ticket on eventID with an active
// certificate the member owns, and the club's template, bound and
// published. It returns the Ticket's id.
func certificatesSampleSeed(t *testing.T, store *certificate.MemoryStore, tickets *ticket.MemoryStore, eventID uuid.UUID) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	held, err := tickets.Create(ctx, ticket.Ticket{EventID: eventID, TicketType: ticket.Guest, GuestFirstName: "Ayşe", GuestLastName: "Yılmaz", GuestEmail: "ayse@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	owner := uuid.MustParse(memberSub)
	if _, err := store.Create(ctx, certificate.Certificate{
		EventID: eventID, TicketID: held.ID, OwnerID: &owner, Serial: certificatesSampleSerial,
		RecipientName: "Ayşe Yılmaz", RecipientEmail: "ayse@example.com", EventName: "Hack", OwnerTeam: "WEBLAB",
		VerifyURL: "https://skyl.app/c/" + certificatesSampleSerial, TemplateSource: certificate.SourceClubDefault,
	}, []byte("%PDF-1.4 sample")); err != nil {
		t.Fatal(err)
	}
	template, err := store.CreateTemplate(ctx, certificate.Template{Name: "Kulüp", OwnerTeam: "SKY_LAB", SourceKind: "layout"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateVersion(ctx, certificate.TemplateVersion{TemplateID: template.ID, Version: 1, Checksum: "sample"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetBinding(ctx, certificate.Binding{Scope: certificate.ScopeClub, ScopeKey: "SKY_LAB", TemplateID: template.ID}); err != nil {
		t.Fatal(err)
	}
	return held.ID
}

func TestOpenAPISampleCertificates(t *testing.T) {
	t.Setenv("CERTIFICATE_PUBLIC_PAGE_ORIGIN", "https://yildizskylab.com/sertifika")
	app, keys, store, tickets := certificatesSampleApp(t)
	yk := groupToken(t, keys, ykSub, "/UYELER/YK")
	member := groupToken(t, keys, memberSub, "/UYELER/ARGE/GAMELAB")

	created := sendJSON(t, app, yk, fiber.MethodPost, "/v1/events", `{"name":"Hack","location":"YTÜ","ownerTeam":"WEBLAB"}`)
	if created.status != fiber.StatusCreated {
		t.Fatalf("create %d %v", created.status, created.body)
	}
	eventID := uuid.MustParse(created.body["id"].(string))
	certificatesSampleSeed(t, store, tickets, eventID)
	other, err := tickets.Create(context.Background(), ticket.Ticket{EventID: eventID, TicketType: ticket.Guest, GuestFirstName: "Ali", GuestLastName: "Kaya", GuestEmail: "ali@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	events := "/v1/events/" + eventID.String() + "/certificates"
	serial := "/v1/certificates/" + certificatesSampleSerial

	// The public routes: the verification under both names, the PDF, the
	// QR and the link to the site's page.
	body := certificatesSampleStatus(t, fiber.MethodGet, "/public/certificates/{serial}",
		certificatesSampleCall(t, app, "", fiber.MethodGet, "/v1/public/certificates/"+certificatesSampleSerial, ""), fiber.StatusOK)
	if !strings.Contains(string(body), `"status":"valid"`) || strings.Contains(string(body), "ayse@example.com") {
		t.Fatalf("public verification %s", body)
	}
	certificatesSampleStatus(t, fiber.MethodGet, "/public/certificates/{serial}",
		certificatesSampleCall(t, app, "", fiber.MethodGet, "/v1/public/certificates/UNKNOWN", ""), fiber.StatusNotFound)
	certificatesSampleStatus(t, fiber.MethodGet, "/certificates/verify/{serial}",
		certificatesSampleCall(t, app, "", fiber.MethodGet, "/v1/certificates/verify/"+certificatesSampleSerial, ""), fiber.StatusOK)
	certificatesSampleStatus(t, fiber.MethodGet, "/certificates/verify/{serial}/pdf",
		certificatesSampleCall(t, app, "", fiber.MethodGet, "/v1/certificates/verify/"+certificatesSampleSerial+"/pdf", ""), fiber.StatusOK)
	certificatesSampleStatus(t, fiber.MethodGet, "/certificates/verify/{serial}/qr",
		certificatesSampleCall(t, app, "", fiber.MethodGet, "/v1/certificates/verify/"+certificatesSampleSerial+"/qr?size=128", ""), fiber.StatusOK)
	certificatesSampleStatus(t, fiber.MethodGet, "/certificates/verify/{serial}/qr",
		certificatesSampleCall(t, app, "", fiber.MethodGet, "/v1/certificates/verify/UNKNOWN/qr", ""), fiber.StatusNotFound)
	page := certificatesSampleCall(t, app, "", fiber.MethodGet, "/v1/go/c/"+certificatesSampleSerial, "")
	certificatesSampleStatus(t, fiber.MethodGet, "/go/c/{serial}", page, fiber.StatusFound)
	if got, want := page.Header.Get(fiber.HeaderLocation), "https://yildizskylab.com/sertifika/"+certificatesSampleSerial; got != want {
		t.Fatalf("location %q, want %q", got, want)
	}

	// The member's own.
	mine := certificatesSampleStatus(t, fiber.MethodGet, "/certificates/me",
		certificatesSampleCall(t, app, member, fiber.MethodGet, "/v1/certificates/me", ""), fiber.StatusOK)
	if !strings.Contains(string(mine), certificatesSampleSerial) {
		t.Fatalf("mine %s", mine)
	}
	certificatesSampleStatus(t, fiber.MethodGet, "/certificates/me",
		certificatesSampleCall(t, app, "", fiber.MethodGet, "/v1/certificates/me", ""), fiber.StatusUnauthorized)

	// The Event's workspace.
	certificatesSampleStatus(t, fiber.MethodGet, "/events/{eventId}/certificates",
		certificatesSampleCall(t, app, yk, fiber.MethodGet, events, ""), fiber.StatusOK)
	certificatesSampleStatus(t, fiber.MethodGet, "/events/{eventId}/certificates",
		certificatesSampleCall(t, app, member, fiber.MethodGet, events, ""), fiber.StatusForbidden)
	certificatesSampleStatus(t, fiber.MethodGet, "/events/{eventId}/certificates",
		certificatesSampleCall(t, app, yk, fiber.MethodGet, "/v1/events/nope/certificates", ""), fiber.StatusBadRequest)
	certificatesSampleStatus(t, fiber.MethodGet, "/events/{eventId}/certificates/summary",
		certificatesSampleCall(t, app, yk, fiber.MethodGet, events+"/summary", ""), fiber.StatusOK)
	certificatesSampleStatus(t, fiber.MethodGet, "/events/{eventId}/certificates/summary",
		certificatesSampleCall(t, app, yk, fiber.MethodGet, "/v1/events/"+uuid.NewString()+"/certificates/summary", ""), fiber.StatusNotFound)
	certificatesSampleStatus(t, fiber.MethodGet, "/events/{eventId}/certificates/attendance",
		certificatesSampleCall(t, app, yk, fiber.MethodGet, events+"/attendance", ""), fiber.StatusOK)
	certificatesSampleStatus(t, fiber.MethodGet, "/events/{eventId}/certificates/template",
		certificatesSampleCall(t, app, yk, fiber.MethodGet, events+"/template", ""), fiber.StatusOK)
	certificatesSampleStatus(t, fiber.MethodGet, "/events/{eventId}/certificates/template",
		certificatesSampleCall(t, app, member, fiber.MethodGet, events+"/template", ""), fiber.StatusForbidden)
	// No renderer is set up here.
	certificatesSampleStatus(t, fiber.MethodPost, "/events/{eventId}/certificates/preview",
		certificatesSampleCall(t, app, yk, fiber.MethodPost, events+"/preview", ""), fiber.StatusServiceUnavailable)

	// A manual issue: with a justification, without a ticket.
	certificatesSampleStatus(t, fiber.MethodPost, "/events/{eventId}/certificates/issue",
		certificatesSampleCall(t, app, yk, fiber.MethodPost, events+"/issue",
			`{"ticketId":"`+other.ID.String()+`","justification":"Son oturuma görevli olarak katıldı"}`), fiber.StatusAccepted)
	certificatesSampleStatus(t, fiber.MethodPost, "/events/{eventId}/certificates/issue",
		certificatesSampleCall(t, app, yk, fiber.MethodPost, events+"/issue", `{"justification":"x"}`), fiber.StatusBadRequest)
	certificatesSampleStatus(t, fiber.MethodPost, "/events/{eventId}/certificates/issue",
		certificatesSampleCall(t, app, member, fiber.MethodPost, events+"/issue", `{"ticketId":"`+other.ID.String()+`"}`), fiber.StatusForbidden)

	// The attendance closes once, under a rule that issues; the rescan
	// opens after it.
	certificatesSampleStatus(t, fiber.MethodPost, "/events/{eventId}/certificates/finalize",
		certificatesSampleCall(t, app, yk, fiber.MethodPost, events+"/finalize", ""), fiber.StatusBadRequest)
	if rule := sendJSON(t, app, yk, fiber.MethodPut, "/v1/events/"+eventID.String()+"/certificate-rule",
		`{"rule":"count","minCount":1,"sessions":[]}`); rule.status != fiber.StatusOK {
		t.Fatalf("certificate rule %d %v", rule.status, rule.body)
	}
	certificatesSampleStatus(t, fiber.MethodPost, "/events/{eventId}/certificates/rescan",
		certificatesSampleCall(t, app, yk, fiber.MethodPost, events+"/rescan", ""), fiber.StatusConflict)
	certificatesSampleStatus(t, fiber.MethodPost, "/events/{eventId}/certificates/finalize",
		certificatesSampleCall(t, app, yk, fiber.MethodPost, events+"/finalize", ""), fiber.StatusAccepted)
	certificatesSampleStatus(t, fiber.MethodPost, "/events/{eventId}/certificates/recompute",
		certificatesSampleCall(t, app, yk, fiber.MethodPost, events+"/recompute", ""), fiber.StatusConflict)
	certificatesSampleStatus(t, fiber.MethodPost, "/events/{eventId}/certificates/rescan",
		certificatesSampleCall(t, app, yk, fiber.MethodPost, events+"/rescan", ""), fiber.StatusOK)

	// The mails: no certificate mail queue is set up here (503
	// certificate_mail_unavailable: the server's setup, not the request).
	certificatesSampleStatus(t, fiber.MethodPost, "/events/{eventId}/certificates/mail/resend",
		certificatesSampleCall(t, app, yk, fiber.MethodPost, events+"/mail/resend", `{"scope":"failed"}`), fiber.StatusServiceUnavailable)
	certificatesSampleStatus(t, fiber.MethodPost, "/certificates/{serial}/mail/resend",
		certificatesSampleCall(t, app, yk, fiber.MethodPost, serial+"/mail/resend", ""), fiber.StatusServiceUnavailable)

	// One certificate: reissued, then revoked, twice.
	certificatesSampleStatus(t, fiber.MethodPost, "/certificates/{serial}/reissue",
		certificatesSampleCall(t, app, member, fiber.MethodPost, serial+"/reissue", ""), fiber.StatusForbidden)
	certificatesSampleStatus(t, fiber.MethodPost, "/certificates/{serial}/reissue",
		certificatesSampleCall(t, app, yk, fiber.MethodPost, serial+"/reissue", ""), fiber.StatusAccepted)
	certificatesSampleStatus(t, fiber.MethodPost, "/certificates/{serial}/revoke",
		certificatesSampleCall(t, app, yk, fiber.MethodPost, serial+"/revoke", ""), fiber.StatusNoContent)
	certificatesSampleStatus(t, fiber.MethodPost, "/certificates/{serial}/revoke",
		certificatesSampleCall(t, app, yk, fiber.MethodPost, serial+"/revoke", ""), fiber.StatusNoContent)
	certificatesSampleStatus(t, fiber.MethodPost, "/certificates/{serial}/revoke",
		certificatesSampleCall(t, app, yk, fiber.MethodPost, "/v1/certificates/UNKNOWN/revoke", ""), fiber.StatusNotFound)
	revoked := certificatesSampleStatus(t, fiber.MethodGet, "/certificates/verify/{serial}",
		certificatesSampleCall(t, app, "", fiber.MethodGet, "/v1/certificates/verify/"+certificatesSampleSerial, ""), fiber.StatusOK)
	if !strings.Contains(string(revoked), `"status":"revoked"`) || strings.Contains(string(revoked), "pdfUrl") {
		t.Fatalf("revoked verification %s", revoked)
	}
	certificatesSampleStatus(t, fiber.MethodGet, "/certificates/verify/{serial}/pdf",
		certificatesSampleCall(t, app, "", fiber.MethodGet, "/v1/certificates/verify/"+certificatesSampleSerial+"/pdf", ""), fiber.StatusNotFound)
}
