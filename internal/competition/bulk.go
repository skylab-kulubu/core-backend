package competition

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// MaxScoresPerRequest bounds one SetScores call.
const MaxScoresPerRequest = 500

// AttendanceScope is which of the Event's active Tickets
// AddEntrantsFromAttendance adds.
type AttendanceScope string

const (
	// AttendanceCheckedIn are the ones that came: with a check-in at a live
	// Session, or on an Event with none, with a Venue entry.
	AttendanceCheckedIn AttendanceScope = "checked_in"
	// AttendanceAll are all of them, guests included.
	AttendanceAll AttendanceScope = "all"
)

// AttendanceEntrants is what AddEntrantsFromAttendance did: the new
// Entrants, and how many Tickets of the scope were left out: already in an
// Entrant, a withdrawn or disqualified one included, or of a deleted account.
type AttendanceEntrants struct {
	Added   []Entrant `json:"added"`
	Skipped int       `json:"skipped" example:"3"`
}

// ScoreItem is one Entrant's score in a ScoresInput. ReplacesID is the live
// score the caller saw and means to correct; nil means the caller saw none.
type ScoreItem struct {
	EntrantID  uuid.UUID
	Points     scoring.Points
	ReplacesID *uuid.UUID
}

// ScoresInput sets the manual scores of several Entrants in a Stage, the first
// one on nil, all or none. Reason is the corrections'.
type ScoresInput struct {
	StageID *uuid.UUID
	Items   []ScoreItem
	Reason  string
	// RequestKey is the request's Idempotency-Key: the same author's second
	// write with it in the Competition returns the first one's rows.
	RequestKey string
}

// ManualScores is what the store writes for a ScoresInput, in one
// transaction.
type ManualScores struct {
	CompetitionID uuid.UUID
	StageID       uuid.UUID
	Items         []ScoreItem
	Reason        string
	Actor         *uuid.UUID
	// Basis is the Actor's, as ManualScore's.
	Basis string
	// RequestHash is the digest of the request's Idempotency-Key
	// (ticket.RequestHash), "" without one.
	RequestHash string
}

// ScoreItemError is why the item at Index of a bulk write is refused: what
// SetScore would answer for it alone, or ErrDuplicateEntrant.
type ScoreItemError struct {
	Index int
	Err   error
}

// ScoresError is a refused bulk score write with every item that is in its
// way, in the items' order. Nothing is written.
type ScoresError struct {
	Items []ScoreItemError
}

func (e *ScoresError) Error() string {
	return fmt.Sprintf("competition: %d scores refused, the first (item %d): %v", len(e.Items), e.Items[0].Index, e.Items[0].Err)
}

// scoresError is the ScoresError of errs, one place per item; nil when every
// item passes.
func scoresError(errs []error) error {
	var out ScoresError
	for i, err := range errs {
		if err != nil {
			out.Items = append(out.Items, ScoreItemError{Index: i, Err: err})
		}
	}
	if len(out.Items) == 0 {
		return nil
	}
	return &out
}

// one is the item's write as SetManualScore's. A bulk write never replaces a
// live score its caller did not name, so the reason, which is the whole
// request's, only stands for an item that names one.
func (w ManualScores) one(item ScoreItem) ManualScore {
	in := ManualScore{
		CompetitionID: w.CompetitionID, StageID: w.StageID, EntrantID: item.EntrantID, ReplacesID: item.ReplacesID,
		Points: item.Points, Actor: w.Actor, Basis: w.Basis,
	}
	if item.ReplacesID != nil {
		in.Reason = w.Reason
	}
	return in
}

// live are the live scores of the Stage in the ledger, by Entrant.
func (w ManualScores) live(ledger []Entry) map[uuid.UUID]Entry {
	out := map[uuid.UUID]Entry{}
	for _, row := range ledger {
		if row.isLiveScore(w.StageID) {
			out[row.EntrantID] = row
		}
	}
	return out
}

// check is SetManualScore's decision for the item: its Entrant is active and in
// the Stage, and the live score is the one its caller saw.
func (w ManualScores) check(item ScoreItem, stage Stage, active map[uuid.UUID]bool, live map[uuid.UUID]Entry) error {
	switch {
	case !active[item.EntrantID]:
		return ErrUnknownEntrant
	case !stage.has(item.EntrantID):
		return ErrNotInStage
	}
	current, hasLive := live[item.EntrantID]
	return checkLive(w.one(item), hasLive, func() *Entry { return &current })
}

// checkAll is check for every item (ScoresError).
func (w ManualScores) checkAll(stage Stage, active map[uuid.UUID]bool, live map[uuid.UUID]Entry) error {
	errs := make([]error, len(w.Items))
	for i, item := range w.Items {
		errs[i] = w.check(item, stage, active, live)
	}
	return scoresError(errs)
}

