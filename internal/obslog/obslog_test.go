package obslog

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"strings"
	"testing"

	"github.com/skylab-kulubu/skykit-go/obs"
	"go.opentelemetry.io/otel/trace"
)

func decode(t *testing.T, out *bytes.Buffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimRight(out.String(), "\n"), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("not one JSON object per line: %q: %v", line, err)
		}
		lines = append(lines, m)
	}
	return lines
}

func TestBridgeWritesEachLineAsAJSONRecord(t *testing.T) {
	var out bytes.Buffer
	logger := log.New(NewBridge(obs.NewLogHandler(&out, obs.LogOptions{Service: "core-backend"})), "", 0)

	logger.Printf("memory limit: %s", "1 GiB")
	logger.Print(`{"event":"skymail_call_failed","level":"warn","kind":"welcome","status":502,"nested":{"a": [1, 2]}}`)
	logger.Print("ERROR certificate job 1: lease not kept")
	logger.Print("WARNING: skypass signing key: none set")
	logger.Print(`{"outcome":"no event member"}`)
	logger.Print(`{"event":"x","msg":"own","time":"t","service":"s"}`)

	lines := decode(t, &out)
	if len(lines) != 6 {
		t.Fatalf("%d lines, want 6:\n%s", len(lines), out.String())
	}
	for i, l := range lines {
		if l["service"] != "core-backend" || l["time"] == nil || l["level"] == nil || l["msg"] == nil {
			t.Errorf("line %d lacks the contract's members: %v", i, l)
		}
	}
	if l := lines[0]; l["msg"] != "memory limit: 1 GiB" || l["level"] != "info" {
		t.Errorf("text line = %v", l)
	}
	if l := lines[1]; l["msg"] != "skymail_call_failed" || l["event"] != "skymail_call_failed" || l["level"] != "warn" ||
		l["kind"] != "welcome" || l["status"] != float64(502) || l["line_level"] != nil {
		t.Errorf("JSON line = %v", l)
	}
	if !strings.Contains(out.String(), `"event":"skymail_call_failed","kind":"welcome","status":502,"nested":{"a":[1,2]}`) {
		t.Errorf("the line's own members are not kept in order and unescaped:\n%s", out.String())
	}
	if l := lines[2]; l["level"] != "error" {
		t.Errorf("ERROR line = %v", l)
	}
	if l := lines[3]; l["level"] != "warn" {
		t.Errorf("WARNING line = %v", l)
	}
	if l := lines[4]; l["msg"] != `{"outcome":"no event member"}` || l["level"] != "info" {
		t.Errorf("JSON without event = %v", l)
	}
	if l := lines[5]; l["msg"] != "x" || l["line_msg"] != "own" || l["line_time"] != "t" || l["line_service"] != "s" || l["service"] != "core-backend" {
		t.Errorf("reserved members = %v", l)
	}
}

func TestPrintAddsTheRequestsIDsThroughTheBridge(t *testing.T) {
	var out bytes.Buffer
	logger := log.New(NewBridge(obs.NewLogHandler(&out, obs.LogOptions{Service: "core-backend"})), "", 0)
	traceID, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	spanID, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	ctx := trace.ContextWithSpanContext(obs.WithRequestID(context.Background(), "req-1"),
		trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled}))

	Print(ctx, logger, `{"event":"guest_apply","correlation_id":"req-1"}`)

	lines := decode(t, &out)
	if len(lines) != 1 {
		t.Fatalf("%d lines", len(lines))
	}
	l := lines[0]
	if l["request_id"] != "req-1" || l["trace_id"] != traceID.String() || l["span_id"] != spanID.String() || l["msg"] != "guest_apply" {
		t.Errorf("line = %v", l)
	}
}

func TestPrintWritesTheLineAsItIsToAnyOtherWriter(t *testing.T) {
	var out bytes.Buffer
	Print(obs.WithRequestID(context.Background(), "req-1"), log.New(&out, "", 0), `{"event":"guest_apply"}`)
	if out.String() != "{\"event\":\"guest_apply\"}\n" {
		t.Errorf("out = %q", out.String())
	}
	Print(context.Background(), nil, "nothing")
}
