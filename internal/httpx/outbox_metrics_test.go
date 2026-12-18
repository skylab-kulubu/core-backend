package httpx_test

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
)

// The outboxes' families are served on the internal /v1/metrics alone:
// with them as its only part the route is there, and the ingress still
// gets 404.
func TestMetricsServeTheOutboxFamiliesInsideOnly(t *testing.T) {
	t.Parallel()
	gauges := fixedGauges("# TYPE skylab_outbox_pending gauge\nskylab_outbox_pending{outbox=\"ticket_notifications\"} 1\n")
	status, text := scrapeMetrics(t, httpx.Deps{OutboxMetrics: gauges})
	if status != fiber.StatusOK || !strings.Contains(text, string(gauges)) {
		t.Fatalf("metrics status=%d body=\n%s", status, text)
	}
	req := httptest.NewRequest(fiber.MethodGet, "/v1/metrics", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.7")
	response, err := testFromInside(httpx.New(httpx.Deps{OutboxMetrics: gauges}), req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != fiber.StatusNotFound || strings.Contains(string(body), "skylab_outbox") {
		t.Fatalf("through the ingress: %d %s", response.StatusCode, body)
	}
}
