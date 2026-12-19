package httpx_test

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/accessgate"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
)

type fixedGauges string

func (g fixedGauges) Prometheus() string { return string(g) }

func scrapeMetrics(t *testing.T, deps httpx.Deps) (int, string) {
	t.Helper()
	response, err := testFromInside(httpx.New(deps), httptest.NewRequest(fiber.MethodGet, "/v1/metrics", nil))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(body)
}

func TestMetricsPublishTheAccountErasureGaugesBesideTheAccessCounters(t *testing.T) {
	t.Parallel()

	gauges := fixedGauges("skylab_account_erasure_open_requests 2\nskylab_account_erasure_overdue_requests 1\n")
	status, text := scrapeMetrics(t, httpx.Deps{AccountAccessMetrics: accessgate.NewMetrics(), AccountErasureMetrics: gauges})
	if status != fiber.StatusOK || !strings.Contains(text, "skylab_account_access_decisions_allowed_total 0\n") ||
		!strings.HasSuffix(text, string(gauges)) {
		t.Fatalf("metrics status=%d body=\n%s", status, text)
	}

	status, text = scrapeMetrics(t, httpx.Deps{AccountErasureMetrics: gauges})
	if status != fiber.StatusOK || text != string(gauges) {
		t.Fatalf("erasure-only metrics status=%d body=\n%s", status, text)
	}

	status, text = scrapeMetrics(t, httpx.Deps{AccountAccessMetrics: accessgate.NewMetrics()})
	if status != fiber.StatusOK || strings.Contains(text, "skylab_account_erasure_") {
		t.Fatalf("worker-off metrics status=%d body=\n%s", status, text)
	}
}

func TestMetricsPublishTheMediaCDNPurgeCounters(t *testing.T) {
	t.Parallel()

	counters := fixedGauges("skylab_media_cdn_purge_backlog 3\n")
	status, text := scrapeMetrics(t, httpx.Deps{MediaCDNPurgeMetrics: counters})
	if status != fiber.StatusOK || text != string(counters) {
		t.Fatalf("purge-only metrics status=%d body=\n%s", status, text)
	}

	status, text = scrapeMetrics(t, httpx.Deps{AccountAccessMetrics: accessgate.NewMetrics()})
	if status != fiber.StatusOK || strings.Contains(text, "skylab_media_cdn_purge_") {
		t.Fatalf("purge-off metrics status=%d body=\n%s", status, text)
	}
}

func TestMetricsPublishTheTeamMembershipMailCounters(t *testing.T) {
	t.Parallel()

	counters := fixedGauges("skylab_team_membership_mail_enabled 1\n")
	status, text := scrapeMetrics(t, httpx.Deps{TeamMailMetrics: counters})
	if status != fiber.StatusOK || text != string(counters) {
		t.Fatalf("team mail metrics status=%d body=\n%s", status, text)
	}
}

func TestMetricsPublishTheDecodeBudgetAndMemoryLimit(t *testing.T) {
	t.Parallel()

	decode := fixedGauges("skylab_media_decode_slots 2\n")
	memory := fixedGauges("skylab_core_go_memory_limit_bytes 966367641\n")
	status, text := scrapeMetrics(t, httpx.Deps{MediaDecodeMetrics: decode, MemoryMetrics: memory})
	if status != fiber.StatusOK || text != string(decode)+string(memory) {
		t.Fatalf("metrics status=%d body=\n%s", status, text)
	}

	status, text = scrapeMetrics(t, httpx.Deps{AccountAccessMetrics: accessgate.NewMetrics()})
	if status != fiber.StatusOK || strings.Contains(text, "skylab_media_decode_") || strings.Contains(text, "skylab_core_go_memory") {
		t.Fatalf("without them status=%d body=\n%s", status, text)
	}
}

// Core answers /v1/metrics 404 to a request that came through the ingress,
// as the edge does (the second layer), and to one from another host.
func TestMetricsAreHiddenFromTheIngress(t *testing.T) {
	t.Parallel()
	app := httpx.New(httpx.Deps{AccountAccessMetrics: accessgate.NewMetrics()})
	for _, header := range []string{"X-Forwarded-For", "X-Real-Ip", "Forwarded"} {
		req := httptest.NewRequest(fiber.MethodGet, "/v1/metrics", nil)
		req.Header.Set(header, "203.0.113.7")
		response, err := testFromInside(app, req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		if response.StatusCode != fiber.StatusNotFound || strings.Contains(string(body), "skylab_") {
			t.Fatalf("%s: %d %s", header, response.StatusCode, body)
		}
	}
	// No header, but not from 127.0.0.1 either (app.Test has no loopback peer),
	// as a caller elsewhere on the Docker network.
	response, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/metrics", nil))
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != fiber.StatusNotFound {
		t.Fatalf("from the network: %d", response.StatusCode)
	}
	response, err = testFromInside(app, httptest.NewRequest(fiber.MethodGet, "/v1/metrics", nil))
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != fiber.StatusOK {
		t.Fatalf("from inside: %d", response.StatusCode)
	}
}
