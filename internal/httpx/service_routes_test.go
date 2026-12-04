package httpx_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/consent"
	"github.com/skylab-kulubu/core-backend/internal/handlers"
)

// Each route SkyNotify calls with an application permission keeps a budget
// for each service client: past it the answer is 429 with Retry-After and
// the route's own code, another client keeps its own, and a person's token
// is refused for who it is (403), never counted.
func TestServiceRoutesLimitEachClient(t *testing.T) {
	for _, route := range []struct {
		method, path, body, role, code string
	}{
		{fiber.MethodPost, trackingResolvePath, `{"subs":[]}`, commpref.TrackingResolveRole, "tracking_resolve_rate_limited"},
		{fiber.MethodPost, recipientsResolvePath, `{"channel":"email","category":"club:duyuru","recipients":[{"email":"uye@example.test"}]}`, commpref.AudienceRole, "recipients_resolve_rate_limited"},
		{fiber.MethodGet, personTeamsPath(uuid.NewString()), "", commpref.AudienceRole, "person_teams_rate_limited"},
		{fiber.MethodPost, "/v1/audiences/resolve", `{"type":"members","newsKind":"duyuru"}`, commpref.AudienceRole, "audience_resolve_rate_limited"},
	} {
		env := newAudienceEnv(t, true)
		token := env.service(t, route.role)
		for i := range handlers.ServiceRoutePerClientMinute {
			if got := audienceCall(t, env.app, token, route.method, route.path, route.body); got.status == fiber.StatusTooManyRequests {
				t.Fatalf("%s request %d: %d %s", route.path, i, got.status, got.raw)
			}
		}
		got := audienceCall(t, env.app, token, route.method, route.path, route.body)
		if got.status != fiber.StatusTooManyRequests || got.header.Get(fiber.HeaderRetryAfter) == "" ||
			!strings.Contains(string(got.raw), fmt.Sprintf("%q", route.code)) {
			t.Fatalf("%s over budget: %d %v %s", route.path, got.status, got.header, got.raw)
		}
		other := env.keys.Token(t, jwt.MapClaims{
			"sub": uuid.NewString(), "azp": "skynotify-other", "client_id": "skynotify-other",
			"resource_access": map[string]any{"core": map[string]any{"roles": []string{route.role}}},
		})
		if got := audienceCall(t, env.app, other, route.method, route.path, route.body); got.status == fiber.StatusTooManyRequests {
			t.Fatalf("%s another client: %d %s", route.path, got.status, got.raw)
		}
		person := env.keys.Token(t, jwt.MapClaims{
			"sub": env.person.String(), "azp": "skynotify", "groups": []string{"/YK"},
			"resource_access": map[string]any{"core": map[string]any{"roles": []string{route.role}}},
		})
		if got := audienceCall(t, env.app, person, route.method, route.path, route.body); got.status != fiber.StatusForbidden {
			t.Fatalf("%s person: %d %s", route.path, got.status, got.raw)
		}
	}
}

// The five contact consent routes share one budget per service client:
// past it any of them answers 429 consents_rate_limited with Retry-After;
// another client keeps its own, and a person's token is never counted.
func TestConsentRoutesShareABudgetPerClient(t *testing.T) {
	env := newAudienceEnv(t, true)
	token := env.service(t, consent.RoleAudienceRead)
	routes := [][2]string{
		{fiber.MethodGet, "/v1/consents/audience?purpose=event_invitations"},
		{fiber.MethodPost, "/v1/consents/lookup"},
		{fiber.MethodPost, "/v1/consents"},
		{fiber.MethodPost, "/v1/consents/withdrawals"},
		{fiber.MethodPost, "/v1/consents/renewal-requests"},
	}
	for i := range handlers.ServiceRoutePerClientMinute {
		route := routes[i%len(routes)]
		if got := audienceCall(t, env.app, token, route[0], route[1], `{}`); got.status == fiber.StatusTooManyRequests {
			t.Fatalf("%s request %d: %d %s", route[1], i, got.status, got.raw)
		}
	}
	for _, route := range routes {
		got := audienceCall(t, env.app, token, route[0], route[1], `{}`)
		if got.status != fiber.StatusTooManyRequests || got.header.Get(fiber.HeaderRetryAfter) == "" ||
			!strings.Contains(string(got.raw), `"consents_rate_limited"`) {
			t.Fatalf("%s over budget: %d %v %s", route[1], got.status, got.header, got.raw)
		}
	}
	other := env.keys.Token(t, jwt.MapClaims{
		"sub": uuid.NewString(), "azp": "skynotify-other", "client_id": "skynotify-other",
		"resource_access": map[string]any{"core": map[string]any{"roles": []string{consent.RoleAudienceRead}}},
	})
	if got := audienceCall(t, env.app, other, fiber.MethodGet, routes[0][1], ""); got.status == fiber.StatusTooManyRequests {
		t.Fatalf("another client: %d %s", got.status, got.raw)
	}
	person := env.keys.Token(t, jwt.MapClaims{"sub": env.person.String(), "azp": "skynotify", "groups": []string{"/YK"}})
	if got := audienceCall(t, env.app, person, fiber.MethodGet, routes[0][1], ""); got.status == fiber.StatusTooManyRequests {
		t.Fatalf("person: %d %s", got.status, got.raw)
	}
}
