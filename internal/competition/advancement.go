package competition

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// MaxStages bounds the Stages a Competition has at one time.
const MaxStages = 10

// Rules of an Advancement.
const (
	// AdvanceTopN takes every place from the first to N; Entrants that share
	// the last of them advance together.
	AdvanceTopN = "top_n"
	// AdvanceThreshold takes who has at least Threshold.
	AdvanceThreshold = "threshold"
	// AdvanceManual takes the Entrants the organizer names.
	AdvanceManual = "manual"
)

const (
	ErrTooManyStages     InvalidReason = "too_many_stages"
	ErrAdvanceRule       InvalidReason = "advance_rule_invalid"
	ErrAdvanceN          InvalidReason = "advance_n_invalid"
	ErrAdvanceThreshold  InvalidReason = "advance_threshold_invalid"
	ErrAdvanceNoEntrants InvalidReason = "advance_entrants_required"
	// ErrNotInStage is a score, verdict, adjustment or advancement of an
	// Entrant that did not advance to the Stage.
	ErrNotInStage InvalidReason = "entrant_not_in_stage"
)

var (
	// ErrStageOverlap is a Stage that starts before one ahead of it ends.
	ErrStageOverlap = errors.New("competition: the stages overlap")
	// ErrFirstStage refuses to archive the first Stage.
	ErrFirstStage = errors.New("competition: the first stage stays")
	// ErrStageHasWeight refuses to archive a Stage that is part of a weighted
	// sum.
	ErrStageHasWeight = errors.New("competition: the stage has a weight in the result")
	// ErrLastStage is an advancement from the last Stage.
	ErrLastStage = errors.New("competition: there is no next stage")
	// ErrAdvanced is a second advancement from a Stage, or a change that the
	// one there is stands in the way of.
	ErrAdvanced = errors.New("competition: the stage has an advancement")
	// ErrNobodyAdvances is a rule that nobody in the Stage meets.
	ErrNobodyAdvances = errors.New("competition: nobody advances")
	// ErrAdvanceChanged is an advancement whose caller saw other Entrants meet
	// the rule than do now. Nothing is written.
	ErrAdvanceChanged = errors.New("competition: who advances changed")
)

// AdvanceChangedError is ErrAdvanceChanged with the Entrants that meet the
// rule now.
type AdvanceChangedError struct {
	EntrantIDs []uuid.UUID
}

func (e *AdvanceChangedError) Error() string { return ErrAdvanceChanged.Error() }

func (e *AdvanceChangedError) Is(target error) bool { return target == ErrAdvanceChanged }

// Advancement is who went from a Stage to the next one. It is a ledger row:
// what changes in the Stage later does not change it, and it is taken back,
// never edited. A Stage has one live Advancement at most.
type Advancement struct {
	ID            uuid.UUID `json:"id"`
	CompetitionID uuid.UUID `json:"competitionId"`
	StageID       uuid.UUID `json:"stageId"`
	ToStageID     uuid.UUID `json:"toStageId"`
	Rule          string    `json:"rule" enums:"top_n,threshold,manual" example:"top_n"`
	// N is top_n's last place, Threshold threshold's lowest score.
	N         *int            `json:"n,omitempty" example:"10"`
	Threshold *scoring.Points `json:"threshold,omitempty" swaggertype:"number" example:"200"`
	// EntrantIDs are who advanced: by the Stage's ranking then, a manual rule's
	// as the organizer named them, and by name for whoever may not see the
	// Stage's table (ErrCompetesHere, ErrJudgesHere).
	EntrantIDs []uuid.UUID `json:"entrantIds"`
	Reason     string      `json:"reason" example:"İlk 10 finale kaldı"`
	RecordedAt time.Time   `json:"recordedAt"`
	RecordedBy *uuid.UUID  `json:"recordedBy,omitempty"`
	// Basis is what the writer's right rested on, as an Entry's.
	Basis        string     `json:"basis,omitempty" example:"leader"`
	RevokedAt    *time.Time `json:"revokedAt,omitempty"`
	RevokedBy    *uuid.UUID `json:"revokedBy,omitempty"`
	RevokeReason string     `json:"revokeReason,omitempty"`
	RevokedBasis string     `json:"revokedBasis,omitempty"`
	// Outdated is whether the rule would take others now, since a score, a
	// setting or an Entrant's status changed; false for a manual one and for
	// one taken back, and absent for whoever may not see the Stage's table.
	Outdated *bool `json:"outdated,omitempty"`
}

