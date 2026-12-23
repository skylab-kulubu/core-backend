package migrate_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

// The outbox takes the kinds of a Team's work and keeps the old ones, a
// notice due at a time is one row whoever makes it, the fingerprints record
// the migrations without running them again, and the down refuses while a
// notice waits.
func TestTeamWorkNoticesMigration(t *testing.T) {
	ctx := t.Context()
	pool := postgresPool(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const version, validate = "20261224011000", "20261224012000"
	const changed, changedValidate = "20261224013000", "20261224014000"
	down, changedDown := readDown(t, version+"_team_work_notices.down.sql"), readDown(t, changed+"_team_meeting_changed.down.sql")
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
	for _, v := range []string{version, validate, changed, changedValidate} {
		rerun(v, 0)
	}
	for _, kind := range append([]mailoutbox.Kind{mailoutbox.KindCompetitionEntryRemoved, mailoutbox.KindTaskAssigned, mailoutbox.KindConsentConfirmation}, mailoutbox.TeamWorkKinds...) {
		if err := insert(kind); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	}
	const notice = `INSERT INTO team_work_notices (id, kind, ref_id, occasion) VALUES (gen_random_uuid(), $1, $2, '2026-12-08T18:00:00Z') ON CONFLICT DO NOTHING`
	ref := uuid.New()
	for kind, want := range map[mailoutbox.Kind]int64{mailoutbox.KindTeamPollClosing: 0, mailoutbox.KindTeamTaskChanged: 1, mailoutbox.KindTeamMeetingChanged: 1} {
		if _, err := pool.Exec(ctx, notice, string(kind), ref); err != nil {
			t.Fatal(err)
		}
		if tag, err := pool.Exec(ctx, notice, string(kind), ref); err != nil || tag.RowsAffected() != want {
			t.Fatalf("a second %s: %d rows, want %d: %v", kind, tag.RowsAffected(), want, err)
		}
	}
	if _, err := pool.Exec(ctx, changedDown); err == nil {
		t.Fatal("down lost a waiting notice of a changed meeting")
	}
	if _, err := pool.Exec(ctx, `UPDATE mail_outbox SET outcome = 'sent', done_at = now() WHERE kind = 'team_meeting_changed'`); err != nil {
		t.Fatal(err)
	}
	// The kinds of 20261224011000 stay when the later one goes.
	if _, err := pool.Exec(ctx, changedDown); err != nil {
		t.Fatal(err)
	}
	if insert(mailoutbox.KindTeamMeetingChanged) == nil || insert(mailoutbox.KindTeamMeetingReminder) != nil {
		t.Fatal("the changed meeting's down left its kind, or took another")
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
	for _, kind := range mailoutbox.TeamWorkKinds {
		if insert(kind) == nil {
			t.Fatalf("%s accepted after the down", kind)
		}
	}
	for _, v := range []string{version, validate, changed, changedValidate} {
		rerun(v, 1)
	}
	for _, kind := range mailoutbox.TeamWorkKinds {
		if err := insert(kind); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	}
}
