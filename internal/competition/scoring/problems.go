package scoring

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// StrategyProblems is the key of Problems.
const StrategyProblems = "problems"

// PresetFixed gives each Item its own points, and ranks equal scores by the
// earlier last accepted submission.
const PresetFixed = "fixed"

// Problems scores the verdicts on the Stage's Items (docs/competitions.md
// "Questions and verdicts"): the first accepted submission to an Item gives
// its points, later ones nothing more. The score is what the solved Items
// gave, with the Entrant's bonuses and penalties. An Entrant without a verdict on
// any of them is not in the standings: it has no score yet.
type Problems struct{}

func (Problems) Key() string { return StrategyProblems }

func (Problems) Describe() Description {
	return Description{
		Title: "Sorular",
		Presets: []Preset{
			{Key: PresetFixed, Title: "Sabit puan", Config: json.RawMessage(`{"preset": "fixed", "tieChain": ["last_accepted"]}`)},
		},
		ConfigSchema: json.RawMessage(`{
			"$schema": "https://json-schema.org/draft/2020-12/schema",
			"type": "object",
			"additionalProperties": false,
			"required": ["preset"],
			"properties": {
				"preset": {
					"title": "Puanlama kuralı",
					"oneOf": [{"const": "fixed", "title": "Sabit puan"}]
				},
				"tieChain": {
					"title": "Eşitlik",
					"description": "Puanı eşit olanları sırasıyla bu kurallar ayırır.",
					"type": "array",
					"uniqueItems": true,
					"items": {"oneOf": [
						{"const": "last_accepted", "title": "Son kabulü daha erken olan önde"},
						{"const": "shared", "title": "Eşitler aynı dereceyi paylaşır"}
					]}
				}
			}
		}`),
		ItemSchema: json.RawMessage(`{
			"$schema": "https://json-schema.org/draft/2020-12/schema",
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"points": {
					"title": "Puan",
					"type": "number",
					"exclusiveMinimum": 0,
					"maximum": 1000000000,
					"multipleOf": 0.001,
					"default": 1
				}
			}
		}`),
	}
}

// problemsConfig is a Problems setting with its preset's defaults filled in.
type problemsConfig struct {
	preset string
	chain  []TieRule
}

func readProblems(config json.RawMessage) (problemsConfig, error) {
	all, err := settings(config)
	if err != nil {
		return problemsConfig{}, err
	}
	var bad []string
	var c problemsConfig
	if !readSetting(all, "preset", &c.preset) || c.preset != PresetFixed {
		bad = append(bad, "preset")
	}
	c.chain = []TieRule{LastAccepted}
	if !readSetting(all, "tieChain", &c.chain) || !validChain(c.chain, LastAccepted, Shared) {
		bad = append(bad, "tieChain")
	}
	return c, checkSettings(all, bad, "preset", "tieChain")
}

func (Problems) Validate(config json.RawMessage) error {
	_, err := readProblems(config)
	return err
}

func (Problems) TieChain(config json.RawMessage) ([]TieRule, error) {
	c, err := readProblems(config)
	return c.chain, err
}

// itemPoints are what an Item gives: 1 unless its setting says.
func itemPoints(config json.RawMessage) (Points, error) {
	all, err := settings(config)
	if err != nil {
		return 0, err
	}
	points := Points(Scale)
	var bad []string
	if !readSetting(all, "points", &points) || points <= 0 {
		bad = append(bad, "points")
	}
	return points, checkSettings(all, bad, "points")
}

func (Problems) ValidateItem(config, item json.RawMessage) error {
	if _, err := readProblems(config); err != nil {
		return err
	}
	_, err := itemPoints(item)
	return err
}

// attempts is an Entrant's submissions to an Item.
type attempts struct {
	// accepted is the first accepted one's time, nil without one.
	accepted *time.Time
	// rejected counts the rejected ones, up to the accepted one when there
	// is one. One of the same moment as the accepted one is before it: a
	// solved question is not submitted again, and a typed in time is often
	// to the minute.
	rejected int
}

// attemptsOn reads the verdicts that count, whatever their order: by Entrant
// and Item, for every Entrant with one.
func (in Input) attemptsOn(points map[uuid.UUID]Points) map[uuid.UUID]map[uuid.UUID]attempts {
	active := in.activeEntrants()
	var verdicts []Entry
	for _, e := range in.Entries {
		if _, live := points[e.ItemID]; live && e.Verdict != "" && active[e.EntrantID] &&
			(in.AsOf.IsZero() || !e.OccurredAt.After(in.AsOf)) {
			verdicts = append(verdicts, e)
		}
	}
	out := map[uuid.UUID]map[uuid.UUID]attempts{}
	for _, e := range verdicts {
		if out[e.EntrantID] == nil {
			out[e.EntrantID] = map[uuid.UUID]attempts{}
		}
		a := out[e.EntrantID][e.ItemID]
		if e.Verdict == Accepted && (a.accepted == nil || e.OccurredAt.Before(*a.accepted)) {
			a.accepted = new(e.OccurredAt.UTC())
		}
		out[e.EntrantID][e.ItemID] = a
	}
	for _, e := range verdicts {
		a := out[e.EntrantID][e.ItemID]
		if e.Verdict == Rejected && (a.accepted == nil || !e.OccurredAt.After(*a.accepted)) {
			a.rejected++
			out[e.EntrantID][e.ItemID] = a
		}
	}
	return out
}

func (Problems) Standings(in Input) ([]Standing, error) {
	if _, err := readProblems(in.Config); err != nil {
		return nil, err
	}
	points := make(map[uuid.UUID]Points, len(in.Items))
	for _, item := range in.Items {
		p, err := itemPoints(item.Config)
		if err != nil {
			return nil, err
		}
		points[item.ID] = p
	}
	scores := map[uuid.UUID]Points{}
	var out []Standing
	for entrant, on := range in.attemptsOn(points) {
		// Who solved nothing comes after who did.
		last := int64(math.MaxInt64)
		s := Standing{EntrantID: entrant, Items: make([]ItemResult, 0, len(in.Items))}
		for _, item := range in.Items {
			a := on[item.ID]
			r := ItemResult{ItemID: item.ID, Key: item.Key, Attempts: a.rejected}
			if a.accepted != nil {
				r.Solved, r.Attempts, r.Points, r.AcceptedAt = true, a.rejected+1, points[item.ID], a.accepted
				if !in.StartsAt.IsZero() {
					r.Minute = new(int64(max(0, a.accepted.Sub(in.StartsAt)) / time.Minute))
				}
				if at := a.accepted.UnixMicro(); last == math.MaxInt64 || at > last {
					last = at
				}
				sum, ok := add(s.Score, r.Points)
				if !ok {
					return nil, errOverflow
				}
				s.Score = sum
			}
			s.Items = append(s.Items, r)
		}
		s.TieKeys = map[TieRule]int64{LastAccepted: last}
		scores[entrant] = s.Score
		out = append(out, s)
	}
	if err := in.adjust(scores); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Score = scores[out[i].EntrantID]
	}
	slices.SortFunc(out, func(a, b Standing) int { return strings.Compare(a.EntrantID.String(), b.EntrantID.String()) })
	return out, nil
}
