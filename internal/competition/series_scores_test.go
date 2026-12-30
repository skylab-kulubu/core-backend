package competition_test

import (
	"encoding/json"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ownerteam"
)

// inSeries is a Competition, a Series of its team, and judging on.
type inSeries struct {
	fixture
	sr, id, stage uuid.UUID
}

func newInSeries(t *testing.T, f fixture) inSeries {
	t.Helper()
	f.svc = competition.NewService(f.store, f.events, authz.NewAuthorizer(authz.DefaultPolicy()),
		competition.WithOwnerTeams(ownerteam.New(agcTree{}, authz.DefaultPolicy())), competition.WithJudging(left{}))
	c := f.create(t)
	return inSeries{fixture: f, sr: f.series(t).ID, id: c.ID, stage: c.Stages[0].ID}
}

func (s inSeries) judged(t *testing.T, stage uuid.UUID, normalization string) error {
	t.Helper()
	_, err := s.svc.UpdateStage(t.Context(), agcLeader, s.id, stage, competition.StageInput{Strategy: new("rubric"),
		Config: json.RawMessage(`{"preset":"weighted","normalization":"` + normalization + `"}`), Reason: "Jüri"})
	return err
}

func (s inSeries) attach(t *testing.T) error {
	t.Helper()
	_, err := s.svc.SetSeries(t.Context(), agcLeader, s.id, &s.sr)
	return err
}

func (s inSeries) detach(t *testing.T) {
	t.Helper()
	if _, err := s.svc.SetSeries(t.Context(), agcLeader, s.id, nil); err != nil {
		t.Fatal(err)
	}
}

func (s inSeries) adds(t *testing.T, aggregation string) error {
	t.Helper()
	_, err := s.svc.UpdateSeries(t.Context(), agcLeader, s.sr, competition.SeriesInput{Aggregation: &aggregation, BestN: new(2), RankPoints: &[]scoring.Points{pts(3), pts(1)}})
	return err
}

func (s inSeries) composite(t *testing.T, c competition.Composite, weights ...float64) error {
	t.Helper()
	in := competition.CompositeInput{Composite: c}
	for i, w := range weights {
		in.Weights = append(in.Weights, competition.StageWeight{StageID: s.get(t, s.id).Stages[i].ID, Weight: pts(w)})
	}
	_, err := s.svc.SetComposite(t.Context(), agcLeader, s.id, in)
	return err
}

func TestServiceSeriesTakesNoZScores(t *testing.T) {
	t.Parallel()
	runSeriesTakesNoZScores(t, newFixture(t, memoryStore))
}

func TestPostgresSeriesTakesNoZScores(t *testing.T) {
	f, _ := postgresFixture(t)
	runSeriesTakesNoZScores(t, f)
}

