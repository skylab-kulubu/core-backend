package competition_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/event"
)

// rule sets the Composite; weights are the Stages', in their order.
func (s several) rule(t *testing.T, c competition.Composite, weights ...float64) (competition.Competition, error) {
	t.Helper()
	in := competition.CompositeInput{Composite: c, Reason: "Duyurudaki oranlar"}
	for i, w := range weights {
		in.Weights = append(in.Weights, competition.StageWeight{StageID: s.get(t, s.id).Stages[i].ID, Weight: pts(w)})
	}
	return s.svc.SetComposite(t.Context(), agcLeader, s.id, in)
}

func weighted(normalization string) competition.Composite {
	return competition.Composite{Kind: scoring.WeightedSum, Normalization: normalization}
}

func places(points ...float64) competition.Composite {
	c := competition.Composite{Kind: scoring.RankPoints}
	for _, p := range points {
		c.RankPoints = append(c.RankPoints, pts(p))
	}
	return c
}

// resultRows are "1 Ada 70 (40+30)", what each Stage gave in parentheses.
func resultRows(rows []competition.ResultRow) string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		name, _, _ := strings.Cut(r.DisplayName, " ")
		var given []string
		for _, part := range r.Stages {
			given = append(given, part.Points.String())
		}
		row := fmt.Sprintf("%d %s %s", r.Rank, name, r.Score)
		if given != nil {
			row += " (" + strings.Join(given, "+") + ")"
		}
		out = append(out, row)
	}
	return inTies(out)
}

func TestServiceComposite(t *testing.T) {
	t.Parallel()
	runComposite(t, newFixture(t, memoryStore))
}

func TestPostgresComposite(t *testing.T) {
	f, _ := postgresFixture(t)
	runComposite(t, f)
}

