package migrate_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

// The check takes the new kinds and keeps the old ones, the fingerprints
// record the migrations without running them again, and the down refuses while
// a notice waits.
func TestRecordNoticesMigration(t *testing.T) {
	ctx := t.Context()
	pool := postgresPool(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const version, validate = "20261222140000", "20261222141000"
	kinds := []string{"guest_items_linked", "app_role_changed", "certificate_revoked", "competition_entry_added", "competition_entry_removed"}
	down := readDown(t, version+"_record_notices.down.sql")
	rerun := func(version string, want int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+version); err != nil {
			t.Fatal(err)
		}
		report, err := migrate.ApplyReport(ctx, pool)
		if err != nil || len(report.Applied) != want || !recorded(t, pool, version) {
			t.Fatalf("%s: %d applied, want %d: %v", version, len(report.Applied), want, err)
		}
	}
	insert := func(kind string) error {
		_, err := pool.Exec(ctx, `INSERT INTO mail_outbox (id, kind, ref_id) VALUES ($1, $2, gen_random_uuid())`, uuid.New(), kind)
		return err
	}
	rerun(version, 0)
	rerun(validate, 0)
	for _, kind := range append(kinds, "security_notice", "task_reviewed", "consent_confirmation") {
		if err := insert(kind); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	}
	if _, err := pool.Exec(ctx, down); err == nil {
		t.Fatal("down lost waiting notices")
	}
	if _, err := pool.Exec(ctx, `UPDATE mail_outbox SET outcome = 'sent', done_at = now()`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM mail_outbox`).Scan(&left); err != nil || left != 3 {
		t.Fatalf("%d rows left, want the 3 of the other kinds: %v", left, err)
	}
	for _, kind := range kinds {
		if insert(kind) == nil {
			t.Fatalf("%s accepted after the down", kind)
		}
	}
	rerun(version, 1)
	rerun(validate, 1)
	for _, kind := range kinds {
		if err := insert(kind); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	}
}
