package competition

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
)

// Kinds of an Adjustment.
const (
	// AdjustmentPenalty takes its points off the Entrant's score.
	AdjustmentPenalty = "penalty"
	// AdjustmentBonus adds its points.
	AdjustmentBonus = "bonus"
	// AdjustmentTiebreak is a decision made outside the contest: the
	// Entrant ranks ahead of the ones it was tied with (AheadOf).
	AdjustmentTiebreak = "tiebreak"
)

// Adjustment is an organizer's correction of an Entrant's result with its
// reason. It is a ledger row: only revoked, never edited or deleted.
type Adjustment struct {
	ID            uuid.UUID `json:"id"`
	CompetitionID uuid.UUID `json:"competitionId"`
	StageID       uuid.UUID `json:"stageId"`
	EntrantID     uuid.UUID `json:"entrantId"`
	Kind          string    `json:"kind"`
	// Points is what a penalty takes off or a bonus adds, always positive;
	// absent on a tiebreak.
	Points *scoring.Points `json:"points,omitempty"`
	// AheadOf are the Entrants a tiebreak puts its Entrant ahead of: the
	// ones it shared its rank with when it was written. Later it orders
	// only those of them still tied with it.
	AheadOf      []uuid.UUID `json:"aheadOf,omitempty"`
	Reason       string      `json:"reason"`
	OccurredAt   time.Time   `json:"occurredAt"`
	RecordedAt   time.Time   `json:"recordedAt"`
	RecordedBy   *uuid.UUID  `json:"recordedBy,omitempty"`
	Basis        string      `json:"basis,omitempty"`
	RevokedAt    *time.Time  `json:"revokedAt,omitempty"`
	RevokedBy    *uuid.UUID  `json:"revokedBy,omitempty"`
	RevokeReason string      `json:"revokeReason,omitempty"`
	RevokedBasis string      `json:"revokedBasis,omitempty"`
}

// AdjustmentInput is a new Adjustment in a Stage (the first one when StageID
// is nil). Points is a penalty's or a bonus's, nil for a tiebreak.
type AdjustmentInput struct {
	EntrantID uuid.UUID
	StageID   *uuid.UUID
	Kind      string
	Points    *scoring.Points
	Reason    string
}

// stageLedger is everything a Stage's standings are computed from.
type stageLedger struct {
	entrants    []Entrant
	entries     []Entry
	adjustments []Adjustment
}

// rank computes the Stage's live ranking: the active Entrants with a score,
// what is revoked left out.
func (l stageLedger) rank(stage Stage) ([]scoring.Ranked, error) {
	strategy, ok := scoring.Lookup(stage.Strategy)
	if !ok {
		return nil, fmt.Errorf("competition: stage %s has unknown strategy %q", stage.ID, stage.Strategy)
	}
	chain, err := scoring.TieChain(stage.Config)
	if err != nil {
		return nil, err
	}
	in := scoring.Input{Config: stage.Config}
	for _, e := range l.entrants {
		if e.Status == EntrantActive {
			in.Entrants = append(in.Entrants, e.ID)
		}
	}
	for _, row := range l.entries {
		if row.StageID != stage.ID || row.RevokedAt != nil || row.Points == nil {
			continue
		}
		in.Entries = append(in.Entries, scoring.Entry{
			EntrantID: row.EntrantID, Source: row.Source, Value: *row.Points, OccurredAt: row.OccurredAt,
		})
	}
	var decisions []scoring.TieDecision
	for _, a := range l.adjustments {
		if a.StageID != stage.ID || a.RevokedAt != nil {
			continue
		}
		if a.Kind == AdjustmentTiebreak {
			decisions = append(decisions, scoring.TieDecision{Winner: a.EntrantID, Over: a.AheadOf})
			continue
		}
		in.Adjustments = append(in.Adjustments, scoring.Adjustment{
			EntrantID: a.EntrantID, Value: a.effect(), OccurredAt: a.OccurredAt,
		})
	}
	standings, err := strategy.Standings(in)
	if err != nil {
		return nil, err
	}
	return scoring.Rank(standings, chain, decisions), nil
}

// effect is what the adjustment does to the score: a penalty's points taken
// off, a bonus's added, nothing for a tiebreak.
func (a Adjustment) effect() scoring.Points {
	switch {
	case a.Points == nil:
		return 0
	case a.Kind == AdjustmentPenalty:
		return -*a.Points
	case a.Kind == AdjustmentBonus:
		return *a.Points
	default:
		return 0
	}
}