// AdvanceInput takes Entrants from a Stage to the next one.
type AdvanceInput struct {
	Rule      string
	N         *int
	Threshold *scoring.Points
	// EntrantIDs are a manual rule's; of the others, whom the caller saw meet
	// the rule: ErrAdvanceChanged when they are others now, nil without a
	// check.
	EntrantIDs []uuid.UUID
	Reason     string
}

// AddStageInput is a new Stage, which comes after the ones there are.
type AddStageInput struct {
	// ID is the client's id for the new Stage, nil without one: a repeat with
	// it finds the Stage it added.
	ID   *uuid.UUID
	Name string
	// Strategy is "" for typed in scores.
	Strategy         string
	Config           []byte
	StartsAt, EndsAt *time.Time
}

// StagesWrite is what a change of a Competition's Stages writes, with its row
// in the lifecycle record; nothing without a Kind. It is one of its parts.
type StagesWrite struct {
	Add     *Stage
	Archive *uuid.UUID
	// Composite is the new rule, with every Stage's Weight.
	Composite *Composite
	Weights   map[uuid.UUID]scoring.Points
	Advance   *Advancement
	// Revoke is the live Advancement as it is taken back.
	Revoke *Advancement

	Kind audit.Kind
	Data audit.Data
}

// StagesChange decides a StagesWrite on the Competition with its Stages, its
// ledger and its Advancements, revoked ones included, as they are while the
// store holds the Competition alone.
type StagesChange func(c Competition, l stageLedger, past []Advancement) (StagesWrite, error)

// on is c with the Stages and the Composite that w writes.
func (w StagesWrite) on(c Competition) Competition {
	c.Stages = slices.Clone(c.Stages)
	if w.Add != nil {
		c.Stages = append(c.Stages, *w.Add)
	}
	if w.Archive != nil {
		c.Stages = slices.DeleteFunc(c.Stages, func(st Stage) bool { return st.ID == *w.Archive })
	}
	if w.Composite != nil {
		c.Composite = w.Composite
	}
	return c
}

// has reports whether the Entrant is in the Stage: everyone is in the first
// one, in a later one who advanced to it. Whether the Entrant is active is
// another question.
func (st Stage) has(entrantID uuid.UUID) bool { return st.Position <= 1 || st.advanced[entrantID] }

// liveAt reports whether a counts at t, now for the zero time.
func (a Advancement) liveAt(t time.Time) bool {
	if t.IsZero() {
		return a.RevokedAt == nil
	}
	return !a.RecordedAt.After(t) && (a.RevokedAt == nil || a.RevokedAt.After(t))
}

// shownStage is the Stage whose table is shown outside the organizers' screens:
// the last one somebody advanced to, the first before that. Its own visibility
// and freeze say who sees it. An Advancement written after the Stage's table
// stopped moving (tableEnds) does not show it, since nobody is in that table:
// the one before stays.
func (c Competition) shownStage() Stage {
	for _, st := range slices.Backward(c.Stages[1:]) {
		ends := c.tableEnds(st)
		if slices.ContainsFunc(st.into, func(a Advancement) bool { return a.liveAt(ends) }) {
			return st
		}
	}
	return c.Stages[0]
}

