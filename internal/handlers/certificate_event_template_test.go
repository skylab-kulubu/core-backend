package handlers

import (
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

// GET/POST /v1/events/{id}/certificate-template and GET
// /v1/certificate-templates?eventId= (docs/certificate-event-templates.md):
// a GECEKODU member creates the Event's template (201), a second one is
// 409 template_event_exists with the current one's templateId, another
// team's member is 403; binding it elsewhere is 400 template_event_scoped.
func TestCertificateEventTemplateHTTP(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	events := event.NewMemoryStore()
	store := certificate.NewMemoryStore()
	certs := certificate.NewServiceWithOptions(store, ticket.NewMemoryStore(), events, user.NewMemoryStore(), az, staticPDF("%PDF-1.4"), &recCertMail{}, certificate.Options{
		PublicAPIOrigin: "https://api.example.test", VerifyOrigin: "https://skyl.app/c", Templates: store, Jobs: store,
	})
	ev, err := events.Create(ctx, event.Event{Name: "Gece Kodu 2026", Location: "YTÜ", OwnerTeam: "GECEKODU"})
	if err != nil {
		t.Fatal(err)
	}
	member := authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/ORGANIZASYON/GECEKODU"}}
	other := authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/ARGE/ARTLAB/LIDERLER"}}
	call := func(who authn.Identity, method, path, body string) (int, map[string]any) {
		t.Helper()
		ch := NewCertificateHandler(certs)
		app := fiber.New()
		app.Use(func(c fiber.Ctx) error {
			c.Locals(authn.LocalsIdentity, who)
			return c.Next()
		})
		app.Get("/v1/events/:eventId/certificate-template", ch.EventTemplate)
		app.Post("/v1/events/:eventId/certificate-template", ch.CreateEventTemplate)
		app.Get("/v1/certificate-templates", ch.ListTemplates)
		app.Put("/v1/certificate-template-bindings", ch.SetBinding)
		app.Delete("/v1/certificate-template-bindings/:scope/:scopeKey", ch.ClearBinding)
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return resp.StatusCode, out
	}
	path := "/v1/events/" + ev.ID.String() + "/certificate-template"

	for _, tc := range []struct{ body, code string }{
		{`{"from":3}`, "invalid_body"},
		{`{"from":"bad"}`, "template_from_invalid"},
	} {
		if status, out := call(member, fiber.MethodPost, path, tc.body); status != fiber.StatusBadRequest || out["code"] != tc.code {
			t.Fatalf("%s: %d %v", tc.body, status, out)
		}
	}
	if status, _ := call(other, fiber.MethodPost, path, `{"from":"bad"}`); status != fiber.StatusForbidden {
		t.Fatalf("other team with bad source: %d", status)
	}
	if status, _ := call(other, fiber.MethodPost, path, `{"from":"blank"}`); status != fiber.StatusForbidden {
		t.Fatalf("other team: %d", status)
	}
	status, created := call(member, fiber.MethodPost, path, `{"from":"blank"}`)
	if status != fiber.StatusCreated || created["eventId"] != ev.ID.String() || created["ownerTeam"] != "GECEKODU" {
		t.Fatalf("create: %d %v", status, created)
	}
	status, conflict := call(member, fiber.MethodPost, path, `{"from":"current"}`)
	if status != fiber.StatusConflict || conflict["code"] != certificate.CodeTemplateEventExists || conflict["templateId"] != created["id"] {
		t.Fatalf("second: %d %v", status, conflict)
	}
	status, state := call(member, fiber.MethodGet, path, "")
	own, _ := state["eventTemplate"].(map[string]any)
	if status != fiber.StatusOK || own["id"] != created["id"] || state["resolution"] != nil {
		t.Fatalf("state: %d %v", status, state)
	}
	if choices, ok := state["choices"].([]any); !ok || len(choices) != 0 {
		t.Fatalf("choices: %v", state["choices"])
	}
	if status, out := call(member, fiber.MethodGet, "/v1/certificate-templates?eventId=nope", ""); status != fiber.StatusBadRequest ||
		out["code"] != "invalid_query" || out["param"] != "eventId" || out["instance"] != "/v1/certificate-templates" {
		t.Fatalf("bad eventId: %d %v", status, out)
	}
	if status, _ := call(member, fiber.MethodGet, "/v1/certificate-templates?eventId=", ""); status != fiber.StatusOK {
		t.Fatalf("empty eventId: %d", status)
	}
	if status, _ := call(member, fiber.MethodGet, "/v1/certificate-templates?eventId="+ev.ID.String(), ""); status != fiber.StatusOK {
		t.Fatalf("list: %d", status)
	}
	status, refused := call(member, fiber.MethodPut, "/v1/certificate-template-bindings",
		`{"scope":"ownerTeam","scopeKey":"GECEKODU","templateId":"`+created["id"].(string)+`"}`)
	if status != fiber.StatusBadRequest || refused["code"] != certificate.CodeTemplateEventScoped {
		t.Fatalf("scoped: %d %v", status, refused)
	}
	unrelated, err := store.CreateTemplate(ctx, certificate.Template{ID: uuid.New(), Name: "Private", OwnerTeam: "ARTLAB", SourceKind: "sky"})
	if err != nil {
		t.Fatal(err)
	}
	const bindings = "/v1/certificate-template-bindings"
	for _, tc := range []struct{ method, suffix, body, code string }{
		{fiber.MethodPut, "", `{"templateId":1}`, "invalid_body"},
		{fiber.MethodPut, "", `{"scope":"event"}`, "template_id_required"},
		{fiber.MethodPut, "", `{"scope":"other","templateId":"` + unrelated.ID.String() + `"}`, "binding_scope_invalid"},
		{fiber.MethodPut, "", `{"scope":"event","scopeKey":"bad","templateId":"` + unrelated.ID.String() + `"}`, "binding_scope_key_invalid"},
		{fiber.MethodPut, "", `{"scope":"event","scopeKey":"` + ev.ID.String() + `","templateId":"` + unrelated.ID.String() + `"}`, "template_binding_invalid"},
		{fiber.MethodDelete, "/club/SKY_LAB", "", "binding_scope_invalid"},
		{fiber.MethodDelete, "/event/bad", "", "binding_scope_key_invalid"},
	} {
		status, out := call(member, tc.method, bindings+tc.suffix, tc.body)
		if status != fiber.StatusBadRequest || out["code"] != tc.code || out["title"] != "Bad Request" || out["detail"] != "Bad Request" || len(out) != 6 {
			t.Fatalf("%s: %d %v", tc.code, status, out)
		}
	}
}
