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
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// Kinds of an Adjustment.
const (
	// AdjustmentPenalty takes its points off the Entrant's score.
	AdjustmentPenalty = "penalty"
	// AdjustmentBonus adds its points.
	AdjustmentBonus = "bonus"
	// AdjustmentHint takes off what a hint cost the Entrant that opened it
	// (Flags.OpenHint). No organizer writes one.
	AdjustmentHint = "hint"
	// AdjustmentTiebreak is a decision made outside the contest: the
	// Entrant ranks ahead of the ones it was tied with (AheadOf), until
	// somebody else reaches the tie.
	AdjustmentTiebreak = "tiebreak"
)

// Adjustment is an organizer's correction of an Entrant's result with its
// reason, or what a hint cost it. It is a ledger row: only revoked, never edited or deleted.
type Adjustment struct {
	ID            uuid.UUID `json:"id"`
	CompetitionID uuid.UUID `json:"competitionId"`
	StageID       uuid.UUID `json:"stageId"`
	EntrantID     uuid.UUID `json:"entrantId"`
	Kind          string    `json:"kind"`
	// Points is what a penalty or a hint takes off or a bonus adds, always
	// positive; absent on a tiebreak.
	Points *scoring.Points `json:"points,omitempty"`
	// AheadOf are the Entrants a tiebreak puts its Entrant ahead of: the
	// ones it shared its rank with when it was written. Later it orders
	// only those of them still tied with it, and nobody while there is
	// anyone else in the tie.
	AheadOf []uuid.UUID `json:"aheadOf,omitempty"`
	// Lapsed is whether a tiebreak that is not revoked no longer counts,
	// though Entrants it decided between are still tied: somebody else
	// reached the tie, or a later tiebreak replaced it. It is computed on
	// every read, so it goes when they are gone. Always false on the others,
	// and absent in a Stage whose table the caller may not see
	// (ErrCompetesHere, ErrJudgesHere): it says who is tied.
	Lapsed       *bool      `json:"lapsed,omitempty"`
	Reason       string     `json:"reason"`
	OccurredAt   time.Time  `json:"occurredAt"`
	RecordedAt   time.Time  `json:"recordedAt"`
	RecordedBy   *uuid.UUID `json:"recordedBy,omitempty"`
	Basis        string     `json:"basis,omitempty"`
	RevokedAt    *time.Time `json:"revokedAt,omitempty"`
	RevokedBy    *uuid.UUID `json:"revokedBy,omitempty"`
	RevokeReason string     `json:"revokeReason,omitempty"`
	RevokedBasis string     `json:"revokedBasis,omitempty"`

	// hintOf is the Item whose hint a hint's paid for, nil on the others.
	hintOf *uuid.UUID
}

// AdjustmentInput is a new Adjustment in a Stage (the first one when StageID
// is nil). Points is a penalty's or a bonus's, nil for a tiebreak.
type AdjustmentInput struct {
	EntrantID uuid.UUID
	StageID   *uuid.UUID
	Kind      string
	Points    *scoring.Points
	Reason    string
	// SeenAheadOf are the Entrants the caller saw tied with a tiebreak's,
	// in any order; nil when it does not say.
	SeenAheadOf []uuid.UUID
	// RequestKey is the request's Idempotency-Key: the same author's second
	// write with it in the Competition returns the first one's row.
	RequestKey string
}

// AdjustmentWrite is a new ledger row and what its write depends on.
type AdjustmentWrite struct {
	Adjustment
	// RequestHash is the digest of the request's Idempotency-Key
	// (ticket.RequestHash), "" without one.
	RequestHash string
	// SeenAheadOf is AdjustmentInput's.
	SeenAheadOf []uuid.UUID
}

