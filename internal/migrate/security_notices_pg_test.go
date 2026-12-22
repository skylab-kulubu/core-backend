package migrate_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

func TestSecurityNoticesMigration(t *testing.T) {
	ctx := t.Context()
	pool := postgresPool(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const version, validate = "20261222110000", "20261222111000"
	down := readDown(t, version+"_account_security_notices.down.sql")
	validated := func(want bool) {
		t.Helper()
		var got bool
		if err := pool.QueryRow(ctx, `SELECT convalidated FROM pg_constraint WHERE conname='mail_outbox_kind_check'`).Scan(&got); err != nil || got != want {
			t.Fatalf("kind check validated %v, want %v: %v", got, want, err)
		}
	}
	// An unrecorded migration whose schema is there is recorded, not run.
	rerun := func(version string, want int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version=`+version); err != nil {
			t.Fatal(err)
		}
		r, err := migrate.ApplyReport(ctx, pool)
		if err != nil || len(r.Applied) != want || !recorded(t, pool, version) {
			t.Fatalf("wanted %d applications of %s: %+v, %v", want, version, r, err)
		}
	}
	validated(true)
	rerun(version, 0)
	rerun(validate, 0)

	const notice = `INSERT INTO account_security_notices (id, user_id, change, previous_email, occurred_at) VALUES (gen_random_uuid(), gen_random_uuid(), $1, $2, now())`
	if _, err := pool.Exec(ctx, notice, "Yeni parola belirlendi", nil); err == nil {
		t.Fatal("a text stored as the change")
	}
	if _, err := pool.Exec(ctx, notice, "primary_email_changed", ""); err == nil {
		t.Fatal("an empty previous address stored")
	}
	id := uuid.New()
	const insert = `INSERT INTO mail_outbox(id,kind,ref_id) VALUES($1,'security_notice',gen_random_uuid())`
	if _, err := pool.Exec(ctx, insert, id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err == nil {
		t.Fatal("down lost a waiting notice")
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
	if _, err := pool.Exec(ctx, `INSERT INTO mail_outbox(id,kind,ref_id) VALUES($1,'problem_reported',gen_random_uuid())`, uuid.New()); err != nil {
		t.Fatalf("down dropped an earlier kind: %v", err)
	}
	rerun(version, 1)
	// The wider check scans no row under the ALTER's lock: the next
	// migration validates it.
	validated(false)
	rerun(validate, 1)
	validated(true)
}
