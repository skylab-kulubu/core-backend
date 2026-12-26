package handlers

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// queueCertMail takes queued certificate mails (certificate.CertificateMailer).
type queueCertMail struct{ recCertMail }

func (*queueCertMail) CertificateMail(context.Context, string, string, string, map[string]string) error {
	return nil
}

// POST /v1/events/{id}/certificates/mail/resend and
// POST /v1/certificates/{serial}/mail/resend (docs/certificate-mail.md): 403
// for who may not issue, 400 for an unknown scope, 202 with what was queued,
// 429 for a second resend to all within the cooldown; for one certificate, an
// Idempotency-Key's replay and 429 for the fourth in an hour.
func TestCertificateMailResendHTTP(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	events := event.NewMemoryStore()
	tickets := ticket.NewMemoryStore()
	store := certificate.NewMemoryStore()
	certs := certificate.NewServiceWithOptions(store, tickets, events, user.NewMemoryStore(), az, staticPDF("%PDF-1.4"), &queueCertMail{}, certificate.Options{
		PublicAPIOrigin: "https://api.example.test", VerifyOrigin: "https://skyl.app/c", Templates: store, Jobs: store,
	})
	ev, err := events.Create(ctx, event.Event{Name: "ARTLAB 2026", Location: "YTÜ", OwnerTeam: "ARTLAB", AttendanceRule: certificate.RuleOnce})
	if err != nil {
		t.Fatal(err)
	}
	item, err := tickets.Create(ctx, ticket.Ticket{ID: uuid.New(), EventID: ev.ID, TicketType: ticket.Guest, GuestFirstName: "Ece", GuestLastName: "Su", GuestEmail: "ece@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	cert, err := store.Create(ctx, certificate.Certificate{ID: uuid.New(), EventID: ev.ID, TicketID: item.ID, Serial: "SERIAL1", RecipientName: "Ece Su", RecipientEmail: "ece@example.com", EventName: ev.Name, OwnerTeam: "ARTLAB", VerifyURL: "https://skyl.app/c/SERIAL1"}, []byte("%PDF"))
	if err != nil {
		t.Fatal(err)
	}

	leader := authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/ARGE/ARTLAB/LIDERLER"}}
	member := authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/ARGE/ARTLAB"}}
	type answer struct {
		certificate.MailResend
		Code   string `json:"code"`
		Detail string `json:"detail"`
	}
	key, retryAfter := "", ""
	post := func(who authn.Identity, path, body string) (int, answer) {
		t.Helper()
		ch := NewCertificateHandler(certs)
		app := fiber.New()
		app.Use(func(c fiber.Ctx) error {
			c.Locals(authn.LocalsIdentity, who)
			return c.Next()
		})
		app.Post("/v1/events/:eventId/certificates/mail/resend", ch.ResendEventMails)
		app.Post("/v1/certificates/:serial/mail/resend", ch.ResendMail)
		req := httptest.NewRequest(fiber.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		retryAfter = resp.Header.Get("Retry-After")
		raw, _ := io.ReadAll(resp.Body)
		var out answer
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, out
	}
	eventPath := "/v1/events/" + ev.ID.String() + "/certificates/mail/resend"
	if status, _ := post(member, eventPath, `{"scope":"all"}`); status != fiber.StatusForbidden {
		t.Fatalf("member %d", status)
	}
	for _, tc := range []struct{ body, code string }{
		{`{"scope":1}`, "invalid_body"},
		{`{}`, "resend_scope_invalid"},
		{`{"scope":null}`, "resend_scope_invalid"},
		{`{"scope":"everyone"}`, "resend_scope_invalid"},
	} {
		if status, got := post(leader, eventPath, tc.body); status != fiber.StatusBadRequest || got.Code != tc.code || got.Detail != "Bad Request" {
			t.Fatalf("%s: %d %+v", tc.body, status, got)
		}
	}
	// The queue and scope checks precede the Event lookup.
	if status, got := post(member, eventPath, `{"scope":"everyone"}`); status != fiber.StatusBadRequest || got.Code != "resend_scope_invalid" {
		t.Fatalf("member with an unknown scope: %d %+v", status, got)
	}
	if status, got := post(leader, eventPath, `{"scope":"all"}`); status != fiber.StatusAccepted || got.Queued != 1 {
		t.Fatalf("all %d %+v", status, got)
	}
	if status, got := post(leader, eventPath, `{"scope":"all"}`); status != fiber.StatusTooManyRequests || got.Code != "resend_too_soon" {
		t.Fatalf("all again within the cooldown %d %+v", status, got)
	}
	if status, got := post(leader, "/v1/certificates/"+cert.Serial+"/mail/resend", ``); status != fiber.StatusAccepted || got.Queued != 0 || got.AlreadyQueued != 1 {
		t.Fatalf("one %d %+v", status, got)
	}
	if status, _ := post(member, "/v1/certificates/"+cert.Serial+"/mail/resend", ``); status != fiber.StatusForbidden && status != fiber.StatusNotFound {
		t.Fatalf("member one %d", status)
	}

	send := func() {
		t.Helper()
		if n, err := certs.ProcessMails(ctx, 10); err != nil || n != 1 {
			t.Fatalf("process %d %v", n, err)
		}
	}
	send()
	one := "/v1/certificates/" + cert.Serial + "/mail/resend"
	key = "k-1"
	for i, replayed := range []bool{false, true} {
		if status, got := post(leader, one, ``); status != fiber.StatusAccepted || got.Queued != 1 || got.Replayed != replayed {
			t.Fatalf("with a key, %d: %d %+v", i, status, got)
		}
	}
	send()
	key = ""
	for range 2 {
		if status, got := post(leader, one, ``); status != fiber.StatusAccepted || got.Queued != 1 || got.Replayed {
			t.Fatalf("without a key %d %+v", status, got)
		}
		send()
	}
	if status, got := post(leader, one, ``); status != fiber.StatusTooManyRequests || got.Code != "certificate_resend_rate_limited" || !retryWithin(retryAfter, time.Hour) {
		t.Fatalf("fourth in an hour %d %+v, Retry-After %q", status, got, retryAfter)
	}
	key = strings.Repeat("k", 129)
	if status, got := post(leader, one, ``); status != fiber.StatusBadRequest || got.Code != "request_key_too_long" {
		t.Fatalf("a long key %d %+v", status, got)
	}
}
