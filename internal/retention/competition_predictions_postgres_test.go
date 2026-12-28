package retention_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/retention"
)

// A file of predictions and who sent it go 90 days after the Event, scored or
// not; the scores and the choice stay. The answer key is the club's and stays.
func TestCompetitionPredictionFiles(t *testing.T) {
	pool := migrated(t)
	person := uuid.New()
	exec(t, pool, `INSERT INTO users (id, email) VALUES ($1, 'yarismaci@example.com')`, person)
	file := func(purpose string) uuid.UUID {
		id := uuid.New()
		exec(t, pool, `INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status)
			VALUES ($1, 'tahmin.csv', 'text/csv', $2, 8, 'FILE', $3, 'pending')`, id, "files/"+id.String(), purpose)
		return id
	}
	// predicted are a scored, a queued and a failed one of an Event that ended.
	predicted := func(end *time.Time) (out [3]uuid.UUID) {
		event, competition, stage, entrant := uuid.New(), uuid.New(), uuid.New(), uuid.New()
		exec(t, pool, `INSERT INTO events (id, name, location, owner_team, end_date) VALUES ($1, 'Datathon', 'YTÜ', 'AILAB', $2)`, event, end)
		exec(t, pool, `INSERT INTO competitions (id, event_id, name) VALUES ($1, $2, 'Datathon')`, competition, event)
		exec(t, pool, `INSERT INTO competition_stages (id, competition_id, position, strategy, config) VALUES ($1, $2, 1, 'metric', '{"metric": "rmse"}')`, stage, competition)
		exec(t, pool, `INSERT INTO competition_entrants (id, competition_id) VALUES ($1, $2)`, entrant, competition)
		exec(t, pool, `INSERT INTO competition_metric_keys (stage_id, competition_id, media_id, split_seed, metric, id_column, value_column, row_count)
			VALUES ($1, $2, $3, decode(repeat('ab', 32), 'hex'), 'rmse', 'id', 'label', 10)`, stage, competition, file("competition_answer_key"))
		for i, set := range []string{
			`state = 'scored', public_score = 1000, private_score = 2000`, `state = 'queued', claimed_until = now()`, `state = 'failed', failure = 'columns', failure_line = 1, final_at = NULL`,
		} {
			out[i] = uuid.New()
			exec(t, pool, `INSERT INTO competition_predictions (id, competition_id, stage_id, entrant_id, media_id, submitted_by, submitted_at, final_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $7)`, out[i], competition, stage, entrant, file("competition_prediction"), person, testNow)
			exec(t, pool, `UPDATE competition_predictions SET `+set+` WHERE id = $1`, out[i])
		}
		return out
	}
	at := func(ago time.Duration) *time.Time { v := testNow.Add(-ago); return &v }
	old, young, undated := predicted(at(91*day)), predicted(at(89*day)), predicted(nil)

	now := testNow
	s := sweeper(pool, dryRunConfig(), &now, nil)
	for i, want := range []struct {
		mode             retention.Mode
		matched, changed int64
	}{{retention.ModeDryRun, 3, 0}, {retention.ModeApply, 3, 3}, {retention.ModeApply, 0, 0}} {
		report, err := s.Run(t.Context(), retention.RunOptions{Mode: want.mode, Trigger: retention.TriggerCLI, Rule: "competition_prediction_files"})
		if err != nil || report.Status != retention.RunOK {
			t.Fatalf("%s: %v %+v", want.mode, err, report)
		}
		if r := results(report)["competition_prediction_files"]; r.Matched != want.matched || r.Changed != want.changed || r.Anchorless != 3 {
			t.Fatalf("run %d: %+v", i+1, r)
		}
	}
	for _, kept := range [][3]uuid.UUID{young, undated} {
		if got := scalar[int](t, pool, `SELECT count(*) FROM competition_predictions WHERE id = ANY($1) AND media_id IS NOT NULL AND submitted_by = $2`, kept[:], person); got != 3 {
			t.Errorf("%d files kept, want 3", got)
		}
	}
	got := scalar[string](t, pool, `SELECT string_agg(concat_ws(' ', state, failure, failure_line, public_score, private_score, final_at IS NOT NULL,
			num_nonnulls(media_id, submitted_by, claimed_until)), ', ' ORDER BY array_position($1::uuid[], id))
		FROM competition_predictions WHERE id = ANY($1)`, old[:])
	if want := "scored 1000 2000 t 0, failed removed f 0, failed columns 1 f 0"; got != want {
		t.Errorf("after: %s, want %s", got, want)
	}
	if got := scalar[string](t, pool, `SELECT string_agg(purpose || ' ' || status, ', ' ORDER BY purpose, status) FROM (
		SELECT DISTINCT m.purpose, m.status FROM media m WHERE m.id IN (SELECT media_id FROM competition_metric_keys) OR m.status = 'detached') f`); got != "competition_answer_key attached, competition_prediction detached" {
		t.Errorf("files: %s", got)
	}
}
