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

var errNoStart = errors.New("scoring: a Stage that is counted from its start has none")

// Problems scores the verdicts on the Stage's Items (docs/competitions.md
// "Questions and verdicts"): the first accepted submission to an Item gives
// its points, later ones nothing more. The score is what the solved Items
// gave, with the Entrant's bonuses and penalties. An Entrant without a verdict on
// any of them is not in the standings: it has no score yet.
type Problems struct{}

func (Problems) Key() string { return StrategyProblems }

func (Problems) Describe() Description {
	d := Description{
		Title:        "Sorular",
		ConfigSchema: problemsSchema(),
		ItemSchema: json.RawMessage(`{
			"$schema": "https://json-schema.org/draft/2020-12/schema",
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"points": {
					"title": "Puan",
					"description": "ICPC kuralında her soru 1 sayılır, puan verilmez.",
					"type": "number",
					"exclusiveMinimum": 0,
					"maximum": 1000000000,
					"multipleOf": 0.001,
					"default": 1
				}
			}
		}`),
	}
	for _, p := range problemsPresets {
		d.Presets = append(d.Presets, Preset{Key: p.key, Title: p.title, Config: json.RawMessage(p.config)})
	}
	return d
}

func (Problems) Validate(config json.RawMessage) error {
	_, err := readProblems(config)
	return err
}

func (Problems) TieChain(config json.RawMessage) ([]TieRule, error) {
	c, err := readProblems(config)
	return c.chain, err
}

// NeedsStart is whether a time from the Stage's start counts.
func (Problems) NeedsStart(config json.RawMessage) bool {
	c, err := readProblems(config)
	return err == nil && c.needsStart
}

// itemPoints are what an Item gives: 1 unless its setting says, and icpc has
// no such setting.
func (c problemsConfig) itemPoints(item json.RawMessage) (Points, error) {
	all, err := settings(item)
	if err != nil {
		return 0, err
	}
	points := Points(Scale)
	if c.key == PresetICPC {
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

// verdicts are the verdicts that count, by Entrant and Item: on an Item of
// the Stage, of an active Entrant, up to AsOf.
func (in Input) verdicts() map[uuid.UUID]map[uuid.UUID][]Entry {
	active := in.activeEntrants()
	out := map[uuid.UUID]map[uuid.UUID][]Entry{}
	for _, e := range in.Entries {
		if e.Verdict == "" || !active[e.EntrantID] || !in.AsOf.IsZero() && e.OccurredAt.After(in.AsOf) ||
			!slices.ContainsFunc(in.Items, func(i Item) bool { return i.ID == e.ItemID }) {
			continue
		}
		if out[e.EntrantID] == nil {
			out[e.EntrantID] = map[uuid.UUID][]Entry{}
		}
		out[e.EntrantID][e.ItemID] = append(out[e.EntrantID][e.ItemID], e)
	}
	return out
}

// result is what an Entrant did on an Item worth points, from its verdicts
// on it in whatever order.
func (c problemsConfig) result(start time.Time, item Item, points Points, rows []Entry) ItemResult {
	r := ItemResult{ItemID: item.ID, Key: item.Key}
	for _, e := range rows {
		if e.Verdict == Accepted && (r.AcceptedAt == nil || e.OccurredAt.Before(*r.AcceptedAt)) {
			r.AcceptedAt = new(e.OccurredAt.UTC())
		}
	}
	for _, e := range rows {
		// One of the same moment as the accepted one is before it: a solved
		// question is not submitted again, and a typed in time is often to
		// the minute.
		if (e.Verdict == Rejected || e.Verdict == CompileError && c.compileErrors) &&
			(r.AcceptedAt == nil || !e.OccurredAt.After(*r.AcceptedAt)) {
			r.Attempts++
		}
	}
	if r.AcceptedAt == nil {
		return r
	}
	r.Solved, r.Points = true, points
	if !start.IsZero() {
		r.Minute = new(int64(max(0, r.AcceptedAt.Sub(start)) / time.Minute))
	}
	if c.key == PresetDecay {
		r.Points = c.decayed(points, *r.Minute, r.Attempts)
	}
	r.Attempts++
	return r
}

// decayed is what an Item worth points gives when it is solved in that
// minute, after so many rejected submissions: a 250th of the points less for
// each minute of a contest of two hours, in a longer one slower by as much,
// rounded down to whole points; the attempts' penalty; and never less than
// the minimum.
func (c problemsConfig) decayed(points Points, minute int64, rejected int) Points {
	least := (points*Points(c.minimumPercent) + 50) / 100
	of := 250 * c.durationMinutes
	if 120*minute >= of || c.attemptPenalty > 0 && Points(rejected) > points/c.attemptPenalty {
		return least // nothing is left, and the products below would grow
	}
	drop := points * Points(120*minute) / Points(of*Scale) * Scale
	return max(least, points-drop-Points(rejected)*c.attemptPenalty)
}

// rankBy fills what breaks the standing's ties, from its Items.
func (c problemsConfig) rankBy(start time.Time, s *Standing) {
	// last is the last accepted submission that solved an Item, sum all of
	// theirs in minutes, rejected the rejected ones before them.
	last, sum, rejected := int64(math.MinInt64), int64(0), int64(0)
	for _, r := range s.Items {
		if !r.Solved {
			continue
		}
		at := r.AcceptedAt.UnixMicro()
		switch c.key {
		case PresetICPC:
			at = *r.Minute // its times are whole minutes
			sum += at
		case PresetAtCoder:
			at = int64(max(0, r.AcceptedAt.Sub(start)) / time.Second)
		}
		last, rejected = max(last, at), rejected+int64(r.Attempts-1)
	}
	none := last == math.MinInt64
	s.TieKeys = map[TieRule]int64{LastAccepted: last}
	switch c.key {
	case PresetICPC:
		s.PenaltyTime = new(sum + rejected*c.penaltyMinutes)
		s.TieKeys[PenaltyTime] = *s.PenaltyTime
	case PresetAtCoder:
		s.PenaltySeconds = new(int64(0))
		if !none {
			*s.PenaltySeconds = last + rejected*c.penaltyMinutes*60
		}
		s.TieKeys[PenaltyTime] = *s.PenaltySeconds
	}
	if none {
		// Who solved nothing comes after who did, whatever a bonus gave.
		for rule := range s.TieKeys {
			s.TieKeys[rule] = math.MaxInt64
		}
	}
}

func (Problems) Standings(in Input) ([]Standing, error) {
	c, err := readProblems(in.Config)
	if err != nil {
		return nil, err
	}
	if c.needsStart && in.StartsAt.IsZero() && len(in.Entries) > 0 {
		return nil, errNoStart
	}
	points := make([]Points, len(in.Items))
	for i, item := range in.Items {
		if points[i], err = c.itemPoints(item.Config); err != nil {
			return nil, err
		}
	}
	scores := map[uuid.UUID]Points{}
	var out []Standing
	for entrant, on := range in.verdicts() {
		s := Standing{EntrantID: entrant, Items: make([]ItemResult, 0, len(in.Items))}
		for i, item := range in.Items {
			r := c.result(in.StartsAt, item, points[i], on[item.ID])
			sum, ok := add(s.Score, r.Points)
			if !ok {
				return nil, errOverflow
			}
			s.Score, s.Items = sum, append(s.Items, r)
		}
		c.rankBy(in.StartsAt, &s)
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
