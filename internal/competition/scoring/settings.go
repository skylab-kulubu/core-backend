package scoring

import (
	"bytes"
	"encoding/json"
	"maps"
	"math"
	"slices"

	"github.com/google/uuid"
)

// settings reads a config as an object. An empty one and null are an object
// without settings.
func settings(config json.RawMessage) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(config)
	if len(trimmed) == 0 {
		return nil, nil
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return nil, &SettingError{}
	}
	return out, nil
}

// readSetting fills v from the setting of that name, if it is given, and
// reports whether it can be v: null is no value.
func readSetting(all map[string]json.RawMessage, name string, v any) bool {
	raw, ok := all[name]
	return !ok || !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) && json.Unmarshal(raw, v) == nil
}

// checkSettings is the SettingError for the settings of bad and the ones that
// are not of known; nil without either.
func checkSettings(all map[string]json.RawMessage, bad []string, known ...string) error {
	for _, name := range slices.Sorted(maps.Keys(all)) {
		if !slices.Contains(known, name) {
			bad = append(bad, name)
		}
	}
	if len(bad) > 0 {
		return &SettingError{Fields: bad}
	}
	return nil
}

// activeEntrants are the Entrants whose rows count.
func (in Input) activeEntrants() map[uuid.UUID]bool {
	out := make(map[uuid.UUID]bool, len(in.Entrants))
	for _, id := range in.Entrants {
		out[id] = true
	}
	return out
}

// adjust adds the bonuses to the scores and takes the penalties off. An
// Entrant without a score has none to change.
func (in Input) adjust(scores map[uuid.UUID]Points) error {
	for _, a := range in.Adjustments {
		score, scored := scores[a.EntrantID]
		if !scored || (!in.AsOf.IsZero() && a.OccurredAt.After(in.AsOf)) {
			continue
		}
		sum, ok := add(score, a.Value)
		if !ok {
			return errOverflow
		}
		scores[a.EntrantID] = sum
	}
	return nil
}

func add(a, b Points) (Points, bool) {
	if (b > 0 && a > math.MaxInt64-b) || (b < 0 && a < math.MinInt64-b) {
		return 0, false
	}
	return a + b, true
}