// tiedWith are the Entrants that share the Entrant's rank in the Stage:
// ErrNotTied when none does, or it has no score.
func (l stageLedger) tiedWith(stage Stage, entrantID uuid.UUID) ([]uuid.UUID, error) {
	ranked, err := l.rank(stage)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(ranked, func(r scoring.Ranked) bool { return r.EntrantID == entrantID })
	if at < 0 {
		return nil, ErrNotTied
	}
	var out []uuid.UUID
	for _, r := range ranked {
		if r.Rank == ranked[at].Rank && r.EntrantID != entrantID {
			out = append(out, r.EntrantID)
		}
	}
	if len(out) == 0 {
		return nil, ErrNotTied
	}
	return out, nil
}

func (s *service) Adjust(ctx context.Context, p authz.Principal, id uuid.UUID, in AdjustmentInput) (Adjustment, error) {
	c, basis, err := s.loadWriter(ctx, p, id)
	if err != nil {
		return Adjustment{}, err
	}
	if !allowed(c.Status, scoreStatuses) {
		return Adjustment{}, ErrStatus
	}
	stage, err := stageOf(c, in.StageID)
	if err != nil {
		return Adjustment{}, err
	}
	switch in.Kind {
	case AdjustmentPenalty, AdjustmentBonus:
		if in.Points == nil || *in.Points <= 0 || *in.Points > scoring.MaxPoints {
			return Adjustment{}, ErrAdjustmentPoints
		}
	case AdjustmentTiebreak:
		if in.Points != nil {
			return Adjustment{}, ErrTiebreakPoints
		}
	default:
		return Adjustment{}, ErrAdjustmentKind
	}
	reason, err := cleanReason(in.Reason)
	if err != nil {
		return Adjustment{}, err
	}
	entrants, err := s.store.Entrants(ctx, c.ID)
	if err != nil {
		return Adjustment{}, err
	}
	at := slices.IndexFunc(entrants, func(e Entrant) bool { return e.ID == in.EntrantID })
	if at < 0 || entrants[at].Status != EntrantActive {
		return Adjustment{}, ErrUnknownEntrant
	}
	if inEntrant(p, entrants[at]) {
		return Adjustment{}, ErrOwnEntrant
	}
	return s.store.AddAdjustment(ctx, stage, Adjustment{
		CompetitionID: c.ID, StageID: stage.ID, EntrantID: in.EntrantID, Kind: in.Kind, Points: in.Points,
		Reason: reason, RecordedBy: lifecycle.ActorID(p.ID), Basis: string(basis),
	})
}

func (s *service) RevokeAdjustment(ctx context.Context, p authz.Principal, id, adjustmentID uuid.UUID, reason string) (Adjustment, error) {
	c, basis, err := s.loadWriter(ctx, p, id)
	if err != nil {
		return Adjustment{}, err
	}
	if !allowed(c.Status, scoreStatuses) {
		return Adjustment{}, ErrStatus
	}
	why, err := cleanReason(reason)
	if err != nil {
		return Adjustment{}, err
	}
	list, err := s.store.Adjustments(ctx, c.ID)
	if err != nil {
		return Adjustment{}, err
	}
	at := slices.IndexFunc(list, func(a Adjustment) bool { return a.ID == adjustmentID })
	if at < 0 {
		return Adjustment{}, ErrNotFound
	}
	entrants, err := s.store.Entrants(ctx, c.ID)
	if err != nil {
		return Adjustment{}, err
	}
	for _, e := range entrants {
		// Taking back the decision that put one's own Entrant behind is
		// writing one's own result too.
		if (e.ID == list[at].EntrantID || slices.Contains(list[at].AheadOf, e.ID)) && inEntrant(p, e) {
			return Adjustment{}, ErrOwnEntrant
		}
	}
	return s.store.RevokeAdjustment(ctx, c.ID, adjustmentID, lifecycle.ActorID(p.ID), string(basis), why)
}

func (s *service) Adjustments(ctx context.Context, p authz.Principal, id uuid.UUID) ([]Adjustment, error) {
	c, err := s.load(ctx, p, id, authz.Read, false)
	if err != nil {
		return nil, err
	}
	return s.store.Adjustments(ctx, c.ID)
}
