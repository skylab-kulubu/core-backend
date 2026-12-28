package scoring

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// StrategyCTF is the key of CTF.
const StrategyCTF = "ctf"

// Presets of CTF. They differ in what a task is worth that has no value of its
// own; any task may have either kind.
const (
	// PresetCTFdStatic gives it 100 points.
	PresetCTFdStatic = "ctfd-static"
	// PresetCTFdDynamic lets it drop from 500 points by 20 with every solve,
	// to no less than 100.
	PresetCTFdDynamic = "ctfd-dynamic"
)

// What a task of a dynamic value loses with its solves.
const (
	// DecayLinear is Decay points with every solve after the first.
	DecayLinear = "linear"
	// DecayLogarithmic is CTFd's name for a parabola: little at first, and all
	// of it once Decay more have solved the task after the first.
	DecayLogarithmic = "logarithmic"
)

const (
	// maxTaskPoints bounds a task's value and the first solver's bonus, maxDecay
	// the decay: their products stay far within an int64.
	maxTaskPoints = 1_000_000
	maxDecay      = 10_000
	// maxWrongPerMinute and maxTaskAttempts bound what an Entrant may try.
	maxWrongPerMinute = 60
	maxTaskAttempts   = 1000
)

// CTF scores tasks solved by their flag (docs/competition-flags.md "Scoring").
// A task gives everyone who solved it what it is worth at that moment: a static
// value, or a dynamic one that drops with every Entrant that solves it, for the
// earlier ones too. The first to solve it may get a bonus. The hints an Entrant
// opened are adjustments and come off its score.
type CTF struct{}

func (CTF) Key() string { return StrategyCTF }

var ctfTies = []TieRule{LastAccepted, Shared}

var ctfPresets = []ruleset{
	{
		key: PresetCTFdStatic, title: "Sabit değerli görevler (CTFd)",
		config: `{"preset": "ctfd-static", "firstBloodBonus": 0, "wrongPerMinute": 10, "tieChain": ["last_accepted"]}`,
		item:   "Değeri verilmeyen görev 100 puandır.", items: []string{"value", "maxAttempts"},
		ties: ctfTies,
	},
	{
		key: PresetCTFdDynamic, title: "Çözüldükçe değeri düşen görevler (CTFd)",
		config: `{"preset": "ctfd-dynamic", "firstBloodBonus": 0, "wrongPerMinute": 10, "tieChain": ["last_accepted"]}`,
		item:   "Değeri verilmeyen görev 500 puandan başlar, ilkinden sonraki her çözümde 20 puan düşer ve 100'ün altına inmez.", items: []string{"value", "maxAttempts"},
		ties: ctfTies,
	},
}

// ctfProperties are the settings of all presets, in a form's order.
const ctfProperties = `
	"firstBloodBonus": {
		"title": "İlk çözene ek puan",
		"description": "Her görevi ilk çözen, görevin değerine ek olarak bunu alır.",
		"type": "integer",
		"minimum": 0,
		"maximum": 1000000
	},
	"wrongPerMinute": {
		"title": "Bir dakikada yanlış deneme",
		"description": "Bir yarışmacı, takımsa bütün takım, bir dakikada en çok bu kadar yanlış bayrak dener.",
		"type": "integer",
		"minimum": 1,
		"maximum": 60
	},
	"tieChain": {
		"title": "Eşitlik",
		"description": "Puanı eşit olanları sırasıyla bu kurallar ayırır.",
		"type": "array",
		"uniqueItems": true,
		"items": {"oneOf": [
			{"const": "last_accepted", "title": "Son çözümü daha erken olan önde"},
			{"const": "shared", "title": "Eşitler aynı dereceyi paylaşır"}
		]}
	}`

func (CTF) Describe() Description {
	return describe("CTF görevleri", ctfProperties, ctfPresets,
		itemSchema("Görevin alabileceği ayarlar.", "value", "maxAttempts"))
}

// ctfConfig is a CTF setting with its preset's defaults filled in. Its ruleset
// and chain are read as a question's: a solve is an accepted submission.
type ctfConfig struct {
	problemsConfig
	firstBlood     int64
	wrongPerMinute int
}

func readCTF(config json.RawMessage) (ctfConfig, error) {
	var c ctfConfig
	var err error
	c.ruleset, c.chain, err = readRules(config, ctfPresets, []setting{
		{"firstBloodBonus", &c.firstBlood, func() bool { return c.firstBlood >= 0 && c.firstBlood <= maxTaskPoints }},
		{"wrongPerMinute", &c.wrongPerMinute, func() bool { return c.wrongPerMinute >= 1 && c.wrongPerMinute <= maxWrongPerMinute }},
	})
	return c, err
}

func (CTF) Validate(config json.RawMessage) error {
	_, err := readCTF(config)
	return err
}

func (CTF) TieChain(config json.RawMessage) ([]TieRule, error) {
	c, err := readCTF(config)
	return c.chain, err
}

// taskValue is what a task is worth, in whole points.
type taskValue struct {
	initial, minimum, decay int64
	function                string
}

