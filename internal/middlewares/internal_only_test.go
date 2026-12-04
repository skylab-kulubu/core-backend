package middlewares

import (
	"io"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
)

// A request carrying any forwarding header came through the ingress and is
// answered a bare 404; one from inside the container sends none.
func TestInternalOnlyHidesTheRouteFromTheIngress(t *testing.T) {
	t.Parallel()
	app := fiber.New()
	app.Get("/v1/metrics", InternalOnly(), func(c fiber.Ctx) error { return c.SendString("ok") })
	get := func(header, value string) (int, string, string) {
		req := httptest.NewRequest(fiber.MethodGet, "/v1/metrics", nil)
		if header != "" {
			req.Header.Set(header, value)
		}
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get(fiber.HeaderCacheControl), string(body)
	}
	for _, step := range []struct{ header, value string }{
		{"X-Forwarded-For", "203.0.113.7"},
		{"X-Forwarded-Proto", "https"},
		{"X-Forwarded-Host", "api.example.test"},
		{"x-real-ip", "203.0.113.7"},
		{"Forwarded", "for=203.0.113.7"},
	} {
		status, cache, body := get(step.header, step.value)
		if status != fiber.StatusNotFound || cache != "no-store" || body != "Not Found" {
			t.Fatalf("%s: %d %q %q", step.header, status, cache, body)
		}
	}
	if status, _, body := get("", ""); status != fiber.StatusOK || body != "ok" {
		t.Fatalf("from inside: %d %q", status, body)
	}
}
