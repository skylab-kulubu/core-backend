package httpx_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/accessgate"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// observedApp is core's app with the observability of
// docs/observability.md writing its access lines to out.
func observedApp(out *bytes.Buffer) (*fiber.App, *obs.HTTP) {
	httpObs := obs.NewHTTP(obs.HTTPOptions{Logger: slog.New(obs.NewLogHandler(out, obs.LogOptions{Service: "core-backend"}))})
	return httpx.New(httpx.Deps{Observability: httpObs, AccountAccessMetrics: accessgate.NewMetrics()}), httpObs
}

func accessLines(t *testing.T, out *bytes.Buffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("access line is not JSON: %q", line)
		}
		lines = append(lines, m)
	}
	return lines
}

// The middleware comes before recover: a handler's panic is the 500 the
// caller gets, logged and measured under the route's template.
func TestObservabilitySeesARecoveredPanic(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	app, httpObs := observedApp(&out)

	// No short-link service: the QR route's handler panics.
	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/go/abc/qr", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusInternalServerError {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	lines := accessLines(t, &out)
	if len(lines) != 1 || lines[0]["route"] != "/v1/go/:alias/qr" || lines[0]["status"] != float64(500) || lines[0]["level"] != "error" {
		t.Fatalf("access lines = %v", lines)
	}
	if !strings.Contains(httpObs.Prometheus(), `http_server_request_duration_seconds_count{method="GET",route="/v1/go/:alias/qr",status_code="500"} 1`) {
		t.Errorf("the 500 is not measured:\n%s", httpObs.Prometheus())
	}
}

// Bearer, mounted with app.Use at the root, answers 401 before the route:
// the line still names the route that would have served the request, never
// the request's own path; a path no route serves is unmatched.
func TestObservabilityNamesTheRouteARootGateAnswered(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	app, _ := observedApp(&out)

	for _, path := range []string{"/v1/users/5f7c2a8e-0000-4000-8000-000000000001", "/v1/users/me", "/v1/no-such-route"} {
		resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, path, nil))
		if err != nil {
			t.Fatal(err)
		}
		if path != "/v1/no-such-route" && resp.StatusCode != fiber.StatusUnauthorized {
			t.Fatalf("%s: status = %d", path, resp.StatusCode)
		}
	}
	lines := accessLines(t, &out)
	want := []string{"/v1/users/:id", "/v1/users/me", obs.UnmatchedRoute}
	if len(lines) != len(want) {
		t.Fatalf("access lines = %v", lines)
	}
	for i, route := range want {
		if lines[i]["route"] != route || route != obs.UnmatchedRoute && lines[i]["status"] != float64(401) {
			t.Errorf("line %d = %v, want route %s", i, lines[i], route)
		}
	}
	if strings.Contains(out.String(), "5f7c2a8e") {
		t.Errorf("a path's id reached the log:\n%s", out.String())
	}
}

// The container's health check (/v1/ready?gate=skip), liveness and the
// metrics route write no access line and add no series.
func TestObservabilitySkipsTheHealthAndMetricsRoutes(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	app, httpObs := observedApp(&out)

	for _, path := range []string{"/v1/ready?gate=skip", "/v1/ready", "/v1/health", "/v1/metrics"} {
		if _, err := app.Test(httptest.NewRequest(fiber.MethodGet, path, nil)); err != nil {
			t.Fatal(err)
		}
	}
	if out.Len() != 0 {
		t.Errorf("access lines for skipped routes:\n%s", out.String())
	}
	if strings.Contains(httpObs.Prometheus(), "http_server_request_duration_seconds_count{") {
		t.Errorf("skipped routes measured:\n%s", httpObs.Prometheus())
	}
}

// X-Request-Id (the contract's §2.2): a valid one is kept and answered, any
// other replaced; the access line carries it.
func TestObservabilityRequestID(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	app, _ := observedApp(&out)

	valid := httptest.NewRequest(fiber.MethodGet, "/v1/users/me", nil)
	valid.Header.Set("X-Request-Id", "req-1.a_B")
	resp, err := app.Test(valid)
	if err != nil {
		t.Fatal(err)
	}
	if got := resp.Header.Get("X-Request-Id"); got != "req-1.a_B" {
		t.Errorf("X-Request-Id = %q, want the caller's", got)
	}
	injected := httptest.NewRequest(fiber.MethodGet, "/v1/users/me", nil)
	injected.Header.Set("X-Request-Id", `x"}{"level":"error`)
	resp, err = app.Test(injected)
	if err != nil {
		t.Fatal(err)
	}
	if got := resp.Header.Get("X-Request-Id"); got == "" || !obs.ValidRequestID(got) || strings.Contains(got, "level") {
		t.Errorf("X-Request-Id = %q, want a new one", got)
	}
	lines := accessLines(t, &out)
	if len(lines) != 2 || lines[0]["request_id"] != "req-1.a_B" || lines[1]["request_id"] != resp.Header.Get("X-Request-Id") {
		t.Errorf("access lines = %v", lines)
	}
}

// /v1/metrics adds the HTTP families and the Go runtime's and the process's
// to core's own, each family once.
func TestMetricsPublishTheHTTPAndRuntimeFamilies(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	app, _ := observedApp(&out)
	if _, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/users/me", nil)); err != nil {
		t.Fatal(err)
	}
	resp, err := testFromInside(app, httptest.NewRequest(fiber.MethodGet, "/v1/metrics", nil))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	for _, family := range []string{"http_server_request_duration_seconds", "http_server_active_requests", "go_goroutines", "process_start_time_seconds"} {
		if !strings.Contains(text, "# TYPE "+family) {
			t.Errorf("no %s family:\n%s", family, text)
		}
	}
	if !strings.Contains(text, "skylab_account_access_decisions_allowed_total") {
		t.Errorf("core's own families are gone:\n%s", text)
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "# TYPE ") {
			name := strings.Fields(line)[2]
			if seen[name] {
				t.Errorf("family %s twice", name)
			}
			seen[name] = true
		}
	}
}
