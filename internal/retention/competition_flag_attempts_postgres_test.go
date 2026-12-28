package retention_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/retention"
)

// What an Entrant tried goes 90 days after the Event; how many of it were wrong,
// and the solve, stay.
func TestCompetitionFlagAttempts(t *testing.T) {
	pool := migrated(t)
	// tried is a Competition of an Event with a wrong and a right flag.
	tried := func(end *time.Time) uuid.UUID {
		event, competition, stage, item, entrant := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
		exec(t, pool, `INSERT INTO events (id, name, location, owner_team, end_date) VALUES ($1, 'CTF', 'YTÜ', 'SKYSEC', $2)`, event, end)
		exec(t, pool, `INSERT INTO competitions (id, event_id, name) VALUES ($1, $2, 'CTF')`, competition, event)
		exec(t, pool, `INSERT INTO competition_stages (id, competition_id, position, strategy, config) VALUES ($1, $2, 1, 'ctf', '{}')`, stage, competition)
		exec(t, pool, `INSERT INTO competition_items (id, stage_id, position, key, name) VALUES ($1, $2, 1, 'web-1', 'Web 1')`, item, stage)
		exec(t, pool, `INSERT INTO competition_entrants (id, competition_id) VALUES ($1, $2)`, entrant, competition)
		for _, correct := range []bool{false, true} {
			exec(t, pool, `INSERT INTO competition_flag_attempts (id, competition_id, stage_id, item_id, entrant_id, submitted_at, correct)
				VALUES ($1, $2, $3, $4, $5, $6, $7)`, uuid.New(), competition, stage, item, entrant, testNow, correct)
		}
		exec(t, pool, `INSERT INTO competition_flag_counts (item_id, entrant_id, wrong) VALUES ($1, $2, 1)`, item, entrant)
		exec(t, pool, `INSERT INTO competition_submissions (id, competition_id, stage_id, entrant_id, source, item_id, verdict, occurred_at, recorded_at)
			VALUES ($1, $2, $3, $4, 'native', $5, 'accepted', $6, $6)`, uuid.New(), competition, stage, entrant, item, testNow)
		return competition
	}
	at := func(ago time.Duration) *time.Time { v := testNow.Add(-ago); return &v }
	old, young, undated := tried(at(91*day)), tried(at(89*day)), tried(nil)

	now := testNow
	s := sweeper(pool, dryRunConfig(), &now, nil)
	for i, want := range []struct {
		mode             retention.Mode
		matched, changed int64
	}{{retention.ModeDryRun, 2, 0}, {retention.ModeApply, 2, 2}, {retention.ModeApply, 0, 0}} {
		report, err := s.Run(t.Context(), retention.RunOptions{Mode: want.mode, Trigger: retention.TriggerCLI, Rule: "competition_flag_attempts"})
		if err != nil || report.Status != retention.RunOK {
			t.Fatalf("%s: %v %+v", want.mode, err, report)
		}
		if r := results(report)["competition_flag_attempts"]; r.Matched != want.matched || r.Changed != want.changed || r.Anchorless != 2 {
			t.Fatalf("run %d: %+v", i+1, r)
		}
	}
	for competition, want := range map[uuid.UUID]int{old: 0, young: 2, undated: 2} {
		if got := scalar[int](t, pool, `SELECT count(*) FROM competition_flag_attempts WHERE competition_id = $1`, competition); got != want {
			t.Errorf("%d attempts kept, want %d", got, want)
		}
	}
	if wrong, solves := scalar[int](t, pool, `SELECT count(*) FROM competition_flag_counts`), scalar[int](t, pool, `SELECT count(*) FROM competition_submissions`); wrong != 3 || solves != 3 {
		t.Errorf("%d counts and %d solves kept, want 3 of each", wrong, solves)
	}
}
