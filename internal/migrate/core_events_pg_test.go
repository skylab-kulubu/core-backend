package migrate_test

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const coreEventsVersion = "20261206140000"

// core's own events (docs/core-events.md): the migration's objects come and
// go with it; a schema that has them and lost its record is recognised by
// the fingerprint; the down drops everything, the trigger included, and
// Apply brings it back.
func TestCoreEventsMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	objects := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT
			(to_regclass('public.core_event_outbox') IS NOT NULL)::int +
			(to_regclass('public.member_states') IS NOT NULL)::int +
			(to_regclass('public.member_state_checks') IS NOT NULL)::int +
			(to_regclass('public.member_state_runs') IS NOT NULL)::int +
			(to_regclass('public.member_state_version') IS NOT NULL)::int +
			(SELECT count(*) FROM pg_trigger WHERE tgname = 'member_state_mark_erasure' AND NOT tgisinternal)::int`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := objects(); n != 6 {
		t.Fatalf("after Apply: %d of 6", n)
	}
	// The record lost: Apply recognises the schema and records it.
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+coreEventsVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if n := objects(); n != 6 {
		t.Fatalf("after recording: %d of 6", n)
	}
	// Down, then Apply again.
	if _, err := pool.Exec(ctx, readDown(t, coreEventsVersion+"_core_events.down.sql")); err != nil {
		t.Fatal(err)
	}
	if n := objects(); n != 0 {
		t.Fatalf("after the down: %d left", n)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+coreEventsVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if n := objects(); n != 6 {
		t.Fatalf("after Apply again: %d of 6", n)
	}
	// A type outside core's is refused.
	if _, err := pool.Exec(ctx, `INSERT INTO core_event_outbox (id, type, body) VALUES (gen_random_uuid(), 'forms.response.created', '\x7b7d')`); err == nil {
		t.Fatal("a type outside core's accepted")
	}
}
