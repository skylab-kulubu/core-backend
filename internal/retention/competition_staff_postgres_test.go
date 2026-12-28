package retention_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/retention"
)

// competition_staff deletes a Competition's staff 90 days after its Event,
// those taken back too: a younger Event's stay, and an Event with no date is
// counted (anchorless) and left. A second apply finds nothing.
func TestCompetitionStaffGoNinetyDaysAfterTheEvent(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	person := uuid.New()
	exec(t, pool, `INSERT INTO users (id, email) VALUES ($1, 'staff@example.com')`, person)
	newCompetition := func(end *time.Time) uuid.UUID {
		t.Helper()
		event, id := uuid.New(), uuid.New()
		exec(t, pool, `INSERT INTO events (id, name, location, owner_team, end_date) VALUES ($1, 'AGC', 'YTÜ', 'AGC', $2)`, event, end)
		exec(t, pool, `INSERT INTO competitions (id, event_id, name) VALUES ($1, $2, 'AGC Hafta 1')`, id, event)
		exec(t, pool, `INSERT INTO competition_staff (id, competition_id, user_id) VALUES (gen_random_uuid(), $1, $2)`, id, person)
		exec(t, pool, `INSERT INTO competition_staff (id, competition_id, user_id, revoked_at) VALUES (gen_random_uuid(), $1, $2, now())`, id, person)
		return id
	}
	at := func(ago time.Duration) *time.Time { v := testNow.Add(-ago); return &v }
	want := map[uuid.UUID]int{newCompetition(at(100 * day)): 0, newCompetition(at(80 * day)): 2, newCompetition(nil): 2}

	now := testNow
	s := sweeper(pool, dryRunConfig(), &now, nil)
	only := func(mode retention.Mode) retention.RuleResult {
		t.Helper()
		report, err := s.Run(ctx, retention.RunOptions{Mode: mode, Trigger: retention.TriggerCLI, Rule: "competition_staff"})
		if err != nil || report.Status != retention.RunOK {
			t.Fatalf("%s: %v %+v", mode, err, report)
		}
		return results(report)["competition_staff"]
	}
	if r := only(retention.ModeDryRun); r.Matched != 2 || r.Changed != 0 || r.Anchorless != 2 {
		t.Fatalf("dry run %+v", r)
	}
	if r := only(retention.ModeApply); r.Matched != 2 || r.Changed != 2 || r.Anchorless != 2 {
		t.Fatalf("apply %+v", r)
	}
	for id, rows := range want {
		if got := scalar[int](t, pool, `SELECT count(*) FROM competition_staff WHERE competition_id = $1`, id); got != rows {
			t.Errorf("competition %s: %d rows, want %d", id, got, rows)
		}
	}
	if r := only(retention.ModeApply); r.Matched != 0 || r.Changed != 0 {
		t.Fatalf("second apply %+v", r)
	}
}
