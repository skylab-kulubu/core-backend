package competition

import (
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
	"github.com/skylab-kulubu/core-backend/internal/event"
)

// Tasks an Entrant solves by finding their flag (docs/competition-flags.md):
// the Items of a Stage the ctf strategy scores. A right flag is an accepted
// verdict in the ledger, what a hint cost an Adjustment.

// Types of a Flag.
const (
	// FlagStatic is a text.
	FlagStatic = "static"
	// FlagRegex is a pattern all of a flag has to match.
	FlagRegex = "regex"
)

// Limits of a task's flags and hints.
const (
	MaxFlags     = 10
	MaxFlagRunes = 500
	// MaxPatternSize is about how many steps a pattern may take: a character
	// that comes n times is n of them.
	MaxPatternSize = 1000
	MaxHints       = 10
	MaxHintRunes   = 2000
	MaxHintCost    = 1_000_000
)

const (
	ErrFlagType     InvalidReason = "flag_type_invalid"
	ErrFlag         InvalidReason = "flag_invalid"
	ErrFlagPattern  InvalidReason = "flag_pattern_invalid"
	ErrTooManyFlags InvalidReason = "too_many_flags"
	ErrHint         InvalidReason = "hint_invalid"
	ErrTooManyHints InvalidReason = "too_many_hints"
)

// FlagRefusal is why an Entrant may try no flag, or open no hint, now.
type FlagRefusal string

func (r FlagRefusal) Error() string { return "competition: " + string(r) }

const (
	FlagsStatus FlagRefusal = "competition_status"
	// FlagsNotTaken is a Stage flags do not score.
	FlagsNotTaken FlagRefusal = "flags_not_taken"
	FlagsNotOpen  FlagRefusal = "flags_not_open"
	FlagsClosed   FlagRefusal = "flags_closed"
	// TaskNotReady is a task without a flag, or with one of another key.
	TaskNotReady FlagRefusal = "task_not_ready"
	TaskSolved   FlagRefusal = "already_solved"
	// AttemptsUsed is one the Entrant tried as often as it may.
	AttemptsUsed FlagRefusal = "flag_attempt_limit"
	// HintTooDear is a hint that costs more than the Entrant's score.
	HintTooDear FlagRefusal = "hint_cost_not_covered"
)

// FlagRateError is too many wrong flags in a minute.
type FlagRateError struct {
	// RetryAfter is how long until the Entrant may try the next one.
	RetryAfter time.Duration
}

func (e *FlagRateError) Error() string { return "competition: too many wrong flags in a minute" }

var (
	// ErrNotFlagged is a flag or a hint for a Stage flags do not score.
	ErrNotFlagged = errors.New("competition: the stage is not scored by flags")
	// ErrHintNotFound is a hint that is not the task's.
	ErrHintNotFound = errors.New("competition: hint not found")
	// ErrHintOpened is a change of a hint an Entrant opened.
	ErrHintOpened = errors.New("competition: the hint was opened")
)

// Flag is one of a task's, as an organizer sets it. Flag is never answered to
// anyone.
type Flag struct {
	Type string
	Flag string
	// CaseInsensitive takes i for I; İ and ı are themselves alone, in a text as
	// in a pattern.
	CaseInsensitive bool
}

// clean is the flag as it is stored.
func (f Flag) clean() (Flag, error) {
	f.Flag = strings.TrimSpace(f.Flag)
	if !validFlag(f.Flag) {
		return Flag{}, ErrFlag
	}
	switch f.Type {
	case FlagStatic:
	case FlagRegex:
		if !f.validPattern() {
			return Flag{}, ErrFlagPattern
		}
	default:
		return Flag{}, ErrFlagType
	}
	return f, nil
}

func validFlag(flag string) bool {
	return flag != "" && dbText(flag) && utf8.RuneCountInString(flag) <= MaxFlagRunes
}

// TaskFlag is what is known of a Flag that is set.
type TaskFlag struct {
	Type            string `json:"type" enums:"static,regex"`
	CaseInsensitive bool   `json:"caseInsensitive"`
}

// Hint is a hint as an organizer sets it: a new one without an ID.
type Hint struct {
	ID *uuid.UUID
	// Cost is what it takes off the score, in whole points.
	Cost int
	Text string
}

