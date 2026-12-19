package migrate_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

func TestProblemReportsMigration(t *testing.T) {
	const version = "20261219150000"
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	// Undo the pending-answer FK before testing the report table alone.
	if _, err := pool.Exec(ctx, readDown(t, "20261219151000_problem_report_answer_notices.down.sql")); err != nil {
		t.Fatal(err)
	}
	down := readDown(t, version+"_problem_reports.down.sql")
	person := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO users(id,email,first_name,last_name) VALUES ($1,'report@example.test','A','B')`, person); err != nil {
		t.Fatal(err)
	}
	insert := func(team uuid.UUID, kind, text string) error {
		_, err := pool.Exec(ctx, `INSERT INTO problem_reports(id,reporter_id,app,team_group_id,kind,description) VALUES ($1,$2,'skyapp',$3,$4,$5)`, uuid.New(), person, team, kind, text)
		return err
	}
	team := uuid.New()
	if err := insert(team, "bug", "A valid example"); err != nil {
		t.Fatal(err)
	}
	if insert(uuid.Nil, "bug", "A valid example") == nil || insert(team, "bad", "A valid example") == nil || insert(team, "other", "short") == nil {
		t.Fatal("invalid report accepted")
	}
	if _, err := pool.Exec(ctx, down); err == nil {
		t.Fatal("down dropped a report")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM problem_reports`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	check := func(want int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+version); err != nil {
			t.Fatal(err)
		}
		result, err := migrate.ApplyReport(ctx, pool)
		if err != nil || len(result.Applied) != want || !recorded(t, pool, version) {
			t.Fatalf("wanted %d applications, error %v", want, err)
		}
	}
	check(1)
	check(0)

	// A guard with the right name but a different UPDATE column or
	// checked account must be rebuilt before the version is recorded.
	for _, broken := range []string{
		`CREATE OR REPLACE TRIGGER problem_reports_reporter
		 BEFORE INSERT OR UPDATE OF answered_by ON problem_reports
		 FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('reporter_id')`,
		`CREATE OR REPLACE TRIGGER problem_reports_responder
		 BEFORE INSERT OR UPDATE OF answered_by ON problem_reports
		 FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('reporter_id')`,
	} {
		if _, err := pool.Exec(ctx, broken); err != nil {
			t.Fatal(err)
		}
		check(1)
		check(0)
	}
}