// stageLedger is everything a Stage's standings are computed from.
type stageLedger struct {
	entrants    []Entrant
	entries     []Entry
	adjustments []Adjustment
	awards      []Award
	judged      []JudgedScore
	predictions []Prediction
	// private is whether the predictions rank by their private scores: for the
	// organizers and the result alone. A ledger as it is read ranks them by the
	// public ones.
	private bool
}

// organizers is l as the organizers' table and the result read it.
func (l stageLedger) organizers() stageLedger {
	l.private = true
	return l
}

// predicted reports whether the Stage has a prediction, scored or queued. One
// that failed has no score a change could make another.
func (l stageLedger) predicted(stageID uuid.UUID) bool {
	return slices.ContainsFunc(l.predictions, func(sent Prediction) bool { return sent.stageID == stageID && sent.State != PredictionFailed })
}

// rank computes the Stage's live ranking: the active Entrants with a score,
// what is revoked left out.
func (l stageLedger) rank(stage Stage) ([]scoring.Ranked, error) {
	standings, chain, err := l.standings(stage)
	if err != nil {
		return nil, err
	}
	decisions, _ := l.decisions(stage)
	return scoring.Rank(standings, chain, decisions), nil
}

// decisions are the Stage's live tiebreaks in the order they were written,
// with their ids.
func (l stageLedger) decisions(stage Stage) (out []scoring.TieDecision, ids []uuid.UUID) {
	for _, a := range l.adjustments {
		if a.StageID == stage.ID && a.RevokedAt == nil && a.Kind == AdjustmentTiebreak {
			out, ids = append(out, scoring.TieDecision{Winner: a.EntrantID, Over: a.AheadOf}), append(ids, a.ID)
		}
	}
	return out, ids
}

// lapsed are the Stage's live tiebreaks that no longer count
// (Adjustment.Lapsed).
func (l stageLedger) lapsed(stage Stage) (map[uuid.UUID]bool, error) {
	decisions, ids := l.decisions(stage)
	if len(decisions) == 0 {
		return nil, nil
	}
	standings, chain, err := l.standings(stage)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]bool{}
	for i, lapsed := range scoring.Lapsed(standings, chain, decisions) {
		out[ids[i]] = lapsed
	}
	return out, nil
}

// standings are the Stage's active Entrants' scores in it and the chain that
// breaks equal ones, before any tiebreak.
func (l stageLedger) standings(stage Stage) ([]scoring.Standing, []scoring.TieRule, error) {
	strategy, ok := scoring.Lookup(stage.Strategy)
	if !ok {
		return nil, nil, fmt.Errorf("competition: stage %s has unknown strategy %q", stage.ID, stage.Strategy)
	}
	chain, err := strategy.TieChain(stage.Config)
	if err != nil {
		return nil, nil, err
	}
	in := scoring.Input{Config: stage.Config, Items: stage.liveItems(), Private: l.private}
	if stage.StartsAt != nil {
		in.StartsAt = *stage.StartsAt
	}
	for _, e := range l.entrants {
		if e.Status == EntrantActive && stage.has(e.ID) {
			in.Entrants = append(in.Entrants, e.ID)
		}
	}
	for _, row := range l.entries {
		if row.StageID != stage.ID || row.RevokedAt != nil || row.Points == nil && row.Verdict == "" {
			continue
		}
		entry := scoring.Entry{EntrantID: row.EntrantID, Source: row.Source, OccurredAt: row.OccurredAt, Verdict: row.Verdict, Subtasks: row.Subtasks}
		if row.Points != nil {
			entry.Value = *row.Points
		}
		if row.ExternalRank != nil {
			entry.ExternalRank = *row.ExternalRank
		}
		if row.ItemID != nil {
			entry.ItemID = *row.ItemID
		}
		in.Entries = append(in.Entries, entry)
	}
	for _, a := range l.adjustments {
		if !stage.takes(a) || a.Kind == AdjustmentTiebreak {
			continue
		}
		in.Adjustments = append(in.Adjustments, scoring.Adjustment{
			EntrantID: a.EntrantID, Value: a.effect(), OccurredAt: a.OccurredAt,
		})
	}
	for _, given := range l.judged {
		if given.StageID == stage.ID && given.RevokedAt == nil {
			in.Judged = append(in.Judged, given.JudgeScore)
		}
	}
	for _, sent := range l.predictions {
		if sent.stageID == stage.ID && sent.State == PredictionScored {
			in.Predictions = append(in.Predictions, scoring.Prediction{
				EntrantID: sent.EntrantID, Public: *sent.PublicScore, Private: *sent.PrivateScore, SubmittedAt: sent.SubmittedAt, Final: sent.Final,
			})
		}
	}
	standings, err := strategy.Standings(in)
	return standings, chain, err
}