// TaskHint is a hint for the organizers.
type TaskHint struct {
	ID   uuid.UUID `json:"id"`
	Cost int       `json:"cost" example:"50"`
	Text string    `json:"text" example:"Sayfanın başlıklarına bakın."`
	// OpenedBy is how many Entrants opened it. One that somebody opened stays as
	// it is.
	OpenedBy int `json:"openedBy" example:"3"`
}

// Task is an Item of the Stage with its flags and hints, for the organizers.
type Task struct {
	ItemID uuid.UUID `json:"itemId"`
	// Ready is whether it can be solved: it has a flag, stored with the key core
	// has now.
	Ready bool       `json:"ready"`
	Flags []TaskFlag `json:"flags"`
	Hints []TaskHint `json:"hints"`
}

// MyTask is a task as an Entrant's person sees it.
type MyTask struct {
	ItemID uuid.UUID `json:"itemId"`
	Key    string    `json:"key" example:"web-1"`
	Name   string    `json:"name" example:"Çerez kavanozu"`
	// Points is what it gives now; null for one whose value drops with its
	// solves while the Entrants may not see the table, or once a result is
	// published.
	Points *scoring.Points `json:"points" swaggertype:"number" example:"480"`
	Ready  bool            `json:"ready"`
	// SolvedAt is when the Entrant solved it, null while it has not.
	SolvedAt *time.Time `json:"solvedAt"`
	// AttemptsLeft is how many wrong flags it may still try, null for any number.
	AttemptsLeft *int     `json:"attemptsLeft" example:"4"`
	Hints        []MyHint `json:"hints"`
}

// MyHint is a hint as an Entrant's person sees it.
type MyHint struct {
	ID   uuid.UUID `json:"id"`
	Cost int       `json:"cost" example:"50"`
	// Text is null until the Entrant opened it.
	Text *string `json:"text" example:"Sayfanın başlıklarına bakın."`
}

// MyTasks is a Stage as an Entrant's person sees it.
type MyTasks struct {
	EntrantID uuid.UUID `json:"entrantId"`
	CanTry    bool      `json:"canTry"`
	// TryRefusal is why not, the code a flag would be refused with.
	TryRefusal FlagRefusal `json:"tryRefusal,omitempty" swaggertype:"string" enums:"competition_status,flags_not_taken,flags_not_open,flags_closed"`
	// Tasks are none before the Stage begins.
	Tasks []MyTask `json:"tasks"`
}

// FlagResult is what became of a flag that was tried.
type FlagResult struct {
	Correct bool `json:"correct"`
	// AttemptsLeft is MyTask's after it.
	AttemptsLeft *int `json:"attemptsLeft" example:"4"`
}

// FlagAttempt is a flag an Entrant tried, not what it was.
type FlagAttempt struct {
	ID          uuid.UUID `json:"id"`
	ItemID      uuid.UUID `json:"itemId"`
	SubmittedAt time.Time `json:"submittedAt"`
	Correct     bool      `json:"correct"`
}

// WrongFlags is how many wrong flags an Entrant tried on a task.
type WrongFlags struct {
	ItemID uuid.UUID `json:"itemId"`
	Wrong  int       `json:"wrong" example:"7"`
}

// EntrantAttempts are an Entrant's in a Stage.
type EntrantAttempts struct {
	// Wrong stays when Attempts, the last one first, are deleted 90 days after
	// the Event.
	Wrong    []WrongFlags  `json:"wrong"`
	Attempts []FlagAttempt `json:"attempts"`
}

// TaskWrite is the flags or the hints an organizer sets on an Item: all of
// them, in their order.
type TaskWrite struct {
	CompetitionID uuid.UUID
	StageID       uuid.UUID
	ItemID        uuid.UUID
	By            audit.Actor
}

// FlagTry is a flag a person tries for their Entrant.
type FlagTry struct {
	CompetitionID uuid.UUID
	StageID       uuid.UUID
	ItemID        uuid.UUID
	Person        uuid.UUID
	Flag          string
}

