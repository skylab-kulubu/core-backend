package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	submissionRemovedVersion         = "20261226130000"
	submissionRemovedValidateVersion = "20261226130100"
	submissionRemovedDown            = submissionRemovedVersion + "_competition_submission_removed.down.sql"
)

// The lifecycle record takes a submission emptied on request, and the down
// migration refuses while it has one.
func TestSubmissionRemovedMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	r := seedCompetition(t, ctx, pool)
	record := func(kind string) error {
		_, err := pool.Exec(ctx, `INSERT INTO competition_audit_events (id, competition_id, kind, data) VALUES (gen_random_uuid(), $1, $2, '{}')`, r.competition, kind)
		return err
	}
	if _, err := pool.Exec(ctx, readDown(t, submissionRemovedDown)); err != nil {
		t.Fatalf("down without one: %v", err)
	}
	if _, got := pgCode(record("submission_removed")); got != "competition_audit_events_kind_check" {
		t.Fatalf("after down: refused by %q", got)
	}
	// What the release before writes.
	for _, kind := range []string{"submission_status", "submission_sent"} {
		if err := record(kind); err != nil {
			t.Fatalf("%s after down: %v", kind, err)
		}
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version IN (`+submissionRemovedVersion+`, `+submissionRemovedValidateVersion+`)`); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, submissionRemovedVersion) || !recorded(t, pool, submissionRemovedValidateVersion) {
		t.Fatalf("up again: %v", err)
	}
	if err := record("submission_removed"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, readDown(t, submissionRemovedDown)); err == nil || !strings.Contains(err.Error(), "submissions emptied on request") {
		t.Fatalf("down with one: %v", err)
	}
}
