package scoring

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Sources of a ledger row (spec §5.5), beside an import's (SourceImport).
const (
	// SourceManual is a score an organizer typed in.
	SourceManual = "manual"
	// SourceNative is a submission made on the platform (tickets 16, 19).
	SourceNative = "native"

	importPrefix = "import:"
)

// SourceImport is the source of the rows an import wrote.
func SourceImport(id uuid.UUID) string { return importPrefix + id.String() }

// IsImport reports whether source is an import's.
func IsImport(source string) bool { return strings.HasPrefix(source, importPrefix) }

// Verdict is what became of a submission to an Item.
type Verdict string

const (
	Accepted Verdict = "accepted"
	Rejected Verdict = "rejected"
	// CompileError is a submission that never ran.
	CompileError Verdict = "compile_error"
)

// Valid reports whether v is one of the verdicts.
func (v Verdict) Valid() bool { return v == Accepted || v == Rejected || v == CompileError }

// ErrInvalidConfig is a setting the strategy does not accept; a SettingError
// says which.
var ErrInvalidConfig = errors.New("scoring: invalid strategy config")

// SettingError is ErrInvalidConfig with the names of the settings at fault,
// none when the setting is no object at all.
type SettingError struct {
	Fields []string
}

func (e *SettingError) Error() string {
	return ErrInvalidConfig.Error() + ": " + strings.Join(e.Fields, ", ")
}

func (e *SettingError) Is(target error) bool { return target == ErrInvalidConfig }

// Entry is one ledger row a strategy reads: never a revoked one, the caller
// leaves those out.
type Entry struct {
	EntrantID  uuid.UUID
	Source     string
	Value      Points
	OccurredAt time.Time
	// ExternalRank is the place the source of an imported score gave it, 0
	// without one.
	ExternalRank int
	// ItemID and Verdict are a verdict's, which has no Value; a score has
	// neither.
	ItemID  uuid.UUID
	Verdict Verdict
	// Subtasks is what a rejected submission got from each subtask of the
	// Item, in their order; none when nobody said, and that is nothing.
	Subtasks []Points
}

// Item is a question of a Stage: what a verdict is on.
type Item struct {
	ID  uuid.UUID
	Key string
	// Config is its setting, as ValidateItem accepted it.
	Config json.RawMessage
}

// Adjustment is a penalty or a bonus of an Entrant: never a revoked one, as
// with Entry. Value is what it adds, negative for a penalty.
type Adjustment struct {
	EntrantID  uuid.UUID
	Value      Points
	OccurredAt time.Time
}

// JudgeScore is what one judge gave an Entrant.
type JudgeScore struct {
	JudgeID   uuid.UUID
	EntrantID uuid.UUID
	// Points are what they gave by Item. Pick is the Entrant's place among
	// the ones they picked, from 1 on, where they pick instead; 0 for one they
	// saw and did not pick.
	Points map[uuid.UUID]Points
	Pick   int
}

// Input is a Stage's ledger at one moment.
type Input struct {
	// Config is the Stage's strategy setting, as Validate accepted it.
	Config json.RawMessage
	// StartsAt is when the Stage begins, zero when nobody said.
	StartsAt time.Time
	// Items are the Stage's, in their order, the archived ones left out: a
	// row on another one never counts.
	Items []Item
	// Entrants are the active Entrants; a row of anyone else never counts.
	Entrants []uuid.UUID
	// Entries are the Stage's rows that are not revoked.
	Entries []Entry
	// Judged is what judges gave what each Entrant handed in, one for a judge
	// and an Entrant. Only what counts: AsOf leaves none of it out.
	Judged []JudgeScore
	// Predictions are the scored files of predictions (Metric). Private is
	// whether their private scores rank: only on the organizers' table and in
	// the result. Without it the table is the one everybody may see.
	Predictions []Prediction
	Private     bool
	// Adjustments are the Stage's penalties and bonuses, not revoked.
	Adjustments []Adjustment
	// AsOf leaves out every row that occurred after it. Zero leaves out
	// nothing.
	AsOf time.Time
}

