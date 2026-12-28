package retention_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/retention"
)

// A Team's notice goes a year after its archive, on the boundary's far side
// alone and its scope with it; one nobody archived stays however old. The
// dry run counts what apply deletes and a second apply finds nothing.
func TestTeamNoticeRule(t *testing.T) {
	pool := migrated(t)
	const period = 365 * 24 * time.Hour
	old := testNow.Add(-3 * period)
	for _, at := range []any{testNow.Add(-period - time.Second), testNow.Add(-period), testNow, nil} {
		id := uuid.New()
		exec(t, pool, `INSERT INTO team_notices (id, team_group_id, body, created_by, created_at, archived_at) VALUES ($1, $2, 'not', $3, $4, $5)`,
			id, uuid.New(), uuid.New(), old, at)
		exec(t, pool, `INSERT INTO team_notice_scope (notice_id, group_id) VALUES ($1, $2)`, id, uuid.New())
	}
	now := testNow
	s := sweeper(pool, dryRunConfig(), &now, nil)
	for _, c := range []struct {
		mode             retention.Mode
		matched, changed int64
		kept             int
	}{{retention.ModeDryRun, 1, 0, 4}, {retention.ModeApply, 1, 1, 3}, {retention.ModeApply, 0, 0, 3}} {
		report, err := s.Run(context.Background(), retention.RunOptions{Mode: c.mode, Trigger: retention.TriggerCLI, Rule: "team_notices_archived"})
		if err != nil || report.Status != retention.RunOK {
			t.Fatalf("%s: %v %+v", c.mode, err, report)
		}
		if r := results(report)["team_notices_archived"]; r.Matched != c.matched || r.Changed != c.changed {
			t.Fatalf("%s %+v", c.mode, r)
		}
		if n, scopes := scalar[int](t, pool, `SELECT count(*) FROM team_notices`), scalar[int](t, pool, `SELECT count(*) FROM team_notice_scope`); n != c.kept || scopes != c.kept {
			t.Fatalf("%s: %d notices and %d scopes kept, want %d", c.mode, n, scopes, c.kept)
		}
	}
}
