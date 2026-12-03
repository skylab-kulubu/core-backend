package httpx_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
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