// prior are the rows the same request wrote before, in the items' order, nil
// when it did not. A key its author used for other scores, or with another
// reason for a correction, is ErrIdempotencyConflict.
func (w ManualScores) prior(ledger []Entry) ([]Entry, error) {
	if w.RequestHash == "" {
		return nil, nil
	}
	byID, byEntrant := map[uuid.UUID]Entry{}, map[uuid.UUID]Entry{}
	for _, row := range ledger {
		byID[row.ID] = row
		if row.RequestHash == w.RequestHash && row.RecordedBy != nil && *row.RecordedBy == *w.Actor {
			byEntrant[row.EntrantID] = row
		}
	}
	if len(byEntrant) == 0 {
		return nil, nil
	}
	if len(byEntrant) != len(w.Items) {
		return nil, ErrIdempotencyConflict
	}
	out := make([]Entry, 0, len(w.Items))
	for _, item := range w.Items {
		row, ok := byEntrant[item.EntrantID]
		if !ok || row.StageID != w.StageID || row.Points == nil || *row.Points != item.Points || (row.ReplacesID == nil) != (item.ReplacesID == nil) {
			return nil, ErrIdempotencyConflict
		}
		if item.ReplacesID != nil && (*row.ReplacesID != *item.ReplacesID || byID[*item.ReplacesID].RevokeReason != w.Reason) {
			return nil, ErrIdempotencyConflict
		}
		delete(byEntrant, item.EntrantID) // a second item of the Entrant is another request
		out = append(out, row)
	}
	return out, nil
}

func (s *service) SetScores(ctx context.Context, p authz.Principal, id uuid.UUID, in ScoresInput) ([]Entry, error) {
	c, basis, err := s.loadWriter(ctx, p, id)
	if err != nil {
		return nil, err
	}
	hash, err := ticket.RequestHash(in.RequestKey)
	if err != nil {
		return nil, err
	}
	switch {
	case len(in.Items) == 0:
		return nil, ErrScoreListEmpty
	case len(in.Items) > MaxScoresPerRequest:
		return nil, ErrTooManyScores
	}
	stage, err := stageOf(c, in.StageID)
	if err != nil {
		return nil, err
	}
	actor := lifecycle.ActorID(p.ID)
	if actor == nil {
		hash = "" // a key is its author's
	}
	w := ManualScores{
		CompetitionID: c.ID, StageID: stage.ID, Items: in.Items, Reason: strings.TrimSpace(in.Reason),
		Actor: actor, Basis: string(basis), RequestHash: hash,
	}
	ledger, err := s.store.Entries(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	// As Adjust: the first answer may have been lost and the Competition
	// changed since.
	if prior, err := w.prior(ledger); err != nil || prior != nil {
		return prior, err
	}
	if !allowed(c.Status, scoreStatuses) {
		return nil, ErrStatus
	}
	if stage.Strategy != scoring.SourceManual {
		return nil, ErrStageNotManual
	}
	if utf8.RuneCountInString(w.Reason) > MaxReasonRunes {
		return nil, ErrReasonTooLong
	}
	entrants, err := s.store.Entrants(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	active, own := map[uuid.UUID]bool{}, map[uuid.UUID]bool{}
	for _, e := range entrants {
		active[e.ID] = e.Status == EntrantActive
		own[e.ID] = active[e.ID] && inEntrant(p, e)
	}
	live, seen := w.live(ledger), map[uuid.UUID]bool{}
	errs := make([]error, len(w.Items))
	for i, item := range w.Items {
		switch {
		case seen[item.EntrantID]:
			errs[i] = ErrDuplicateEntrant
		case item.Points > scoring.MaxPoints || item.Points < -scoring.MaxPoints:
			errs[i] = fmt.Errorf("%w: %w", ErrInvalid, scoring.ErrInvalidPoints)
		case own[item.EntrantID]:
			errs[i] = ErrOwnEntrant
		default:
			errs[i] = w.check(item, stage, active, live)
		}
		seen[item.EntrantID] = true
	}
	if err := scoresError(errs); err != nil {
		return nil, err
	}
	return s.store.SetManualScores(ctx, w)
}

func (s *service) AddEntrantsFromAttendance(ctx context.Context, p authz.Principal, id uuid.UUID, scope AttendanceScope) (AttendanceEntrants, error) {
	c, err := s.load(ctx, p, id, authz.Update, false)
	if err != nil {
		return AttendanceEntrants{}, err
	}
	if scope != AttendanceCheckedIn && scope != AttendanceAll {
		return AttendanceEntrants{}, ErrAttendanceScope
	}
	if !allowed(c.Status, entrantStatuses) {
		return AttendanceEntrants{}, ErrStatus
	}
	ids, skipped, err := s.store.AddFromAttendance(ctx, c.ID, c.EventID, scope, lifecycle.ActorID(p.ID))
	if err != nil {
		return AttendanceEntrants{}, err
	}
	added, err := s.entrantsOf(ctx, c.ID, ids)
	return AttendanceEntrants{Added: added, Skipped: skipped}, err
}

// entrantsOf are the Competition's Entrants of ids, in that order.
func (s *service) entrantsOf(ctx context.Context, competitionID uuid.UUID, ids []uuid.UUID) ([]Entrant, error) {
	out := make([]Entrant, 0, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	all, err := s.store.Entrants(ctx, competitionID)
	if err != nil {
		return nil, err
	}
	byID := make(map[uuid.UUID]Entrant, len(all))
	for _, e := range all {
		byID[e.ID] = e
	}
	for _, id := range ids {
		out = append(out, byID[id])
	}
	return out, nil
}
