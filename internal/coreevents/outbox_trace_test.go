package coreevents

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// captureTx is a transaction that keeps the bodies Insert writes.
type captureTx struct {
	pgx.Tx
	bodies [][]byte
}

func (t *captureTx) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	t.bodies = append(t.bodies, args[2].([]byte))
	return pgconn.CommandTag{}, nil
}

func traceParentOf(t *testing.T, body []byte) string {
	t.Helper()
	var envelope struct {
		TraceParent string `json:"traceparent"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope.TraceParent
}

// The row keeps the traceparent of the work that wrote it, so the relay
// carries the trace on (docs/observability.md); an event's own wins, and
// work without a trace writes none.
func TestInsertKeepsTheWritersTraceParent(t *testing.T) {
	t.Parallel()
	const writer = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	const own = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"
	ctx := obs.ContextWithTraceParent(context.Background(), writer)
	at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	data := map[string]any{"sub": "5f7c2a8e-0000-4000-8000-000000000001", "version": 1}

	tx := &captureTx{}
	if _, err := Insert(ctx, tx,
		Event{Type: TypeMemberJoined, Time: at, Data: data},
		Event{Type: TypeYKJoined, Time: at, Data: data, TraceParent: own}); err != nil {
		t.Fatal(err)
	}
	if got := traceParentOf(t, tx.bodies[0]); got != writer {
		t.Errorf("traceparent = %q, want the writer's %q", got, writer)
	}
	if got := traceParentOf(t, tx.bodies[1]); got != own {
		t.Errorf("traceparent = %q, want the event's own %q", got, own)
	}

	untraced := &captureTx{}
	if _, err := Insert(context.Background(), untraced, Event{Type: TypeMemberLeft, Time: at, Data: data}); err != nil {
		t.Fatal(err)
	}
	if got := traceParentOf(t, untraced.bodies[0]); got != "" {
		t.Errorf("traceparent = %q without a trace", got)
	}
}
