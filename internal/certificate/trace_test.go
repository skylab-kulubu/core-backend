package certificate

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skylab-kulubu/skykit-go/obs"
)

// Gotenberg and pdf-tools are our own services: their default clients
// carry the request's traceparent and X-Request-Id (docs/observability.md).
func TestDefaultClientsCarryTheTrace(t *testing.T) {
	t.Parallel()
	const parent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	for name, client := range map[string]*http.Client{
		"gotenberg": (&Gotenberg{}).client(),
		"pdf-tools": (&PDFToolsClient{}).client(),
	} {
		var traceparent, requestID string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			traceparent, requestID = r.Header.Get("traceparent"), r.Header.Get("X-Request-Id")
		}))
		ctx := obs.WithRequestID(obs.ContextWithTraceParent(context.Background(), parent), "req-1")
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		server.Close()
		if len(traceparent) != len(parent) || traceparent[3:35] != parent[3:35] || requestID != "req-1" {
			t.Errorf("%s: traceparent %q, X-Request-Id %q", name, traceparent, requestID)
		}
	}
}
