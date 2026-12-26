package retention_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/retention"
)

// What Entrants handed in goes a year after the Event: files, links, reasons
// and who; the versions stay as counts. The last version of who has an award
// in the last published result is the Club archive's and stays. An Event with
// no date is counted (anchorless) and left. A second apply finds nothing.
func TestCompetitionSubmissionRules(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	person := uuid.New()
	exec(t, pool, `INSERT INTO users (id, email) VALUES ($1, 'yarismaci@example.com')`, person)
	type stage struct{ competition, id uuid.UUID }
	newStage := func(end *time.Time) stage {
		event, s := uuid.New(), stage{uuid.New(), uuid.New()}
		exec(t, pool, `INSERT INTO events (id, name, location, owner_team, end_date) VALUES ($1, 'Jam', 'YTÜ', 'AGC', $2)`, event, end)
		exec(t, pool, `INSERT INTO competitions (id, event_id, name) VALUES ($1, $2, 'Jam')`, s.competition, event)
		exec(t, pool, `INSERT INTO competition_stages (id, competition_id, position, strategy) VALUES ($1, $2, 1, 'manual')`, s.id, s.competition)
		return s
	}
	entrant := func(s stage) uuid.UUID {
		id := uuid.New()
		exec(t, pool, `INSERT INTO competition_entrants (id, competition_id) VALUES ($1, $2)`, id, s.competition)
		return id
	}
	version := func(s stage, entrant uuid.UUID, n int) uuid.UUID {
		id, media := uuid.New(), uuid.New()
		exec(t, pool, `INSERT INTO competition_submission_versions (id, competition_id, stage_id, entrant_id, version, links, submitted_by, submitted_as, submitted_at, status, status_reason, status_by)
			VALUES ($1, $2, $3, $4, $5, '{https://github.com/x/y}', $6, 'entrant', $7, 'rejected', 'Eksik', $6)`, id, s.competition, s.id, entrant, n, person, testNow)
		exec(t, pool, `INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status)
			VALUES ($1, 'oyun.zip', 'application/zip', $2, 8, 'FILE', 'competition_submission', 'pending')`, media, "files/"+media.String())
		exec(t, pool, `INSERT INTO competition_submission_files (version_id, media_id, position) VALUES ($1, $2, 0)`, id, media)
		return id
	}
	publish := func(s stage, n int, awards map[uuid.UUID]string) {
		id := uuid.New()
		exec(t, pool, `INSERT INTO competition_results (id, competition_id, version, stage_id, strategy, published_at, actor_basis, reason, standings_hash)
			VALUES ($1, $2, $3, $4, 'manual', $5, 'leader', 'Neden', repeat('a', 64))`, id, s.competition, n, s.id, testNow)
		position := 0
		for entrant, awards := range awards {
			position++
			exec(t, pool, `INSERT INTO competition_result_rows (result_id, position, rank, entrant_id, display_name, name_state, score, awards)
				VALUES ($1, $2, $2, $3, 'Ad', 'shown', 1000, $4::jsonb)`, id, position, entrant, awards)
		}
	}
	at := func(ago time.Duration) *time.Time { v := testNow.Add(-ago); return &v }
	old, young, undated := newStage(at(366*day)), newStage(at(364*day)), newStage(nil)
	const award = `[{"id": "8a4f4f0e-6f0a-4d43-9a51-2c8c0f6f2d11", "title": "Birincilik"}]`
	winner, former, loser := entrant(old), entrant(old), entrant(old)
	kept := map[uuid.UUID]bool{
		version(old, winner, 1): false, version(old, winner, 2): true,
		version(old, former, 1): false, version(old, loser, 1): false,
		version(young, entrant(young), 1): true, version(undated, entrant(undated), 1): true,
	}
	publish(old, 1, map[uuid.UUID]string{winner: `[]`, former: award})
	publish(old, 2, map[uuid.UUID]string{winner: award, former: `[]`, loser: `[]`})

	now := testNow
	s := sweeper(pool, dryRunConfig(), &now, nil)
	for _, rule := range []string{"competition_submission_files", "competition_submission_content"} {
		for i, want := range []struct {
			mode             retention.Mode
			matched, changed int64
		}{{retention.ModeDryRun, 3, 0}, {retention.ModeApply, 3, 3}, {retention.ModeApply, 0, 0}} {
			report, err := s.Run(ctx, retention.RunOptions{Mode: want.mode, Trigger: retention.TriggerCLI, Rule: rule})
			if err != nil || report.Status != retention.RunOK {
				t.Fatalf("%s %s: %v %+v", rule, want.mode, err, report)
			}
			if r := results(report)[rule]; r.Matched != want.matched || r.Changed != want.changed || r.Anchorless != 1 {
				t.Fatalf("%s run %d: %+v", rule, i+1, r)
			}
		}
	}
	for id, kept := range kept {
		if got := scalar[int](t, pool, `SELECT count(*) FROM competition_submission_files WHERE version_id = $1`, id) == 1; got != kept {
			t.Errorf("version %s: file kept %v, want %v", id, got, kept)
		}
		if got := scalar[bool](t, pool, `SELECT links <> '{}' AND status_reason <> '' AND submitted_by IS NOT NULL AND status_by IS NOT NULL AND content_removed_at IS NULL
			FROM competition_submission_versions WHERE id = $1 AND status = 'rejected' AND (content_removed_at IS NULL) = (submitted_by IS NOT NULL)`, id); got != kept {
			t.Errorf("version %s: content kept %v, want %v", id, got, kept)
		}
	}
	if got := scalar[int](t, pool, `SELECT count(*) FROM media WHERE purpose = 'competition_submission' AND status = 'detached'`); got != 3 {
		t.Errorf("%d Media detached, want 3", got)
	}
}
