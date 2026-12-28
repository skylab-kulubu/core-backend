package migrate_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

// The outbox takes the kind of a published result and keeps the old ones, the
// fingerprints record the migrations without running them again, and the down
// refuses while a notice waits.
func TestCompetitionResultNoticesMigration(t *testing.T) {
	ctx := t.Context()
	pool := postgresPool(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const version, validate = "20261224910000", "20261224911000"
	down := readDown(t, version+"_competition_result_notices.down.sql")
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
	old := append([]mailoutbox.Kind{mailoutbox.KindCompetitionEntryRemoved, mailoutbox.KindConsentConfirmation}, mailoutbox.TeamWorkKinds...)
	for _, kind := range append([]mailoutbox.Kind{mailoutbox.KindCompetitionResultPublished}, old...) {
		if err := insert(kind); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	}
	if _, err := pool.Exec(ctx, down); err == nil {
		t.Fatal("down lost a waiting notice")
	}
	if _, err := pool.Exec(ctx, `UPDATE mail_outbox SET outcome = 'sent', done_at = now() WHERE kind = 'competition_result_published'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM mail_outbox`).Scan(&left); err != nil || left != len(old) {
		t.Fatalf("%d rows left, want the %d of the other kinds: %v", left, len(old), err)
	}
	if insert(mailoutbox.KindCompetitionResultPublished) == nil || insert(mailoutbox.KindTeamMeetingChanged) != nil {
		t.Fatal("the down left the kind, or took another")
	}
	rerun(version, 1)
	rerun(validate, 1)
	if err := insert(mailoutbox.KindCompetitionResultPublished); err != nil {
		t.Fatal(err)
	}
}
