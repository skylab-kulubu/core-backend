package scoring

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Presets of Problems; the rules and their sources are in
// docs/competitions.md.
const (
	// PresetFixed gives each Item its own points, and ranks equal scores by
	// the earlier last accepted submission.
	PresetFixed = "fixed"
	// PresetICPC gives every Item 1, and ranks equal scores by the lower
	// penalty time, then by the earlier last accepted submission ("The ICPC
	// rules").
	PresetICPC = "icpc"
	// PresetAtCoder gives each Item its own points, and ranks equal scores by
	// the lower penalty time in seconds ("The AtCoder rules").
	PresetAtCoder = "atcoder"
	// PresetDecay lets an Item's points drop by the minute and by each
	// rejected submission until it is solved ("The Codeforces rules").
	PresetDecay = "decay"
	// PresetIOI gives an Item's points by subtask, each the best of all
	// submissions ("The IOI rules").
	PresetIOI = "ioi"
)

// MaxSubtasks is how many subtasks an Item has at most.
const MaxSubtasks = 50

const (
	maxPenaltyMinutes = 1000
	// maxDurationMinutes is two weeks.
	maxDurationMinutes = 14 * 24 * 60
)

// problemsPreset is a ready setting of Problems, and what is not a setting
// about it.
type problemsPreset struct {
	key, title string
	// config is every setting it takes, with its default.
	config string
	// item is the setting an Item takes by it (itemProperties), "" without
	// one: every Item counts 1.
	item string
	// ties are the rules its tieChain may have.
	ties []TieRule
	// needsStart is whether it counts from the Stage's start.
	needsStart bool
}

var problemsPresets = []problemsPreset{
	{
		key: PresetFixed, title: "Sabit puan",
		config: `{"preset": "fixed", "tieChain": ["last_accepted"]}`,
		item:   "points",
		ties:   []TieRule{LastAccepted, Shared},
	},
	{
		key: PresetICPC, title: "ICPC",
		config:     `{"preset": "icpc", "penaltyMinutes": 20, "compileErrorPenalty": false, "tieChain": ["penalty_time", "last_accepted"]}`,
		ties:       []TieRule{PenaltyTime, LastAccepted, Shared},
		needsStart: true,
	},
	{
		key: PresetAtCoder, title: "AtCoder",
		config:     `{"preset": "atcoder", "penaltyMinutes": 5, "compileErrorPenalty": false, "tieChain": ["penalty_time"]}`,
		item:       "points",
		ties:       []TieRule{PenaltyTime, LastAccepted, Shared},
		needsStart: true,
	},
	{
		key: PresetDecay, title: "Azalan puan (Codeforces)",
		config:     `{"preset": "decay", "attemptPenalty": 50, "minimumPercent": 30, "durationMinutes": 120, "compileErrorPenalty": false, "tieChain": ["shared"]}`,
		item:       "points",
		ties:       []TieRule{LastAccepted, Shared},
		needsStart: true,
	},
	// Its rules have no time: nothing breaks a tie.
	{key: PresetIOI, title: "IOI (alt görevli)", config: `{"preset": "ioi"}`, item: "subtasks"},
}

// defaults are the preset's settings by name; preset itself is one.
func (p problemsPreset) defaults() map[string]json.RawMessage {
	all, _ := settings(json.RawMessage(p.config))
	return all
}

// problemsConfig is a Problems setting with its preset's defaults filled in.
type problemsConfig struct {
	problemsPreset
	chain []TieRule
	// penaltyMinutes is what a rejected submission before the accepted one
	// costs, compileErrors whether one that never ran is rejected too.
	penaltyMinutes int64
	compileErrors  bool
	// attemptPenalty is what each rejected submission before the accepted
	// one takes off the Item's points, minimumPercent how much of them stays
	// whatever happens, durationMinutes the contest the drop is spread over.
	attemptPenalty  Points
	minimumPercent  int64
	durationMinutes int64
}

func readProblems(config json.RawMessage) (problemsConfig, error) {
	given, err := settings(config)
	if err != nil {
		return problemsConfig{}, err
	}
	var key string
	readSetting(given, "preset", &key)
	at := slices.IndexFunc(problemsPresets, func(p problemsPreset) bool { return p.key == key })
	if at < 0 {
		// Nothing says what the other settings may be.
		return problemsConfig{}, &SettingError{Fields: []string{"preset"}}
	}
	c := problemsConfig{problemsPreset: problemsPresets[at]}
	all := c.defaults()
	known := slices.Collect(maps.Keys(all))
	maps.Copy(all, given)
	var bad []string
	for _, setting := range []struct {
		name  string
		value any
		valid func() bool
	}{
		{"penaltyMinutes", &c.penaltyMinutes, func() bool { return c.penaltyMinutes >= 0 && c.penaltyMinutes <= maxPenaltyMinutes }},
		{"attemptPenalty", &c.attemptPenalty, func() bool { return c.attemptPenalty >= 0 }},
		{"minimumPercent", &c.minimumPercent, func() bool { return c.minimumPercent >= 0 && c.minimumPercent <= 100 }},
		{"durationMinutes", &c.durationMinutes, func() bool { return c.durationMinutes >= 1 && c.durationMinutes <= maxDurationMinutes }},
		{"compileErrorPenalty", &c.compileErrors, func() bool { return true }},
		{"tieChain", &c.chain, func() bool { return validChain(c.chain, c.ties...) }},
	} {
		if slices.Contains(known, setting.name) && (!readSetting(all, setting.name, setting.value) || !setting.valid()) {
			bad = append(bad, setting.name)
		}
	}
	return c, checkSettings(given, bad, known...)
}

