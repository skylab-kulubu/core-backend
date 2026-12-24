package competition_test

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// Of many advancements from a Stage at once one is written; the others learn
// that there is one.
func TestPostgresConcurrentAdvances(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	s := f.several(t, "Ada", "Bora", "Can")
	s.score(t, s.first, "Ada 3, Bora 2, Can 1")
	var wg sync.WaitGroup
	errs := make([]error, 12)
	for i := range errs {
		wg.Go(func() {
			in := top(1 + i%3)
			in.Reason = "Finale kalanlar"
			_, errs[i] = f.svc.Advance(ctx, agcLeader, s.id, s.first, in)
		})
	}
	wg.Wait()
	made := 0
	for _, err := range errs {
		switch {
		case err == nil:
			made++
		case !errors.Is(err, competition.ErrAdvanced):
			t.Error(err)
		}
	}
	var live, entrants int
	if err := pool.QueryRow(ctx, `SELECT count(DISTINCT a.id), count(*) FROM competition_advancements a
		JOIN competition_advancement_entrants e ON e.advancement_id = a.id WHERE a.competition_id = $1`, s.id).Scan(&live, &entrants); err != nil {
		t.Fatal(err)
	}
	if list, err := f.svc.Advancements(ctx, agcLeader, s.id); err != nil || made != 1 || live != 1 || len(list) != 1 || len(list[0].EntrantIDs) != entrants {
		t.Errorf("%d written, %d rows with %d Entrants, %+v, %v", made, live, entrants, list, err)
	}
}

// Scores written while somebody advances are before the advancement or after
// it, never in between: whoever went are the ones the table had at that moment.
// A score of the next Stage is only of who is in it, and never later than the
// advancement was taken back.
func TestPostgresAdvanceWhileScoring(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	s := f.several(t, "Ada", "Bora", "Can", "Derya")
	s.score(t, s.first, "Ada 40, Bora 30, Can 20, Derya 10")
	stop, done := make(chan struct{}), make(chan error, 2)
	keep := func(write func(i int) error) {
		for i := 0; ; i++ {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			if err := write(i); err != nil {
				done <- err
				return
			}
		}
	}
	last := latest(t, f, s.id, s.entrants["Derya"])
	go keep(func(i int) error {
		row, err := f.svc.SetScore(ctx, agcLeader, s.id, competition.ScoreInput{EntrantID: last.EntrantID, StageID: &s.first, ReplacesID: &last.ID, Points: pts(float64(10 + 25*(i%2))), Reason: "Düzeltme"})
		last = row
		return err
	})
	var written *uuid.UUID
	go keep(func(i int) error {
		row, err := f.svc.SetScore(ctx, agcLeader, s.id, competition.ScoreInput{EntrantID: s.entrants["Ada"], StageID: &s.final, ReplacesID: written, Points: pts(float64(i)), Reason: "Düzeltme"})
		if errors.Is(err, competition.ErrNotInStage) {
			return nil
		}
		if err == nil {
			written = &row.ID
		}
		return err
	})
	for range 12 {
		s.undo(t, s.advance(t, s.first, top(2)).ID)
	}
	close(stop)
	if err := errors.Join(<-done, <-done); err != nil {
		t.Fatal(err)
	}
	list, err := f.svc.Advancements(ctx, agcLeader, s.id)
	if err != nil || len(list) != 12 {
		t.Fatalf("%d, %v", len(list), err)
	}
	for _, a := range list {
		board, err := f.svc.LeaderboardAt(ctx, agcLeader, s.id, &s.first, &a.RecordedAt)
		if err != nil {
			t.Fatal(err)
		}
		if went := []uuid.UUID{board.Rows[0].EntrantID, board.Rows[1].EntrantID}; !slices.Equal(went, a.EntrantIDs) {
			t.Errorf("at %s the first two were %s, %s advanced", a.RecordedAt, s.named(went), s.named(a.EntrantIDs))
		}
	}
	var outside int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM competition_submissions s WHERE s.stage_id = $1 AND NOT EXISTS (
		SELECT 1 FROM competition_advancements a JOIN competition_advancement_entrants e ON e.advancement_id = a.id
		WHERE a.to_stage_id = s.stage_id AND e.entrant_id = s.entrant_id AND s.recorded_at BETWEEN a.recorded_at AND a.revoked_at)`, s.final).Scan(&outside); err != nil || outside != 0 {
		t.Errorf("%d scores of the final by who was not in it, %v", outside, err)
	}
}

// A publication and a change of the Stages take turns: what is published is
// what its preview showed, or nothing.
func TestPostgresPublishWhileStagesChange(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	s := f.several(t, "Ada", "Bora")
	s.score(t, s.first, "Ada 2, Bora 1")
	s.advance(t, s.first, top(2))
	s.score(t, s.final, "Ada 1, Bora 2")
	seen := s.preview(t, s.id).BasedOn
	var published error
	waited(t, pool, s.id, holdCompetition, `UPDATE competitions SET composite = '{"kind":"rank_points","rankPoints":[3,1]}' WHERE id = $1`, func() error {
		_, published = f.svc.PublishResult(ctx, agcLeader, s.id, competition.PublishInput{BasedOn: seen})
		return nil
	})
	wantErr(t, "a publication of the rule before", published, competition.ErrResultChanged)
	if got := s.publish(t, s.id, ""); got.Composite == nil || got.Composite.Kind != scoring.RankPoints {
		t.Errorf("published %+v", got)
	}
}

// Rows of the ledger stay as they are: not edited, not deleted, and only their
// actors can go.
func TestPostgresAdvancementsAreAppendOnly(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	s := f.several(t, "Ada", "Bora")
	s.score(t, s.first, "Ada 2, Bora 1")
	made := s.advance(t, s.first, top(1))
	for _, change := range []string{
		`UPDATE competition_advancements SET reason = 'Başka' WHERE id = $1`,
		`UPDATE competition_advancements SET top_n = 2 WHERE id = $1`,
		`DELETE FROM competition_advancements WHERE id = $1`,
		`DELETE FROM competition_advancement_entrants WHERE advancement_id = $1`,
		`UPDATE competition_advancement_entrants SET position = 2 WHERE advancement_id = $1`,
	} {
		if _, err := pool.Exec(ctx, change, made.ID); err == nil {
			t.Errorf("%s was written", change)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE competition_advancements SET recorded_by = NULL WHERE id = $1`, made.ID); err != nil {
		t.Error(err)
	}
	if list, err := f.svc.Advancements(ctx, agcLeader, s.id); err != nil || list[0].RecordedBy != nil || list[0].RecordedAt.After(time.Now().Add(time.Minute)) {
		t.Errorf("%+v, %v", list, err)
	}
}
