package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type staticPDF []byte

func (s staticPDF) PDF(context.Context, string) ([]byte, error) {
	return []byte(s), nil
}

type recCertMail struct{ n int }

func (r *recCertMail) Certificate(context.Context, string, string, map[string]string) {
	r.n++
}

func TestCertificateIssueProblemCodes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	events, tickets, store := event.NewMemoryStore(), ticket.NewMemoryStore(), certificate.NewMemoryStore()
	ev, err := events.Create(ctx, event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB"})
	if err != nil {
		t.Fatal(err)
	}
	tk, err := tickets.Create(ctx, ticket.Ticket{EventID: ev.ID, TicketType: ticket.Guest, GuestEmail: "guest@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(ctx, certificate.Certificate{EventID: ev.ID, TicketID: tk.ID, Serial: "ACTIVE"}, nil); err != nil {
		t.Fatal(err)
	}
	svc := certificate.NewServiceWithOptions(store, tickets, events, user.NewMemoryStore(),
		authz.NewAuthorizer(authz.DefaultPolicy()), nil, nil, certificate.Options{Templates: store, Jobs: store})
	h := NewCertificateHandler(svc)
	appAs := func(ident authn.Identity) *fiber.App {
		app := fiber.New()
		app.Use(func(c fiber.Ctx) error {
			if ident.ID != uuid.Nil {
				c.Locals(authn.LocalsIdentity, ident)
			}
			return c.Next()
		})
		app.Get("/v1/events/:eventId/certificates", h.ListByEvent)
		app.Post("/v1/events/:eventId/certificates/issue", h.Issue)
		app.Post("/v1/events/:eventId/certificates/finalize", h.Finalize)
		app.Post("/v1/events/:eventId/certificates/recompute", h.Recompute)
		return app
	}
	app := appAs(weblabLeader())
	badPath := "/v1/events/bad/certificates/issue"
	path := "/v1/events/" + ev.ID.String() + "/certificates/issue"
	wantCode(t, "anonymous", callCoded(t, appAs(authn.Identity{}), fiber.MethodPost, badPath, "{"), fiber.StatusUnauthorized, "")
	got := callCoded(t, app, fiber.MethodPost, badPath, "{")
	wantCode(t, "event id", got, fiber.StatusBadRequest, "invalid_id")
	if got.body["param"] != "eventId" {
		t.Fatalf("param: %s", got.raw)
	}
	for _, body := range []string{"", "{", "[]", `{"ticketId":"wrong"}`, `{"ticketId":3}`, `{"justification":3}`} {
		wantCode(t, body, callCoded(t, app, fiber.MethodPost, path, body), fiber.StatusBadRequest, "invalid_body")
	}
	for _, body := range []string{"null", `{}`, `{"ticketId":null}`, `{"ticketId":"` + uuid.Nil.String() + `"}`} {
		wantCode(t, body, callCoded(t, app, fiber.MethodPost, path, body), fiber.StatusBadRequest, "ticket_id_required")
	}
	for _, got := range []codedAnswer{
		callCoded(t, app, fiber.MethodGet, "/v1/events/bad/certificates", ""),
		callCoded(t, app, fiber.MethodPost, "/v1/events/bad/certificates/recompute", ""),
	} {
		wantCode(t, "event id", got, fiber.StatusBadRequest, "invalid_id")
		if got.body["param"] != "eventId" {
			t.Fatalf("param: %s", got.raw)
		}
	}
	for _, action := range []string{"finalize", "recompute"} {
		endpoint := "/v1/events/" + ev.ID.String() + "/certificates/" + action
		wantCode(t, action+" member", callCoded(t, appAs(partialMember()), fiber.MethodPost, endpoint, ""), fiber.StatusForbidden, "")
		wantCode(t, action, callCoded(t, app, fiber.MethodPost, endpoint, ""), fiber.StatusBadRequest, "attendance_rule_required")
	}
	other, err := events.Create(ctx, event.Event{Name: "Private", Location: "YTÜ", OwnerTeam: "ARTLAB", Status: event.StatusDraft})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := tickets.Create(ctx, ticket.Ticket{EventID: other.ID, TicketType: ticket.Guest, GuestEmail: "private@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	foreignBody := `{"ticketId":"` + foreign.ID.String() + `"}`
	wantCode(t, "member", callCoded(t, appAs(partialMember()), fiber.MethodPost, path, foreignBody), fiber.StatusForbidden, "")
	wantCode(t, "unknown Ticket", callCoded(t, app, fiber.MethodPost, path, `{"ticketId":"`+uuid.NewString()+`"}`), fiber.StatusNotFound, "")
	got = callCoded(t, app, fiber.MethodPost, path, foreignBody)
	wantCode(t, "unusable Ticket", got, fiber.StatusBadRequest, "ticket_invalid")
	if got.body["title"] != "Bad Request" || got.body["detail"] != "Bad Request" || len(got.body) != 6 ||
		strings.Contains(got.raw, foreign.ID.String()) || strings.Contains(got.raw, other.ID.String()) || strings.Contains(got.raw, foreign.GuestEmail) {
		t.Fatalf("unexpected Ticket details: %s", got.raw)
	}
	// Only an issuer learns that a valid Ticket already has a certificate.
	body := `{"ticketId":"` + tk.ID.String() + `"}`
	wantCode(t, "member", callCoded(t, appAs(partialMember()), fiber.MethodPost, path, body), fiber.StatusForbidden, "")
	got = callCoded(t, app, fiber.MethodPost, path, body)
	wantCode(t, "active certificate", got, fiber.StatusConflict, "")
	if _, present := got.body["code"]; present {
		t.Fatalf("expected a codeless conflict: %s", got.raw)
	}
}

func TestCertificateV2RequestProblems(t *testing.T) {
	t.Parallel()
	store := certificate.NewMemoryStore()
	svc := certificate.NewServiceWithOptions(store, ticket.NewMemoryStore(), event.NewMemoryStore(), user.NewMemoryStore(),
		authz.NewAuthorizer(authz.DefaultPolicy()), nil, nil, certificate.Options{Templates: store, Jobs: store})
	h := NewCertificateHandler(svc)
	routes := []struct {
		method, path string
		handler      fiber.Handler
	}{
		{"GET", "/v1/events/:eventId/certificates/summary", h.Summary},
		{"GET", "/v1/events/:eventId/certificates/attendance", h.Attendance},
		{"POST", "/v1/events/:eventId/certificates/finalize", h.Finalize},
		{"POST", "/v1/events/:eventId/certificates/rescan", h.Rescan},
		{"GET", "/v1/events/:eventId/certificates/template", h.Resolve},
		{"POST", "/v1/events/:eventId/certificates/preview", h.PreviewEvent},
		{"GET", "/v1/events/:eventId/certificate-batches", h.ListBatches},
		{"GET", "/v1/events/:eventId/certificate-template", h.EventTemplate},
		{"POST", "/v1/events/:eventId/certificate-template", h.CreateEventTemplate},
		{"POST", "/v1/events/:eventId/certificates/mail/resend", h.ResendEventMails},
		{"GET", "/v1/certificate-batches/:id", h.GetBatch},
		{"POST", "/v1/certificate-batches/:id/retry", h.RetryBatch},
		{"GET", "/v1/certificate-templates/:id", h.GetTemplate},
		{"PUT", "/v1/certificate-templates/:id", h.UpdateTemplate},
		{"POST", "/v1/certificate-templates/:id/publish", h.PublishTemplate},
		{"POST", "/v1/certificate-templates/:id/preview", h.PreviewTemplate},
		{"GET", "/v1/certificate-assets/:id/info", h.AssetInfo},
		{"GET", "/v1/certificate-assets/:id/preview", h.AssetPreview},
		{"GET", "/v1/certificate-assets/:id/text", h.AssetText},
		{"POST", "/v1/certificate-assets/:id/text-conversion", h.ConvertAssetText},
		{"GET", "/v1/certificate-fonts/:id/file", h.FontFile},
		{"DELETE", "/v1/certificate-fonts/:id", h.ArchiveFont},
	}
	app, anonymous := fiber.New(), fiber.New()
	app.Use(func(c fiber.Ctx) error {
		c.Locals(authn.LocalsIdentity, weblabLeader())
		return c.Next()
	})
	for _, r := range routes {
		app.Add([]string{r.method}, r.path, r.handler)
		anonymous.Add([]string{r.method}, r.path, r.handler)
	}
	app.Post("/v1/certificate-templates", h.CreateTemplate)
	for _, r := range routes {
		param := "id"
		if strings.Contains(r.path, ":eventId") {
			param = "eventId"
		}
		path := strings.Replace(r.path, ":"+param, "bad", 1)
		wantCode(t, path, callCoded(t, anonymous, r.method, path, "{"), fiber.StatusUnauthorized, "")
		got := callCoded(t, app, r.method, path, "{")
		wantCode(t, path, got, fiber.StatusBadRequest, "invalid_id")
		if got.body["param"] != param || got.body["title"] != "Bad Request" || got.body["detail"] != "Bad Request" {
			t.Fatalf("%s %s: %s", r.method, path, got.raw)
		}
	}
	template := "/v1/certificate-templates/" + uuid.NewString()
	for _, tc := range []struct{ method, path string }{
		{"POST", "/v1/certificate-templates"},
		{"PUT", template},
		{"POST", template + "/preview"},
		{"POST", "/v1/events/" + uuid.NewString() + "/certificates/mail/resend"},
	} {
		wantCode(t, tc.path, callCoded(t, app, tc.method, tc.path, "{"), fiber.StatusBadRequest, "invalid_body")
	}
	// A preview with no sample still reaches the template lookup.
	wantCode(t, "empty preview", callCoded(t, app, fiber.MethodPost, template+"/preview", ""), fiber.StatusNotFound, "")
}

func TestCertificateHTTP_VerifyPDFAndCheckInIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	events := event.NewMemoryStore()
	tickets := ticket.NewMemoryStore()
	users := user.NewMemoryStore()
	mailer := &recCertMail{}
	certs := certificate.NewService(certificate.NewMemoryStore(), tickets, events, users, az, staticPDF("%PDF-1.4"), mailer, "https://api.example.test")
	ticketSvc := ticket.WithSettledCheckIn(ticket.NewService(tickets, events, az, users), func(ctx context.Context, ticketID uuid.UUID) {
		_, _ = certs.RecomputeTicket(ctx, ticketID)
	})

	ratio := 0.75
	ev, err := events.Create(ctx, event.Event{
		Name: "ARTLAB 2026", Location: "YTÜ", OwnerTeam: "ARTLAB",
		AttendanceRule: certificate.RuleRatio, AttendanceRatio: &ratio,
	})
	if err != nil {
		t.Fatal(err)
	}
	day, err := events.CreateDay(ctx, event.Day{EventID: ev.ID, Name: "Day 1"})
	if err != nil {
		t.Fatal(err)
	}
	sessions := make([]event.Session, 8)
	for i := 0; i < 8; i++ {
		sess, err := events.CreateSession(ctx, event.Session{
			EventDayID: day.ID, Title: "Talk", SpeakerName: "Ada", SessionType: "PRESENTATION", CertificateCounted: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		sessions[i] = sess
	}
	ownerID := uuid.MustParse("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa")
	if _, _, err := users.Upsert(ctx, user.User{ID: ownerID, Email: "ada@example.com", FirstName: "Ada", LastName: "Lovelace"}); err != nil {
		t.Fatal(err)
	}
	tk, err := ticketSvc.Apply(ctx, authz.Principal{ID: ownerID.String()}, ev.ID)
	if err != nil {
		t.Fatal(err)
	}
	leadP := authz.Principal{ID: "lead", Groups: []string{"/UYELER/ARGE/ARTLAB/LIDERLER"}}
	for i := 0; i < 5; i++ {
		if _, err := ticketSvc.CheckIn(ctx, leadP, tk.ID, sessions[i].ID); err != nil {
			t.Fatal(err)
		}
	}
	if mailer.n != 0 {
		t.Fatalf("mail before eligible %d", mailer.n)
	}
	if _, err := ticketSvc.CheckIn(ctx, leadP, tk.ID, sessions[5].ID); err != nil {
		t.Fatal(err)
	}
	if mailer.n != 1 {
		t.Fatalf("mail after sixth %d", mailer.n)
	}
	listed, err := certs.ListByEvent(ctx, leadP, ev.ID)
	if err != nil || len(listed) != 1 {
		t.Fatalf("listed %v %+v", err, listed)
	}
	serial := listed[0].Serial

	ch := NewCertificateHandler(certs)
	app := fiber.New()
	app.Get("/v1/certificates/verify/:serial", ch.Verify)
	app.Get("/v1/certificates/verify/:serial/pdf", ch.Download)
	app.Get("/v1/certificates/verify/:serial/qr", ch.QR)
	app.Use(func(c fiber.Ctx) error {
		c.Locals(authn.LocalsIdentity, authn.Identity{ID: ownerID, Groups: []string{"/UYELER/ARGE/ARTLAB"}})
		return c.Next()
	})
	app.Post("/v1/events/:eventId/certificates/issue", ch.Issue)
	app.Post("/v1/certificates/:serial/revoke", ch.Revoke)

	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/certificates/verify/"+serial, nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("verify %d %s", resp.StatusCode, body)
	}
	body, _ := io.ReadAll(resp.Body)
	var got certificate.Certificate
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Serial != serial || got.OwnerTeam != "ARTLAB" {
		t.Fatalf("got %+v", got)
	}
	// The immediate issue keeps the attendance too: 6 of 8 Sessions, none
	// with times. The public answer names no e-mail, User or Ticket.
	if !strings.Contains(string(body), `"attendance":{"attended":6,"total":8,"programMinutes":0}`) {
		t.Fatalf("verify attendance %s", body)
	}
	for _, forbidden := range []string{"ada@example.com", "recipientEmail", "ownerId", "ticketId", tk.ID.String(), ownerID.String()} {
		if strings.Contains(string(body), forbidden) {
			t.Fatalf("verify leaks %q: %s", forbidden, body)
		}
	}

	resp, err = app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/certificates/verify/"+serial+"/pdf", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		t.Fatalf("pdf %d", resp.StatusCode)
	}
	pdf, _ := io.ReadAll(resp.Body)
	if string(pdf) != "%PDF-1.4" {
		t.Fatalf("pdf %q", pdf)
	}

	resp, err = app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/certificates/verify/"+serial+"/qr", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		t.Fatalf("qr %d", resp.StatusCode)
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "image/png") {
		t.Fatalf("qr type %s", resp.Header.Get("Content-Type"))
	}
	png, _ := io.ReadAll(resp.Body)
	if len(png) < 100 || string(png[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Fatalf("not png")
	}

	req := httptest.NewRequest(fiber.MethodPost, "/v1/events/"+ev.ID.String()+"/certificates/issue", bytes.NewReader([]byte(`{"ticketId":"`+tk.ID.String()+`"}`)))
	req.Header.Set("Content-Type", "application/json")
	resp, err = app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusForbidden {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("member issue %d %s", resp.StatusCode, body)
	}

	rev := httptest.NewRequest(fiber.MethodPost, "/v1/certificates/"+serial+"/revoke", nil)
	resp, err = app.Test(rev)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusForbidden {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("member revoke %d %s", resp.StatusCode, body)
	}
}

func TestEventHTTP_AttendanceRule(t *testing.T) {
	t.Parallel()
	ident := weblabLeader()
	store := event.NewMemoryStore()
	app := eventApp(t, ident, store)
	req := httptest.NewRequest(fiber.MethodPost, "/v1/events", strings.NewReader(
		`{"name":"ARTLAB","location":"YTÜ","ownerTeam":"WEBLAB","attendanceRule":"count","attendanceMinCount":6}`,
	))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	var created event.Event
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.AttendanceRule != "count" || created.AttendanceMinCount == nil || *created.AttendanceMinCount != 6 || created.AttendanceRatio != nil {
		t.Fatalf("created %+v", created)
	}
	// The ratio rule is not a new write's to choose, with a ratio or
	// without; nor is a threshold below 1.
	for _, body := range []string{
		`{"name":"X","location":"YTÜ","ownerTeam":"WEBLAB","attendanceRule":"ratio","attendanceRatio":0.75}`,
		`{"name":"X","location":"YTÜ","ownerTeam":"WEBLAB","attendanceRule":"ratio"}`,
		`{"name":"X","location":"YTÜ","ownerTeam":"WEBLAB","attendanceRule":"count","attendanceMinCount":0}`,
	} {
		req = httptest.NewRequest(fiber.MethodPost, "/v1/events", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err = app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != fiber.StatusBadRequest {
			t.Fatalf("%s: %d", body, resp.StatusCode)
		}
	}
}
