package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const workspaceNoticesVersion = "20261224010000"

// The Teams' notices: the up migration runs again over itself, an empty and
// a long text are refused, down refuses while a notice is kept and up makes
// the tables again.
func TestWorkspaceNoticesMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	again := func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+workspaceNoticesVersion); err != nil {
			t.Fatal(err)
		}
		if err := migrate.Apply(ctx, pool); err != nil {
			t.Fatal(err)
		}
		if !recorded(t, pool, workspaceNoticesVersion) {
			t.Fatal("not recorded")
		}
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	again()
	const insert = `INSERT INTO team_notices (id, team_group_id, body) VALUES (gen_random_uuid(), gen_random_uuid(), $1)`
	if _, err := pool.Exec(ctx, insert, strings.Repeat("ş", 1000)); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"", strings.Repeat("ş", 1001)} {
		if _, err := pool.Exec(ctx, insert, body); err == nil || !strings.Contains(err.Error(), "team_notices_body_check") {
			t.Fatalf("a text of %d bytes: %v", len(body), err)
		}
	}
	down := readDown(t, workspaceNoticesVersion+"_workspace_notices.down.sql")
	if _, err := pool.Exec(ctx, down); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("down with a notice kept: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM team_notices`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	again()
	if _, err := pool.Exec(ctx, insert, "x"); err != nil {
		t.Fatal(err)
	}
}
