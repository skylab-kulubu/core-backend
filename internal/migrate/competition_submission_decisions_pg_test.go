package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	submissionDecisionsVersion         = "20261226110000"
	submissionDecisionsValidateVersion = "20261226110100"
	submissionDecisionsDown            = submissionDecisionsVersion + "_competition_submission_decisions.down.sql"
)

// The lifecycle record takes an organizer's decision on a submission and one
// they sent for an Entrant, and the down migration refuses while it has either.
func TestSubmissionDecisionsMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	r := seedCompetition(t, ctx, pool)
	kinds := []string{"submission_status", "submission_sent"}
	record := `INSERT INTO competition_audit_events (id, competition_id, kind, data) VALUES (gen_random_uuid(), $1, $2, '{}')`
	if err := exec(readDown(t, submissionDecisionsDown)); err != nil {
		t.Fatalf("down without one: %v", err)
	}
	for _, kind := range kinds {
		if _, got := pgCode(exec(record, r.competition, kind)); got != "competition_audit_events_kind_check" {
			t.Fatalf("%s after down: refused by %q", kind, got)
		}
	}
	if err := exec(`DELETE FROM schema_migrations WHERE version IN (` + submissionDecisionsVersion + `, ` + submissionDecisionsValidateVersion + `)`); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, submissionDecisionsVersion) || !recorded(t, pool, submissionDecisionsValidateVersion) {
		t.Fatalf("up again: %v", err)
	}
	for _, kind := range kinds {
		// Rolled back: a row of the record is never deleted.
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, record, r.competition, kind); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, readDown(t, submissionDecisionsDown)); err == nil || !strings.Contains(err.Error(), "submissions sent for an Entrant or decisions") {
			t.Fatalf("down with %s: %v", kind, err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