// What every rule makes of the same two Stages, by hand: 200, 150, 100 and 50
// points in the qualifier, whose first three go on to 10, 8 and 5 in the final.
func runComposite(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	s := f.several(t, "Ada", "Bora", "Can", "Derya", "Ece")
	s.score(t, s.first, "Ada 200, Bora 150, Can 100, Derya 50")
	s.advance(t, s.first, top(3))
	s.score(t, s.final, "Bora 10, Can 8, Ada 5")
	if c := s.get(t, s.id); c.Composite == nil || c.Composite.Kind != scoring.LastStage || c.Stages[0].Weight != nil {
		t.Errorf("the last Stage decides without a choice: %+v", c)
	}
	for _, c := range []struct {
		name    string
		rule    competition.Composite
		weights []float64
		want    string
	}{
		{"the last Stage", competition.Composite{Kind: scoring.LastStage}, nil, "1 Bora 10, 2 Can 8, 3 Ada 5"},
		{"points as they are", weighted(scoring.NormalizeNone), []float64{50, 50}, "1 Ada 102.5 (100+2.5), 2 Bora 80 (75+5), 3 Can 54 (50+4)"},
		{"by the highest", weighted(scoring.NormalizeMax), []float64{40, 60}, "1 Bora 90 (30+60), 2 Ada 70 (40+30), 3 Can 68 (20+48)"},
		// The lowest of the qualifier is Derya's, who did not go on.
		{"between the lowest and the highest", weighted(scoring.NormalizeMinMax), []float64{40, 60}, "1 Bora 86.667 (26.667+60), 2 Can 49.333 (13.333+36), 3 Ada 40 (40+0)"},
		{"all of it on one Stage", weighted(scoring.NormalizeMax), []float64{100, 0}, "1 Ada 100 (100+0), 2 Bora 75 (75+0), 3 Can 50 (50+0)"},
		{"points for places", places(10, 6, 3), nil, "1 Bora 16 (6+10), 2 Ada 13 (10+3), 3 Can 9 (3+6)"},
		{"nothing past the table", places(10, 6), nil, "1 Bora 16 (6+10), 2 Ada 10 (10+0), 3 Can 6 (0+6)"},
		{"equals by the final", places(1), nil, "1 Bora 1 (0+1), 2 Ada 1 (1+0), 3 Can 0 (0+0)"},
	} {
		got, err := s.rule(t, c.rule, c.weights...)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		preview := s.preview(t, s.id)
		wantSeen(t, c.name, resultRows(preview.Rows), c.want)
		if (preview.Composite == nil) != (c.rule.Kind == scoring.LastStage) || got.Composite == nil || got.Composite.Kind != c.rule.Kind {
			t.Errorf("%s: %+v, of %+v", c.name, preview.Composite, got.Composite)
		}
		// The Stages' own tables are what they were.
		wantSeen(t, c.name+", the qualifier", s.table(t, s.first), "1 Ada 200, 2 Bora 150, 3 Can 100, 4 Derya 50, - Ece")
		wantSeen(t, c.name+", the final", s.table(t, s.final), "1 Bora 10, 2 Can 8, 3 Ada 5")
	}

	for what, c := range map[string]struct {
		rule    competition.Composite
		weights []float64
		want    error
	}{
		"an unknown kind":          {competition.Composite{Kind: "best"}, nil, competition.ErrCompositeKind},
		"no normalization":         {weighted(""), []float64{50, 50}, competition.ErrNormalization},
		"places normalized":        {competition.Composite{Kind: scoring.RankPoints, Normalization: scoring.NormalizeMax, RankPoints: []scoring.Points{pts(1)}}, nil, competition.ErrNormalization},
		"weights of 90":            {weighted(scoring.NormalizeMax), []float64{40, 50}, competition.ErrStageWeights},
		"weights below zero":       {weighted(scoring.NormalizeMax), []float64{110, -10}, competition.ErrStageWeights},
		"a Stage without one":      {weighted(scoring.NormalizeMax), []float64{100}, competition.ErrStageWeights},
		"weights of the places":    {places(1), []float64{50, 50}, competition.ErrStageWeights},
		"no table":                 {places(), nil, competition.ErrRankPoints},
		"places below zero":        {places(1, -1), nil, competition.ErrRankPoints},
		"a table of a sum":         {competition.Composite{Kind: scoring.WeightedSum, Normalization: scoring.NormalizeMax, RankPoints: []scoring.Points{pts(1)}}, []float64{50, 50}, competition.ErrRankPoints},
		"a table that is too long": {places(make([]float64, competition.MaxRankPoints+1)...), nil, competition.ErrRankPoints},
	} {
		_, err := s.rule(t, c.rule, c.weights...)
		wantErr(t, what, err, c.want)
	}
	_, err := s.svc.SetComposite(ctx, agcLeader, s.id, competition.CompositeInput{Composite: places(3, 1)})
	wantErr(t, "without a reason", err, competition.ErrReasonRequired)
	_, err = s.svc.SetComposite(ctx, agcLeader, s.id, competition.CompositeInput{Composite: weighted(scoring.NormalizeMax), Reason: "Neden", Weights: []competition.StageWeight{
		{StageID: uuid.New(), Weight: pts(100)},
	}})
	wantErr(t, "a weight of no Stage", err, competition.ErrUnknownStage)
	_, err = s.svc.SetComposite(ctx, agcMember, s.id, competition.CompositeInput{Composite: places(3, 1), Reason: "Neden"})
	wantErr(t, "a member", err, competition.ErrForbidden)

	// Points as they are add up only where the Stages score the same way: not
	// with another strategy chosen before, nor after.
	questions := competition.StageInput{Strategy: new("problems"), Config: json.RawMessage(`{"preset":"fixed"}`), Reason: "Sorularla"}
	if _, err := s.rule(t, weighted(scoring.NormalizeNone), 50, 50); err != nil {
		t.Fatal(err)
	}
	_, err = s.svc.UpdateStage(ctx, agcLeader, s.id, s.final, questions)
	wantErr(t, "another strategy under a plain sum", err, competition.ErrNormalizationRequired)
	if _, err := s.rule(t, weighted(scoring.NormalizeMax), 50, 50); err != nil {
		t.Fatal(err)
	}
	if _, err := s.svc.UpdateStage(ctx, agcLeader, s.id, s.final, questions); err != nil {
		t.Fatal(err)
	}
	_, err = s.rule(t, weighted(scoring.NormalizeNone), 50, 50)
	wantErr(t, "a plain sum of two strategies", err, competition.ErrNormalizationRequired)
	wantSeen(t, "a final nobody has a score in", resultRows(s.preview(t, s.id).Rows), "1 Ada 50 (50+0), 2 Bora 37.5 (37.5+0), 3 Can 25 (25+0)")
	if got := warned(s.preview(t, s.id), competition.WarningMissingStageScores); len(got) != 3 {
		t.Errorf("warned about %s", s.named(got))
	}

	// Nor of two presets of one strategy: an icpc score counts questions.
	if _, err := s.svc.UpdateStage(ctx, agcLeader, s.id, s.first, questions); err != nil {
		t.Fatal(err)
	}
	if _, err := s.rule(t, weighted(scoring.NormalizeNone), 50, 50); err != nil {
		t.Fatalf("a plain sum of one preset: %v", err)
	}
	counted := competition.StageInput{Config: json.RawMessage(`{"preset":"icpc"}`), StartsAt: sent(&stageStart), Reason: "ICPC"}
	_, err = s.svc.UpdateStage(ctx, agcLeader, s.id, s.final, counted)
	wantErr(t, "another preset under a plain sum", err, competition.ErrNormalizationRequired)
	if _, err := s.rule(t, weighted(scoring.NormalizeMax), 50, 50); err != nil {
		t.Fatal(err)
	}
	if _, err := s.svc.UpdateStage(ctx, agcLeader, s.id, s.final, counted); err != nil {
		t.Fatal(err)
	}
	_, err = s.rule(t, weighted(scoring.NormalizeNone), 50, 50)
	wantErr(t, "a plain sum of two presets", err, competition.ErrNormalizationRequired)
}