// markOutside says of each of several Stages whether its dates go outside the
// Event's, which is no error: the organizer should see it.
func (c *Competition) markOutside(starts, ends *time.Time) {
	c.eventStarts, c.eventEnds = starts, ends
	if len(c.Stages) < 2 {
		return
	}
	for i := range c.Stages {
		st := &c.Stages[i]
		outside := func(t *time.Time) bool {
			return t != nil && (starts != nil && t.Before(*starts) || ends != nil && t.After(*ends))
		}
		st.OutsideEvent = outside(st.StartsAt) || outside(st.EndsAt)
	}
}

// inOrder is ErrStageOverlap when a Stage starts before one ahead of it ends.
// A Stage with one of its dates is only that moment; one without any is left
// out.
func inOrder(stages []Stage) error {
	var after *time.Time
	for _, st := range stages {
		from, to := st.StartsAt, st.EndsAt
		if from == nil {
			from = to
		}
		if to == nil {
			to = from
		}
		if from == nil {
			continue
		}
		if after != nil && from.Before(*after) {
			return ErrStageOverlap
		}
		after = to
	}
	return nil
}

// advancedTo are the Entrants in the Stage by the Advancements live at t, or
// now for the zero time.
func advancedTo(stageID uuid.UUID, list []Advancement, t time.Time) map[uuid.UUID]bool {
	var out map[uuid.UUID]bool
	for _, a := range list {
		if a.ToStageID == stageID && a.liveAt(t) {
			out = make(map[uuid.UUID]bool, len(a.EntrantIDs))
			for _, id := range a.EntrantIDs {
				out[id] = true
			}
		}
	}
	return out
}

// meets are the Entrants of the Stage that meet a top_n or threshold rule, in
// its ranking's order.
func (l stageLedger) meets(stage Stage, a Advancement) ([]uuid.UUID, error) {
	ranked, err := l.rank(stage)
	if err != nil {
		return nil, err
	}
	out := []uuid.UUID{}
	for _, r := range ranked {
		if a.Rule == AdvanceTopN && r.Rank <= *a.N || a.Rule == AdvanceThreshold && r.Score >= *a.Threshold {
			out = append(out, r.EntrantID)
		}
	}
	return out, nil
}

// check is whether the rule has what it needs and nothing else.
func (in AdvanceInput) check() error {
	switch {
	case !slices.Contains([]string{AdvanceTopN, AdvanceThreshold, AdvanceManual}, in.Rule):
		return ErrAdvanceRule
	case (in.Rule == AdvanceTopN) != (in.N != nil), in.N != nil && (*in.N < 1 || *in.N > MaxAwardRank):
		return ErrAdvanceN
	case (in.Rule == AdvanceThreshold) != (in.Threshold != nil):
		return ErrAdvanceThreshold
	case in.Rule == AdvanceManual && len(in.EntrantIDs) == 0:
		return ErrAdvanceNoEntrants
	}
	return nil
}

// picked are a manual rule's Entrants, each once: active ones of the Stage,
// with a score or without. Nobody picks an Entrant they are in.
func (in AdvanceInput) picked(p authz.Principal, stage Stage, entrants []Entrant) ([]uuid.UUID, error) {
	out := []uuid.UUID{}
	for _, id := range in.EntrantIDs {
		at := slices.IndexFunc(entrants, func(e Entrant) bool { return e.ID == id })
		switch {
		case slices.Contains(out, id):
			return nil, ErrDuplicateEntrant
		case at < 0 || entrants[at].Status != EntrantActive:
			return nil, ErrUnknownEntrant
		case !stage.has(id):
			return nil, ErrNotInStage
		case inEntrant(p, entrants[at]):
			return nil, ErrOwnEntrant
		}
		out = append(out, id)
	}
	return out, nil
}

// optionalReason is a reason only some changes need.
func optionalReason(raw string) (string, error) {
	reason := strings.TrimSpace(raw)
	if utf8.RuneCountInString(reason) > MaxReasonRunes {
		return "", ErrReasonTooLong
	}
	return reason, nil
}

