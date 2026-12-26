package migrate_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

// The outbox takes the renewal mail beside every kind before it, the
// fingerprints record the migrations without running them again, and the down
// refuses while a mail waits and, once it was sent, keeps when and to how many.
func TestClubMembershipRenewalMailMigration(t *testing.T) {
	ctx := t.Context()
	pool := postgresPool(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const version, validate = "20261226200000", "20261226200100"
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
	// goDown runs the down and reports whether the last sending is still there.
	goDown := func() (kept bool) {
		t.Helper()
		if _, err := pool.Exec(ctx, down); err != nil {
			t.Fatal(err)
		}
		var left, columns int
		if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM mail_outbox), (SELECT count(*) FROM information_schema.columns
			WHERE table_name = 'seasons' AND column_name LIKE 'membership_renewal_%')`).Scan(&left, &columns); err != nil || left != len(old) || columns%3 != 0 {
			t.Fatalf("%d rows and %d columns left, want the %d of the other kinds: %v", left, columns, len(old), err)
		}
		if insert(mailoutbox.KindClubMembershipRenewal) == nil {
			t.Fatal("the down left the kind")
		}
		return columns == 3
	}
	if _, err := pool.Exec(ctx, `INSERT INTO seasons (id, name, membership_renewal_sent_at, membership_renewal_sent_count) VALUES (gen_random_uuid(), '2027-2028', now(), 87)`); err != nil {
		t.Fatal(err)
	}
	if !goDown() {
		t.Fatal("the down forgot the last sending")
	}
	rerun(version, 1)
	rerun(validate, 1)
	if _, err := pool.Exec(ctx, `UPDATE seasons SET membership_renewal_sent_at = NULL, membership_renewal_sent_count = NULL`); err != nil {
		t.Fatal(err)
	}
	if goDown() {
		t.Fatal("the down left columns nothing is in")
	}
	rerun(version, 1)
	rerun(validate, 1)
	if err := insert(mailoutbox.KindClubMembershipRenewal); err != nil {
		t.Fatal(err)
	}
}