// problemsProperties are the settings of all presets, in a form's order.
const problemsProperties = `
	"penaltyMinutes": {
		"title": "Reddedilen deneme başına ceza (dakika)",
		"description": "Çözülen soruda, kabulden önceki her ret için ceza süresine eklenir.",
		"type": "integer",
		"minimum": 0,
		"maximum": 1000
	},
	"attemptPenalty": {
		"title": "Reddedilen deneme başına düşen puan",
		"description": "Çözülen soruda, kabulden önceki her ret için sorunun puanından düşer.",
		"type": "number",
		"minimum": 0,
		"maximum": 1000000000,
		"multipleOf": 0.001
	},
	"minimumPercent": {
		"title": "En az kalan puan (yüzde)",
		"description": "Çözülen soru, ne kadar geç çözülürse çözülsün puanının en az bu kadarını verir.",
		"type": "integer",
		"minimum": 0,
		"maximum": 100
	},
	"durationMinutes": {
		"title": "Yarışmanın süresi (dakika)",
		"description": "Puanın düşme hızını belirler: 120 dakikada her dakika puanın 1/250'si düşer, daha uzun yarışmada düşüş yavaşlar. Yarışma uzatılırsa bu değer değişmez.",
		"type": "integer",
		"minimum": 1,
		"maximum": 20160
	},
	"compileErrorPenalty": {
		"title": "Derleme hatası ret sayılsın",
		"type": "boolean"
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
	}`

// itemProperties are the settings an Item may have.
var itemProperties = map[string]string{
	"points": `{
		"title": "Puan",
		"type": "number",
		"exclusiveMinimum": 0,
		"maximum": 1000000000,
		"multipleOf": 0.001,
		"default": 1
	}`,
	"subtasks": `{
		"title": "Alt görevlerin puanları",
		"description": "Her alt görevin tam puanı, sırasıyla. Verilmezse soru tek parça ve 100 puandır.",
		"type": "array",
		"minItems": 1,
		"maxItems": 50,
		"items": {"type": "number", "exclusiveMinimum": 0, "maximum": 1000000000, "multipleOf": 0.01},
		"default": [100]
	}`,
}

// itemSchema is the JSON Schema of an Item's setting that takes these.
func itemSchema(description string, names ...string) json.RawMessage {
	var properties []string
	for _, name := range names {
		properties = append(properties, fmt.Sprintf("%q: %s", name, itemProperties[name]))
	}
	return json.RawMessage(fmt.Sprintf(`{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"description": %q,
		"type": "object",
		"additionalProperties": false,
		"properties": {%s}
	}`, description, strings.Join(properties, ",")))
}

// itemSchema is of what an Item takes by the preset.
func (p problemsPreset) itemSchema() json.RawMessage {
	switch p.item {
	case "":
		return itemSchema("Her soru 1 sayılır, puan verilmez.")
	case "subtasks":
		return itemSchema("Sorunun puanı alt görevlerinin toplamıdır.", p.item)
	default:
		return itemSchema("Her sorunun kendi puanı vardır.", p.item)
	}
}

// problemsSchema is the JSON Schema of a Problems setting: every property,
// and by preset which of them it takes, with their defaults.
func problemsSchema() json.RawMessage {
	var all map[string]any
	if err := json.Unmarshal([]byte("{"+problemsProperties+"}"), &all); err != nil {
		panic("scoring: the settings of problems: " + err.Error())
	}
	var presets, rules []any
	for _, p := range problemsPresets {
		presets = append(presets, map[string]any{"const": p.key, "title": p.title})
		defaults := p.defaults()
		takes := map[string]any{}
		for name := range all {
			if value, ok := defaults[name]; ok {
				takes[name] = map[string]any{"default": value}
			} else {
				takes[name] = false
			}
		}
		if chain, ok := defaults["tieChain"]; ok {
			takes["tieChain"] = map[string]any{"default": chain, "items": map[string]any{"enum": p.ties}}
		}
		rules = append(rules, map[string]any{
			"if":   map[string]any{"properties": map[string]any{"preset": map[string]any{"const": p.key}}},
			"then": map[string]any{"properties": takes},
		})
	}
	oneOf, _ := json.Marshal(presets)
	allOf, _ := json.Marshal(rules)
	return json.RawMessage(fmt.Sprintf(`{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type": "object",
		"additionalProperties": false,
		"required": ["preset"],
		"properties": {"preset": {"title": "Puanlama kuralı", "oneOf": %s},%s},
		"allOf": %s
	}`, oneOf, problemsProperties, allOf))
}
