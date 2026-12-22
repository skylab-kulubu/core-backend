package retention_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/retention"
)

// Who gave which vote goes 30 days after the poll closed; its totals and
// number of voters stay. An open poll, however old, and one closed a week
// ago keep their votes.
func TestTeamPollVotesRule(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	day := 24 * time.Hour
	poll := func(closesAt time.Time, closed bool) uuid.UUID {
		t.Helper()
		id, option := uuid.New(), uuid.New()
		var closedAt *time.Time
		var voters *int
		if closed {
			two := 2
			closedAt, voters = &closesAt, &two
		}
		exec(t, pool, `INSERT INTO team_polls (id, team_group_id, title, kind, closes_at, closed_at, voters) VALUES ($1, $2, 'Proje', 'ideas', $3, $4, $5)`,
			id, uuid.New(), closesAt, closedAt, voters)
		exec(t, pool, `INSERT INTO team_poll_options (id, poll_id, position, title) VALUES ($1, $2, 0, 'Drone')`, option, id)
		exec(t, pool, `INSERT INTO team_poll_votes (option_id, user_id, value) VALUES ($1, $2, 1), ($1, $3, -1)`, option, uuid.New(), uuid.New())
		if closed {
			exec(t, pool, `INSERT INTO team_poll_option_totals (option_id, support, neutral, against) VALUES ($1, 1, 0, 1)`, option)
		}
		return id
	}
	old, recent, unclosed := poll(testNow.Add(-31*day), true), poll(testNow.Add(-7*day), true), poll(testNow.Add(-31*day), false)
	now := testNow
	s := sweeper(pool, dryRunConfig(), &now, nil)
	for i, want := range []struct {
		mode             retention.Mode
		matched, changed int64
	}{{retention.ModeDryRun, 2, 0}, {retention.ModeApply, 2, 2}, {retention.ModeApply, 0, 0}} {
		report, err := s.Run(ctx, retention.RunOptions{Mode: want.mode, Trigger: retention.TriggerCLI, Rule: "team_poll_votes"})
		if err != nil || report.Status != retention.RunOK {
			t.Fatalf("run %d: %v %+v", i, err, report)
		}
		if r := results(report)["team_poll_votes"]; r.Matched != want.matched || r.Changed != want.changed {
			t.Fatalf("run %d: %+v", i, r)
		}
	}
	for id, want := range map[uuid.UUID]int{old: 0, recent: 2, unclosed: 2} {
		if got := scalar[int](t, pool, `SELECT count(*) FROM team_poll_votes v JOIN team_poll_options o ON o.id = v.option_id WHERE o.poll_id = $1`, id); got != want {
			t.Errorf("poll %s keeps %d votes, want %d", id, got, want)
		}
	}
	if got := scalar[int](t, pool, `SELECT sum(support + against)::int FROM team_poll_option_totals`); got != 4 {
		t.Errorf("totals of %d votes, want 4", got)
	}
}
