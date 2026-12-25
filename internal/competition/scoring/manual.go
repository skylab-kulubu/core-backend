package scoring

import (
	"encoding/json"
	"errors"
	"math"
	"sort"

	"github.com/google/uuid"
)

// Manual is the score an organizer types in (AGC's weekly 30, 50, 60) or
// imports as a total: the sum of an Entrant's rows, its bonuses added and its
// penalties taken off. An Entrant without a row is not in the standings,
// whatever its adjustments: it has no score yet. Its one setting is tieChain.
// A typed in score has nothing to break a tie by; an imported one may have
// the place its source gave it (external_rank). Score columns ("Tur 1",
// "Tur 2") come later.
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
				"items": {"oneOf": [
					{"const": "external_rank", "title": "İçe aktarılan sonucun kaynağında önde olan önde"},
					{"const": "shared", "title": "Eşitler aynı dereceyi paylaşır"}
				]}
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
	if chain, err := TieChain(config); err != nil || !validChain(chain, ExternalRank, Shared) {
		bad = append(bad, "tieChain")
	}
	return checkSettings(all, bad, "tieChain")
}

func (Manual) TieChain(config json.RawMessage) ([]TieRule, error) { return TieChain(config) }

// errOverflow is a sum past what Points holds.
var errOverflow = errors.New("scoring: score overflows")

func (Manual) Standings(in Input) ([]Standing, error) {
	active := in.activeEntrants()
	sums, places := map[uuid.UUID]Points{}, map[uuid.UUID]int64{}
	for _, e := range in.Entries {
		// A verdict is left from when the Stage had another strategy.
		if e.Source != SourceManual && !IsImport(e.Source) || e.Verdict != "" || !active[e.EntrantID] {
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
		if e.ExternalRank > 0 {
			places[e.EntrantID] = int64(e.ExternalRank)
		}
	}
	if err := in.adjust(sums); err != nil {
		return nil, err
	}
	out := make([]Standing, 0, len(sums))
	for id, score := range sums {
		st := Standing{EntrantID: id, Score: score}
		if len(places) > 0 {
			place, ok := places[id]
			if !ok {
				place = math.MaxInt32
			}
			st.TieKeys = map[TieRule]int64{ExternalRank: place}
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].EntrantID.String() < out[j].EntrantID.String() })
	return out, nil
}
