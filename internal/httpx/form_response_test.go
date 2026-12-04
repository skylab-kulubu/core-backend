package httpx_test

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
)

// The forms service's old HTTP report, deprecated
// (docs/form-response-tickets.md): only the forms service's account with
// ticket:forms passes, as before; it is then 204 whatever the request
// holds, and no Ticket is written (core.forms events write them). A caller
// who may not report is refused before the request is read.
func TestFormResponseReportIsCheckedThenAnswered204(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	app := httpx.New(deps)
	yk := groupToken(t, keys, ykSub, "/UYELER/YK")
	formID := uuid.NewString()
	created := sendJSON(t, app, yk, fiber.MethodPost, "/v1/events",
		`{"name":"Hack","location":"YTÜ","ownerTeam":"WEBLAB","formUrl":"https://forms.yildizskylab.com/`+formID+`"}`)
	if created.status != fiber.StatusCreated {
		t.Fatalf("create event %d %v", created.status, created.body)
	}
	eventID := created.body["id"].(string)
	path := "/v1/forms/" + formID + "/responses"
	report := `{"responseId":"` + uuid.NewString() + `","status":"accepted","guest":{"firstName":"Ada","lastName":"Lovelace","email":"ada@example.com"}}`

	req := httptest.NewRequest(fiber.MethodPost, path, strings.NewReader(report))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("no token: %d", resp.StatusCode)
	}
	for name, token := range map[string]string{
		"person":                         yk,
		"person through forms with role": personToken(t, keys, uuid.NewString(), "forms", "ticket:forms"),
		"forms no role":                  serviceToken(t, keys, "forms"),
		"other product":                  serviceToken(t, keys, cmsClient, "ticket:forms"),
		"unmapped client":                serviceToken(t, keys, "unknown-app", "ticket:forms"),
	} {
		for _, body := range []string{report, `{"status":`} {
			if got := sendJSON(t, app, token, fiber.MethodPost, path, body); got.status != fiber.StatusForbidden {
				t.Errorf("%s %s: %d %v", name, body, got.status, got.body)
			}
		}
	}

	forms := serviceToken(t, keys, "forms", "ticket:forms")
	for _, tc := range []struct{ path, body string }{
		{path, report},
		{path, report},
		{path, `{"status":"approved"}`},
		{path, `{"responseId":"` + uuid.NewString() + `","status":"accepted","userId":"` + uuid.Nil.String() + `"}`},
		{path, `{"status":`},
		{"/v1/forms/not-a-uuid/responses", report},
	} {
		if got := sendJSON(t, app, forms, fiber.MethodPost, tc.path, tc.body); got.status != fiber.StatusNoContent || len(got.body) != 0 {
			t.Errorf("%s %s: %d %v", tc.path, tc.body, got.status, got.body)
		}
	}
	if tickets := eventTickets(t, app, yk, eventID); len(tickets) != 0 {
		t.Fatalf("tickets %v", tickets)
	}
}

func eventTickets(t *testing.T, app *fiber.App, token, eventID string) []map[string]any {
	t.Helper()
	req := httptest.NewRequest(fiber.MethodGet, "/v1/events/"+eventID+"/tickets", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		t.Fatalf("tickets %d %s", resp.StatusCode, raw)
	}
	var tickets []map[string]any
	if err := json.Unmarshal(raw, &tickets); err != nil {
		t.Fatal(err)
	}
	return tickets
}
