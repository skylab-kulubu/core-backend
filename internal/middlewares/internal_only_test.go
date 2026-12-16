package middlewares

import (
	"io"
	"net"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/valyala/fasthttp"
)

// A request carrying any forwarding header came through the ingress and is
// answered a bare 404; one from inside the container sends none.
func TestInternalOnlyHidesTheRouteFromTheIngress(t *testing.T) {
	t.Parallel()
	app := fiber.New()
	app.Get("/v1/metrics", InternalOnly(), func(c fiber.Ctx) error { return c.SendString("ok") })
	get := func(header, value string) (int, string, string) {
		ctx := fromPeer("127.0.0.1")
		if header != "" {
			ctx.Request.Header.Set(header, value)
		}
		app.Handler()(ctx)
		return ctx.Response.StatusCode(), string(ctx.Response.Header.Peek(fiber.HeaderCacheControl)), string(ctx.Response.Body())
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

// Only a connection from the container's own loopback reaches the route; a
// caller elsewhere on the Docker network gets the same bare 404 without
// sending any header.
func TestInternalOnlyAnswersOnlyTheLoopback(t *testing.T) {
	t.Parallel()
	app := fiber.New()
	app.Get("/v1/metrics", InternalOnly(), func(c fiber.Ctx) error { return c.SendString("ok") })
	for peer, want := range map[string]int{
		"127.0.0.1":  fiber.StatusOK,
		"::1":        fiber.StatusOK,
		"10.0.1.15":  fiber.StatusNotFound,
		"172.18.0.4": fiber.StatusNotFound,
		"fd00::4":    fiber.StatusNotFound,
	} {
		ctx := fromPeer(peer)
		app.Handler()(ctx)
		if got := ctx.Response.StatusCode(); got != want {
			t.Errorf("%s: %d, want %d", peer, got, want)
		}
	}
	// app.Test's connection has no loopback peer either.
	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/metrics", nil))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != fiber.StatusNotFound || resp.Header.Get(fiber.HeaderCacheControl) != "no-store" {
		t.Fatalf("no loopback peer: %d %q", resp.StatusCode, body)
	}
}

// fromPeer is a GET /v1/metrics as the connection from peer delivers it.
func fromPeer(peer string) *fasthttp.RequestCtx {
	var req fasthttp.Request
	req.Header.SetMethod(fiber.MethodGet)
	req.SetRequestURI("/v1/metrics")
	ctx := &fasthttp.RequestCtx{}
	ctx.Init(&req, &net.TCPAddr{IP: net.ParseIP(peer), Port: 41000}, nil)
	return ctx
}
