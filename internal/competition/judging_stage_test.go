package competition_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// left are the Stages with something to score in them, by judge.
type left map[string][]uuid.UUID

func (l left) Unscored(_ context.Context, person, _ uuid.UUID) ([]uuid.UUID, error) {
	return l[person.String()], nil
}

// judging is f with judging on.
func (f fixture) judging() fixture { return f.withJudges(f.store, left{}) }

func (f fixture) withJudges(store competition.Store, queues left) fixture {
	f.store = store
	f.svc = competition.NewService(store, f.events, authz.NewAuthorizer(authz.DefaultPolicy()), competition.WithJudging(queues))
	return f
}

// A Stage judges score: its criteria are its Items, and nothing but the
// judges' points counts there. No verdict, typed score or import is taken, and
// its table is nobody's but the organizers' before the result is published.
// With judging off no Stage is made one, and one there is stays as it is.
func TestJudgedStage(t *testing.T) {
	t.Parallel()
	runJudgedStage(t, newFixture(t, memoryStore))
}

func TestPostgresJudgedStage(t *testing.T) {
	f, _ := postgresFixture(t)
	runJudgedStage(t, f)
}

func runJudgedStage(t *testing.T, f fixture) {
	ctx, off := t.Context(), f.svc
	pr := f.problems(t, 1)
	rubric := competition.StageInput{Strategy: new("rubric"), Config: json.RawMessage(`{"preset":"weighted","minJudges":2}`), ClearItemConfigs: true}
	_, err := pr.set(t, rubric)
	wantFields(t, err, competition.ErrStrategyUnknown, "strategy")
	_, err = off.AddStage(ctx, agcLeader, pr.id, competition.AddStageInput{Name: "Final", Strategy: "rubric", Config: rubric.Config})
	wantFields(t, err, competition.ErrStrategyUnknown, "strategy")
	if got := off.Strategies(); !slices.Equal(got, []string{"manual", "problems"}) {
		t.Errorf("offered while off: %v", got)
	}

	pr.fixture = f.judging()
	if got := pr.svc.Strategies(); !slices.Equal(got, []string{"manual", "problems", "rubric"}) {
		t.Errorf("offered: %v", got)
	}
	// Seen by everyone before: it has to be hidden first, or at once.
	if _, err := pr.set(t, competition.StageInput{Visibility: new(competition.VisibilityLive)}); err != nil {
		t.Fatal(err)
	}
	_, err = pr.set(t, rubric)
	wantFields(t, err, competition.ErrJudgedTable, "visibility")
	hidden := rubric
	hidden.Visibility = new(competition.VisibilityHidden)
	if _, err := pr.set(t, hidden); err != nil {
		t.Fatal(err)
	}
	for _, visibility := range []string{competition.VisibilityLive, competition.VisibilityParticipants} {
		_, err = pr.set(t, competition.StageInput{Visibility: &visibility})
		wantFields(t, err, competition.ErrJudgedTable, "visibility")
	}
	if _, err := pr.svc.AddStage(ctx, agcLeader, pr.id, competition.AddStageInput{Name: "Final", Strategy: "rubric", Config: rubric.Config}); err != nil {
		t.Errorf("a second judged Stage: %v", err)
	}

	_, err = pr.edit(t, pr.a.ID, competition.ItemInput{Config: json.RawMessage(`{"weight":0,"points":5}`)})
	wantFields(t, err, competition.ErrItemConfig, "config.weight", "config.points")
	if item, err := pr.edit(t, pr.a.ID, competition.ItemInput{Config: json.RawMessage(`{"weight":0.3,"scale":[1,5]}`)}); err != nil || string(item.Config) == "{}" {
		t.Errorf("a criterion's weight: %s, %v", item.Config, err)
	}
	_, err = pr.svc.AddVerdict(ctx, agcLeader, pr.id, pr.stage, competition.VerdictInput{EntrantID: pr.entrants[0], ItemID: pr.a.ID, Verdict: scoring.Accepted, OccurredAt: minute(1)})
	wantInvalidReason(t, err, competition.ErrStageTakesNoItems)
	if _, err := pr.svc.SetScore(ctx, agcLeader, pr.id, competition.ScoreInput{EntrantID: pr.entrants[0], Points: pts(5)}); err == nil {
		t.Error("a typed score on a judged Stage")
	}
	_, err = pr.svc.PreviewImport(ctx, agcLeader, pr.id, competition.ImportInput{Format: competition.ImportCSV, File: []byte("ad;puan\nYarışmacı A;10\n")})
	wantInvalidReason(t, err, competition.ErrImportFormatStage)
	board, err := pr.svc.Leaderboard(ctx, agcLeader, pr.id)
	if err != nil || len(board.Rows) != 1 || board.Rows[0].Rank != nil {
		t.Errorf("board %+v, %v", board, err)
	}
	// No criteria where the judges pick.
	_, err = pr.set(t, competition.StageInput{Config: json.RawMessage(`{"preset":"mlh-stack"}`)})
	wantFields(t, err, competition.ErrItemConfig, "items.A.config")

	// The order of the criteria tells equal scores apart: a rule of the score,
	// kept with its values.
	if _, err := pr.edit(t, pr.b.ID, competition.ItemInput{Position: new(1)}); err != nil {
		t.Fatal(err)
	}
	history, err := pr.svc.History(ctx, agcLeader, pr.id)
	if err != nil {
		t.Fatal(err)
	}
	wantChanges(t, history, `items.position: 2 > 1`)

	pr.svc = off
	if _, err := pr.set(t, competition.StageInput{Name: new("Jüri"), Config: json.RawMessage(`{"preset":"weighted"}`)}); err != nil {
		t.Errorf("an edit while off: %v", err)
	}
}