// FlagStore keeps the flags, the hints and what was tried. Its reads and writes
// for a person answer ErrNotFound for whoever is not in the Stage as an active
// Entrant, as SubmissionStore does, and its writes a FlagRefusal.
type FlagStore interface {
	// Tasks are the Stage's live Items: ErrNotFlagged, ErrStageNotFound.
	Tasks(ctx context.Context, competitionID, stageID uuid.UUID) ([]Task, error)
	// SetFlags and SetHints refuse an Entrant (ErrCompetesHere) and an Item that
	// is not a live one of the Stage (ErrItemNotFound).
	SetFlags(ctx context.Context, w TaskWrite, flags []Flag) error
	// SetHints keeps the ones that come with their ID: ErrHintNotFound, and
	// ErrHintOpened for one that was opened and changed or left out.
	SetHints(ctx context.Context, w TaskWrite, hints []Hint) error
	Attempts(ctx context.Context, competitionID, stageID, entrantID uuid.UUID) (EntrantAttempts, error)
	// Mine is told whether the public pages are on: without them the Entrants see
	// no table, nor what says how many solved a task.
	Mine(ctx context.Context, competitionID, stageID, person uuid.UUID, public bool) (MyTasks, error)
	// Try reads whether the Stage takes the flag under the lock it writes with,
	// by the database's clock; *FlagRateError.
	Try(ctx context.Context, try FlagTry) (FlagResult, error)
	// OpenHint opens it, or answers with it once it is.
	OpenHint(ctx context.Context, competitionID, stageID, itemID, hintID, person uuid.UUID) (MyHint, error)
}

// Flags are the tasks of the Stages the ctf strategy scores.
type Flags struct {
	competitions *service
	store        FlagStore
}

// NewFlags takes WithPublic alone of the options.
func NewFlags(competitions Store, events event.Store, az authz.Authorizer, store FlagStore, opts ...Option) *Flags {
	s := &service{store: competitions, events: events, authz: az}
	for _, opt := range opts {
		opt(s)
	}
	return &Flags{competitions: s, store: store}
}

// Mine is the Stage for one of its Entrants.
func (s *Flags) Mine(ctx context.Context, p authz.Principal, id, stageID uuid.UUID) (MyTasks, error) {
	person, err := ownID(p)
	if err != nil {
		return MyTasks{}, err
	}
	return s.store.Mine(ctx, id, stageID, person, !s.competitions.publicOff)
}

// Try is a flag the caller tries for their Entrant.
func (s *Flags) Try(ctx context.Context, p authz.Principal, id, stageID, itemID uuid.UUID, flag string) (FlagResult, error) {
	person, err := ownID(p)
	if err != nil {
		return FlagResult{}, err
	}
	if flag = strings.TrimSpace(flag); !validFlag(flag) {
		return FlagResult{}, ErrFlag
	}
	return s.store.Try(ctx, FlagTry{CompetitionID: id, StageID: stageID, ItemID: itemID, Person: person, Flag: flag})
}

// OpenHint opens a hint for the caller's Entrant.
func (s *Flags) OpenHint(ctx context.Context, p authz.Principal, id, stageID, itemID, hintID uuid.UUID) (MyHint, error) {
	person, err := ownID(p)
	if err != nil {
		return MyHint{}, err
	}
	return s.store.OpenHint(ctx, id, stageID, itemID, hintID, person)
}

// organizer is the Competition for one of its organizers. One who competes in it
// reads the hints and the attempts only once a result is published and while it
// does not run, and never, as change says, changes them (ErrCompetesHere).
func (s *Flags) organizer(ctx context.Context, p authz.Principal, id uuid.UUID, change bool) (Competition, audit.Actor, error) {
	if _, err := ownID(p); err != nil {
		return Competition{}, audit.Actor{}, err
	}
	c, by, err := s.competitions.loadToChange(ctx, p, id, authz.Update, false)
	if err != nil {
		return Competition{}, audit.Actor{}, err
	}
	if change || c.LatestResult == nil || c.Status == StatusRunning {
		if competes, err := s.competitions.competes(ctx, p, c.ID); err != nil {
			return Competition{}, audit.Actor{}, err
		} else if competes {
			return Competition{}, audit.Actor{}, ErrCompetesHere
		}
	}
	return c, by, nil
}