// Standing is one Entrant's computed score.
type Standing struct {
	EntrantID uuid.UUID
	Score     Points
	// TieKeys are the strategy's values for the rules of a tie chain, the
	// lower one ranking first.
	TieKeys map[TieRule]int64
	// PenaltyTime is the minutes the solved Items took and their rejected
	// submissions cost, PenaltySeconds the same where the rules count
	// seconds: the last solved Item's time and those submissions'. At most
	// one is there.
	PenaltyTime    *int64
	PenaltySeconds *int64
	// Items are the Entrant's results on every Item of the Stage, in the
	// Items' order; none for a strategy without Items.
	Items []ItemResult
	// PartiallyJudged is whether fewer judges scored the Entrant than there
	// have to be, or some of them not on every criterion (Rubric).
	PartiallyJudged bool
	// PublicScore is the best score on the public rows where Score is on the
	// private ones (Metric), before the adjustments; nil anywhere else.
	PublicScore *Points
}

// ItemResult is what an Entrant did on one Item.
type ItemResult struct {
	ItemID uuid.UUID `json:"itemId"`
	// Key is the Item's at that moment.
	Key    string `json:"key" example:"A"`
	Solved bool   `json:"solved" example:"true"`
	// Attempts are the submissions that count: the accepted one and the
	// rejected ones before it, or every rejected one without it. Every one
	// that ran counts where each subtask gives its best.
	Attempts int `json:"attempts" example:"2"`
	// Points is what the Item gave; on a judged criterion what its judges'
	// points come to, its weight not in it.
	Points Points `json:"points" swaggertype:"number" example:"100"`
	// Judges is how many judges' points on a judged criterion count; absent
	// on a question.
	Judges *int `json:"judges,omitempty" example:"3"`
	// Subtasks is what each subtask gave, in their order; absent where the
	// rules have none.
	Subtasks []Points `json:"subtasks,omitempty"`
	// Minute is the whole minutes from the Stage's start to the accepted
	// submission, rounded down; absent without one, or without a start.
	Minute *int64 `json:"minute,omitempty" example:"47"`
	// PenaltyTime is the solved Item's share of the row's penaltyTime, in
	// minutes: Minute and what the rejected submissions before it cost.
	// Absent where the row has none or its penalty is no sum over the Items.
	PenaltyTime *int64 `json:"penaltyTime,omitempty" example:"67"`
	// AcceptedAt is when the first accepted submission was made.
	AcceptedAt *time.Time `json:"acceptedAt,omitempty"`
}

// Preset is a ready setting of a strategy, for its form to start from.
type Preset struct {
	Key    string
	Title  string
	Config json.RawMessage
	// ItemSchema is the JSON Schema of an Item's setting by this preset; nil
	// for a strategy without Items.
	ItemSchema json.RawMessage
	// NeedsStart is whether the Stage must have its start by it.
	NeedsStart bool
}

// Description is what a strategy tells a form about itself.
type Description struct {
	Title   string
	Presets []Preset
	// ConfigSchema is the JSON Schema of a Stage's setting, ItemSchema of an
	// Item's by any preset; nil for a strategy without Items.
	ConfigSchema json.RawMessage
	ItemSchema   json.RawMessage
}

// Strategy computes a Stage's standings from its ledger. A new kind of
// scoring is a new Strategy here, registered in init; there are no runtime
// plugins (ADR-0068).
type Strategy interface {
	Key() string
	Describe() Description
	// Validate checks a Stage's setting before it is saved (SettingError).
	Validate(config json.RawMessage) error
	// TieChain is what breaks equal scores under a setting Validate
	// accepted.
	TieChain(config json.RawMessage) ([]TieRule, error)
	// Standings is pure: the same Input gives the same standings, whatever
	// the order of its slices. It ranks nothing; Rank does.
	Standings(in Input) ([]Standing, error)
}

// ItemStrategy is a Strategy that scores the Stage's Items.
type ItemStrategy interface {
	Strategy
	// ValidateItem checks an Item's setting in a Stage of that config
	// (SettingError).
	ValidateItem(config, item json.RawMessage) error
}