// changeStages writes change with the caller's right to the Competition, while
// its status is one of in, and returns the Competition after it.
func (s *service) changeStages(ctx context.Context, p authz.Principal, id uuid.UUID, in []Status,
	change func(c Competition, l stageLedger, past []Advancement, by audit.Actor) (StagesWrite, error)) (Competition, error) {
	c, by, err := s.loadToChange(ctx, p, id, authz.Update, false)
	if err != nil {
		return Competition{}, err
	}
	if err := s.store.ChangeStages(ctx, c.ID, by, func(now Competition, l stageLedger, past []Advancement) (StagesWrite, error) {
		if !allowed(now.Status, in) {
			return StagesWrite{}, ErrStatus
		}
		w, err := change(now, l, past, by)
		if err != nil {
			return StagesWrite{}, err
		}
		return w, now.staysInSeries(w.on(now))
	}); err != nil {
		return Competition{}, err
	}
	updated, err := s.store.Get(ctx, c.ID)
	return s.answer(ctx, c, updated, err)
}

func (s *service) AddStage(ctx context.Context, p authz.Principal, id uuid.UUID, in AddStageInput) (Competition, error) {
	name, err := cleanName(in.Name)
	if err != nil {
		return Competition{}, err
	}
	st := Stage{ID: uuid.New(), CompetitionID: id, Name: name, Strategy: in.Strategy, Config: configOf(in.Config), ConfigVersion: 1, Visibility: VisibilityHidden}
	if in.ID != nil {
		if st.ID = *in.ID; st.ID == uuid.Nil {
			return Competition{}, ErrInvalid
		}
	}
	if st.Strategy == "" {
		st.Strategy = scoring.SourceManual
	}
	if in.StartsAt != nil {
		st.StartsAt = new(momentOf(*in.StartsAt))
	}
	if in.EndsAt != nil {
		st.EndsAt = new(momentOf(*in.EndsAt))
	}
	if !slices.Contains(s.Strategies(), st.Strategy) {
		return Competition{}, &SettingError{Reason: ErrStrategyUnknown, Fields: []string{"strategy"}}
	}
	if err := st.check(nil); err != nil {
		return Competition{}, err
	}
	return s.changeStages(ctx, p, id, entrantStatuses, func(c Competition, _ stageLedger, _ []Advancement, _ audit.Actor) (StagesWrite, error) {
		if _, err := c.stageAt(st.ID); err == nil {
			// The same request again.
			return StagesWrite{}, nil
		}
		if len(c.Stages) >= MaxStages {
			return StagesWrite{}, ErrTooManyStages
		}
		if c.composite().Kind == scoring.WeightedSum {
			st.Weight = new(scoring.Points(0))
		}
		st.Position = len(c.Stages) + 1
		stages := append(slices.Clone(c.Stages), st)
		if err := inOrder(stages); err != nil {
			return StagesWrite{}, err
		}
		if err := c.composite().check(stages); err != nil {
			return StagesWrite{}, err
		}
		return StagesWrite{Add: &st, Kind: audit.StageAdded, Data: audit.Data{StageID: &st.ID, Stage: st.Name}}, nil
	})
}