// A Stage scored by errors, 0 at best, goes into a sum by the least and the
// highest alone: any other way the 0 of who sent nothing is worth as much as the
// best, or more (TestNobodyGainsBySendingNothing).
func TestErrorsAreSummedByMinAndMax(t *testing.T) {
	t.Parallel()
	f := newFixture(t, memoryStore)
	f.svc = competition.NewService(f.store, f.events, authz.NewAuthorizer(authz.DefaultPolicy()), competition.WithPredictions())
	s := f.several(t, "Ada")
	scored := func(stage uuid.UUID, metric string) error {
		t.Helper()
		_, err := s.svc.UpdateStage(t.Context(), agcLeader, s.id, stage, competition.StageInput{Strategy: new("metric"), Config: json.RawMessage(`{"metric":"` + metric + `"}`), Reason: "Ölçü"})
		return err
	}
	for _, stage := range []uuid.UUID{s.first, s.final} {
		if err := scored(stage, "accuracy"); err != nil {
			t.Fatal(err)
		}
	}
	for _, how := range []string{scoring.NormalizeNone, scoring.NormalizeMax} {
		if _, err := s.rule(t, weighted(how), 50, 50); err != nil {
			t.Fatalf("%s of two shares: %v", how, err)
		}
	}
	wantErr(t, "an error under the highest", scored(s.first, "rmse"), competition.ErrErrorsNeedMinMax)
	if _, err := s.rule(t, weighted(scoring.NormalizeMinMax), 50, 50); err != nil {
		t.Fatal(err)
	}
	for stage, metric := range map[uuid.UUID]string{s.first: "mae", s.final: "mae"} {
		if err := scored(stage, metric); err != nil {
			t.Fatal(err)
		}
	}
	for _, how := range []string{scoring.NormalizeNone, scoring.NormalizeMax} {
		_, err := s.rule(t, weighted(how), 50, 50)
		wantErr(t, how+" of two errors", err, competition.ErrErrorsNeedMinMax)
		wantErr(t, how+" of two errors, as the code", err, competition.ErrNormalizationRequired)
	}
	if _, err := s.rule(t, places(3, 1)); err != nil {
		t.Errorf("by the place: %v", err)
	}
}

