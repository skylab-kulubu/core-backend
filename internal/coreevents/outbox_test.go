package coreevents

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/events"
)

// The envelope is CloudEvents 1.0 in structured mode as ADR-0071 karar 5
// and its 2026-12-04 addendum say, and core's own decoder reads it back.
func TestEnvelope(t *testing.T) {
	t.Parallel()
	id := uuid.MustParse("0193a1b2-0000-7000-8000-000000000001")
	at := time.Date(2026, 12, 4, 10, 0, 0, 0, time.FixedZone("TRT", 3*3600))
	body, err := Envelope(id, Event{Type: TypeMemberLeft, Time: at,
		Data: map[string]any{"sub": "5f7c2a8e-0000-4000-8000-000000000001", "version": 42}})
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	for attr, want := range map[string]string{
		"specversion": "1.0", "id": id.String(), "source": "https://api.yildizskylab.com", "type": "com.yildizskylab.core.member.left",
		"time": "2026-12-04T07:00:00Z", "datacontenttype": "application/json",
		"dataschema": "tag:yildizskylab.com,2026:schema:core.member.left:1",
	} {
		if raw[attr] != want {
			t.Errorf("%s = %v, want %s", attr, raw[attr], want)
		}
	}
	if _, ok := raw["traceparent"]; ok {
		t.Error("traceparent written without one")
	}
	e, err := events.DecodeCloudEvent(events.Message{Body: body, ContentType: events.CloudEventsContentType})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := e.SchemaVersion(); !ok || v != 1 || e.Source != Source || e.ID != id.String() || !strings.Contains(string(e.Data), `"version":42`) {
		t.Fatalf("decoded %+v", e)
	}
	const trace = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	body, err = Envelope(id, Event{Type: TypeYKJoined, Time: at, Data: map[string]any{}, TraceParent: trace})
	if err != nil {
		t.Fatal(err)
	}
	if e, err := events.DecodeCloudEvent(events.Message{Body: body}); err != nil || e.TraceParent != trace {
		t.Fatalf("traceparent: %+v %v", e, err)
	}
}

// Only core's own types go out, and a body over the broker's limit is
// refused before it is written.
func TestEnvelopeRefuses(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"", "forms.response.created", "core.member", "Core.member.left", "core.member.left.x", "core..left"} {
		if _, err := Envelope(uuid.New(), Event{Type: bad, Data: 1}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := Envelope(uuid.New(), Event{Type: TypeMemberJoined, Data: strings.Repeat("x", events.MaxBody)}); err == nil {
		t.Error("an oversized body accepted")
	}
	for _, good := range Types {
		if _, err := Envelope(uuid.New(), Event{Type: good, Data: 1}); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}
}

func TestRetryWait(t *testing.T) {
	t.Parallel()
	for attempts, want := range map[int]string{0: "1s", 1: "1s", 2: "2s", 5: "16s", 9: "4m16s", 10: "5m0s", 1000: "5m0s"} {
		if got := RetryWait(attempts).String(); got != want {
			t.Errorf("%d: %s, want %s", attempts, got, want)
		}
	}
}

// The relay's metrics name an event by its CloudEvents type, as its log lines
// and every consumer's metrics do (one form), every type's series there from
// the start.
func TestRelayMetricsAreByCloudEventsType(t *testing.T) {
	t.Parallel()
	r := NewRelay(nil, nil, RelayOptions{})
	r.count(r.published, TypeMemberJoined)
	metrics := r.Prometheus()
	for _, typ := range Types {
		want := 0
		if typ == TypeMemberJoined {
			want = 1
		}
		series := fmt.Sprintf("skylab_core_events_published_total{type=%q} %d\n", CloudType(typ), want)
		if !strings.Contains(metrics, series) {
			t.Errorf("no %q in:\n%s", series, metrics)
		}
	}
	if strings.Contains(metrics, `{type="core.`) {
		t.Errorf("a routing key as the type:\n%s", metrics)
	}
}
