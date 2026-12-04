package migrate_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const memberStateDisabledVersion = "20261206180000"

// The account's flag of core's member events (docs/core-events.md) comes as
// a column that defaults to on: a row recorded before reads as on. A schema
// that has it and lost its record is recognised by the fingerprint; the
// down drops the column and Apply brings it back.
func TestMemberStateDisabledMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	column := func() bool {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'member_states' AND column_name = 'disabled'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	if !column() {
		t.Fatal("after Apply: no disabled column")
	}
	// The record lost: Apply recognises the schema and records it.
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+memberStateDisabledVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if !column() {
		t.Fatal("after recording: no disabled column")
	}
	// Down: a row recorded before the column; Apply again reads it as on.
	if _, err := pool.Exec(ctx, readDown(t, memberStateDisabledVersion+"_member_state_disabled.down.sql")); err != nil {
		t.Fatal(err)
	}
	if column() {
		t.Fatal("after the down: the column is left")
	}
	sub := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO member_states (sub, member, yk, erasing, version, changed_at)
		VALUES ($1, true, false, false, nextval('member_state_version'), now())`, sub); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+memberStateDisabledVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var disabled bool
	if err := pool.QueryRow(ctx, `SELECT disabled FROM member_states WHERE sub = $1`, sub).Scan(&disabled); err != nil {
		t.Fatal(err)
	}
	if disabled {
		t.Fatal("a row recorded before the column reads as off")
	}
}
