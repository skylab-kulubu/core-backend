package retention_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/retention"
)

// A Team's status update goes three years after it was written, on the
// boundary's far side alone; the dry run counts what apply deletes and a
// second apply finds nothing.
func TestTeamStatusUpdateRule(t *testing.T) {
	pool := migrated(t)
	const period = 3 * 365 * 24 * time.Hour
	for _, at := range []time.Time{testNow.Add(-period - time.Second), testNow.Add(-period), testNow} {
		exec(t, pool, `INSERT INTO team_status_updates (id, team_group_id, status, note, written_by, written_at) VALUES ($1, $2, 'on_track', 'not', $3, $4)`,
			uuid.New(), uuid.New(), uuid.New(), at)
	}
	now := testNow
	s := sweeper(pool, dryRunConfig(), &now, nil)
	for _, c := range []struct {
		mode             retention.Mode
		matched, changed int64
		kept             int
	}{{retention.ModeDryRun, 1, 0, 3}, {retention.ModeApply, 1, 1, 2}, {retention.ModeApply, 0, 0, 2}} {
		report, err := s.Run(context.Background(), retention.RunOptions{Mode: c.mode, Trigger: retention.TriggerCLI, Rule: "team_status_updates_age"})
		if err != nil || report.Status != retention.RunOK {
			t.Fatalf("%s: %v %+v", c.mode, err, report)
		}
		if r := results(report)["team_status_updates_age"]; r.Matched != c.matched || r.Changed != c.changed {
			t.Fatalf("%s %+v", c.mode, r)
		}
		if n := scalar[int](t, pool, `SELECT count(*) FROM team_status_updates`); n != c.kept {
			t.Fatalf("%s: %d updates kept, want %d", c.mode, n, c.kept)
		}
	}
}