func (s *service) ArchiveStage(ctx context.Context, p authz.Principal, id, stageID uuid.UUID, reason string) (Competition, error) {
	reason, err := optionalReason(reason)
	if err != nil {
		return Competition{}, err
	}
	return s.changeStages(ctx, p, id, scoreStatuses, func(c Competition, l stageLedger, past []Advancement, _ audit.Actor) (StagesWrite, error) {
		at, err := c.stageAt(stageID)
		if err != nil {
			return StagesWrite{}, err
		}
		st := c.Stages[at]
		switch {
		case at == 0:
			return StagesWrite{}, ErrFirstStage
		case slices.ContainsFunc(past, func(a Advancement) bool {
			return a.RevokedAt == nil && (a.StageID == stageID || a.ToStageID == stageID)
		}):
			return StagesWrite{}, ErrAdvanced
		// With two Stages left the other one decides alone.
		case len(c.Stages) > 2 && st.Weight != nil && *st.Weight > 0:
			return StagesWrite{}, ErrStageHasWeight
		case reason == "" && rescoreNeedsReason(c.Status, st, l):
			return StagesWrite{}, ErrReasonRequired
		}
		out := StagesWrite{Archive: &stageID, Kind: audit.StageArchived, Data: audit.Data{StageID: &stageID, Stage: st.Name, Reason: reason}}
		if len(c.Stages) == 2 {
			out.Composite = &Composite{Kind: scoring.LastStage}
		}
		return out, nil
	})
}

// stageAt is the index of the Competition's Stage, ErrStageNotFound without it.
func (c Competition) stageAt(stageID uuid.UUID) (int, error) {
	at := slices.IndexFunc(c.Stages, func(st Stage) bool { return st.ID == stageID })
	if at < 0 {
		return 0, ErrStageNotFound
	}
	return at, nil
}

func (s *service) Advance(ctx context.Context, p authz.Principal, id, stageID uuid.UUID, in AdvanceInput) (Advancement, error) {
	if err := in.check(); err != nil {
		return Advancement{}, err
	}
	reason, err := cleanReason(in.Reason)
	if err != nil {
		return Advancement{}, err
	}
	if in.Rule != AdvanceManual {
		// The answer, a refusal too, says who is ahead in the Stage.
		c, _, err := s.loadToChange(ctx, p, id, authz.Update, false)
		if err != nil {
			return Advancement{}, err
		}
		at, err := c.stageAt(stageID)
		if err == nil {
			err = s.seesJudged(ctx, p, c, c.Stages[at])
		}
		if err != nil {
			return Advancement{}, err
		}
	}
	made := uuid.New()
	c, err := s.changeStages(ctx, p, id, scoreStatuses, func(c Competition, l stageLedger, past []Advancement, by audit.Actor) (StagesWrite, error) {
		at, err := c.stageAt(stageID)
		if err != nil {
			return StagesWrite{}, err
		}
		if at == len(c.Stages)-1 {
			return StagesWrite{}, ErrLastStage
		}
		if slices.ContainsFunc(past, func(a Advancement) bool { return a.RevokedAt == nil && a.StageID == stageID }) {
			return StagesWrite{}, ErrAdvanced
		}
		stage, next := c.Stages[at], c.Stages[at+1]
		a := Advancement{
			ID: made, CompetitionID: c.ID, StageID: stage.ID, ToStageID: next.ID, Rule: in.Rule, N: in.N, Threshold: in.Threshold,
			Reason: reason, RecordedBy: by.ID, Basis: by.Basis,
		}
		if in.Rule == AdvanceManual {
			a.EntrantIDs, err = in.picked(p, stage, l.entrants)
		} else {
			a.EntrantIDs, err = l.meets(stage, a)
		}
		switch {
		case err != nil:
			return StagesWrite{}, err
		case in.EntrantIDs != nil && !sameEntrants(a.EntrantIDs, in.EntrantIDs):
			return StagesWrite{}, &AdvanceChangedError{EntrantIDs: a.EntrantIDs}
		case len(a.EntrantIDs) == 0:
			return StagesWrite{}, ErrNobodyAdvances
		}
		return StagesWrite{Advance: &a, Kind: audit.StageAdvanced, Data: audit.Data{
			StageID: &stage.ID, Stage: stage.Name, AdvancementID: &made, Entrants: len(a.EntrantIDs), Reason: reason,
		}}, nil
	})
	if err != nil {
		return Advancement{}, err
	}
	return s.advancement(ctx, p, c, made)
}

