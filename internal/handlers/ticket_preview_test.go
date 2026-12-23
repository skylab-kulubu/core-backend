package handlers

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticketpage"
)

// previewApp serves the preview with render, as whoever who names now.
func previewApp(t *testing.T, render ticketpage.Renderer, who *authn.Identity) (*fiber.App, event.Event) {
	t.Helper()
	events := event.NewMemoryStore()
	ev, err := events.Create(t.Context(), event.Event{Name: "Yapay Zeka Kampı", Location: "YTÜ", OwnerTeam: "AILAB", Status: event.StatusDraft})
	if err != nil {
		t.Fatal(err)
	}
	svc := ticketpage.New(nil, events, nil, nil, render, nil, ticketpage.Config{})
	svc.Authz = authz.NewAuthorizer(authz.DefaultPolicy())
	app := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
	app.Use(func(c fiber.Ctx) error {
		if who.ID != uuid.Nil {
			c.Locals(authn.LocalsIdentity, *who)
		}
		return c.Next()
	})
	app.Post("/v1/events/:id/ticket-preview", TicketPreviewLimit(), NewTicketPageHandler(svc).Preview)
	return app, ev
}

func postPreview(t *testing.T, app *fiber.App, id string) (*http.Response, string) {
	t.Helper()
	resp, err := app.Test(httptest.NewRequest(fiber.MethodPost, "/v1/events/"+id+"/ticket-preview", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("%d: Cache-Control %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
	return resp, string(body)
}

func aiLead() authn.Identity {
	return authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/ARGE/AILAB/LIDERLER"}}
}

func TestTicketPreviewRoute(t *testing.T) {
	t.Parallel()
	who := aiLead()
	app, ev := previewApp(t, pdfStub{}, &who)
	resp, body := postPreview(t, app, ev.ID.String())
	if resp.StatusCode != fiber.StatusOK || resp.Header.Get("Content-Type") != "application/pdf" || !strings.HasPrefix(body, "%PDF") ||
		resp.Header.Get("Content-Disposition") != `inline; filename="ornek-bilet-yapay-zeka-kampi.pdf"` {
		t.Fatalf("%d %v %.100s", resp.StatusCode, resp.Header, body)
	}
	for _, tc := range []struct {
		who    authn.Identity
		id     string
		status int
		code   string
	}{
		{aiLead(), "nope", fiber.StatusBadRequest, "invalid_id"},
		{aiLead(), uuid.NewString(), fiber.StatusNotFound, "event_not_found"},
		{authn.Identity{}, ev.ID.String(), fiber.StatusUnauthorized, ""},
		{authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/DK"}}, ev.ID.String(), fiber.StatusForbidden, ""},
		{authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/ARGE/AILAB"}}, ev.ID.String(), fiber.StatusNotFound, "event_not_found"},
	} {
		who = tc.who
		if resp, body := postPreview(t, app, tc.id); resp.StatusCode != tc.status || !strings.Contains(body, tc.code) {
			t.Fatalf("%s as %v: %d %s", tc.id, tc.who.Groups, resp.StatusCode, body)
		}
	}
}

// No renderer, or a failing one: 503 ticket_pdf_unavailable, try again.
func TestTicketPreviewUnavailable(t *testing.T) {
	t.Parallel()
	for name, render := range map[string]ticketpage.Renderer{"none": nil, "failing": failingPDF{}} {
		who := aiLead()
		app, ev := previewApp(t, render, &who)
		resp, body := postPreview(t, app, ev.ID.String())
		if resp.StatusCode != fiber.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "30" || !strings.Contains(body, `"code":"ticket_pdf_unavailable"`) {
			t.Fatalf("%s: %d %s", name, resp.StatusCode, body)
		}
	}
}

// Ten previews a minute for one person, over every Event; another person
// has their own.
func TestTicketPreviewLimitPerPerson(t *testing.T) {
	t.Parallel()
	who := aiLead()
	app, ev := previewApp(t, pdfStub{}, &who)
	for i := range TicketPreviewsPerMinute {
		if resp, body := postPreview(t, app, ev.ID.String()); resp.StatusCode != fiber.StatusOK {
			t.Fatalf("preview %d: %d %s", i+1, resp.StatusCode, body)
		}
	}
	for _, id := range []string{ev.ID.String(), uuid.NewString()} {
		resp, body := postPreview(t, app, id)
		if resp.StatusCode != fiber.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" ||
			!strings.Contains(body, `"code":"ticket_preview_rate_limited"`) || !strings.Contains(body, "retryAfterSeconds") {
			t.Fatalf("over the budget: %d %s", resp.StatusCode, body)
		}
	}
	who = aiLead()
	if resp, body := postPreview(t, app, ev.ID.String()); resp.StatusCode != fiber.StatusOK {
		t.Fatalf("another person: %d %s", resp.StatusCode, body)
	}
}

// The preview's QR at the door, a Session's (both scan routes) and the
// Event's own: refused, and nobody is checked in.
func TestSampleQRIsRefusedAtTheDoor(t *testing.T) {
	t.Parallel()
	d := newTicketQRDoor(t)
	for _, route := range []string{"scan", "skypass"} {
		if got := d.scan(d.app(d.staff), route, d.sess.ID, ticketpage.SampleQR); got.status != fiber.StatusBadRequest || got.code != "skypass_invalid" {
			t.Fatalf("%s: %+v", route, got)
		}
	}
	got := d.call(d.eventDoorApp(d.staff), fiber.MethodPost, "/v1/events/"+d.ev.ID.String()+"/entries/scan", `{"token":`+jsonString(ticketpage.SampleQR)+`}`)
	if got.status != fiber.StatusBadRequest || got.code != "skypass_invalid" {
		t.Fatalf("the Event's door: %+v", got)
	}
	tickets, err := d.tickets.ListByEvent(t.Context(), d.ev.ID)
	if err != nil || len(tickets) != 2 {
		t.Fatalf("%d Tickets, %v", len(tickets), err)
	}
	for _, tk := range tickets {
		if len(tk.CheckIns) != 0 {
			t.Fatalf("checked in: %+v", tk.CheckIns)
		}
	}
}
