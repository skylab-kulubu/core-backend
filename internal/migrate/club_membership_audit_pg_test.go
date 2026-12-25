package migrate_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// The Team audit record takes a club_membership.year row, which has neither
// a Group nor a person, and every action before it, its checks validated;
// the older release's rollback leaves the checks wide, as rows of the new
// action may be there.
func TestClubMembershipAuditMigration(t *testing.T) {
	ctx := t.Context()
	pool := postgresPool(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	reapply := func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version IN (20261225100000, 20261225100100)`); err != nil {
			t.Fatal(err)
		}
		report, err := migrate.ApplyReport(ctx, pool)
		if err != nil || len(report.Applied) != 0 {
			t.Fatalf("applied %v: %v", report.Applied, err)
		}
	}
	reapply()
	audit := teamaudit.NewPostgres(pool)
	actor := teamaudit.Actor{ID: uuid.New(), Basis: teamaudit.BasisPrivileged, Client: "test"}
	season := uuid.NewString()
	before := teamaudit.MembershipYearInfo{SeasonID: season, StartsOn: "2026-10-01", EndsOn: "2027-09-30", FeeKurus: 2000}
	after := before
	after.FeeKurus, after.NoteChanged = 2500, true
	id, err := audit.Begin(ctx, teamaudit.Record{Actor: actor, Action: teamaudit.ActionMembershipYear, Before: &teamaudit.State{MembershipYear: &before}})
	if err != nil {
		t.Fatal(err)
	}
	if err := audit.Finish(ctx, id, teamaudit.OutcomeOK, "", &teamaudit.State{MembershipYear: &after}); err != nil {
		t.Fatal(err)
	}
	var fees [2]int
	var bare bool
	if err := pool.QueryRow(ctx, `SELECT (before->'membershipYear'->>'feeKurus')::int, (after->'membershipYear'->>'feeKurus')::int,
			group_id IS NULL AND group_path = '' AND target_user_id IS NULL AND outcome = 'ok'
		FROM team_audit_records WHERE id = $1`, id).Scan(&fees[0], &fees[1], &bare); err != nil || fees != [2]int{2000, 2500} || !bare {
		t.Fatalf("row: %v %v %v", fees, bare, err)
	}
	if _, err := audit.Begin(ctx, teamaudit.Record{Actor: actor, Action: teamaudit.ActionMembershipRenewalMail,
		After: &teamaudit.State{RenewalMail: &teamaudit.RenewalMailInfo{SeasonID: season, People: 1}}}); err != nil {
		t.Fatal(err)
	}
	// The table refuses a Group by itself, whoever writes; a person is the
	// package's to refuse.
	insert := `INSERT INTO team_audit_records (id, occurred_at, actor_id, actor_basis, action, outcome, group_id, group_path, target_user_id)
		VALUES (gen_random_uuid(), now(), gen_random_uuid(), 'privileged', 'club_membership.year', 'pending', `
	for name, target := range map[string]string{
		"a Group": `gen_random_uuid(), '/UYELER', NULL)`,
		"a path":  `NULL, '/UYELER', NULL)`,
	} {
		if _, err := pool.Exec(ctx, insert+target); err == nil {
			t.Errorf("a club_membership.year row took %s", name)
		}
	}
	if _, err := pool.Exec(ctx, insert+`NULL, '', NULL)`); err != nil {
		t.Error(err)
	}
	for _, action := range teamaudit.Actions {
		var ok bool
		if err := pool.QueryRow(ctx, `SELECT convalidated AND pg_get_constraintdef(oid) LIKE '%''' || $1 || '''%' FROM pg_constraint
			WHERE conrelid = 'team_audit_records'::regclass AND conname = 'team_audit_records_action_check'`, string(action)).Scan(&ok); err != nil || !ok {
			t.Errorf("the validated action check leaves out %s (%v)", action, err)
		}
	}
	for _, name := range []string{"20261225100100_club_membership_audit_validate.down.sql", "20261225100000_club_membership_audit.down.sql"} {
		if _, err := pool.Exec(ctx, readDown(t, name)); err != nil {
			t.Fatal(err)
		}
	}
	reapply()
}