// So does a Stage where the judges' points count as z-scores, about half of them
// below 0: such a rule takes no such Stage, nor such a Stage the rule.
func TestZScoresAreSummedByMinAndMax(t *testing.T) {
	t.Parallel()
	p := newPanel(t, "Ada")
	judged := func(stage uuid.UUID, normalization string) error {
		t.Helper()
		_, err := p.svc.UpdateStage(t.Context(), agcLeader, p.id, stage, competition.StageInput{Strategy: new("rubric"), Config: json.RawMessage(`{"preset":"weighted","normalization":"` + normalization + `"}`), Reason: "Jüri"})
		return err
	}
	sums := []string{scoring.NormalizeNone, scoring.NormalizeMax}
	for _, stage := range []uuid.UUID{p.first, p.final} {
		if err := judged(stage, "none"); err != nil {
			t.Fatal(err)
		}
	}
	for _, how := range sums {
		if _, err := p.rule(t, weighted(how), 50, 50); err != nil {
			t.Fatalf("%s of two judges' points: %v", how, err)
		}
	}
	wantErr(t, "z-scores under the highest", judged(p.first, "zscore"), competition.ErrZScoresNeedMinMax)
	_, err := p.svc.AddStage(t.Context(), agcLeader, p.id, competition.AddStageInput{Name: "Son", Strategy: "rubric", Config: []byte(`{"preset":"devpost","normalization":"zscore"}`)})
	wantErr(t, "another Stage of z-scores", err, competition.ErrZScoresNeedMinMax)
	if _, err := p.rule(t, weighted(scoring.NormalizeMinMax), 50, 50); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []uuid.UUID{p.first, p.final} {
		if err := judged(stage, "zscore"); err != nil {
			t.Fatal(err)
		}
	}
	for _, how := range sums {
		_, err := p.rule(t, weighted(how), 50, 50)
		wantErr(t, how+" of z-scores", err, competition.ErrZScoresNeedMinMax)
		wantErr(t, how+" of z-scores, as the code", err, competition.ErrNormalizationRequired)
	}
	if _, err := p.rule(t, places(3, 1)); err != nil {
		t.Errorf("by the place: %v", err)
	}
	if _, err := p.rule(t, competition.Composite{Kind: scoring.LastStage}); err != nil {
		t.Errorf("the last Stage: %v", err)
	}
}

func TestServiceCompositeResult(t *testing.T) {
	t.Parallel()
	runCompositeResult(t, newFixture(t, memoryStore))
}

func TestPostgresCompositeResult(t *testing.T) {
	f, _ := postgresFixture(t)
	runCompositeResult(t, f)
}

// The result, its Awards and what it counts in the Series are of the composite
// score, and a published version stays what it was whatever becomes of the
// Stages.
func runCompositeResult(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	f = f.withTeams()
	s := f.several(t, "Ada", "Bora", "Can")
	sr := f.series(t)
	if _, err := s.svc.SetSeries(ctx, agcLeader, s.id, &sr.ID); err != nil {
		t.Fatal(err)
	}
	s.ranged(t, s.id, "Birinci", 1, 1)
	s.score(t, s.first, "Ada 200, Bora 100, Can 50")
	made := s.advance(t, s.first, top(2))
	s.score(t, s.final, "Bora 10, Ada 9")
	if _, err := s.rule(t, weighted(scoring.NormalizeMax), 50, 50); err != nil {
		t.Fatal(err)
	}
	first := s.publish(t, s.id, "")
	wantSeen(t, "published", resultRows(first.Rows), "1 Ada 95 (50+45), 2 Bora 75 (25+50)")
	if got := won(first.Rows, s.ids("Ada", "Bora")); got[0] != "Birinci" || got[1] != "" {
		t.Errorf("Awards by the composite: %q", got)
	}
	if c := first.Composite; c == nil || c.Kind != scoring.WeightedSum || len(c.Stages) != 2 || c.Stages[1].Name != "Final" || *c.Stages[1].Weight != pts(50) {
		t.Errorf("how it was made: %+v", c)
	}
	if part := first.Rows[1].Stages[1]; part.StageID != s.final || part.Rank == nil || *part.Rank != 1 || part.Score == nil || *part.Score != pts(10) {
		t.Errorf("Bora in the final: %+v", part)
	}
	_, table := f.board(t, sr.ID, competition.LeaderboardFilter{})
	wantBoard(t, "the Series", table, "1 Ada Işık 95 1", "2 Bora Işık 75 1")
	public, err := s.public().Result(ctx, s.slug)
	if err != nil {
		t.Fatal(err)
	}

	// Everything that may change after it.
	kept := func(what string, changed bool) {
		t.Helper()
		if a, b := asJSON(t, s.result(t, s.id, 1)), asJSON(t, first); a != b {
			t.Errorf("%s changed the published version:\n%s\nwas\n%s", what, a, b)
		}
		now, err := s.public().Result(ctx, s.slug)
		if err != nil || asJSON(t, now) != asJSON(t, public) {
			t.Errorf("%s changed the public result: %+v, %v", what, now, err)
		}
		_, table := f.board(t, sr.ID, competition.LeaderboardFilter{})
		wantBoard(t, what+", the Series", table, "1 Ada Işık 95 1", "2 Bora Işık 75 1")
		if got := s.get(t, s.id).UnpublishedChanges; got != changed {
			t.Errorf("%s: unpublished changes %v", what, got)
		}
	}
	kept("nothing", false)
	seen := s.preview(t, s.id).BasedOn
	if _, err := s.rule(t, places(3, 1)); err != nil {
		t.Fatal(err)
	}
	kept("another rule", true)
	_, err = s.svc.PublishResult(ctx, agcLeader, s.id, competition.PublishInput{BasedOn: seen, Reason: "Yeni kural"})
	wantErr(t, "a preview of the rule before", err, competition.ErrResultChanged)
	s.undo(t, made.ID)
	kept("an advancement taken back", true)
	seen = s.preview(t, s.id).BasedOn
	s.advance(t, s.first, top(3))
	kept("others advanced", true)
	_, err = s.svc.PublishResult(ctx, agcLeader, s.id, competition.PublishInput{BasedOn: seen, Reason: "Yeni kural"})
	wantErr(t, "a preview of the advancement before", err, competition.ErrResultChanged)
	if _, err := s.svc.UpdateStage(ctx, agcLeader, s.id, s.final, competition.StageInput{Name: new("Büyük final")}); err != nil {
		t.Fatal(err)
	}
	kept("another name of a Stage", true)

	second := s.publish(t, s.id, "Kural duyurudaki gibi düzeltildi")
	wantSeen(t, "the second version", resultRows(second.Rows), "1 Bora 4 (1+3), 2 Ada 4 (3+1), 3 Can 0 (0+0)")
	if a, b := asJSON(t, s.result(t, s.id, 1)), asJSON(t, first); a != b {
		t.Errorf("the second version changed the first: %s, was %s", a, b)
	}
}

