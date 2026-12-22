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
	// Undo the image links before testing the report table alone: they
	// reference it. Their version goes too, so they come back with the table.
	undoProblemReportImages(t, pool)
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
	// A release goes on while something reads users: neither the new table
	// nor a repair that leaves the keys alone waits for the reader. Dropping
	// a key would, until the lock timeout fails the migration.
	reader, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Rollback(ctx) }()
	if _, err := reader.Exec(ctx, `SELECT count(*) FROM users`); err != nil {
		t.Fatal(err)
	}
	check(2) // The report table and its image links both need to be recreated.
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

	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	// So must a reference to users that no longer deletes or forgets as
	// account erasure expects, or a missing one.
	for _, broken := range []string{
		`ALTER TABLE problem_reports DROP CONSTRAINT problem_reports_reporter_id_fkey,
		 ADD CONSTRAINT problem_reports_reporter_id_fkey FOREIGN KEY (reporter_id) REFERENCES users (id)`,
		`ALTER TABLE problem_reports DROP CONSTRAINT problem_reports_answered_by_fkey,
		 ADD CONSTRAINT problem_reports_answered_by_fkey FOREIGN KEY (answered_by) REFERENCES users (id) ON DELETE CASCADE`,
		`ALTER TABLE problem_reports DROP CONSTRAINT problem_reports_answered_by_fkey`,
	} {
		if _, err := pool.Exec(ctx, broken); err != nil {
			t.Fatal(err)
		}
		check(1)
		check(0)
	}
	responder := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO users(id,email,first_name,last_name) VALUES ($1,'responder@example.test','C','D')`, responder); err != nil {
		t.Fatal(err)
	}
	report := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO problem_reports(id,reporter_id,app,team_group_id,kind,description,answer,answered_by)
		VALUES ($1,$2,'skyapp',$3,'bug','A valid example','Yanıt',$4)`, report, person, team, responder); err != nil {
		t.Fatal(err)
	}
	var answeredBy *uuid.UUID
	if _, err := pool.Exec(ctx, `DELETE FROM users WHERE id=$1`, responder); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT answered_by FROM problem_reports WHERE id=$1`, report).Scan(&answeredBy); err != nil || answeredBy != nil {
		t.Fatalf("responder kept: %v, %v", answeredBy, err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM users WHERE id=$1`, person); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM problem_reports`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("reporter's reports kept: %d, %v", left, err)
	}
}