// Tasks are the Stage's for the organizers.
func (s *Flags) Tasks(ctx context.Context, p authz.Principal, id, stageID uuid.UUID) ([]Task, error) {
	c, _, err := s.organizer(ctx, p, id, false)
	if err != nil {
		return nil, err
	}
	return s.store.Tasks(ctx, c.ID, stageID)
}

// Attempts are what an Entrant tried in the Stage.
func (s *Flags) Attempts(ctx context.Context, p authz.Principal, id, stageID, entrantID uuid.UUID) (EntrantAttempts, error) {
	c, _, err := s.organizer(ctx, p, id, false)
	if err != nil {
		return EntrantAttempts{}, err
	}
	return s.store.Attempts(ctx, c.ID, stageID, entrantID)
}

// change writes to a task for the organizers and answers with it.
func (s *Flags) change(ctx context.Context, p authz.Principal, id, stageID, itemID uuid.UUID, write func(w TaskWrite) error) (Task, error) {
	c, by, err := s.organizer(ctx, p, id, true)
	if err != nil {
		return Task{}, err
	}
	if err := write(TaskWrite{CompetitionID: c.ID, StageID: stageID, ItemID: itemID, By: by}); err != nil {
		return Task{}, err
	}
	tasks, err := s.store.Tasks(ctx, c.ID, stageID)
	if err != nil {
		return Task{}, err
	}
	at := slices.IndexFunc(tasks, func(t Task) bool { return t.ItemID == itemID })
	if at < 0 {
		return Task{}, ErrItemNotFound
	}
	return tasks[at], nil
}

// SetFlags replaces the task's flags; without one it cannot be solved. Who
// solved it before did.
func (s *Flags) SetFlags(ctx context.Context, p authz.Principal, id, stageID, itemID uuid.UUID, flags []Flag) (Task, error) {
	return s.change(ctx, p, id, stageID, itemID, func(w TaskWrite) error {
		if len(flags) > MaxFlags {
			return ErrTooManyFlags
		}
		clean := make([]Flag, len(flags))
		for i, f := range flags {
			var err error
			if clean[i], err = f.clean(); err != nil {
				return err
			}
		}
		return s.store.SetFlags(ctx, w, clean)
	})
}

// SetHints replaces the task's hints.
func (s *Flags) SetHints(ctx context.Context, p authz.Principal, id, stageID, itemID uuid.UUID, hints []Hint) (Task, error) {
	return s.change(ctx, p, id, stageID, itemID, func(w TaskWrite) error {
		if len(hints) > MaxHints {
			return ErrTooManyHints
		}
		clean, seen := slices.Clone(hints), map[uuid.UUID]bool{}
		for i := range clean {
			h := &clean[i]
			h.Text = strings.TrimSpace(h.Text)
			if h.Text == "" || !dbText(h.Text) || utf8.RuneCountInString(h.Text) > MaxHintRunes || h.Cost < 0 || h.Cost > MaxHintCost {
				return ErrHint
			}
			if h.ID != nil {
				if seen[*h.ID] {
					return ErrHint
				}
				seen[*h.ID] = true
			}
		}
		return s.store.SetHints(ctx, w, clean)
	})
}

// flagRefusal is why no Entrant may try a flag in the Stage, or open a hint, at
// now while the Competition has the status; "" when it may.
func (st Stage) flagRefusal(status Status, now time.Time) FlagRefusal {
	switch {
	case !st.flagged():
		return FlagsNotTaken
	case status != StatusRunning:
		return FlagsStatus
	case st.StartsAt != nil && now.Before(*st.StartsAt):
		return FlagsNotOpen
	case !st.during(now):
		return FlagsClosed
	}
	return ""
}

// showsTasks is whether the Entrants see the Stage's tasks at now: once it began.
func (st Stage) showsTasks(status Status, now time.Time) bool {
	return st.flagged() && (status == StatusRunning || status == StatusClosed) && (st.StartsAt == nil || !now.Before(*st.StartsAt))
}

// attemptsLeft is what a limit leaves after so many wrong flags, nil without
// one.
func attemptsLeft(limit, wrong int) *int {
	if limit == 0 {
		return nil
	}
	return new(max(0, limit-wrong))
}
