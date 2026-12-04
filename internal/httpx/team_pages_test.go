package httpx_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// The public team routes share one budget per client address
// (perClientLimit): their reads reach Keycloak.
func TestPublicTeamRoutesShareAPerClientBudget(t *testing.T) {
	t.Parallel()
	dir := identity.NewMemory()
	dir.PutGroup(identity.Group{ID: "g-weblab", Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB", Attributes: map[string]string{"public_listing": "true"}})
	app := httpx.New(memoryDepsOver(dir, identity.Options{}))
	paths := []string{"/v1/teams", "/v1/teams/WEBLAB/members", "/v1/teams/WEBLAB/leaders"}
	limited := -1
	for n := range 130 {
		resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, paths[n%len(paths)], nil))
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode == fiber.StatusTooManyRequests {
			// A spent budget is a problem (RFC 9457) with Retry-After, as
			// the document says, not the limiter's plain text.
			if got := resp.Header.Get(fiber.HeaderContentType); got != "application/problem+json" || resp.Header.Get(fiber.HeaderRetryAfter) == "" {
				t.Fatalf("429: Content-Type %q, Retry-After %q", got, resp.Header.Get(fiber.HeaderRetryAfter))
			}
			body := string(documentedResponse(t, fiber.MethodGet, "/teams", resp))
			if !strings.Contains(body, `"code":"rate_limited"`) || !strings.Contains(body, `"maxRequests":120`) {
				t.Fatalf("429 body: %s", body)
			}
			limited = n
			break
		}
		resp.Body.Close()
		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("%s: %d", paths[n%len(paths)], resp.StatusCode)
		}
	}
	if limited != 120 {
		t.Fatalf("limited at request %d, want 120", limited)
	}
}
