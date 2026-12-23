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
// its points, later ones nothing more; in ioi every submission may add to
// them. The score is what the Items gave, with the Entrant's bonuses and
// penalties. An Entrant without a verdict on any of them is not in the
// standings: it has no score yet.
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
					"description": "ICPC kuralında her soru 1 sayılır, puan verilmez. IOI kuralında puan alt görevlere verilir.",
					"type": "number",
					"exclusiveMinimum": 0,
					"maximum": 1000000000,
					"multipleOf": 0.001,
					"default": 1
				},
				"subtasks": {
					"title": "Alt görevlerin puanları",
					"description": "Yalnız IOI kuralında: her alt görevin tam puanı, sırasıyla. Verilmezse soru tek parça ve 100 puandır.",
					"type": "array",
					"minItems": 1,
					"maxItems": 50,
					"items": {"type": "number", "exclusiveMinimum": 0, "maximum": 1000000000, "multipleOf": 0.01}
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

// itemWorth is what an Item gives: points once it is solved, or in ioi each
// subtask its own.
type itemWorth struct {
	points   Points
	subtasks []Points
}

// readItem reads an Item's setting. Without one it gives 1, in ioi 100 in
// one piece; so it is a setting every preset takes, and icpc takes no other.
func (c problemsConfig) readItem(item json.RawMessage) (itemWorth, error) {
	all, err := settings(item)
	if err != nil {
		return itemWorth{}, err
	}
	worth := itemWorth{points: Scale}
	var bad []string
	switch c.key {
	case PresetICPC:
		return worth, checkSettings(all, nil)
	case PresetIOI:
		worth.subtasks = []Points{100 * Scale}
		if !readSetting(all, "subtasks", &worth.subtasks) || !validSubtasks(worth.subtasks) {
			bad = append(bad, "subtasks")
		}
		return worth, checkSettings(all, bad, "subtasks")
	default:
		if !readSetting(all, "points", &worth.points) || worth.points <= 0 {
			bad = append(bad, "points")
		}
		return worth, checkSettings(all, bad, "points")
	}
}

// hundredth is the least a subtask's score differs by.
const hundredth Points = Scale / 100

// subtaskScore is what a score counts as: rounded to hundredths, half up.
func subtaskScore(p Points) Points { return (p + hundredth/2) / hundredth * hundredth }

func validSubtasks(points []Points) bool {
	sum := Points(0)
	for _, p := range points {
		sum += p
		if p <= 0 || p%hundredth != 0 || sum > MaxPoints {
			return false
		}
	}
	return len(points) > 0 && len(points) <= MaxSubtasks
}

func (Problems) ValidateItem(config, item json.RawMessage) error {
	c, err := readProblems(config)
	if err != nil {
		return err
	}
	_, err = c.readItem(item)
	return err
}

// ValidSubtasks takes them for a rejected submission in ioi: one score for
// each subtask of the Item, at most its points, and not all of them once
// they are rounded, since that is an accepted one.
func (Problems) ValidSubtasks(config, item json.RawMessage, v Verdict, scores []Points) bool {
	if len(scores) == 0 {
		return true
	}
	c, err := readProblems(config)
	if err != nil || c.key != PresetIOI || v != Rejected {
		return false
	}
	worth, err := c.readItem(item)
	if err != nil || len(scores) != len(worth.subtasks) {
		return false
	}
	solved := true
	for i, p := range scores {
		if p < 0 || p > worth.subtasks[i] {
			return false
		}
		solved = solved && subtaskScore(p) == worth.subtasks[i]
	}
	return !solved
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

// bySubtask is what an Entrant did on an Item in ioi: every subtask gives
// the best any submission got from it. When a submission was made has no say.
func bySubtask(item Item, subtasks []Points, rows []Entry) ItemResult {
	r := ItemResult{ItemID: item.ID, Key: item.Key, Solved: true, Subtasks: make([]Points, len(subtasks))}
	for _, e := range rows {
		if e.Verdict != CompileError {
			r.Attempts++
		}
	}
	for i, all := range subtasks {
		for _, e := range rows {
			got := Points(0)
			if e.Verdict == Accepted {
				got = all
			} else if i < len(e.Subtasks) {
				// The subtask may give less by now than when this was written.
				got = min(all, subtaskScore(e.Subtasks[i]))
			}
			r.Subtasks[i] = max(r.Subtasks[i], got)
		}
		r.Points += r.Subtasks[i]
		r.Solved = r.Solved && r.Subtasks[i] == all
	}
	return r
}

// result is what an Entrant did on an Item, from its verdicts on it in
// whatever order.
func (c problemsConfig) result(start time.Time, item Item, worth itemWorth, rows []Entry) ItemResult {
	if c.key == PresetIOI {
		return bySubtask(item, worth.subtasks, rows)
	}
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
	r.Solved, r.Points = true, worth.points
	if !start.IsZero() {
		r.Minute = new(int64(max(0, r.AcceptedAt.Sub(start)) / time.Minute))
	}
	if c.key == PresetDecay {
		r.Points = c.decayed(worth.points, *r.Minute, r.Attempts)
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
	if len(c.ties) == 0 {
		return
	}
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
	worth := make([]itemWorth, len(in.Items))
	for i, item := range in.Items {
		if worth[i], err = c.readItem(item.Config); err != nil {
			return nil, err
		}
	}
	scores := map[uuid.UUID]Points{}
	var out []Standing
	for entrant, on := range in.verdicts() {
		s := Standing{EntrantID: entrant, Items: make([]ItemResult, 0, len(in.Items))}
		for i, item := range in.Items {
			r := c.result(in.StartsAt, item, worth[i], on[item.ID])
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
