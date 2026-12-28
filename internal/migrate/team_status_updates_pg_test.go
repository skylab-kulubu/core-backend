package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const teamStatusUpdatesVersion = "20261223220000"

// The Teams' status updates: the up migration runs again over itself, only
// the three statuses are taken, down refuses while an update is kept and up
// makes the table again.
func TestTeamStatusUpdatesMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	again := func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+teamStatusUpdatesVersion); err != nil {
			t.Fatal(err)
		}
		if err := migrate.Apply(ctx, pool); err != nil {
			t.Fatal(err)
		}
		if !recorded(t, pool, teamStatusUpdatesVersion) {
			t.Fatal("not recorded")
		}
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	again()
	const insert = `INSERT INTO team_status_updates (id, team_group_id, status, written_at) VALUES (gen_random_uuid(), gen_random_uuid(), $1, now())`
	if _, err := pool.Exec(ctx, insert, "on_track"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, insert, "green"); err == nil || !strings.Contains(err.Error(), "team_status_updates_status_check") {
		t.Fatalf("another status: %v", err)
	}
	down := readDown(t, teamStatusUpdatesVersion+"_team_status_updates.down.sql")
	if _, err := pool.Exec(ctx, down); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("down with an update kept: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM team_status_updates`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	again()
	if _, err := pool.Exec(ctx, insert, "off_track"); err != nil {
		t.Fatal(err)
	}
}