// VerdictStrategy is an ItemStrategy that scores the verdicts on them.
type VerdictStrategy interface {
	ItemStrategy
	// ValidSubtasks reports whether a submission to an Item of that setting
	// can have got these scores from its subtasks; none is always fine.
	ValidSubtasks(config, item json.RawMessage, v Verdict, scores []Points) bool
	// TakesSubtasks is whether a rejected submission counts by its subtasks'
	// scores under a setting Validate accepted.
	TakesSubtasks(config json.RawMessage) bool
	// NeedsStart is whether the standings under a setting Validate accepted
	// are counted from the Stage's start.
	NeedsStart(config json.RawMessage) bool
}

var registry = map[string]Strategy{}

func init() {
	Register(Manual{})
	Register(Problems{})
	Register(Rubric{})
	Register(Metric{})
	Register(CTF{})
}

// Register adds a strategy under its key. Two with one key is a mistake in
// the code: it panics.
func Register(s Strategy) {
	if _, ok := registry[s.Key()]; ok {
		panic("scoring: strategy " + s.Key() + " registered twice")
	}
	registry[s.Key()] = s
}

// Lookup is the strategy with key.
func Lookup(key string) (Strategy, bool) {
	s, ok := registry[key]
	return s, ok
}

// SameScale reports whether the scores of two Stages are points of one kind,
// which add up as they are: by one strategy, and one preset and normalization
// of it. An icpc score counts questions, a fixed one their points; a judge's
// points and how far they are from that judge's mean are two kinds as well, and
// so are two metrics.
func SameScale(strategy string, config json.RawMessage, other string, otherConfig json.RawMessage) bool {
	if strategy == StrategyMetric && other == StrategyMetric {
		a, _ := ReadMetric(config)
		b, _ := ReadMetric(otherConfig)
		return a.Metric == b.Metric
	}
	return strategy == other && scaleOf(config) == scaleOf(otherConfig)
}

// scale is what of a setting says which kind of points it gives.
type scale struct {
	Preset        string `json:"preset"`
	Normalization string `json:"normalization"`
}

// scaleOf is the scale of a setting Validate accepted, its preset "" for a
// strategy without any.
func scaleOf(config json.RawMessage) scale {
	in := scale{Normalization: NormalizeNone}
	_ = json.Unmarshal(config, &in)
	return in
}

// Keys are the registered strategies, sorted.
func Keys() []string {
	out := make([]string, 0, len(registry))
	for k := range registry {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Ranked is a Standing with its rank.
type Ranked struct {
	Standing
	Rank int
	// TieReopened is whether the Entrant shares its rank with one a decision
	// told apart from another before, which counts no longer (Lapsed): the tie
	// has to be decided again.
	TieReopened bool
}

// Rank orders standings by score (highest first), then by the Stage's tie
// chain, then by the organizers' decisions, given in the order they were
// written, and gives what is still equal the same rank: 1, 1, 3 (standard
// competition ranking, as core and the Java era did). Entrants that share a
// rank are listed by id, so the order never depends on the standings'.
func Rank(standings []Standing, chain []TieRule, decisions []TieDecision) []Ranked {
	out := make([]Ranked, 0, len(standings))
	for _, run := range runs(standings, chain) {
		byID := make(map[uuid.UUID]Standing, len(run))
		for _, s := range run {
			byID[s.EntrantID] = s
		}
		winners, rest, _ := decide(entrantsOf(run), decisions)
		for _, id := range winners {
			out = append(out, Ranked{Standing: byID[id], Rank: len(out) + 1})
		}
		rank := len(out) + 1
		reopened := slices.ContainsFunc(decisions, func(d TieDecision) bool { return d.about(rest) })
		for _, id := range rest {
			out = append(out, Ranked{Standing: byID[id], Rank: rank, TieReopened: reopened})
		}
	}
	return out
}

// compare is negative when a ranks before b by score and chain, zero when
// they are tied.
func compare(a, b Standing, chain []TieRule) int {
	if c := cmp.Compare(b.Score, a.Score); c != 0 {
		return c
	}
	for _, rule := range chain {
		if c := cmp.Compare(a.TieKeys[rule], b.TieKeys[rule]); c != 0 {
			return c
		}
	}
	return 0
}
