package retention_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/retention"
)

// A finished team invitation goes 90 days after its ending, a waiting one
// never here, and an address's daily count after 30 days.
func TestTeamInvitationsAge(t *testing.T) {
	ctx := context.Background()
	pool := migrated(t)
	person := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO users(id,email,first_name,last_name) VALUES ($1,'inviter@example.test','A','B')`, person); err != nil {
		t.Fatal(err)
	}
	now := testNow
	edge := now.Add(-90 * day)
	create := func(finished *time.Time) uuid.UUID {
		t.Helper()
		id := uuid.New()
		if _, err := pool.Exec(ctx, `INSERT INTO team_invitations
				(id, group_id, group_path, email, inviter_id, status, created_at, expires_at, finished_at)
			VALUES ($1, gen_random_uuid(), '/UYELER/ARGE/WEBLAB', CASE WHEN $3::timestamptz IS NULL THEN 'a@example.test' END, $2,
				CASE WHEN $3::timestamptz IS NULL THEN 'pending' ELSE 'expired' END, $4, $4, $3)`, id, person, finished, edge.Add(-100*day)); err != nil {
			t.Fatal(err)
		}
		return id
	}
	before := edge.Add(-time.Second)
	old, boundary, waiting := create(&before), create(&edge), create(nil)
	today := now.In(time.FixedZone("TRT", 3*3600))
	for i, age := range []int{0, 30, 31} {
		if _, err := pool.Exec(ctx, `INSERT INTO team_invitation_address_counts (email_sha256, day, n) VALUES (sha256('a'::bytea), $1, $2)`,
			today.AddDate(0, 0, -age), i+1); err != nil {
			t.Fatal(err)
		}
	}
	s := sweeper(pool, dryRunConfig(), &now, nil)
	run := func(rule string, mode retention.Mode) retention.RuleResult {
		t.Helper()
		report, err := s.Run(ctx, retention.RunOptions{Mode: mode, Trigger: retention.TriggerCLI, Rule: rule})
		if err != nil || report.Status != retention.RunOK {
			t.Fatalf("run: %s %v", report.Status, err)
		}
		return results(report)[rule]
	}
	for _, rule := range []string{"team_invitations_age", "team_invitation_address_counts_age"} {
		if r := run(rule, retention.ModeDryRun); r.Matched != 1 || r.Changed != 0 {
			t.Fatalf("%s dry run: %+v", rule, r)
		}
		if r := run(rule, retention.ModeApply); r.Matched != 1 || r.Changed != 1 {
			t.Fatalf("%s apply: %+v", rule, r)
		}
	}
	for id, kept := range map[uuid.UUID]bool{old: false, boundary: true, waiting: true} {
		if scalar[bool](t, pool, `SELECT EXISTS(SELECT 1 FROM team_invitations WHERE id=$1)`, id) != kept {
			t.Errorf("kept wrongly: want %t", kept)
		}
	}
	if n := scalar[int](t, pool, `SELECT sum(n)::int FROM team_invitation_address_counts`); n != 1+2 {
		t.Fatalf("counts left %d", n)
	}
}