// By z-scores half of who took part is below 0, and who stayed away has 0: a
// Series that adds scores up takes no such Competition, whichever of the two is
// written last. The one that counts places or awards does, and so does every one
// a result that is never below 0.
func runSeriesTakesNoZScores(t *testing.T, f fixture) {
	t.Helper()
	s := newInSeries(t, f)
	ok := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	refused := func(what string, err error) {
		t.Helper()
		wantErr(t, what, err, competition.ErrSeriesAddsScores)
	}

	for _, sum := range []string{competition.AggregateSum, competition.AggregateBestN} {
		ok(sum, s.adds(t, sum))
		ok("z-scores outside a Series", s.judged(t, s.stage, "zscore"))
		refused("z-scores into "+sum, s.attach(t))
		if got := s.get(t, s.id).SeriesID; got != nil {
			t.Fatalf("%s: in the series %s", sum, got)
		}
		for _, how := range []string{"none", "minmax"} {
			ok(how, s.judged(t, s.stage, how))
			ok(how+" into "+sum, s.attach(t))
			refused("from "+how+" to z-scores in "+sum, s.judged(t, s.stage, "zscore"))
			s.detach(t)
		}
	}
	for _, other := range []string{competition.AggregateRankPoints, competition.AggregateCountAwards} {
		ok(other, s.adds(t, other))
		ok(other+" takes it", s.attach(t))
		ok("z-scores in "+other, s.judged(t, s.stage, "zscore"))
		refused(other+" to sum", s.adds(t, competition.AggregateSum))
		refused(other+" to best_n", s.adds(t, competition.AggregateBestN))
	}

	// With several Stages it is the result's scores that count.
	second := func(name, config string) (uuid.UUID, error) {
		c, err := s.svc.AddStage(t.Context(), agcLeader, s.id, competition.AddStageInput{Name: name, Strategy: "rubric", Config: []byte(config)})
		if err != nil {
			return uuid.Nil, err
		}
		return c.Stages[len(c.Stages)-1].ID, nil
	}
	final, err := second("Final", `{"preset":"weighted"}`)
	ok("a final", err)
	ok("sum while the last Stage decides", s.adds(t, competition.AggregateSum))
	refused("the final by z-scores", s.judged(t, final, "zscore"))
	_, err = second("Son", `{"preset":"weighted","normalization":"zscore"}`)
	refused("one more by z-scores", err)
	_, err = s.svc.ArchiveStage(t.Context(), agcLeader, s.id, final, "Tek aşama kalsın")
	refused("without the final", err)
	ok("by the places", s.composite(t, places(3, 1)))
	ok("the final by z-scores, by the places", s.judged(t, final, "zscore"))
	refused("the last Stage alone", s.composite(t, competition.Composite{Kind: scoring.LastStage}))
	ok("by min and max", s.composite(t, weighted(scoring.NormalizeMinMax), 50, 50))
	refused("places to the last Stage", s.composite(t, competition.Composite{Kind: scoring.LastStage}))

	// What an organizer types in may be below 0, as before.
	s.detach(t)
	c := s.create(t)
	if _, err := s.svc.SetSeries(t.Context(), agcLeader, c.ID, &s.sr); err != nil {
		t.Errorf("typed in scores: %v", err)
	}
}

// Predictions scored by an error have 0 at best and count below it: a Series
// that adds scores up takes no such Competition, and one scored by a share it does.
func TestSeriesTakesNoErrors(t *testing.T) {
	t.Parallel()
	s := newInSeries(t, newFixture(t, memoryStore))
	s.svc = competition.NewService(s.store, s.events, authz.NewAuthorizer(authz.DefaultPolicy()),
		competition.WithOwnerTeams(ownerteam.New(agcTree{}, authz.DefaultPolicy())), competition.WithPredictions())
	scored := func(metric string) error {
		_, err := s.svc.UpdateStage(t.Context(), agcLeader, s.id, s.stage, competition.StageInput{Strategy: new("metric"),
			Config: json.RawMessage(`{"metric":"` + metric + `"}`), Reason: "Ölçü"})
		return err
	}
	for _, sum := range []string{competition.AggregateSum, competition.AggregateBestN} {
		for _, metric := range []string{"rmse", "mae"} {
			for what, err := range map[string]error{sum: s.adds(t, sum), metric + " outside a Series": scored(metric)} {
				if err != nil {
					t.Fatalf("%s: %v", what, err)
				}
			}
			wantErr(t, metric+" into "+sum, s.attach(t), competition.ErrSeriesAddsScores)
			if err := scored("accuracy"); err != nil {
				t.Fatalf("accuracy: %v", err)
			}
			if err := s.attach(t); err != nil {
				t.Fatalf("accuracy into %s: %v", sum, err)
			}
			wantErr(t, "from accuracy to "+metric+" in "+sum, scored(metric), competition.ErrSeriesAddsScores)
			s.detach(t)
		}
	}
}

