package handlers

import (
	"io"
	"log"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The forms service's old HTTP report (deprecated): its caller is checked as
// before, then the answer is 204 whatever the request holds. Nothing is
// read, written or logged; core.forms events write the Tickets.
func TestFormResponseReportIsCheckedThenIgnored(t *testing.T) {
	t.Parallel()
	events := event.NewMemoryStore()
	tickets := ticket.NewMemoryStore()
	users := user.NewMemoryStore()
	formID := uuid.New()
	ev, err := events.Create(t.Context(), event.Event{
		Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB", FormURL: "https://forms.yildizskylab.com/" + formID.String(),
	})
	if err != nil {
		t.Fatal(err)
	}
	member := uuid.New()
	seedTicketUser(t, users, member)
	var logs lockedBuffer
	h := NewTicketHandler(ticket.NewService(tickets, events, authz.NewAuthorizer(authz.DefaultPolicy()), users))
	h.logger = log.New(&logs, "", 0)
	app := func(ident *authn.Identity) *fiber.App {
		a := fiber.New()
		a.Use(func(c fiber.Ctx) error {
			if ident != nil {
				c.Locals(authn.LocalsIdentity, *ident)
			}
			return c.Next()
		})
		a.Post("/v1/forms/:formId/responses", h.RecordFormResponse)
		return a
	}
	send := func(a *fiber.App, form, body string) (int, string) {
		t.Helper()
		req := httptest.NewRequest(fiber.MethodPost, "/v1/forms/"+form+"/responses", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := a.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(raw)
	}
	guest := `{"responseId":"` + uuid.NewString() + `","status":"accepted","guest":{"firstName":"Ada","lastName":"Lovelace","email":"ada@example.com"}}`

	for name, tc := range map[string]struct {
		ident *authn.Identity
		want  int
	}{
		"no token":                  {nil, fiber.StatusUnauthorized},
		"forms without the role":    {&authn.Identity{ID: uuid.New(), Client: "forms", ServiceAccount: true, Product: authz.ProductForms}, fiber.StatusForbidden},
		"another product with role": {&authn.Identity{ID: uuid.New(), Client: "cms", ServiceAccount: true, Product: authz.ProductCMS, Roles: []string{"ticket:forms"}}, fiber.StatusForbidden},
		"a person with the role":    {&authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/YK"}, Roles: []string{"ticket:forms"}}, fiber.StatusForbidden},
	} {
		for _, body := range []string{guest, `{"status":`} {
			if status, raw := send(app(tc.ident), formID.String(), body); status != tc.want {
				t.Errorf("%s %s: %d %s", name, body, status, raw)
			}
		}
	}

	forms := app(&authn.Identity{ID: uuid.New(), Client: "forms", ServiceAccount: true, Product: authz.ProductForms, Roles: []string{"ticket:forms"}})
	for _, tc := range []struct{ form, body string }{
		{formID.String(), guest},
		{formID.String(), `{"responseId":"` + uuid.NewString() + `","status":"accepted","userId":"` + member.String() + `"}`},
		{formID.String(), `{"responseId":"` + uuid.NewString() + `","status":"accepted","invite":"Q2FuIHlvdSBzZWUgbWU_Pw","submittedAt":"2026-12-04T09:00:00Z"}`},
		{formID.String(), `{"status":"maybe"}`},
		{formID.String(), `{"status":`},
		{formID.String(), ``},
		{uuid.Nil.String(), guest},
		{"not-a-uuid", guest},
	} {
		if status, raw := send(forms, tc.form, tc.body); status != fiber.StatusNoContent || raw != "" {
			t.Errorf("%s %s: %d %q", tc.form, tc.body, status, raw)
		}
	}
	if listed, err := tickets.ListByEvent(t.Context(), ev.ID); err != nil || len(listed) != 0 {
		t.Fatalf("tickets %+v %v", listed, err)
	}
	if out := logs.String(); out != "" {
		t.Fatalf("logged %s", out)
	}
}
