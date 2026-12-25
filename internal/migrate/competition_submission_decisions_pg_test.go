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

// The lifecycle record takes an organizer's decision on a submission, and the
// down migration refuses while it has one.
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
	decision := `INSERT INTO competition_audit_events (id, competition_id, kind, data) VALUES (gen_random_uuid(), $1, 'submission_status', '{}')`
	if err := exec(readDown(t, submissionDecisionsDown)); err != nil {
		t.Fatalf("down without one: %v", err)
	}
	if _, got := pgCode(exec(decision, r.competition)); got != "competition_audit_events_kind_check" {
		t.Fatalf("after down: refused by %q", got)
	}
	if err := exec(`DELETE FROM schema_migrations WHERE version IN (` + submissionDecisionsVersion + `, ` + submissionDecisionsValidateVersion + `)`); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, submissionDecisionsVersion) || !recorded(t, pool, submissionDecisionsValidateVersion) {
		t.Fatalf("up again: %v", err)
	}
	if err := exec(decision, r.competition); err != nil {
		t.Fatal(err)
	}
	if err := exec(readDown(t, submissionDecisionsDown)); err == nil || !strings.Contains(err.Error(), "decisions on submissions") {
		t.Fatalf("down with one: %v", err)
	}
}