// at is the value once so many Entrants solved the task: CTFd's formulas, which
// count from the first solve on, and round up to a whole point.
func (v taskValue) at(solves int) Points {
	after, worth := int64(max(0, solves-1)), v.initial
	switch {
	case v.function == DecayLinear:
		worth -= v.decay * after
	case v.function == DecayLogarithmic && after >= v.decay:
		worth = v.minimum
	case v.function == DecayLogarithmic:
		worth -= (v.initial - v.minimum) * after * after / (v.decay * v.decay)
	}
	return Points(max(v.minimum, worth)) * Scale
}

// Task is an Item's setting in a Stage CTF scores.
type Task struct {
	value taskValue
	// MaxAttempts is how many wrong flags an Entrant may try on it, 0 for any
	// number, WrongPerMinute how many in a minute on all of the Stage's.
	MaxAttempts, WrongPerMinute int
}

// Dynamic is whether its value drops with its solves.
func (t Task) Dynamic() bool { return t.value.function != "" }

// Worth is what it gives each of so many Entrants that solved it.
func (t Task) Worth(solves int) Points { return t.value.at(solves) }

// ReadTask reads an Item's setting in a Stage of that config (SettingError).
func ReadTask(config, item json.RawMessage) (Task, error) {
	c, err := readCTF(config)
	if err != nil {
		return Task{}, err
	}
	return c.readTask(item)
}

// readTask reads an Item's setting; without a value it is the preset's.
func (c ctfConfig) readTask(item json.RawMessage) (Task, error) {
	all, err := settings(item)
	if err != nil {
		return Task{}, err
	}
	t := Task{value: taskValue{initial: 100, minimum: 100}, WrongPerMinute: c.wrongPerMinute}
	if c.key == PresetCTFdDynamic {
		t.value = taskValue{initial: 500, minimum: 100, decay: 20, function: DecayLinear}
	}
	var bad []string
	if raw, ok := all["value"]; ok && !t.value.read(raw) {
		bad = append(bad, "value")
	}
	if !readSetting(all, "maxAttempts", &t.MaxAttempts) || t.MaxAttempts < 0 || t.MaxAttempts > maxTaskAttempts {
		bad = append(bad, "maxAttempts")
	}
	return t, checkSettings(all, bad, "value", "maxAttempts")
}

// read fills v from a value setting and reports whether it is one.
func (v *taskValue) read(raw json.RawMessage) bool {
	all, err := settings(raw)
	if err != nil {
		return false
	}
	var kind string
	readSetting(all, "type", &kind)
	points := func(name string, n *int64) bool {
		_, given := all[name]
		return given && readSetting(all, name, n) && *n >= 1 && *n <= maxTaskPoints
	}
	*v = taskValue{}
	switch kind {
	case "static":
		ok := points("points", &v.initial)
		v.minimum = v.initial
		return ok && checkSettings(all, nil, "type", "points") == nil
	case "dynamic":
		v.function = DecayLinear
		return points("initial", &v.initial) && points("minimum", &v.minimum) && v.minimum <= v.initial &&
			points("decay", &v.decay) && v.decay <= maxDecay &&
			readSetting(all, "function", &v.function) && (v.function == DecayLinear || v.function == DecayLogarithmic) &&
			checkSettings(all, nil, "type", "initial", "minimum", "decay", "function") == nil
	}
	return false
}

func (CTF) ValidateItem(config, item json.RawMessage) error {
	_, err := ReadTask(config, item)
	return err
}

// ValidSubtasks takes none: a task is solved or not.
func (CTF) ValidSubtasks(_, _ json.RawMessage, _ Verdict, scores []Points) bool {
	return len(scores) == 0
}

func (CTF) TakesSubtasks(json.RawMessage) bool { return false }

func (CTF) NeedsStart(json.RawMessage) bool { return false }

// solved is what a task gives now, and who solved it first: more than one when
// they did at the same moment.
type solved struct {
	worth Points
	first map[uuid.UUID]bool
}

// solvedTask is the Item's, of every active Entrant's verdicts.
func (c ctfConfig) solvedTask(in Input, item Item, verdicts map[uuid.UUID]map[uuid.UUID][]Entry) (solved, error) {
	t, err := c.readTask(item.Config)
	if err != nil {
		return solved{}, err
	}
	var out solved
	var earliest time.Time
	solves := 0
	for entrant, on := range verdicts {
		r := c.result(in.StartsAt, item, itemWorth{}, on[item.ID])
		if !r.Solved {
			continue
		}
		if solves == 0 || r.AcceptedAt.Before(earliest) {
			out.first, earliest = map[uuid.UUID]bool{}, *r.AcceptedAt
		}
		if r.AcceptedAt.Equal(earliest) {
			out.first[entrant] = true
		}
		solves++
	}
	out.worth = t.Worth(solves)
	return out, nil
}

func (CTF) Standings(in Input) ([]Standing, error) {
	c, err := readCTF(in.Config)
	if err != nil {
		return nil, err
	}
	worth, first, verdicts := make([]itemWorth, len(in.Items)), map[uuid.UUID]map[uuid.UUID]bool{}, in.verdicts()
	for i, item := range in.Items {
		task, err := c.solvedTask(in, item, verdicts)
		if err != nil {
			return nil, err
		}
		worth[i], first[item.ID] = itemWorth{points: task.worth}, task.first
	}
	return c.standings(in, worth, func(item Item, entrant uuid.UUID) Points {
		if first[item.ID][entrant] {
			return Points(c.firstBlood) * Scale
		}
		return 0
	})
}
