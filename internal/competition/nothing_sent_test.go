package competition

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// Whatever the Stages are scored by and however the result is made of them,
// whoever sent predictions for a Stage, or was judged in it, is not behind one
// who was not and has the same points in the others: with the best score, the
// worst, or one between. No weighted sum of theirs is below 0. A rule that is
// refused, saved before it was, still gives a table.
func TestNobodyGainsBySendingNothing(t *testing.T) {
	t.Parallel()
	kinds := map[string]Stage{"by hand": {Strategy: "manual", Config: json.RawMessage(`{}`)}}
	// The scores of the others are 40 and 60; an error's are below 0.
	scores := map[string]map[string]scoring.Points{"by hand": {"best": 50 * scoring.Scale, "worst": 50 * scoring.Scale, "middle": 50 * scoring.Scale}}
	for _, m := range []scoring.MetricKind{scoring.MetricAccuracy, scoring.MetricF1Macro, scoring.MetricRMSE, scoring.MetricMAE} {
		name := string(m)
		kinds[name] = Stage{Strategy: scoring.StrategyMetric, Config: json.RawMessage(`{"metric":"` + name + `"}`)}
		scores[name] = map[string]scoring.Points{"best": 100 * scoring.Scale, "worst": 0, "middle": 50 * scoring.Scale}
		if m.Numeric() {
			scores[name] = map[string]scoring.Points{"best": 0, "worst": -100 * scoring.Scale, "middle": -50 * scoring.Scale}
		}
	}
	// A judge's points on one criterion, 4 and 6 of the others.
	criterion := []Item{{ID: uuid.New(), Key: "k", Config: json.RawMessage(`{}`)}}
	for _, how := range []string{scoring.NormalizeNone, scoring.NormalizeMinMax, scoring.NormalizeZScore} {
		name := "judges' " + how
		kinds[name] = Stage{Strategy: scoring.StrategyRubric, Config: json.RawMessage(`{"preset":"weighted","normalization":"` + how + `"}`), items: criterion}
		scores[name] = map[string]scoring.Points{"best": 10 * scoring.Scale, "worst": scoring.Scale, "middle": 5 * scoring.Scale}
	}
	rules := map[string]Composite{
		"the last":     {Kind: scoring.LastStage},
		"as they are":  {Kind: scoring.WeightedSum, Normalization: scoring.NormalizeNone},
		"by the best":  {Kind: scoring.WeightedSum, Normalization: scoring.NormalizeMax},
		"min and max":  {Kind: scoring.WeightedSum, Normalization: scoring.NormalizeMinMax},
		"by the place": {Kind: scoring.RankPoints, RankPoints: []scoring.Points{3 * scoring.Scale, scoring.Scale}},
	}
	sent, nothing, one, two := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	at := time.Date(2026, 3, 5, 15, 0, 0, 0, time.UTC)
	others := map[bool][2]scoring.Points{false: {40 * scoring.Scale, 60 * scoring.Scale}, true: {-60 * scoring.Scale, -40 * scoring.Scale}}
	judge, taken := uuid.New(), map[string]int{}
	for first, a := range kinds {
		for last, b := range kinds {
			for how, rule := range rules {
				for _, share := range []scoring.Points{0, 30, 100} {
					c := Competition{Stages: []Stage{a, b}, Composite: &rule}
					c.Stages[0].ID, c.Stages[1].ID = uuid.New(), uuid.New()
					if rule.Kind == scoring.WeightedSum {
						c.Stages[0].Weight, c.Stages[1].Weight = new(share*scoring.Scale), new((100-share)*scoring.Scale)
					}
					err := rule.check(c.Stages)
					refused := errors.Is(err, ErrNormalizationRequired)
					if err != nil && !refused {
						t.Fatalf("%s of %s and %s: %v", how, first, last, err)
					}
					if !refused {
						taken[how]++
					}
					for _, score := range []string{"best", "middle", "worst"} {
						// Where the one sent nothing: in the first Stage, the last, both.
						for missed := 1; missed <= 3; missed++ {
							l := stageLedger{private: true}
							for _, id := range []uuid.UUID{sent, nothing, one, two} {
								l.entrants = append(l.entrants, Entrant{ID: id, Status: EntrantActive})
							}
							for i, st := range c.Stages {
								give := func(id uuid.UUID, points scoring.Points) {
									if st.judged() {
										l.judged = append(l.judged, JudgedScore{ID: uuid.New(), StageID: st.ID, RecordedAt: at,
											JudgeScore: scoring.JudgeScore{JudgeID: judge, EntrantID: id, Points: map[uuid.UUID]scoring.Points{st.items[0].ID: points}}})
										return
									}
									if st.predicts() {
										l.predictions = append(l.predictions, Prediction{EntrantID: id, stageID: st.ID, State: PredictionScored,
											SubmittedAt: at, PublicScore: &points, PrivateScore: &points})
										return
									}
									l.entries = append(l.entries, Entry{ID: uuid.New(), EntrantID: id, StageID: st.ID, Points: &points, OccurredAt: at})
								}
								for i, id := range []uuid.UUID{one, two} {
									points := others[st.scoresErrors()][i]
									if st.judged() {
										points /= 10
									}
									give(id, points)
								}
								points := scores[[]string{first, last}[i]][score]
								give(sent, points)
								if st.Strategy == scoring.SourceManual || missed&(1<<i) == 0 {
									give(nothing, points)
								}
							}
							ranked, _, err := l.ranking(c)
							if err != nil {
								t.Fatalf("%s of %s and %s, refused %t: %v", how, first, last, refused, err)
							}
							if refused {
								continue
							}
							place := map[uuid.UUID]int{}
							for _, r := range ranked {
								place[r.EntrantID] = r.Rank
								if rule.Kind == scoring.WeightedSum && r.Score < 0 {
									t.Errorf("%s of %s and %s, %d%% and the rest: a sum of %s", how, first, last, share, r.Score)
								}
							}
							if place[nothing] > 0 && (place[sent] == 0 || place[sent] > place[nothing]) {
								t.Errorf("%s of %s and %s, %d%% and the rest, the %s score: who sent all is %d., who left out %02b %d.",
									how, first, last, share, score, place[sent], missed, place[nothing])
							}
						}
					}
				}
			}
		}
	}
	for how := range rules {
		if taken[how] == 0 {
			t.Errorf("%s was never taken: %v", how, taken)
		}
	}
}
