package scoring

import (
	"encoding/json"
	"maps"
	"math/big"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// StrategyRubric is the key of Rubric.
const StrategyRubric = "rubric"

// Presets of Rubric; the rules and their sources are in
// docs/competition-judging.md.
const (
	// PresetDevpost scores every criterion 1–5, all of one weight.
	PresetDevpost = "devpost"
	// PresetWeighted gives each criterion its own scale and weight.
	PresetWeighted = "weighted"
	// PresetStack has each judge pick the best few instead of scoring them.
	PresetStack = "mlh-stack"
)

// What a criterion makes of its judges' points.
const (
	AggregateMean   = "mean"
	AggregateMedian = "median"
	// AggregateTrimmedMean is the mean without one highest and one lowest
	// score, from three judges on.
	AggregateTrimmedMean = "trimmed_mean"
)

// NormalizeZScore is how many standard deviations a judge's points are from
// their mean. It is Rubric's alone, beside NormalizeNone and NormalizeMinMax.
const NormalizeZScore = "zscore"

const (
	maxJudges = 100
	maxPicks  = 10
	// maxCriterion bounds a criterion's weight and the points of its scale.
	maxCriterion Points = 1000 * Scale
)

// Rubric scores what judges gave (docs/competition-judging.md "Scoring"): of
// each criterion what the judges' points come to, times its weight, added up;
// or, where the judges pick, what their picks give. Bonuses and penalties are
// added to that. An Entrant nobody judged is not in the standings: it has no
// score yet.
type Rubric struct{}

func (Rubric) Key() string { return StrategyRubric }

var criterionTies = []TieRule{HigherItem, Shared}

var rubricPresets = []ruleset{
	{
		key: PresetDevpost, title: "Devpost (1–5, eşit ağırlık)",
		config: `{"preset": "devpost", "aggregate": "mean", "normalization": "none", "minJudges": 1, "tieChain": ["higher_item"]}`,
		item:   "Her kriter 1–5 arası puanlanır, hepsinin ağırlığı aynıdır.",
		ties:   criterionTies,
	},
	{
		key: PresetWeighted, title: "Ağırlıklı kriterler",
		config: `{"preset": "weighted", "aggregate": "mean", "normalization": "none", "minJudges": 1, "tieChain": ["higher_item"]}`,
		item:   "Her kriterin kendi ağırlığı ve puan aralığı vardır.", items: []string{"weight", "scale"},
		ties: criterionTies,
	},
	{
		key: PresetStack, title: "En iyileri seçme (MLH)",
		config: `{"preset": "mlh-stack", "picks": 3, "minJudges": 1, "tieChain": ["shared"]}`,
		item:   "Jüri puan vermez, en iyileri sıralar: kriter eklenmez.",
		ties:   []TieRule{Shared},
	},
}

// rubricProperties are the settings of all presets, in a form's order.
const rubricProperties = `
	"picks": {
		"title": "Her jürinin seçtiği",
		"description": "Jüri gördüklerinin en iyilerini bu kadar kişiye kadar sıralar. 3 ise sırasıyla 3, 2 ve 1 puan verir.",
		"type": "integer",
		"minimum": 1,
		"maximum": 10
	},
	"aggregate": {
		"title": "Kriterin puanı",
		"description": "Bir kriterde jürilerin puanları böyle birleştirilir. Uçları atılmış ortalama, üç jüriden itibaren en yüksek ve en düşük birer puanı atar.",
		"oneOf": [
			{"const": "mean", "title": "Ortalama"},
			{"const": "median", "title": "Ortanca"},
			{"const": "trimmed_mean", "title": "Uçları atılmış ortalama"}
		]
	},
	"normalization": {
		"title": "Jüri farkını dengeleme",
		"description": "Sert ve yumuşak jürileri dengeler: her jürinin bir kriterdeki puanları, kendi verdiği puanlara göre yeniden ölçeklenir.",
		"oneOf": [
			{"const": "none", "title": "Yok"},
			{"const": "zscore", "title": "Ortalamasına uzaklığı (z-puanı)"},
			{"const": "minmax", "title": "En düşüğü 0, en yükseği 1"}
		]
	},
	"minJudges": {
		"title": "En az jüri",
		"description": "Daha azının puanladığı yarışmacı eksik puanlanmış görünür.",
		"type": "integer",
		"minimum": 1,
		"maximum": 100
	},
	"tieChain": {
		"title": "Eşitlik",
		"description": "Puanı eşit olanları sırasıyla bu kurallar ayırır.",
		"type": "array",
		"uniqueItems": true,
		"items": {"oneOf": [
			{"const": "higher_item", "title": "İlk kriterde önde olan önde, eşitse sonraki kritere bakılır"},
			{"const": "shared", "title": "Eşitler aynı dereceyi paylaşır"}
		]}
	}`

func (Rubric) Describe() Description {
	return describe("Jüri puanı", rubricProperties, rubricPresets,
		itemSchema("Kriterin alabileceği ayarlar. Hangisini aldığı puanlama kuralına bağlıdır.", "weight", "scale"))
}

// rubricConfig is a Rubric setting with its preset's defaults filled in.
type rubricConfig struct {
	ruleset
	chain                    []TieRule
	aggregate, normalization string
	minJudges, picks         int
}

func readRubric(config json.RawMessage) (rubricConfig, error) {
	var c rubricConfig
	var err error
	c.ruleset, c.chain, err = readRules(config, rubricPresets, []setting{
		{"picks", &c.picks, func() bool { return c.picks >= 1 && c.picks <= maxPicks }},
		{"aggregate", &c.aggregate, func() bool {
			return slices.Contains([]string{AggregateMean, AggregateMedian, AggregateTrimmedMean}, c.aggregate)
		}},
		{"normalization", &c.normalization, func() bool {
			return slices.Contains([]string{NormalizeNone, NormalizeZScore, NormalizeMinMax}, c.normalization)
		}},
		{"minJudges", &c.minJudges, func() bool { return c.minJudges >= 1 && c.minJudges <= maxJudges }},
	})
	return c, err
}

// ByZScore reports whether a setting Validate accepted reads the judges' points
// by NormalizeZScore.
func ByZScore(config json.RawMessage) bool {
	c, err := readRubric(config)
	return err == nil && c.normalization == NormalizeZScore
}

func (Rubric) Validate(config json.RawMessage) error {
	_, err := readRubric(config)
	return err
}

func (Rubric) TieChain(config json.RawMessage) ([]TieRule, error) {
	c, err := readRubric(config)
	return c.chain, err
}

// Criterion is an Item's setting: what its judges may give, both included, and
// how much it counts.
type Criterion struct {
	Weight, Low, High Points
}

// Sheet is what a judge gives an Entrant by config: points on each of items or,
// where the judges pick, one of the first picks places.
func (Rubric) Sheet(config json.RawMessage, items []Item) (picks int, on []Criterion, err error) {
	c, err := readRubric(config)
	if err != nil || c.key == PresetStack {
		return c.picks, nil, err
	}
	for _, item := range items {
		criterion, err := c.readCriterion(item.Config)
		if err != nil {
			return 0, nil, err
		}
		on = append(on, criterion)
	}
	return 0, on, nil
}

// readCriterion reads an Item's setting. Without one it counts 1, and is
// scored 1–10, by devpost 1–5.
func (c rubricConfig) readCriterion(item json.RawMessage) (Criterion, error) {
	if c.key == PresetStack {
		return Criterion{}, &SettingError{}
	}
	all, err := settings(item)
	if err != nil {
		return Criterion{}, err
	}
	if c.key == PresetDevpost {
		return Criterion{Weight: Scale, Low: Scale, High: 5 * Scale}, checkSettings(all, nil)
	}
	weight, scale := Points(Scale), []Points{Scale, 10 * Scale}
	var bad []string
	if !readSetting(all, "weight", &weight) || weight <= 0 || weight > maxCriterion {
		bad = append(bad, "weight")
	}
	if !readSetting(all, "scale", &scale) || len(scale) != 2 || scale[0] < 0 || scale[0] >= scale[1] || scale[1] > maxCriterion {
		return Criterion{}, checkSettings(all, append(bad, "scale"), "weight", "scale")
	}
	return Criterion{Weight: weight, Low: scale[0], High: scale[1]}, checkSettings(all, bad, "weight", "scale")
}

func (Rubric) ValidateItem(config, item json.RawMessage) error {
	c, err := readRubric(config)
	if err != nil {
		return err
	}
	_, err = c.readCriterion(item)
	return err
}

// normalize is a judge's points on one criterion as the normalization reads
// them, in their order. Points without a difference say nothing about who is
// better: they are the middle, 0 of a z-score and 0.5 between 0 and 1.
func normalize(how string, points []Points) []Points {
	if how == NormalizeNone {
		return points
	}
	out := slices.Clone(points)
	n, sum, squares := big.NewInt(int64(len(points))), new(big.Int), new(big.Int)
	for _, p := range points {
		x := big.NewInt(int64(p))
		sum.Add(sum, x)
		squares.Add(squares, x.Mul(x, x))
	}
	low, high := slices.Min(points), slices.Max(points)
	for i, p := range points {
		switch {
		case how == NormalizeZScore && low == high:
			out[i] = 0
		case how == NormalizeMinMax && low == high:
			out[i] = Scale / 2
		case how == NormalizeZScore:
			// (p - mean) / SD is (n·p - sum) / √(n·squares - sum²), over the
			// judge's own points: a whole population.
			from := new(big.Int).Mul(n, big.NewInt(int64(p)))
			spread := new(big.Int).Mul(n, squares)
			out[i] = overRoot(from.Sub(from, sum), spread.Sub(spread, new(big.Int).Mul(sum, sum)))
		default:
			part := big.NewInt(int64(p - low))
			out[i] = Points(divide(part.Mul(part, big.NewInt(Scale)), big.NewInt(int64(high-low))).Int64())
		}
	}
	return out
}

// overRoot is a/√b in Points, rounded half up as divide, without a float: b is
// above 0.
func overRoot(a, b *big.Int) Points {
	// Twice the thousandths, squared, over b.
	twice := new(big.Int).Mul(a, big.NewInt(2*Scale))
	square, rest := twice.Mul(twice, twice).QuoRem(twice, b, new(big.Int))
	root := new(big.Int).Sqrt(square)
	if a.Sign() >= 0 {
		return Points((root.Int64() + 1) / 2)
	}
	// Below 0 half up is towards 0, for which the root is rounded up.
	if rest.Sign() > 0 || new(big.Int).Mul(root, root).Cmp(square) < 0 {
		root.Add(root, big.NewInt(1))
	}
	return -Points(root.Int64() / 2)
}

// aggregated is what the points of a criterion's judges come to, exactly.
func aggregated(how string, points []Points) *big.Rat {
	points = slices.Sorted(slices.Values(points))
	switch n := len(points); {
	case how == AggregateMedian:
		points = points[(n-1)/2 : n/2+1]
	case how == AggregateTrimmedMean && n >= 3:
		points = points[1 : n-1]
	}
	sum := new(big.Int)
	for _, p := range points {
		sum.Add(sum, big.NewInt(int64(p)))
	}
	return new(big.Rat).SetFrac(sum, big.NewInt(int64(len(points))))
}

// rounded is r to the nearest whole number, half up.
func rounded(r *big.Rat) Points { return Points(divide(r.Num(), r.Denom()).Int64()) }

func (Rubric) Standings(in Input) ([]Standing, error) {
	c, err := readRubric(in.Config)
	if err != nil {
		return nil, err
	}
	active := in.activeEntrants()
	cards := map[uuid.UUID][]JudgeScore{}
	for _, card := range in.Judged {
		if active[card.EntrantID] {
			cards[card.EntrantID] = append(cards[card.EntrantID], card)
		}
	}
	var out []Standing
	if c.key == PresetStack {
		out = c.picked(cards)
	} else if out, err = c.judged(in.Items, cards); err != nil {
		return nil, err
	}
	scores := make(map[uuid.UUID]Points, len(out))
	for _, s := range out {
		scores[s.EntrantID] = s.Score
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

// picked are the standings where the judges pick: the first of picks gives as
// many points, the last 1.
func (c rubricConfig) picked(cards map[uuid.UUID][]JudgeScore) []Standing {
	var out []Standing
	for entrant, given := range cards {
		s, judges := Standing{EntrantID: entrant}, 0
		for _, card := range given {
			// From before the judges picked, or when they picked more.
			if len(card.Points) > 0 || card.Pick > c.picks {
				continue
			}
			judges++
			if card.Pick > 0 {
				s.Score += Points(c.picks-card.Pick+1) * Scale
			}
		}
		if s.PartiallyJudged = judges < c.minJudges; judges > 0 {
			out = append(out, s)
		}
	}
	return out
}

// judged are the standings by criteria. The score is rounded once, from the
// exact averages: two Entrants the judges gave the same are equal, whatever
// their rounded averages add up to.
func (c rubricConfig) judged(items []Item, cards map[uuid.UUID][]JudgeScore) ([]Standing, error) {
	averages := make(map[uuid.UUID][]*big.Rat, len(cards))
	totals, standings := map[uuid.UUID]*big.Rat{}, map[uuid.UUID]*Standing{}
	for i, item := range items {
		on, err := c.readCriterion(item.Config)
		if err != nil {
			return nil, err
		}
		counted := c.counted(item.ID, on, cards)
		for entrant, given := range cards {
			if averages[entrant] == nil {
				averages[entrant] = make([]*big.Rat, len(items))
				standings[entrant] = &Standing{EntrantID: entrant}
			}
			points, s := counted[entrant], standings[entrant]
			result := ItemResult{ItemID: item.ID, Key: item.Key, Judges: new(len(points))}
			if len(points) > 0 {
				average := aggregated(c.aggregate, points)
				if totals[entrant] == nil {
					totals[entrant] = new(big.Rat)
				}
				averages[entrant][i], result.Points = average, rounded(average)
				totals[entrant].Add(totals[entrant], new(big.Rat).Mul(average, big.NewRat(int64(on.Weight), Scale)))
			}
			s.Items = append(s.Items, result)
			s.PartiallyJudged = s.PartiallyJudged || len(points) < max(c.minJudges, len(given))
		}
	}
	// Who has a point on some criterion, the one ahead on the first first.
	order := func(a, b uuid.UUID) int {
		return slices.CompareFunc(averages[a], averages[b], func(x, y *big.Rat) int {
			switch {
			case x == nil && y == nil:
				return 0
			case x == nil:
				return 1
			case y == nil:
				return -1
			}
			return y.Cmp(x)
		})
	}
	out, place := make([]Standing, 0, len(totals)), int64(0)
	ahead := slices.SortedFunc(maps.Keys(totals), order)
	for i, entrant := range ahead {
		if i > 0 && order(ahead[i-1], entrant) != 0 {
			place++
		}
		s := standings[entrant]
		s.Score, s.TieKeys = rounded(totals[entrant]), map[TieRule]int64{HigherItem: place}
		out = append(out, *s)
	}
	return out, nil
}

// counted are the points on the criterion that count, by Entrant, as the
// normalization reads them: not one outside its scale, from before that was
// changed.
func (c rubricConfig) counted(item uuid.UUID, on Criterion, cards map[uuid.UUID][]JudgeScore) map[uuid.UUID][]Points {
	type own struct {
		entrants []uuid.UUID
		points   []Points
	}
	byJudge := map[uuid.UUID]own{}
	for entrant, given := range cards {
		for _, card := range given {
			if p, ok := card.Points[item]; ok && p >= on.Low && p <= on.High {
				j := byJudge[card.JudgeID]
				byJudge[card.JudgeID] = own{append(j.entrants, entrant), append(j.points, p)}
			}
		}
	}
	out := map[uuid.UUID][]Points{}
	for _, j := range byJudge {
		for i, p := range normalize(c.normalization, j.points) {
			out[j.entrants[i]] = append(out[j.entrants[i]], p)
		}
	}
	return out
}