func (s *service) RevokeAdvancement(ctx context.Context, p authz.Principal, id, advancementID uuid.UUID, reason string) (Advancement, error) {
	reason, err := cleanReason(reason)
	if err != nil {
		return Advancement{}, err
	}
	c, err := s.changeStages(ctx, p, id, scoreStatuses, func(c Competition, _ stageLedger, past []Advancement, by audit.Actor) (StagesWrite, error) {
		at := slices.IndexFunc(past, func(a Advancement) bool { return a.ID == advancementID })
		if at < 0 {
			return StagesWrite{}, ErrNotFound
		}
		a := past[at]
		switch {
		case a.RevokedAt != nil:
			return StagesWrite{}, ErrConflict
		// Whoever went further came through this one: the last is taken back
		// first.
		case slices.ContainsFunc(past, func(next Advancement) bool { return next.RevokedAt == nil && next.StageID == a.ToStageID }):
			return StagesWrite{}, ErrAdvanced
		}
		a.RevokedBy, a.RevokeReason, a.RevokedBasis = by.ID, reason, by.Basis
		data := audit.Data{StageID: &a.StageID, AdvancementID: &a.ID, Entrants: len(a.EntrantIDs), Reason: reason}
		if from, err := c.stageAt(a.StageID); err == nil {
			data.Stage = c.Stages[from].Name
		}
		return StagesWrite{Revoke: &a, Kind: audit.AdvancementRevoked, Data: data}, nil
	})
	if err != nil {
		return Advancement{}, err
	}
	return s.advancement(ctx, p, c, advancementID)
}

func (s *service) advancement(ctx context.Context, p authz.Principal, c Competition, id uuid.UUID) (Advancement, error) {
	list, err := s.advancements(ctx, p, c)
	if err != nil {
		return Advancement{}, err
	}
	at := slices.IndexFunc(list, func(a Advancement) bool { return a.ID == id })
	if at < 0 {
		return Advancement{}, ErrNotFound
	}
	return list[at], nil
}

func (s *service) Advancements(ctx context.Context, p authz.Principal, id uuid.UUID) ([]Advancement, error) {
	c, err := s.load(ctx, p, id, authz.Read, false)
	if err != nil {
		return nil, err
	}
	return s.advancements(ctx, p, c)
}

// advancements are c's as the caller reads them, with Outdated as it is now.
func (s *service) advancements(ctx context.Context, p authz.Principal, c Competition) ([]Advancement, error) {
	list, err := s.store.Advancements(ctx, c.ID)
	if err != nil || len(list) == 0 {
		return list, err
	}
	l, err := s.ledger(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	past, err := s.store.Past(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	name := map[uuid.UUID]string{}
	for _, e := range l.entrants {
		name[e.ID] = e.DisplayName
	}
	for i := range list {
		a := &list[i]
		// An archived Stage is not here to ask: judges may have scored it.
		stage := Stage{ID: a.StageID, Strategy: scoring.StrategyRubric}
		at, archived := c.stageAt(a.StageID)
		if archived == nil {
			stage = c.Stages[at]
		}
		then, _ := past.at(stage, stageLedger{}, a.RecordedAt)
		closed, err := s.keepsJudged(ctx, p, c, stage, then)
		if err != nil {
			return nil, err
		}
		if closed {
			a.EntrantIDs = slices.SortedFunc(slices.Values(a.EntrantIDs), func(x, y uuid.UUID) int {
				return cmp.Or(cmp.Compare(name[x], name[y]), cmp.Compare(x.String(), y.String()))
			})
			continue
		}
		a.Outdated = new(false)
		if a.RevokedAt != nil || a.Rule == AdvanceManual || archived != nil {
			continue
		}
		now, err := l.meets(stage, *a)
		if err != nil {
			return nil, err
		}
		*a.Outdated = !sameEntrants(now, a.EntrantIDs)
	}
	return list, nil
}
