package migrate_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

func TestProblemAnswerNoticesMigration(t *testing.T) {
	ctx := t.Context()
	pool := postgresPool(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const version = "20261219151000"
	down := readDown(t, version+"_problem_report_answer_notices.down.sql")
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
	check(0)
	if _, err := pool.Exec(ctx, `ALTER TABLE mail_outbox DISABLE TRIGGER mail_outbox_clear_problem_answer`); err != nil {
		t.Fatal(err)
	}
	// Simulate a settled copy left by the disabled trigger, an orphan
	// and a live correction that must survive the repair.
	if _, err := pool.Exec(ctx, `
		INSERT INTO users(id,email,first_name,last_name)
		VALUES(gen_random_uuid(),'reporter@example.test','Ada','A');
		WITH report AS (
			INSERT INTO problem_reports(id,reporter_id,app,team_group_id,kind,description)
			SELECT gen_random_uuid(),id,'skyapp',gen_random_uuid(),'bug','An example report'
			FROM users WHERE email='reporter@example.test' RETURNING id
		), notices AS (
			INSERT INTO problem_report_answer_notices(id,report_id,revision_at,answer)
			SELECT gen_random_uuid(),report.id,now()+offsets.d,offsets.label FROM report
			CROSS JOIN (VALUES (interval '0 seconds','obsolete'),(interval '1 second','orphan'),(interval '2 seconds','current')) AS offsets(d,label)
			RETURNING id,answer
		)
		INSERT INTO mail_outbox(id,kind,ref_id)
		SELECT gen_random_uuid(),'problem_answered',id FROM notices WHERE answer <> 'orphan';
		UPDATE mail_outbox SET outcome='sent',done_at=now()
		WHERE ref_id IN (SELECT id FROM problem_report_answer_notices WHERE answer='obsolete')`); err != nil {
		t.Fatal(err)
	}
	check(1)
	check(0)
	var live bool
	if err := pool.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(answer='current') FROM problem_report_answer_notices`).Scan(&live); err != nil || !live {
		t.Fatal("repair left stale text or lost the live correction")
	}
	if _, err := pool.Exec(ctx, `CREATE OR REPLACE FUNCTION public.clear_problem_report_answer_notice() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END; $$`); err != nil {
		t.Fatal(err)
	}
	check(1)
	check(0)
	if _, err := pool.Exec(ctx, `UPDATE mail_outbox SET outcome='sent',done_at=now() WHERE kind='problem_answered' AND done_at IS NULL`); err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	const insert = `INSERT INTO mail_outbox(id,kind,ref_id) VALUES($1,'problem_answered',gen_random_uuid())`
	if _, err := pool.Exec(ctx, insert, id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err == nil {
		t.Fatal("down lost pending work")
	}
	if _, err := pool.Exec(ctx, `UPDATE mail_outbox SET outcome='skipped',done_at=now() WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, insert, uuid.New()); err == nil {
		t.Fatal("previous kind check not restored")
	}
	check(1)
	check(0)
}
