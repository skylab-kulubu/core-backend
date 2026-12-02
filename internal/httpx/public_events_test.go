package httpx_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
)

// The sites' public reads (docs/public-events.md) as the app serves them:
// the past list and the calendar feed answer without a sign-in, with an
// ETag a repeated request is answered 304 with; the past list has a budget
// per client address (120 a minute) that the other lists on the same path
// do not spend, and the feed a budget of its own.
func TestPublicEventsRoutes(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	create := httptest.NewRequest(fiber.MethodPost, "/v1/events", strings.NewReader(
		`{"name":"Geçmiş","location":"YTÜ","ownerTeam":"WEBLAB","startDate":"2026-01-10T10:00:00Z","endDate":"2026-01-10T12:00:00Z"}`))
	create.Header.Set("Content-Type", "application/json")
	create.Header.Set("Authorization", "Bearer "+keys.Token(t, jwt.MapClaims{
		"sub": "11111111-1111-1111-1111-111111111111", "email": "yk@example.com", "groups": []string{"/UYELER/YK"},
	}))
	if resp, err := app.Test(create); err != nil || resp.StatusCode != fiber.StatusCreated {
		t.Fatalf("create: %v %v", resp, err)
	}
	get := func(path, etag string) (int, string) {
		t.Helper()
		req := httptest.NewRequest(fiber.MethodGet, path, nil)
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, resp.Header.Get("ETag")
	}
	for _, path := range []string{"/v1/events?period=past", "/v1/public/events.ics"} {
		status, etag := get(path, "")
		if status != fiber.StatusOK || etag == "" {
			t.Fatalf("%s: %d, ETag %q", path, status, etag)
		}
		if status, again := get(path, etag); status != fiber.StatusNotModified || again != etag {
			t.Fatalf("%s again: %d, ETag %q", path, status, again)
		}
	}
	if _, etag := get("/v1/events", ""); etag != "" {
		t.Fatalf("the signed-out list has an ETag: %q", etag)
	}

	limited := false
	for range 130 {
		if status, _ := get("/v1/events?period=past", ""); status == fiber.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("the past list has no budget")
	}
	for _, path := range []string{"/v1/events", "/v1/events?team=WEBLAB", "/v1/public/events.ics"} {
		if status, _ := get(path, ""); status != fiber.StatusOK {
			t.Errorf("%s after the past list's budget: %d", path, status)
		}
	}
}
