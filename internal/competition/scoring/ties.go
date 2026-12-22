package scoring

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/google/uuid"
)

// TieRule is a rule of a Stage's tie chain: what breaks equal scores, in the
// chain's order, before an organizer's decision does.
type TieRule string

const (
	// HigherItem is the higher best single score.
	HigherItem TieRule = "higher_item"
	// FewerSubmissions is fewer submissions.
	FewerSubmissions TieRule = "fewer_submissions"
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
		return nil, fmt.Errorf("%w: tieChain is a list of rules", ErrInvalidConfig)
	}
	for i, rule := range c.TieChain {
		switch {
		case rule != HigherItem && rule != FewerSubmissions && rule != Shared:
			return nil, fmt.Errorf("%w: unknown tie rule %q", ErrInvalidConfig, rule)
		case slices.Contains(c.TieChain[:i], rule):
			return nil, fmt.Errorf("%w: tie rule %q twice", ErrInvalidConfig, rule)
		case rule == Shared && i != len(c.TieChain)-1:
			return nil, fmt.Errorf("%w: shared ends the tie chain", ErrInvalidConfig)
		}
	}
	return c.TieChain, nil
}

// TieDecision is an organizer's decision outside the contest (a sudden
// death round): Winner ranks ahead of every one of Over it is tied with. It
// never moves an Entrant past one with another score.
type TieDecision struct {
	Winner uuid.UUID
	Over   []uuid.UUID
}

// decide splits a run of Entrants equal by score and chain: places[i] is how
// many of the run rank ahead of run[i] by the decisions, theirs over each
// other included. Decisions that contradict each other cancel out: those
// Entrants keep the same place.
func decide(run []uuid.UUID, decisions []TieDecision) []int {
	index := make(map[uuid.UUID]int, len(run))
	for i, id := range run {
		index[id] = i
	}
	beats := make([][]int, len(run))
	for _, d := range decisions {
		w, ok := index[d.Winner]
		if !ok {
			continue
		}
		for _, id := range d.Over {
			if o, ok := index[id]; ok && o != w {
				beats[w] = append(beats[w], o)
			}
		}
	}
	places := make([]int, len(run))
	for start := range run {
		if len(beats[start]) == 0 {
			continue
		}
		seen := make([]bool, len(run))
		seen[start] = true
		for queue := []int{start}; len(queue) > 0; queue = queue[1:] {
			for _, next := range beats[queue[0]] {
				if !seen[next] {
					seen[next] = true
					places[next]++
					queue = append(queue, next)
				}
			}
		}
	}
	return places
}