// takes reports whether the adjustment is the Stage's and counts: it is not
// revoked, nor what a hint of an archived Item cost.
func (st Stage) takes(a Adjustment) bool {
	if a.StageID != st.ID || a.RevokedAt != nil {
		return false
	}
	if a.hintOf == nil {
		return true
	}
	_, err := st.liveItem(*a.hintOf)
	return err == nil
}

// effect is what the adjustment does to the score: a penalty's and a hint's
// points taken off, a bonus's added, nothing for a tiebreak.
func (a Adjustment) effect() scoring.Points {
	switch {
	case a.Points == nil:
		return 0
	case a.Kind == AdjustmentPenalty || a.Kind == AdjustmentHint:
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

// decideOver is whom a tiebreak for the Entrant decides over: the ones it is
// tied with, *TieChangedError when the caller saw others.
func (l stageLedger) decideOver(stage Stage, entrantID uuid.UUID, seen []uuid.UUID) ([]uuid.UUID, error) {
	tied, err := l.tiedWith(stage, entrantID)
	if err != nil || seen == nil {
		return tied, err
	}
	if !sameEntrants(tied, seen) {
		return nil, &TieChangedError{AheadOf: tied}
	}
	return tied, nil
}

// sameEntrants reports whether a and b name the same Entrants, in any order.
func sameEntrants(a, b []uuid.UUID) bool {
	return !slices.ContainsFunc(a, func(id uuid.UUID) bool { return !slices.Contains(b, id) }) &&
		!slices.ContainsFunc(b, func(id uuid.UUID) bool { return !slices.Contains(a, id) })
}

// repeats reports whether in asks for the row a already is. A tiebreak that
// does not say whom its caller saw is for whoever a decided over.
func (in AdjustmentInput) repeats(c Competition, a Adjustment) bool {
	stage, err := stageOf(c, in.StageID)
	if err != nil {
		return false
	}
	reason, err := cleanReason(in.Reason)
	if err != nil {
		return false
	}
	samePoints := (in.Points == nil) == (a.Points == nil) && (in.Points == nil || *in.Points == *a.Points)
	sameTie := in.SeenAheadOf == nil || sameEntrants(a.AheadOf, in.SeenAheadOf)
	return a.StageID == stage.ID && a.EntrantID == in.EntrantID && a.Kind == in.Kind && samePoints && sameTie && a.Reason == reason
}

func (s *service) Adjust(ctx context.Context, p authz.Principal, id uuid.UUID, in AdjustmentInput) (Adjustment, error) {
	c, basis, err := s.loadWriter(ctx, p, id)
	if err != nil {
		return Adjustment{}, err
	}
	hash, err := ticket.RequestHash(in.RequestKey)
	if err != nil {
		return Adjustment{}, err
	}
	actor := lifecycle.ActorID(p.ID)
	if actor == nil {
		hash = "" // a key is its author's
	}
	// The first answer may have been lost, and the Competition or the
	// Entrant changed since: a repeated request gets its row before any
	// check of them.
	if hash != "" {
		prior, found, err := s.store.AdjustmentByRequest(ctx, c.ID, *actor, hash)
		if err != nil {
			return Adjustment{}, err
		}
		if found {
			if !in.repeats(c, prior) {
				return Adjustment{}, ErrIdempotencyConflict
			}
			return s.markLapsed(ctx, p, c, prior)
		}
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
	if in.Kind != AdjustmentTiebreak && in.SeenAheadOf != nil {
		return Adjustment{}, ErrAheadOfNotTiebreak
	}
	reason, err := cleanReason(in.Reason)
	if err != nil {
		return Adjustment{}, err
	}
	if in.Kind == AdjustmentTiebreak {
		// The answer, a refusal too, says who is tied in the Stage.
		if err := s.seesJudged(ctx, p, c, stage); err != nil {
			return Adjustment{}, err
		}
	}
	entrants, err := s.store.Entrants(ctx, c.ID)
	if err != nil {
		return Adjustment{}, err
	}
	at := slices.IndexFunc(entrants, func(e Entrant) bool { return e.ID == in.EntrantID })
	if at < 0 {
		return Adjustment{}, ErrUnknownEntrant
	}
	if entrants[at].Status != EntrantActive {
		return Adjustment{}, ErrEntrantStatus
	}
	if inEntrant(p, entrants[at]) {
		return Adjustment{}, ErrOwnEntrant
	}
	written, err := s.store.AddAdjustment(ctx, stage, AdjustmentWrite{
		Adjustment: Adjustment{
			CompetitionID: c.ID, StageID: stage.ID, EntrantID: in.EntrantID, Kind: in.Kind, Points: in.Points,
			Reason: reason, RecordedBy: actor, Basis: string(basis),
		},
		RequestHash: hash, SeenAheadOf: in.SeenAheadOf,
	})
	if err != nil {
		return Adjustment{}, err
	}
	// The same key at the same time, for something else.
	if !in.repeats(c, written) {
		return Adjustment{}, ErrIdempotencyConflict
	}
	written.Lapsed = new(false)
	return written, nil
}

// markLapsed is the adjustment with Lapsed as it is now.
func (s *service) markLapsed(ctx context.Context, p authz.Principal, c Competition, a Adjustment) (Adjustment, error) {
	a.Lapsed = new(false)
	if a.Kind != AdjustmentTiebreak || a.RevokedAt != nil {
		return a, nil
	}
	list, err := s.adjustments(ctx, p, c)
	if err != nil {
		return Adjustment{}, err
	}
	if at := slices.IndexFunc(list, func(one Adjustment) bool { return one.ID == a.ID }); at >= 0 {
		return list[at], nil
	}
	return a, nil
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
	revoked, err := s.store.RevokeAdjustment(ctx, c.ID, adjustmentID, lifecycle.ActorID(p.ID), string(basis), why)
	revoked.Lapsed = new(false)
	return revoked, err
}

func (s *service) Adjustments(ctx context.Context, p authz.Principal, id uuid.UUID) ([]Adjustment, error) {
	c, err := s.load(ctx, p, id, authz.Read, false)
	if err != nil {
		return nil, err
	}
	return s.adjustments(ctx, p, c)
}

// adjustments are c's as the caller reads them, with Lapsed as it is now.
func (s *service) adjustments(ctx context.Context, p authz.Principal, c Competition) ([]Adjustment, error) {
	l, err := s.ledger(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	for i := range l.adjustments {
		l.adjustments[i].Lapsed = new(false)
	}
	for _, stage := range c.Stages {
		closed, err := s.keepsJudged(ctx, p, c, stage)
		if err != nil {
			return nil, err
		}
		lapsed, err := l.lapsed(stage)
		if err != nil {
			return nil, err
		}
		for i := range l.adjustments {
			switch a := &l.adjustments[i]; {
			case a.StageID != stage.ID:
			case closed:
				a.Lapsed = nil
			default:
				*a.Lapsed = lapsed[a.ID]
			}
		}
	}
	return l.adjustments, nil
}
