package migrate_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

// The outbox takes the renewal mail beside every kind before it, the
// fingerprints record the migrations without running them again, and the down
// refuses while a mail waits and, once one went, keeps whom it went to.
func TestClubMembershipRenewalMailMigration(t *testing.T) {
	ctx := t.Context()
	pool := postgresPool(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const version, validate = "20261226100000", "20261226100100"
	down := readDown(t, version+"_club_membership_renewal_mail.down.sql")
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
	old := append([]mailoutbox.Kind{mailoutbox.KindClubMembershipCancelled, mailoutbox.KindCompetitionResultPublished, mailoutbox.KindConsentConfirmation}, mailoutbox.TeamWorkKinds...)
	for _, kind := range append([]mailoutbox.Kind{mailoutbox.KindClubMembershipRenewal}, old...) {
		if err := insert(kind); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	}
	if _, err := pool.Exec(ctx, down); err == nil {
		t.Fatal("down lost a waiting mail")
	}
	if _, err := pool.Exec(ctx, `UPDATE mail_outbox SET outcome = 'sent', done_at = now() WHERE kind = 'club_membership_renewal'`); err != nil {
		t.Fatal(err)
	}
	// goDown runs the down and reports whether the marks are still there.
	goDown := func() (kept bool) {
		t.Helper()
		if _, err := pool.Exec(ctx, down); err != nil {
			t.Fatal(err)
		}
		var left int
		if err := pool.QueryRow(ctx, `SELECT count(*), to_regclass('public.club_membership_renewal_mails') IS NOT NULL FROM mail_outbox`).Scan(&left, &kept); err != nil || left != len(old) {
			t.Fatalf("%d rows left, want the %d of the other kinds: %v", left, len(old), err)
		}
		if insert(mailoutbox.KindClubMembershipRenewal) == nil {
			t.Fatal("the down left the kind")
		}
		return kept
	}
	// The mark's record and year are another test's matter.
	if _, err := pool.Exec(ctx, `BEGIN; SET LOCAL session_replication_role = replica;
		INSERT INTO club_membership_renewal_mails (membership_id, season_id, sent_at) VALUES (gen_random_uuid(), gen_random_uuid(), now()); COMMIT`); err != nil {
		t.Fatal(err)
	}
	if !goDown() {
		t.Fatal("the down forgot whom the mail went to")
	}
	rerun(version, 1)
	rerun(validate, 1)
	if _, err := pool.Exec(ctx, `DELETE FROM club_membership_renewal_mails`); err != nil {
		t.Fatal(err)
	}
	if goDown() {
		t.Fatal("the down left an empty table")
	}
	rerun(version, 1)
	rerun(validate, 1)
	if err := insert(mailoutbox.KindClubMembershipRenewal); err != nil {
		t.Fatal(err)
	}
}
