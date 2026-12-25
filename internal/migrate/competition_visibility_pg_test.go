package migrate_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	competitionVisibilityVersion = "20261224790000"
	competitionVisibilityDown    = competitionVisibilityVersion + "_competition_visibility.down.sql"
)

// Every table there is stays hidden, and a closed Competition gets the moment
// it was closed at. Down refuses while a table is open; without one Apply
// brings it back.
func TestCompetitionVisibilityMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	r := seedCompetition(t, ctx, pool)
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	for range 2 {
		if err := exec(readDown(t, competitionVisibilityDown)); err != nil {
			t.Fatalf("down: %v", err)
		}
	}
	if err := exec(`DELETE FROM schema_migrations WHERE version = ` + competitionVisibilityVersion); err != nil {
		t.Fatal(err)
	}

	// The release before: one closed twice and cancelled with its Event, one
	// closed before there was a record, and one that runs.
	at := func(hour int) time.Time { return time.Date(2026, 12, 1, hour, 0, 0, 0, time.UTC) }
	unrecorded, running := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{unrecorded, running} {
		if err := exec(`INSERT INTO competitions (id, event_id, name) VALUES ($1, $2, 'AGC')`, id, r.event); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE competitions SET status = 'cancelled', cancel_reason = 'x', status_before_event_cancel = 'closed', cancelled_with_event_at = now() WHERE id = $1`, []any{r.competition}},
		{`UPDATE competitions SET status = 'closed', updated_at = $2 WHERE id = $1`, []any{unrecorded, at(9)}},
		{`UPDATE competitions SET status = 'running' WHERE id = $1`, []any{running}},
		{`INSERT INTO competition_audit_events (id, competition_id, kind, at, data) VALUES
			(gen_random_uuid(), $1, 'status', $2, '{"from": "running", "to": "closed"}'),
			(gen_random_uuid(), $1, 'status', $3, '{"from": "closed", "to": "running"}'),
			(gen_random_uuid(), $1, 'status', $4, '{"from": "running", "to": "closed"}'),
			(gen_random_uuid(), $1, 'status', $5, '{"from": "closed", "to": "cancelled", "withEvent": true}'),
			(gen_random_uuid(), $1, 'status', $6, '{"from": "cancelled", "to": "closed", "withEvent": true}'),
			(gen_random_uuid(), $7, 'status', $2, '{"from": "running", "to": "closed"}')`, []any{r.competition, at(10), at(11), at(12), at(13), at(14), running}},
	} {
		if err := exec(q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, competitionVisibilityVersion) {
		t.Fatalf("up again: %v", err)
	}
	for id, want := range map[uuid.UUID]*time.Time{r.competition: new(at(12)), unrecorded: new(at(9)), running: nil} {
		var got *time.Time
		if err := pool.QueryRow(ctx, `SELECT closed_at FROM competitions WHERE id = $1`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if (got == nil) != (want == nil) || got != nil && !got.Equal(*want) {
			t.Errorf("closed at %v, want %v", got, want)
		}
	}
	var visibility string
	if err := pool.QueryRow(ctx, `SELECT visibility FROM competition_stages WHERE id = $1`, r.stage).Scan(&visibility); err != nil || visibility != "hidden" {
		t.Errorf("a table there was: %q %v", visibility, err)
	}

	for what, set := range map[string]string{
		"an unknown visibility":      `visibility = 'everyone'`,
		"frozen without a moment":    `visibility = 'frozen'`,
		"a live one with a moment":   `visibility = 'live', freeze_at = now()`,
		"a hidden one with a moment": `freeze_at = now()`,
	} {
		err := exec(`UPDATE competition_stages SET `+set+` WHERE id = $1`, r.stage)
		if code, _ := pgCode(err); code != "23514" {
			t.Errorf("%s: %v", what, err)
		}
	}
	if err := exec(`UPDATE competition_stages SET visibility = 'frozen', freeze_at = now() WHERE id = $1`, r.stage); err != nil {
		t.Fatal(err)
	}
	if err := exec(readDown(t, competitionVisibilityDown)); err == nil || !strings.Contains(err.Error(), "competition tables are open") {
		t.Errorf("down with an open table: %v", err)
	}
}