// An archived Competition can come back, so it counts when the rule is chosen.
func TestSeriesRuleReadsArchivedCompetitions(t *testing.T) {
	t.Parallel()
	s := newInSeries(t, newFixture(t, memoryStore))
	for what, err := range map[string]error{"places": s.adds(t, competition.AggregateRankPoints), "z-scores": s.judged(t, s.stage, "zscore"),
		"attach": s.attach(t), "archive": s.svc.Archive(t.Context(), agcLeader, s.id)} {
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	wantErr(t, "sum", s.adds(t, competition.AggregateSum), competition.ErrSeriesAddsScores)
}

// One cancelled on its own never comes back, and can neither be scored otherwise
// nor taken out: the Series is free of it.
func runSeriesRulePastCancelled(t *testing.T, f fixture) inSeries {
	t.Helper()
	s := newInSeries(t, f)
	for _, step := range []struct {
		what string
		do   func() error
	}{
		{"places", func() error { return s.adds(t, competition.AggregateRankPoints) }},
		{"z-scores", func() error { return s.judged(t, s.stage, "zscore") }},
		{"attach", func() error { return s.attach(t) }},
		{"cancel", func() error {
			_, err := s.svc.Cancel(t.Context(), agcLeader, s.id, "Salon yok")
			return err
		}},
		{"sum", func() error { return s.adds(t, competition.AggregateSum) }},
	} {
		if err := step.do(); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
	}
	return s
}

func TestServiceSeriesRulePastCancelled(t *testing.T) {
	t.Parallel()
	runSeriesRulePastCancelled(t, newFixture(t, memoryStore))
}

func TestPostgresSeriesRulePastCancelled(t *testing.T) {
	f, pool := postgresFixture(t)
	s := runSeriesRulePastCancelled(t, f)

	// Cancelled with its Event it may come back.
	if err := s.adds(t, competition.AggregateRankPoints); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE competitions SET cancelled_with_event_at = now(), status_before_event_cancel = 'draft' WHERE id = $1`, s.id); err != nil {
		t.Fatal(err)
	}
	wantErr(t, "sum", s.adds(t, competition.AggregateSum), competition.ErrSeriesAddsScores)
}

// A Series that already adds z-scores up is read and edited as before; only
// choosing such a rule again is refused.
func TestPostgresAnOldSeriesOfZScoresIsRead(t *testing.T) {
	f, pool := postgresFixture(t)
	s := newInSeries(t, f)
	ctx := t.Context()
	ada := s.person(t, "Ada", "Lovelace")
	c, _ := s.week(t, s.sr, event.Event{StartDate: istanbulTime(t, "2026-10-01T18:00:00")}, weekScore{ada, -1})
	s.id, s.stage = c.ID, c.Stages[0].ID
	if _, err := pool.Exec(ctx, `UPDATE competition_stages SET strategy = 'rubric', config = '{"preset":"weighted","normalization":"zscore"}' WHERE id = $1`, s.stage); err != nil {
		t.Fatal(err)
	}

	_, got := s.board(t, s.sr, competition.LeaderboardFilter{})
	wantBoard(t, "the old table", got, "1 Ada Lovelace -1 1")
	if _, err := s.svc.UpdateSeries(ctx, agcLeader, s.sr, competition.SeriesInput{Name: new("AGC haftaları"), Aggregation: new(competition.AggregateSum)}); err != nil {
		t.Errorf("another name: %v", err)
	}
	if _, err := s.svc.UpdateStage(ctx, agcLeader, s.id, s.stage, competition.StageInput{
		Config: json.RawMessage(`{"preset":"weighted","normalization":"zscore","minJudges":2}`), Reason: "İki jüri"}); err != nil {
		t.Errorf("another setting of the Stage: %v", err)
	}
	wantErr(t, "best_n", s.adds(t, competition.AggregateBestN), competition.ErrSeriesAddsScores)
	if err := s.adds(t, competition.AggregateRankPoints); err != nil {
		t.Errorf("rank_points: %v", err)
	}
	wantErr(t, "sum again", s.adds(t, competition.AggregateSum), competition.ErrSeriesAddsScores)
}

// Of the Series' rule and the Stage's scoring changed at once, one is refused.
func TestPostgresSeriesRuleAndScoringAtOnce(t *testing.T) {
	f, _ := postgresFixture(t)
	s := newInSeries(t, f)
	for range 10 {
		for what, err := range map[string]error{"places": s.adds(t, competition.AggregateRankPoints), "points": s.judged(t, s.stage, "none"), "attach": s.attach(t)} {
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
		}
		var sum, zscore error
		var both sync.WaitGroup
		both.Go(func() { sum = s.adds(t, competition.AggregateSum) })
		both.Go(func() { zscore = s.judged(t, s.stage, "zscore") })
		both.Wait()
		switch {
		case sum == nil && zscore == nil:
			t.Fatal("both were written")
		case sum != nil:
			wantErr(t, "the rule", sum, competition.ErrSeriesAddsScores)
		default:
			wantErr(t, "the scoring", zscore, competition.ErrSeriesAddsScores)
		}
	}
}
