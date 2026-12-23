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

// Sources of a ledger row (spec §5.5). An import's source is "import:<batch>".
const (
	// SourceManual is a score an organizer typed in.
	SourceManual = "manual"
	// SourceNative is a submission made on the platform (tickets 16, 19).
	SourceNative = "native"
)

// ErrInvalidConfig is a Stage setting the strategy does not accept.
var ErrInvalidConfig = errors.New("scoring: invalid strategy config")

// Entry is one ledger row a strategy reads: never a revoked one, the caller
// leaves those out.
type Entry struct {
	EntrantID  uuid.UUID
	Source     string
	Value      Points
	OccurredAt time.Time
}

// Adjustment is a penalty or a bonus of an Entrant: never a revoked one, as
// with Entry. Value is what it adds, negative for a penalty.
type Adjustment struct {
	EntrantID  uuid.UUID
	Value      Points
	OccurredAt time.Time
}

// Input is a Stage's ledger at one moment.
type Input struct {
	// Config is the Stage's strategy setting, as Validate accepted it.
	Config json.RawMessage
	// Entrants are the active Entrants; a row of anyone else never counts.
	Entrants []uuid.UUID
	// Entries are the Stage's rows that are not revoked.
	Entries []Entry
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
}

// Strategy computes a Stage's standings from its ledger. A new kind of
// scoring is a new Strategy here and a line in registry; there are no
// runtime plugins (ADR-0068).
type Strategy interface {
	Key() string
	// Validate checks a Stage's setting before it is saved.
	Validate(config json.RawMessage) error
	// Standings is pure: the same Input gives the same standings, whatever
	// the order of its slices. It ranks nothing; Rank does.
	Standings(in Input) ([]Standing, error)
}

var registry = map[string]Strategy{
	SourceManual: Manual{},
}

// Lookup is the strategy with key.
func Lookup(key string) (Strategy, bool) {
	s, ok := registry[key]
	return s, ok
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
}

// Rank orders standings by score (highest first), then by the Stage's tie
// chain, then by the organizers' decisions, and gives what is still equal
// the same rank: 1, 1, 3 (standard competition ranking, as core and the Java
// era did). Entrants that share a rank are listed by id, so the order never
// depends on the input's.
func Rank(standings []Standing, chain []TieRule, decisions []TieDecision) []Ranked {
	sorted := slices.Clone(standings)
	slices.SortFunc(sorted, func(a, b Standing) int {
		return cmp.Or(compare(a, b, chain), strings.Compare(a.EntrantID.String(), b.EntrantID.String()))
	})
	out := make([]Ranked, 0, len(sorted))
	for start := 0; start < len(sorted); {
		end := start + 1
		for end < len(sorted) && compare(sorted[start], sorted[end], chain) == 0 {
			end++
		}
		run := make([]uuid.UUID, 0, end-start)
		for _, s := range sorted[start:end] {
			run = append(run, s.EntrantID)
		}
		places := decide(run, decisions)
		tied := make([]int, len(run))
		for i := range tied {
			tied[i] = i
		}
		slices.SortStableFunc(tied, func(a, b int) int { return cmp.Compare(places[a], places[b]) })
		for n, i := range tied {
			rank := start + n + 1
			if n > 0 && places[i] == places[tied[n-1]] {
				rank = out[len(out)-1].Rank
			}
			out = append(out, Ranked{Standing: sorted[start+i], Rank: rank})
		}
		start = end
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
