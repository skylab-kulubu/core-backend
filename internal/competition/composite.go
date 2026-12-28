package competition

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// MaxRankPoints bounds the table of a Composite: a place past its end gives
// nothing.
const MaxRankPoints = 100

const (
	ErrCompositeKind InvalidReason = "composite_kind_invalid"
	// ErrCompositeStages is a Composite of several Stages for a Competition
	// with one.
	ErrCompositeStages InvalidReason = "composite_needs_stages"
	ErrNormalization   InvalidReason = "normalization_invalid"
	// ErrNormalizationRequired refuses to add up scores of Stages that are
	// not scored the same way as they are: their points are not of one size.
	ErrNormalizationRequired InvalidReason = "normalization_required"
	// ErrStageWeights is a weighted sum whose weights are not one for each
	// Stage, from 0 to 100, that add up to 100; or weights for another kind.
	ErrStageWeights InvalidReason = "stage_weights_invalid"
)

// ErrErrorsNeedMinMax is the ErrNormalizationRequired of a Stage whose scores
// are errors, 0 at best (MetricKind.Numeric). As they are, or by the highest, the
// 0 of whoever sent nothing would be worth more than every prediction, or as
// much.
var ErrErrorsNeedMinMax = fmt.Errorf("%w: a stage is scored by errors", ErrNormalizationRequired)

// ErrZScoresNeedMinMax is the ErrNormalizationRequired of a Stage whose scores
// are around 0 (Stage.scoresAroundZero). As they are, whoever was not judged,
// with 0, would be ahead of everyone below the middle, who could end up below 0;
// by the highest they would all get 0 as well.
var ErrZScoresNeedMinMax = fmt.Errorf("%w: a stage is scored by z-scores", ErrNormalizationRequired)

// Composite is how the result of a Competition with several Stages is made of
// them (docs/competitions.md "Several Stages"). Whatever its kind, the result
// is the whole Competition's and ranks who is in the last Stage.
type Composite struct {
	// Kind is last_stage (the last Stage's ranking is the result),
	// weighted_sum (the Stages' scores by their weights) or rank_points (what
	// RankPoints gives for the place in each Stage).
	Kind string `json:"kind" enums:"last_stage,weighted_sum,rank_points" example:"weighted_sum"`
	// Normalization is a weighted sum's: max divides a score by the Stage's
	// highest, minmax puts the Stage's lowest at 0 and its highest at 1, none
	// takes it as it is. By the first two the weights give at most 100 points
	// together.
	Normalization string `json:"normalization,omitempty" enums:"none,max,minmax" example:"max"`
	// RankPoints are rank_points' for each place, the first one first.
	RankPoints []scoring.Points `json:"rankPoints,omitempty"`
}

// CompositeInput replaces the Competition's Composite and the Stages' weights
// together. Weights are a weighted sum's, in percent, one for each Stage.
type CompositeInput struct {
	Composite
	Weights []StageWeight
	// Reason is needed once somebody may have seen a result that changes with
	// it (rescoreNeedsReason).
	Reason string
}

// StageWeight is a Stage's part in a weighted sum, in percent.
type StageWeight struct {
	StageID uuid.UUID
	Weight  scoring.Points
}

// ResultComposite is a Composite with its Stages as they were at one moment.
type ResultComposite struct {
	Composite
	Stages []ResultStage `json:"stages"`
}

// ResultStage is a Stage in a ResultComposite.
type ResultStage struct {
	StageID  uuid.UUID `json:"stageId"`
	Position int       `json:"position" example:"1"`
	Name     string    `json:"name" example:"Ön eleme"`
	// Weight is the Stage's percent in a weighted sum; absent in another kind.
	Weight *scoring.Points `json:"weight,omitempty" swaggertype:"number" example:"80"`
}

// StageScore is what a Stage gave to a row of a composite result.
type StageScore struct {
	StageID uuid.UUID `json:"stageId"`
	// Rank and Score are the Entrant's in the Stage, whoever did not advance
	// counted; null without a score there, which gives nothing.
	Rank  *int            `json:"rank" example:"2"`
	Score *scoring.Points `json:"score" swaggertype:"number" example:"340"`
	// Points is what it adds to the row's score.
	Points scoring.Points `json:"points" swaggertype:"number" example:"68"`
}

