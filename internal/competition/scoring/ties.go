package scoring

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// TieRule is a rule of a Stage's tie chain: what breaks equal scores, in the
// chain's order, before an organizer's decision does.
type TieRule string

const (
	// HigherItem is the higher score on the first Item in the Stage's list,
	// between equal ones on the next, and so on.
	HigherItem TieRule = "higher_item"
	// FewerSubmissions is fewer submissions.
	FewerSubmissions TieRule = "fewer_submissions"
	// LastAccepted is the earlier last accepted submission of those that
	// gave points.
	LastAccepted TieRule = "last_accepted"
	// PenaltyTime is the lower Standing.PenaltyTime, or PenaltySeconds.
	PenaltyTime TieRule = "penalty_time"
	// ExternalRank is the better place in the source the score was imported
	// from; a score without one comes last.
	ExternalRank TieRule = "external_rank"
	// Shared breaks nothing: equal scores share a rank. It ends a chain,
	// and is what an empty one means.
	Shared TieRule = "shared"
)

// TieChain reads the tieChain of a Stage's config; none is an empty chain.
func TieChain(config json.RawMessage) ([]TieRule, error) {
	if len(bytes.TrimSpace(config)) == 0 {
		return nil, nil
	}
	var c struct {
		TieChain []TieRule `json:"tieChain"`
	}
	if err := json.Unmarshal(config, &c); err != nil {
		return nil, &SettingError{Fields: []string{"tieChain"}}
	}
	if !validChain(c.TieChain, HigherItem, FewerSubmissions, LastAccepted, PenaltyTime, ExternalRank, EarlierPrediction, Shared) {
		return nil, &SettingError{Fields: []string{"tieChain"}}
	}
	return c.TieChain, nil
}

// validChain reports whether chain has only rules of known, each once, with
// Shared at its end.
func validChain(chain []TieRule, known ...TieRule) bool {
	for i, rule := range chain {
		if !slices.Contains(known, rule) || slices.Contains(chain[:i], rule) || rule == Shared && i != len(chain)-1 {
			return false
		}
	}
	return true
}

// TieDecision is an organizer's decision outside the contest (a sudden
// death round): Winner ranks ahead of Over, everyone it was tied with when it
// was written. It holds for them alone: once somebody else is in the tie it no
// longer counts, and it never moves an Entrant past one with another score.
type TieDecision struct {
	Winner uuid.UUID
	Over   []uuid.UUID
}

// covers reports whether the decision was about every one of tied.
func (d TieDecision) covers(tied []uuid.UUID) bool {
	return !slices.ContainsFunc(tied, func(id uuid.UUID) bool { return id != d.Winner && !slices.Contains(d.Over, id) })
}

// about reports whether the decision puts one of tied ahead of another.
func (d TieDecision) about(tied []uuid.UUID) bool {
	return slices.Contains(tied, d.Winner) &&
		slices.ContainsFunc(d.Over, func(id uuid.UUID) bool { return id != d.Winner && slices.Contains(tied, id) })
}

// decide splits a run of Entrants equal by score and chain: winners rank ahead
// of the rest one after the other, and rest shares the place behind them. counts
// says which of the decisions, oldest first, did it.
//
// The latest decision about everyone in the tie names who leaves it first, and
// from there on only later ones are read, about those still in it. So a
// decision holds when somebody of its tie is gone, none does when somebody it
// does not know is there, and one that a later one replaced stays replaced.
func decide(run []uuid.UUID, decisions []TieDecision) (winners, rest []uuid.UUID, counts []bool) {
	rest, counts = slices.Clone(run), make([]bool, len(decisions))
	for from := 0; len(rest) > 1; {
		at := len(decisions) - 1
		for at >= from && !decisions[at].covers(rest) {
			at--
		}
		if at < from {
			break
		}
		winner := slices.Index(rest, decisions[at].Winner)
		if winner < 0 {
			// It was won by somebody who is gone, and left these equal.
			break
		}
		winners, rest = append(winners, rest[winner]), slices.Delete(rest, winner, winner+1)
		counts[at], from = true, at+1
	}
	return winners, rest, counts
}

// Lapsed says which of the decisions, oldest first, no longer count though
// Entrants they decided between are tied by score and chain: somebody else
// reached the tie, or a later decision replaced them.
func Lapsed(standings []Standing, chain []TieRule, decisions []TieDecision) []bool {
	out := make([]bool, len(decisions))
	for _, run := range runs(standings, chain) {
		tied := entrantsOf(run)
		_, _, counts := decide(tied, decisions)
		for i, d := range decisions {
			out[i] = out[i] || !counts[i] && d.about(tied)
		}
	}
	return out
}

// runs are the standings in their order (Rank), split where score or chain
// tell them apart; the Entrants of one run by id.
func runs(standings []Standing, chain []TieRule) [][]Standing {
	sorted := slices.SortedFunc(slices.Values(standings), func(a, b Standing) int {
		return cmp.Or(compare(a, b, chain), strings.Compare(a.EntrantID.String(), b.EntrantID.String()))
	})
	var out [][]Standing
	for start := 0; start < len(sorted); {
		end := start + 1
		for end < len(sorted) && compare(sorted[start], sorted[end], chain) == 0 {
			end++
		}
		out = append(out, sorted[start:end])
		start = end
	}
	return out
}

func entrantsOf(run []Standing) []uuid.UUID {
	out := make([]uuid.UUID, len(run))
	for i, s := range run {
		out[i] = s.EntrantID
	}
	return out
}