func TestServiceLastStageEmpty(t *testing.T) {
	t.Parallel()
	runLastStageEmpty(t, newFixture(t, memoryStore))
}

func TestPostgresLastStageEmpty(t *testing.T) {
	f, _ := postgresFixture(t)
	runLastStageEmpty(t, f)
}

// While nobody has advanced to the last Stage nothing is published: not a first
// version, and not one that would empty the version there is.
func runLastStageEmpty(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	s := f.several(t, "Ada", "Bora")
	refused := func(what string) {
		t.Helper()
		preview := s.preview(t, s.id)
		if !preview.NothingToPublish || len(preview.Rows) != 0 || len(preview.Warnings) != 1 || preview.Warnings[0].Code != competition.WarningLastStageEmpty {
			t.Errorf("%s: the preview %+v", what, preview)
		}
		_, err := s.svc.PublishResult(ctx, agcLeader, s.id, competition.PublishInput{BasedOn: preview.BasedOn, Reason: "Düzeltme"})
		wantErr(t, what, err, competition.ErrLastStageEmpty)
	}
	s.score(t, s.first, "Ada 20, Bora 10")
	refused("nobody in the final")
	made := s.advance(t, s.first, top(1))
	s.score(t, s.final, "Ada 5")
	s.publish(t, s.id, "")

	kept := func(what string) {
		t.Helper()
		public, err := s.public().Result(ctx, s.slug)
		if err != nil || public.Version != 1 || len(public.Rows) != 1 || !s.get(t, s.id).UnpublishedChanges {
			t.Errorf("%s: the published result %+v, %v", what, public, err)
		}
	}
	s.undo(t, made.ID)
	refused("the advancement taken back")
	kept("the advancement taken back")
	s.advance(t, s.first, top(1))

	if _, err := s.svc.Reopen(ctx, agcLeader, s.id); err != nil {
		t.Fatal(err)
	}
	last := s.add(t, "Süper final").Stages[2].ID
	refused("a Stage added after the publication")
	kept("a Stage added after the publication")
	s.advance(t, s.final, top(1))
	s.score(t, last, "Ada 7")
	if got := s.publish(t, s.id, "Süper final yapıldı"); got.Version != 2 || resultRows(got.Rows) != "1 Ada 7" {
		t.Errorf("published %+v", got)
	}

	// Who advanced and is out since is another matter: that empties a wrong
	// result.
	if _, err := s.svc.Withdraw(ctx, agcLeader, s.id, s.entrants["Ada"], "Yanlış kişi"); err != nil {
		t.Fatal(err)
	}
	if got := s.publish(t, s.id, "Yanlış kişi"); got.Version != 3 || len(got.Rows) != 0 {
		t.Errorf("published %+v", got)
	}
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestServiceStages(t *testing.T) {
	t.Parallel()
	runStages(t, newFixture(t, memoryStore))
}

func TestPostgresStages(t *testing.T) {
	f, _ := postgresFixture(t)
	runStages(t, f)
}

// Stages come one after another, in the order of their dates.
func runStages(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	day := func(day, hour int) *time.Time { return new(time.Date(2026, 10, day, hour, 0, 0, 0, time.UTC)) }
	ev, err := f.events.Create(ctx, event.Event{Name: "Final haftası", Location: "YTÜ", OwnerTeam: "AGC", StartDate: day(1, 0), EndDate: day(8, 0)})
	if err != nil {
		t.Fatal(err)
	}
	c, err := f.svc.Create(ctx, agcLeader, ev.ID, competition.CreateInput{Name: "AGC"})
	if err != nil {
		t.Fatal(err)
	}
	first := c.Stages[0].ID
	dates := func(stage uuid.UUID, from, to *time.Time) (competition.Competition, error) {
		return f.svc.UpdateStage(ctx, agcLeader, c.ID, stage, competition.StageInput{
			StartsAt: sent(from), EndsAt: sent(to),
		})
	}
	// One Stage says nothing about the Event's dates, as before.
	if got, err := dates(first, day(20, 0), day(21, 0)); err != nil || got.Stages[0].OutsideEvent || got.Composite != nil {
		t.Fatalf("one Stage: %+v, %v", got, err)
	}
	if _, err := dates(first, day(1, 10), day(1, 12)); err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.SetComposite(ctx, agcLeader, c.ID, competition.CompositeInput{Composite: places(1)})
	wantErr(t, "a composite of one Stage", err, competition.ErrCompositeStages)
	_, err = f.svc.ArchiveStage(ctx, agcLeader, c.ID, first, "")
	wantErr(t, "the only Stage", err, competition.ErrFirstStage)

	add := func(in competition.AddStageInput) (competition.Competition, error) {
		return f.svc.AddStage(ctx, agcLeader, c.ID, in)
	}
	_, err = add(competition.AddStageInput{Name: " "})
	wantErr(t, "no name", err, competition.ErrNameRequired)
	_, err = add(competition.AddStageInput{Name: "Final", Strategy: "yok"})
	wantErr(t, "no such strategy", err, competition.ErrStrategyUnknown)
	_, err = add(competition.AddStageInput{Name: "Final", StartsAt: day(3, 0), EndsAt: day(2, 0)})
	wantErr(t, "an end before its start", err, competition.ErrStageDates)
	_, err = add(competition.AddStageInput{Name: "Final", StartsAt: day(1, 11), EndsAt: day(2, 0)})
	wantErr(t, "a start before the one ahead ends", err, competition.ErrStageOverlap)
	_, err = f.svc.AddStage(ctx, agcMember, c.ID, competition.AddStageInput{Name: "Final"})
	wantErr(t, "a member", err, competition.ErrForbidden)
	got, err := add(competition.AddStageInput{Name: "Final", Strategy: "problems", Config: []byte(`{"preset":"fixed"}`), StartsAt: day(1, 12), EndsAt: day(1, 14)})
	if err != nil || len(got.Stages) != 2 {
		t.Fatalf("a start when the one ahead ends: %+v, %v", got, err)
	}
	final := got.Stages[1]
	if final.Position != 2 || final.Strategy != "problems" || final.Visibility != competition.VisibilityHidden || final.OutsideEvent || got.Composite == nil {
		t.Errorf("added %+v of %+v", final, got)
	}
	_, err = dates(first, day(1, 10), day(1, 13))
	wantErr(t, "an end after the next one starts", err, competition.ErrStageOverlap)
	_, err = dates(final.ID, day(1, 9), day(1, 10))
	wantErr(t, "a start before the one ahead", err, competition.ErrStageOverlap)
	if got, err := dates(final.ID, day(8, 1), day(8, 2)); err != nil || !got.Stages[1].OutsideEvent || got.Stages[0].OutsideEvent {
		t.Errorf("after the Event: %+v, %v", got.Stages, err)
	}
	if got := f.get(t, c.ID); !got.Stages[1].OutsideEvent {
		t.Errorf("after the Event, read: %+v", got.Stages)
	}
	version := f.get(t, c.ID).Stages[0].ConfigVersion
	if got, err := f.svc.UpdateStage(ctx, agcLeader, c.ID, first, competition.StageInput{Name: new(" Ön eleme ")}); err != nil || got.Stages[0].Name != "Ön eleme" || got.Stages[0].ConfigVersion != version {
		t.Errorf("a name: %+v, %v", got.Stages, err)
	}
	_, err = f.svc.UpdateStage(ctx, agcLeader, c.ID, first, competition.StageInput{Name: new("")})
	wantErr(t, "no name on a Stage", err, competition.ErrNameRequired)

	// A copy has the Stages and the rule, and neither who advanced nor what
	// is archived.
	extra := uuid.New()
	if _, err = add(competition.AddStageInput{ID: &extra, Name: "Fazladan"}); err != nil {
		t.Fatal(err)
	}
	// The same request again adds no other one.
	if got, err = add(competition.AddStageInput{ID: &extra, Name: "Fazladan"}); err != nil || len(got.Stages) != 3 || got.Stages[2].ID != extra {
		t.Fatalf("the same id again: %+v, %v", got.Stages, err)
	}
	other := f.create(t)
	_, err = f.svc.AddStage(ctx, agcLeader, other.ID, competition.AddStageInput{ID: &extra, Name: "Fazladan"})
	wantErr(t, "another Competition's Stage", err, competition.ErrConflict)
	_, err = add(competition.AddStageInput{ID: new(uuid.Nil), Name: "Fazladan"})
	wantErr(t, "an empty id", err, competition.ErrInvalid)
	set := func(weights ...float64) error {
		in := competition.CompositeInput{Composite: weighted(scoring.NormalizeMinMax)}
		for i, w := range weights {
			in.Weights = append(in.Weights, competition.StageWeight{StageID: f.get(t, c.ID).Stages[i].ID, Weight: pts(w)})
		}
		_, err := f.svc.SetComposite(ctx, agcLeader, c.ID, in)
		return err
	}
	if err := set(25, 70, 5); err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.ArchiveStage(ctx, agcLeader, c.ID, extra, "")
	wantErr(t, "a Stage in the sum", err, competition.ErrStageHasWeight)
	if err := set(30, 70, 0); err != nil {
		t.Fatal(err)
	}
	if got, err = f.svc.ArchiveStage(ctx, agcLeader, c.ID, extra, ""); err != nil || len(got.Stages) != 2 {
		t.Fatalf("a Stage without a weight: %+v, %v", got, err)
	}
	_, err = f.svc.ArchiveStage(ctx, agcLeader, c.ID, extra, "")
	wantErr(t, "one that is archived", err, competition.ErrStageNotFound)
	_, err = f.svc.UpdateStage(ctx, agcLeader, c.ID, extra, competition.StageInput{Name: new("Yine")})
	wantErr(t, "a change of one that is archived", err, competition.ErrStageNotFound)
	_, err = f.svc.LeaderboardAt(ctx, agcLeader, c.ID, &extra, nil)
	wantErr(t, "the table of one that is archived", err, competition.ErrUnknownStage)
	copied := f.copyOf(t, c.ID, ev)
	if len(copied.Stages) != 2 || copied.Stages[1].Name != "Final" || copied.Stages[1].Weight == nil || *copied.Stages[1].Weight != pts(70) ||
		copied.Composite == nil || copied.Composite.Normalization != scoring.NormalizeMinMax {
		t.Errorf("copied %+v of %+v", copied.Stages, copied.Composite)
	}

	// One Stage again is a Competition as before.
	if got, err = f.svc.ArchiveStage(ctx, agcLeader, c.ID, final.ID, ""); err != nil || len(got.Stages) != 1 || got.Composite != nil || got.Stages[0].Weight != nil {
		t.Fatalf("one Stage again: %+v, %v", got, err)
	}
	for range competition.MaxStages - 1 {
		if _, err := add(competition.AddStageInput{Name: "Aşama"}); err != nil {
			t.Fatal(err)
		}
	}
	_, err = add(competition.AddStageInput{Name: "Bir tane daha"})
	wantErr(t, "too many", err, competition.ErrTooManyStages)
	if _, err := f.svc.Cancel(ctx, agcLeader, c.ID, "Salon yok"); err != nil {
		t.Fatal(err)
	}
	_, err = add(competition.AddStageInput{Name: "Final"})
	if !errors.Is(err, competition.ErrStatus) {
		t.Errorf("a cancelled Competition: %v", err)
	}
}
