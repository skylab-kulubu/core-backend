package mediaframe

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skylab-kulubu/skykit-go/obs"
)

// The frame service is ours: core's client carries the request's
// traceparent and X-Request-Id (docs/observability.md).
func TestClientCarriesTheTrace(t *testing.T) {
	t.Parallel()
	const parent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	var traceparent, requestID string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		traceparent, requestID = r.Header.Get("traceparent"), r.Header.Get("X-Request-Id")
	}))
	defer server.Close()
	client, err := NewClient(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := obs.WithRequestID(obs.ContextWithTraceParent(context.Background(), parent), "req-1")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, client.base, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(traceparent) != len(parent) || traceparent[3:35] != parent[3:35] || requestID != "req-1" {
		t.Errorf("traceparent %q, X-Request-Id %q", traceparent, requestID)
	}
}
