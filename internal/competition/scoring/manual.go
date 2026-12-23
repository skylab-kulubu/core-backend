package scoring

import (
	"encoding/json"
	"errors"
	"sort"

	"github.com/google/uuid"
)

// Manual is the score an organizer types in (AGC's weekly 30, 50, 60): the
// sum of an Entrant's manual rows, its bonuses added and its penalties taken
// off. An Entrant without a manual row is not in the standings, whatever its
// adjustments: it has no score yet. Its one setting is tieChain, and since a
// typed in score has nothing to break a tie by, only shared is taken there;
// score columns ("Tur 1", "Tur 2") come later.
type Manual struct{}

func (Manual) Key() string { return SourceManual }

func (Manual) Describe() Description {
	return Description{Title: "Elle puan", ConfigSchema: json.RawMessage(`{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type": "object",
		"additionalProperties": false,
		"properties": {
			"tieChain": {
				"title": "Eşitlik",
				"type": "array",
				"uniqueItems": true,
				"items": {"oneOf": [{"const": "shared", "title": "Eşitler aynı dereceyi paylaşır"}]}
			}
		}
	}`)}
}

func (Manual) Validate(config json.RawMessage) error {
	all, err := settings(config)
	if err != nil {
		return err
	}
	var bad []string
	if chain, err := TieChain(config); err != nil || !validChain(chain, Shared) {
		bad = append(bad, "tieChain")
	}
	return checkSettings(all, bad, "tieChain")
}

func (Manual) TieChain(config json.RawMessage) ([]TieRule, error) { return TieChain(config) }

// errOverflow is a sum past what Points holds.
var errOverflow = errors.New("scoring: score overflows")

func (Manual) Standings(in Input) ([]Standing, error) {
	active := in.activeEntrants()
	sums := map[uuid.UUID]Points{}
	for _, e := range in.Entries {
		// A verdict is left from when the Stage had another strategy.
		if e.Source != SourceManual || e.Verdict != "" || !active[e.EntrantID] {
			continue
		}
		if !in.AsOf.IsZero() && e.OccurredAt.After(in.AsOf) {
			continue
		}
		sum, ok := add(sums[e.EntrantID], e.Value)
		if !ok {
			return nil, errOverflow
		}
		sums[e.EntrantID] = sum
	}
	if err := in.adjust(sums); err != nil {
		return nil, err
	}
	out := make([]Standing, 0, len(sums))
	for id, score := range sums {
		out = append(out, Standing{EntrantID: id, Score: score})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].EntrantID.String() < out[j].EntrantID.String() })
	return out, nil
}
