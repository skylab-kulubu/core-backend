package retention_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/retention"
)

// The judges' comments go a year after the Event and the judges' names with
// the staff's, 90 days after it: the scores stay, without either. An Event
// with no date is counted (anchorless) and left. A second apply finds nothing.
func TestCompetitionJudgingRules(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	person := uuid.New()
	exec(t, pool, `INSERT INTO users (id, email) VALUES ($1, 'juri@example.com')`, person)
	// judged is a Competition whose Event ended so long ago, with a judge and
	// their scorecard.
	judged := func(end *time.Time) uuid.UUID {
		event, competition, stage, entrant, version, judge := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
		exec(t, pool, `INSERT INTO events (id, name, location, owner_team, end_date) VALUES ($1, 'Jam', 'YTÜ', 'AGC', $2)`, event, end)
		exec(t, pool, `INSERT INTO competitions (id, event_id, name) VALUES ($1, $2, 'Jam')`, competition, event)
		exec(t, pool, `INSERT INTO competition_stages (id, competition_id, position, strategy) VALUES ($1, $2, 1, 'rubric')`, stage, competition)
		exec(t, pool, `INSERT INTO competition_entrants (id, competition_id) VALUES ($1, $2)`, entrant, competition)
		exec(t, pool, `INSERT INTO competition_submission_versions (id, competition_id, stage_id, entrant_id, version, submitted_as, submitted_at)
			VALUES ($1, $2, $3, $4, 1, 'entrant', $5)`, version, competition, stage, entrant, testNow)
		exec(t, pool, `INSERT INTO competition_judges (id, competition_id, user_id, assigned_by, assigned_at) VALUES ($1, $2, $3, $3, $4)`, judge, competition, person, testNow)
		exec(t, pool, `INSERT INTO competition_judge_scores (id, judge_id, version_id, scores, comment, recorded_at)
			VALUES ($1, $2, $3, '{"a": 7000}', 'Güzel', $4)`, uuid.New(), judge, version, testNow)
		return judge
	}
	at := func(ago time.Duration) *time.Time { v := testNow.Add(-ago); return &v }
	type kept struct{ name, comment bool }
	want := map[uuid.UUID]kept{
		judged(at(366 * day)): {false, false},
		judged(at(91 * day)):  {false, true},
		judged(at(89 * day)):  {true, true},
		judged(nil):           {true, true},
	}

	now := testNow
	s := sweeper(pool, dryRunConfig(), &now, nil)
	for rule, due := range map[string]int64{"competition_judge_comments": 1, "competition_judge_people": 2} {
		for i, want := range []struct {
			mode             retention.Mode
			matched, changed int64
		}{{retention.ModeDryRun, due, 0}, {retention.ModeApply, due, due}, {retention.ModeApply, 0, 0}} {
			report, err := s.Run(ctx, retention.RunOptions{Mode: want.mode, Trigger: retention.TriggerCLI, Rule: rule})
			if err != nil || report.Status != retention.RunOK {
				t.Fatalf("%s %s: %v %+v", rule, want.mode, err, report)
			}
			if r := results(report)[rule]; r.Matched != want.matched || r.Changed != want.changed || r.Anchorless != 1 {
				t.Fatalf("%s run %d: %+v", rule, i+1, r)
			}
		}
	}
	for judge, want := range want {
		got := kept{
			name:    scalar[bool](t, pool, `SELECT user_id IS NOT NULL AND assigned_by IS NOT NULL AND revoked_at IS NULL FROM competition_judges WHERE id = $1 AND (user_id IS NULL) = (assigned_by IS NULL) AND (user_id IS NULL) = (revoked_at IS NOT NULL)`, judge),
			comment: scalar[bool](t, pool, `SELECT comment <> '' FROM competition_judge_scores WHERE judge_id = $1 AND scores = '{"a": 7000}' AND revoked_at IS NULL`, judge),
		}
		if got != want {
			t.Errorf("judge %s: kept %+v, want %+v", judge, got, want)
		}
	}
}
