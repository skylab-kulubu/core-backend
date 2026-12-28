package migrate_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

// The outbox takes the kinds of a club membership and keeps the old ones, the
// fingerprints record the migrations without running them again, and the down
// refuses while a mail waits.
func TestClubMembershipMailsMigration(t *testing.T) {
	ctx := t.Context()
	pool := postgresPool(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const version, validate = "20261225110000", "20261225110100"
	down := readDown(t, version+"_club_membership_mails.down.sql")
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
	insert := func(kind mailoutbox.Kind) error {
		_, err := pool.Exec(ctx, `INSERT INTO mail_outbox (id, kind, ref_id) VALUES ($1, $2, gen_random_uuid())`, uuid.New(), string(kind))
		return err
	}
	rerun(version, 0)
	rerun(validate, 0)
	added := []mailoutbox.Kind{mailoutbox.KindClubMembershipRecorded, mailoutbox.KindClubMembershipCancelled}
	// The last is another change's: neither check drops the other's kind.
	old := append([]mailoutbox.Kind{mailoutbox.KindCompetitionEntryRemoved, mailoutbox.KindConsentConfirmation, "competition_result_published"}, mailoutbox.TeamWorkKinds...)
	for _, kind := range append(append([]mailoutbox.Kind{}, added...), old...) {
		if err := insert(kind); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	}
	if _, err := pool.Exec(ctx, down); err == nil {
		t.Fatal("down lost a waiting mail")
	}
	if _, err := pool.Exec(ctx, `UPDATE mail_outbox SET outcome = 'sent', done_at = now() WHERE kind LIKE 'club_membership_%'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM mail_outbox`).Scan(&left); err != nil || left != len(old) {
		t.Fatalf("%d rows left, want the %d of the other kinds: %v", left, len(old), err)
	}
	if insert(added[0]) == nil || insert(added[1]) == nil || insert("competition_result_published") != nil {
		t.Fatal("the down left a kind, or took another's")
	}
	rerun(version, 1)
	rerun(validate, 1)
	for _, kind := range added {
		if err := insert(kind); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	}
}
