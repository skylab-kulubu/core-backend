package apppref_test

import (
	"strings"
	"testing"
	"unsafe"

	"github.com/skylab-kulubu/core-backend/internal/apppref"
)

// The app comes from a route parameter, whose bytes Fiber reuses for the
// next request: a label that shared them would turn into the next request's
// app, and the counts of forms would be read as panel's.
func TestMetricsKeepNoRequestBytes(t *testing.T) {
	m := apppref.NewMetrics(testConfig(t))
	request := []byte("forms")
	app := unsafe.String(&request[0], len(request))
	m.Record(app, apppref.OpPut, "ok")
	m.ObserveValue(app, 10)
	// The next request's parameter: panel.
	copy(request, "panel")
	text := m.Prometheus()
	for _, want := range []string{
		`skylab_app_preferences_requests_total{app="forms",op="put",outcome="ok"} 1`,
		`skylab_app_preferences_value_bytes_count{app="forms"} 1`,
	} {
		if !strings.Contains(text, want+"\n") {
			t.Errorf("missing %s in:\n%s", want, text)
		}
	}
	if strings.Contains(text, `app="panel"`) {
		t.Errorf("forms' counts read as panel's:\n%s", text)
	}
}
