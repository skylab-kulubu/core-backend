package migrate_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

func TestTeamNoticesMigration(t *testing.T) {
	ctx := t.Context()
	pool := postgresPool(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const version = "20261219180000"
	down := readDown(t, version+"_team_notices.down.sql")
	validated := func(want bool) {
		t.Helper()
		var got bool
		if err := pool.QueryRow(ctx, `SELECT convalidated FROM pg_constraint WHERE conname='mail_outbox_kind_check'`).Scan(&got); err != nil || got != want {
			t.Fatalf("kind check validated %v, want %v: %v", got, want, err)
		}
	}
	rerun := func(version string, want int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version=`+version); err != nil {
			t.Fatal(err)
		}
		r, err := migrate.ApplyReport(ctx, pool)
		if err != nil || len(r.Applied) != want || !recorded(t, pool, version) {
			t.Fatalf("wanted %d applications: %v", want, err)
		}
	}
	check := func(want int) { t.Helper(); rerun(version, want) }
	validated(true)
	check(0)
	notice := func(sealed bool, recipients any) error {
		_, err := pool.Exec(ctx, `INSERT INTO problem_report_team_notices(id,app,team_group_id,report_count,sealed_at,recipients)
            VALUES (gen_random_uuid(),'skyapp',gen_random_uuid(),1,CASE WHEN $1 THEN now() END,$2)`, sealed, recipients)
		return err
	}
	if notice(false, []uuid.UUID{uuid.New()}) == nil {
		t.Fatal("leaders recorded before a try")
	}
	team := uuid.New()
	open := `INSERT INTO problem_report_team_notices(id,app,team_group_id,report_count) VALUES (gen_random_uuid(),'skyapp',$1,1)`
	if _, err := pool.Exec(ctx, open, team); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, open, team); err == nil {
		t.Fatal("two open notices for one app and team")
	}
	if notice(true, []uuid.UUID{uuid.New()}) != nil || notice(true, []uuid.UUID{uuid.New()}) != nil {
		t.Fatal("tried notices")
	}
	id := uuid.New()
	const insert = `INSERT INTO mail_outbox(id,kind,ref_id) VALUES($1,'problem_reported',gen_random_uuid())`
	if _, err := pool.Exec(ctx, insert, id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err == nil {
		t.Fatal("down lost a pending notice")
	}
	if _, err := pool.Exec(ctx, `UPDATE mail_outbox SET outcome='sent',done_at=now() WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, insert, uuid.New()); err == nil {
		t.Fatal("previous kind check not restored")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO mail_outbox(id,kind,ref_id) VALUES($1,'problem_answered',gen_random_uuid())`, uuid.New()); err != nil {
		t.Fatal("down dropped an earlier kind")
	}
	check(1)
	check(0)
	// The wider check scans no row under the ALTER's lock: the next
	// migration validates it.
	const validate = "20261219181000"
	validated(false)
	rerun(validate, 1)
	validated(true)
	rerun(validate, 0)
}
