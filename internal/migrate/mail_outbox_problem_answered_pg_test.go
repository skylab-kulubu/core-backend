package migrate_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

func TestMailOutboxProblemAnsweredMigration(t *testing.T) {
	ctx := t.Context()
	pool := postgresPool(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const version = "20261219151000"
	down := readDown(t, version+"_mail_outbox_problem_answered.down.sql")
	check := func(want int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version=`+version); err != nil {
			t.Fatal(err)
		}
		r, err := migrate.ApplyReport(ctx, pool)
		if err != nil || len(r.Applied) != want || !recorded(t, pool, version) {
			t.Fatalf("wanted %d applications: %v", want, err)
		}
	}
	insert := func(kind string) (uuid.UUID, error) {
		id := uuid.New()
		_, err := pool.Exec(ctx, `INSERT INTO mail_outbox(id,kind,ref_id) VALUES($1,$2,gen_random_uuid())`, id, kind)
		return id, err
	}
	check(0)
	// The queue points at the report. Nothing it could keep a text in exists:
	// a team notice counts reports.
	var columns, tables int
	if err := pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM information_schema.columns WHERE table_schema='public' AND table_name='mail_outbox'),
		(SELECT count(*) FROM information_schema.tables WHERE table_schema='public' AND table_name LIKE 'problem_report%notice%' AND table_name <> 'problem_report_team_notices')`).Scan(&columns, &tables); err != nil || columns != 12 || tables != 0 {
		t.Fatalf("mail_outbox has %d columns, %d notice tables: %v", columns, tables, err)
	}
	// A check that lost the kind is rebuilt before the version is recorded.
	if _, err := pool.Exec(ctx, `ALTER TABLE mail_outbox DROP CONSTRAINT mail_outbox_kind_check,
		ADD CONSTRAINT mail_outbox_kind_check CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized'))`); err != nil {
		t.Fatal(err)
	}
	check(1)
	check(0)

	pending, err := insert("problem_answered")
	if err != nil {
		t.Fatal(err)
	}
	other, err := insert("consent_confirmation")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err == nil {
		t.Fatal("down lost pending work")
	}
	if _, err := pool.Exec(ctx, `UPDATE mail_outbox SET outcome='skipped',done_at=now() WHERE id=$1`, pending); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	var left uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM mail_outbox`).Scan(&left); err != nil || left != other {
		t.Fatalf("down removed another kind's row or kept its own: %v", err)
	}
	if _, err := insert("problem_answered"); err == nil {
		t.Fatal("previous kind check not restored")
	}
	check(1)
	check(0)
}