// UnmarshalJSON reads what a published version keeps: a Stage's score may be
// more than one value in a request may be (scoring.MaxPoints).
func (s *StageScore) UnmarshalJSON(raw []byte) error {
	var in struct {
		StageID uuid.UUID    `json:"stageId"`
		Rank    *int         `json:"rank"`
		Score   *json.Number `json:"score"`
		Points  json.Number  `json:"points"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return err
	}
	points, err := scoring.ParseSum(in.Points)
	if err != nil {
		return err
	}
	*s = StageScore{StageID: in.StageID, Rank: in.Rank, Points: points}
	if in.Score != nil {
		score, err := scoring.ParseSum(*in.Score)
		if err != nil {
			return err
		}
		s.Score = &score
	}
	return nil
}

// composite is c's rule: the last Stage decides where nobody chose another.
func (c Competition) composite() Composite {
	if c.Composite == nil {
		return Composite{Kind: scoring.LastStage}
	}
	return *c.Composite
}

// showComposite fills Composite where the organizers can choose one: in a
// Competition with several Stages.
func (c *Competition) showComposite() {
	if len(c.Stages) > 1 && c.Composite == nil {
		c.Composite = &Composite{Kind: scoring.LastStage}
	}
}

// compositeOf is c's rule with its Stages; nil where the last Stage decides.
func (c Competition) compositeOf() *ResultComposite {
	rule := c.composite()
	if rule.Kind == scoring.LastStage {
		return nil
	}
	return new(c.withStages(rule))
}

func (c Competition) withStages(rule Composite) ResultComposite {
	out := ResultComposite{Composite: rule, Stages: []ResultStage{}}
	for _, st := range c.Stages {
		out.Stages = append(out.Stages, ResultStage{StageID: st.ID, Position: st.Position, Name: st.Name, Weight: st.Weight})
	}
	return out
}

// check is whether the rule can make a result of the Stages, their weights
// among them.
func (r Composite) check(stages []Stage) error {
	weighted, places := r.Kind == scoring.WeightedSum, r.Kind == scoring.RankPoints
	switch {
	case !weighted && !places && r.Kind != scoring.LastStage:
		return ErrCompositeKind
	case r.Kind != scoring.LastStage && len(stages) < 2:
		return ErrCompositeStages
	case weighted && !slices.Contains([]string{scoring.NormalizeNone, scoring.NormalizeMax, scoring.NormalizeMinMax}, r.Normalization),
		!weighted && r.Normalization != "":
		return ErrNormalization
	case places != (len(r.RankPoints) > 0), len(r.RankPoints) > MaxRankPoints,
		slices.ContainsFunc(r.RankPoints, func(p scoring.Points) bool { return p < 0 }):
		return ErrRankPoints
	case r.Normalization == scoring.NormalizeNone && slices.ContainsFunc(stages, func(st Stage) bool {
		return !scoring.SameScale(st.Strategy, st.Config, stages[0].Strategy, stages[0].Config)
	}):
		return ErrNormalizationRequired
	case weighted && r.Normalization != scoring.NormalizeMinMax && slices.ContainsFunc(stages, Stage.scoresErrors):
		return ErrErrorsNeedMinMax
	case weighted && r.Normalization != scoring.NormalizeMinMax && slices.ContainsFunc(stages, Stage.scoresAroundZero):
		return ErrZScoresNeedMinMax
	}
	var total scoring.Points
	for _, st := range stages {
		switch {
		case !weighted && st.Weight == nil:
		case !weighted || st.Weight == nil || *st.Weight < 0 || *st.Weight > scoring.FullWeight:
			return ErrStageWeights
		default:
			total += *st.Weight
		}
	}
	if weighted && total != scoring.FullWeight {
		return ErrStageWeights
	}
	return nil
}

// ranking is c's result before any Award: the last Stage's standings or, with
// a Composite of several, everyone in the last Stage who has a score in any,
// by the sum of what the Stages give. A Stage counts everybody who was in it,
// so its highest score and its places do not change with who advanced. Equal
// sums are ranked by the last Stage's place; the organizers' decisions there
// break them that way too. The StageScores are in the Stages' order, one for
// each; nil where the last Stage decides.
func (l stageLedger) ranking(c Competition) ([]scoring.Ranked, map[uuid.UUID][]StageScore, error) {
	last := c.Stages[len(c.Stages)-1]
	rule := c.composite()
	if rule.Kind == scoring.LastStage {
		ranked, err := l.rank(last)
		return ranked, nil, err
	}
	parts, scored, partial := map[uuid.UUID][]StageScore{}, map[uuid.UUID]bool{}, map[uuid.UUID]bool{}
	var in []uuid.UUID
	for _, e := range l.entrants {
		if e.Status != EntrantActive || !last.has(e.ID) {
			continue
		}
		in = append(in, e.ID)
		for _, st := range c.Stages {
			parts[e.ID] = append(parts[e.ID], StageScore{StageID: st.ID})
		}
	}
	lastRank := map[uuid.UUID]int{}
	for i, st := range c.Stages {
		ranked, err := l.rank(st)
		if err != nil {
			return nil, nil, err
		}
		given, err := rule.give(st, ranked)
		if err != nil {
			return nil, nil, err
		}
		for _, r := range ranked {
			if part := parts[r.EntrantID]; part != nil {
				part[i].Rank, part[i].Score, part[i].Points = new(r.Rank), new(r.Score), given[r.EntrantID]
				scored[r.EntrantID] = true
				partial[r.EntrantID] = partial[r.EntrantID] || r.PartiallyJudged
				if st.ID == last.ID {
					lastRank[r.EntrantID] = r.Rank
				}
			}
		}
	}
	standings := []scoring.Standing{}
	for _, id := range in {
		if !scored[id] {
			continue
		}
		points := make([]scoring.Points, len(parts[id]))
		for i, part := range parts[id] {
			points[i] = part.Points
		}
		total, err := scoring.Total(points...)
		if err != nil {
			return nil, nil, err
		}
		place, ok := lastRank[id]
		if !ok {
			place = len(in) + 1 // behind everyone the last Stage ranks
		}
		standings = append(standings, scoring.Standing{EntrantID: id, Score: total, PartiallyJudged: partial[id], TieKeys: map[scoring.TieRule]int64{scoring.AheadInLastStage: int64(place)}})
	}
	return scoring.Rank(standings, []scoring.TieRule{scoring.AheadInLastStage}, nil), parts, nil
}

// give is what the Stage's ranking adds to the result by the rule.
func (r Composite) give(st Stage, ranked []scoring.Ranked) (map[uuid.UUID]scoring.Points, error) {
	if r.Kind == scoring.RankPoints {
		return scoring.PlacePoints(ranked, r.RankPoints), nil
	}
	if r.Kind != scoring.WeightedSum || st.Weight == nil {
		return nil, fmt.Errorf("competition: stage %s has no part in a composite %q", st.ID, r.Kind)
	}
	return scoring.WeightedStage{Weight: *st.Weight, Ranking: ranked}.Weigh(r.Normalization)
}

func (s *service) SetComposite(ctx context.Context, p authz.Principal, id uuid.UUID, in CompositeInput) (Competition, error) {
	reason, err := optionalReason(in.Reason)
	if err != nil {
		return Competition{}, err
	}
	return s.changeStages(ctx, p, id, scoreStatuses, func(c Competition, l stageLedger, _ []Advancement, _ audit.Actor) (StagesWrite, error) {
		before := c.withStages(c.composite())
		weights := map[uuid.UUID]scoring.Points{}
		for _, w := range in.Weights {
			if _, twice := weights[w.StageID]; twice {
				return StagesWrite{}, ErrStageWeights
			}
			weights[w.StageID] = w.Weight
		}
		for i := range c.Stages {
			st := &c.Stages[i]
			st.Weight = nil
			if weight, ok := weights[st.ID]; ok {
				st.Weight = &weight
				delete(weights, st.ID)
			}
		}
		if len(weights) > 0 {
			return StagesWrite{}, ErrUnknownStage
		}
		rule := in.Composite
		if err := rule.check(c.Stages); err != nil {
			return StagesWrite{}, err
		}
		after := c.withStages(rule)
		if sameJSON(before, after) {
			return StagesWrite{}, nil
		}
		if reason == "" && slices.ContainsFunc(c.Stages, func(st Stage) bool { return rescoreNeedsReason(c.Status, st, l) }) {
			return StagesWrite{}, ErrReasonRequired
		}
		data := audit.Data{Reason: reason}
		data.Changed("composite", before, after)
		return StagesWrite{Composite: &rule, Weights: c.weights(), Kind: audit.Updated, Data: data}, nil
	})
}

// weights are the Stages' in a weighted sum, by id; the others are not in it.
func (c Competition) weights() map[uuid.UUID]scoring.Points {
	out := map[uuid.UUID]scoring.Points{}
	for _, st := range c.Stages {
		if st.Weight != nil {
			out[st.ID] = *st.Weight
		}
	}
	return out
}

// sameJSON reports whether a and b are written the same.
func sameJSON(a, b any) bool {
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	return errors.Join(errX, errY) == nil && string(x) == string(y)
}
