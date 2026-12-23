package scoring

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// StrategyProblems is the key of Problems.
const StrategyProblems = "problems"

// Presets of Problems.
const (
	// PresetFixed gives each Item its own points, and ranks equal scores by
	// the earlier last accepted submission.
	PresetFixed = "fixed"
	// PresetICPC gives every Item 1, and ranks equal scores by the lower
	// penalty time, then by the earlier last accepted submission: the ICPC
	// rules, sources in docs/competitions.md "The ICPC rules".
	PresetICPC = "icpc"
)

const (
	defaultPenaltyMinutes = 20
	maxPenaltyMinutes     = 1000
)

var errNoStart = errors.New("scoring: an icpc Stage has no start to count from")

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
			{Key: PresetICPC, Title: "ICPC", Config: json.RawMessage(`{"preset": "icpc", "penaltyMinutes": 20, "compileErrorPenalty": false, "tieChain": ["penalty_time", "last_accepted"]}`)},
		},
		ConfigSchema: json.RawMessage(`{
			"$schema": "https://json-schema.org/draft/2020-12/schema",
			"type": "object",
			"additionalProperties": false,
			"required": ["preset"],
			"properties": {
				"preset": {
					"title": "Puanlama kuralı",
					"oneOf": [{"const": "fixed", "title": "Sabit puan"}, {"const": "icpc", "title": "ICPC"}]
				},
				"penaltyMinutes": {
					"title": "Reddedilen deneme başına ceza (dakika)",
					"description": "Çözülen soruda, kabulden önceki her ret için ceza süresine eklenir.",
					"type": "integer",
					"minimum": 0,
					"maximum": 1000,
					"default": 20
				},
				"compileErrorPenalty": {
					"title": "Derleme hatası ret sayılsın",
					"type": "boolean",
					"default": false
				},
				"tieChain": {
					"title": "Eşitlik",
					"description": "Puanı eşit olanları sırasıyla bu kurallar ayırır.",
					"type": "array",
					"uniqueItems": true,
					"items": {"oneOf": [
						{"const": "penalty_time", "title": "Ceza süresi daha az olan önde"},
						{"const": "last_accepted", "title": "Son kabulü daha erken olan önde"},
						{"const": "shared", "title": "Eşitler aynı dereceyi paylaşır"}
					]}
				}
			},
			"if": {"properties": {"preset": {"const": "fixed"}}},
			"then": {"properties": {
				"penaltyMinutes": false,
				"compileErrorPenalty": false,
				"tieChain": {"items": {"enum": ["last_accepted", "shared"]}}
			}}
		}`),
		ItemSchema: json.RawMessage(`{
			"$schema": "https://json-schema.org/draft/2020-12/schema",
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"points": {
					"title": "Puan",
					"description": "Sabit puan kuralında verilir. ICPC kuralında her soru 1 sayılır, puan verilmez.",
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
	// penaltyMinutes is what a rejected submission before the accepted one
	// costs, compileErrors whether one that never ran is rejected too; only
	// icpc has them.
	penaltyMinutes int64
	compileErrors  bool
}

func readProblems(config json.RawMessage) (problemsConfig, error) {
	all, err := settings(config)
	if err != nil {
		return problemsConfig{}, err
	}
	var bad []string
	var c problemsConfig
	if !readSetting(all, "preset", &c.preset) || c.preset != PresetFixed && c.preset != PresetICPC {
		bad = append(bad, "preset")
	}
	known, rules := []string{"preset", "tieChain"}, []TieRule{LastAccepted, Shared}
	c.chain = []TieRule{LastAccepted}
	if c.preset == PresetICPC {
		known, rules = append(known, "penaltyMinutes", "compileErrorPenalty"), append(rules, PenaltyTime)
		c.chain = []TieRule{PenaltyTime, LastAccepted}
		c.penaltyMinutes = defaultPenaltyMinutes
		if !readSetting(all, "penaltyMinutes", &c.penaltyMinutes) || c.penaltyMinutes < 0 || c.penaltyMinutes > maxPenaltyMinutes {
			bad = append(bad, "penaltyMinutes")
		}
		if !readSetting(all, "compileErrorPenalty", &c.compileErrors) {
			bad = append(bad, "compileErrorPenalty")
		}
	}
	if !readSetting(all, "tieChain", &c.chain) || !validChain(c.chain, rules...) {
		bad = append(bad, "tieChain")
	}
	return c, checkSettings(all, bad, known...)
}

// rejects reports whether v is an attempt that did not solve the Item.
func (c problemsConfig) rejects(v Verdict) bool {
	return v == Rejected || v == CompileError && c.compileErrors
}

func (Problems) Validate(config json.RawMessage) error {
	_, err := readProblems(config)
	return err
}

func (Problems) TieChain(config json.RawMessage) ([]TieRule, error) {
	c, err := readProblems(config)
	return c.chain, err
}

// NeedsStart is icpc's: the penalty time runs from the Stage's start.
func (Problems) NeedsStart(config json.RawMessage) bool {
	c, err := readProblems(config)
	return err == nil && c.preset == PresetICPC
}

// itemPoints are what an Item gives: 1 unless its setting says, and icpc has
// no such setting.
func (c problemsConfig) itemPoints(item json.RawMessage) (Points, error) {
	all, err := settings(item)
	if err != nil {
		return 0, err
	}
	points := Points(Scale)
	if c.preset == PresetICPC {
		return points, checkSettings(all, nil)
	}
	var bad []string
	if !readSetting(all, "points", &points) || points <= 0 {
		bad = append(bad, "points")
	}
	return points, checkSettings(all, bad, "points")
}

func (Problems) ValidateItem(config, item json.RawMessage) error {
	c, err := readProblems(config)
	if err != nil {
		return err
	}
	_, err = c.itemPoints(item)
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
func (c problemsConfig) attemptsOn(in Input, points map[uuid.UUID]Points) map[uuid.UUID]map[uuid.UUID]attempts {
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
		if c.rejects(e.Verdict) && (a.accepted == nil || !e.OccurredAt.After(*a.accepted)) {
			a.rejected++
			out[e.EntrantID][e.ItemID] = a
		}
	}
	return out
}

func (Problems) Standings(in Input) ([]Standing, error) {
	c, err := readProblems(in.Config)
	if err != nil {
		return nil, err
	}
	icpc := c.preset == PresetICPC
	if icpc && in.StartsAt.IsZero() && len(in.Entries) > 0 {
		return nil, errNoStart
	}
	points := make(map[uuid.UUID]Points, len(in.Items))
	for _, item := range in.Items {
		p, err := c.itemPoints(item.Config)
		if err != nil {
			return nil, err
		}
		points[item.ID] = p
	}
	scores := map[uuid.UUID]Points{}
	var out []Standing
	for entrant, on := range c.attemptsOn(in, points) {
		// Who solved nothing comes after who did.
		last, penalty := int64(math.MaxInt64), int64(0)
		s := Standing{EntrantID: entrant, Items: make([]ItemResult, 0, len(in.Items))}
		for _, item := range in.Items {
			a := on[item.ID]
			r := ItemResult{ItemID: item.ID, Key: item.Key, Attempts: a.rejected}
			if a.accepted != nil {
				r.Solved, r.Attempts, r.Points, r.AcceptedAt = true, a.rejected+1, points[item.ID], a.accepted
				at := a.accepted.UnixMicro()
				if !in.StartsAt.IsZero() {
					r.Minute = new(int64(max(0, a.accepted.Sub(in.StartsAt)) / time.Minute))
				}
				if icpc {
					at = *r.Minute // its times are whole minutes
					penalty += at + int64(a.rejected)*c.penaltyMinutes
				}
				if last == math.MaxInt64 || at > last {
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
		if icpc {
			s.TieKeys[PenaltyTime], s.PenaltyTime = penalty, &penalty
			if last == math.MaxInt64 {
				s.TieKeys[PenaltyTime] = last // a bonus is no solved Item
			}
		}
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
