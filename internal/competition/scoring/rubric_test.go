package scoring

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// panel is a judged Stage on paper: Entrants, criteria and judges by name.
type panel struct {
	config string
	// criteria are "Fikir" or `Teknik {"weight": 0.5}`, in order.
	criteria []string
	entrants []string
	// cards are "ali ada 4 5 3": who scored whom, and the points of each
	// criterion in order, "-" for one without any. By a preset that picks it
	// is "ali ada 1", or "-" for a card without a pick.
	cards []string
	// bonus are the points of a bonus, or of a penalty when negative.
	bonus map[string]Points
}

func named(name string) uuid.UUID { return uuid.NewSHA1(uuid.Nil, []byte(name)) }

func points(t *testing.T, raw string) Points {
	t.Helper()
	p, err := ParsePoints(raw)
	if err != nil {
		t.Fatalf("%q: %v", raw, err)
	}
	return p
}

func (p panel) input(t *testing.T) Input {
	t.Helper()
	in := Input{Config: json.RawMessage(p.config)}
	for _, c := range p.criteria {
		key, config, _ := strings.Cut(c, " ")
		in.Items = append(in.Items, Item{ID: named(key), Key: key, Config: json.RawMessage(config)})
	}
	for _, name := range p.entrants {
		in.Entrants = append(in.Entrants, named(name))
	}
	for _, card := range p.cards {
		f := strings.Fields(card)
		j := JudgeScore{JudgeID: named("jüri " + f[0]), EntrantID: named(f[1]), Points: map[uuid.UUID]Points{}}
		for i, raw := range f[2:] {
			switch {
			case raw == "-":
			case len(in.Items) == 0:
				j.Pick = int(points(t, raw) / Scale)
			default:
				j.Points[in.Items[i].ID] = points(t, raw)
			}
		}
		in.Judged = append(in.Judged, j)
	}
	for name, value := range p.bonus {
		in.Adjustments = append(in.Adjustments, Adjustment{EntrantID: named(name), Value: value})
	}
	return in
}

// rows are the ranking as "1 ada 12.333 (4.333 4.333 3.667)": the place, the
// score and each criterion's average, with "/2" after one that so many judges
// scored, and "?" at the end of an Entrant partially judged; "- dan" is not in
// the standings.
func (p panel) rows(t *testing.T, in Input) []string {
	t.Helper()
	standings, err := Rubric{}.Standings(in)
	if err != nil {
		t.Fatal(err)
	}
	chain, err := Rubric{}.TieChain(in.Config)
	if err != nil {
		t.Fatal(err)
	}
	names := map[uuid.UUID]string{}
	for _, name := range p.entrants {
		names[named(name)] = name
	}
	var out []string
	for _, r := range Rank(standings, chain, nil) {
		row := fmt.Sprintf("%d %s %s", r.Rank, names[r.EntrantID], r.Score)
		if len(r.Items) > 0 {
			var items []string
			for i, item := range r.Items {
				if item.Judges == nil || item.ItemID != in.Items[i].ID || item.Key != in.Items[i].Key {
					t.Fatalf("%s: item %+v", names[r.EntrantID], item)
				}
				items = append(items, fmt.Sprintf("%s/%d", item.Points, *item.Judges))
			}
			row += " (" + strings.Join(items, " ") + ")"
		}
		if r.PartiallyJudged {
			row += " ?"
		}
		out = append(out, row)
		delete(names, r.EntrantID)
	}
	slices.Sort(out) // those that share a rank by name
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for _, name := range names {
			if !yield(name) {
				return
			}
		}
	}) {
		out = append(out, "- "+name)
	}
	return out
}

func (p panel) want(t *testing.T, want ...string) {
	t.Helper()
	in := p.input(t)
	got := p.rows(t, in)
	if !slices.Equal(got, want) {
		t.Errorf("got\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	// Whatever the order of what is read.
	for range 5 {
		rand.Shuffle(len(in.Judged), func(i, j int) { in.Judged[i], in.Judged[j] = in.Judged[j], in.Judged[i] })
		rand.Shuffle(len(in.Entrants), func(i, j int) { in.Entrants[i], in.Entrants[j] = in.Entrants[j], in.Entrants[i] })
		if again := p.rows(t, in); !slices.Equal(again, got) {
			t.Fatalf("in another order: %q, was %q", again, got)
		}
	}
}

// devpost: 1–5 and every criterion the same. Three judges:
//
//	       Fikir       Teknik      Tasarım
//	ada    4+5+4 = 13  5+4+4 = 13  3+4+4 = 11   37/3 = 12.333
//	bob    5+4+4 = 13  4+4+5 = 13  4+5+4 = 13   39/3 = 13
//	ece    5+5+4 = 14  5+5+4 = 14  3+3+3 = 9    37/3 = 12.333
//	cem    2           3           1            6, by one judge
//
// ada's rounded averages add up to 12.333 and ece's to 12.334: they are equal,
// because only the total is rounded. ece is ahead by the first criterion.
var jam = panel{
	config:   `{"preset": "devpost", "minJudges": 3}`,
	criteria: []string{"Fikir", "Teknik", "Tasarım"},
	entrants: []string{"ada", "bob", "cem", "dan", "ece"},
	cards: []string{
		"ali ada 4 5 3", "ali bob 5 4 4", "ali ece 5 5 3",
		"can ada 5 4 4", "can bob 4 4 5", "can ece 5 5 3",
		"efe ada 4 4 4", "efe bob 4 5 4", "efe ece 4 4 3", "efe cem 2 3 1",
	},
}

func TestRubricDevpostGoldenTable(t *testing.T) {
	t.Parallel()
	jam.want(t,
		"1 bob 13 (4.333/3 4.333/3 4.333/3)",
		"2 ece 12.333 (4.667/3 4.667/3 3/3)",
		"3 ada 12.333 (4.333/3 4.333/3 3.667/3)",
		"4 cem 6 (2/1 3/1 1/1) ?",
		"- dan",
	)
	shared := jam
	shared.config = `{"preset": "devpost", "tieChain": ["shared"]}`
	shared.bonus = map[string]Points{"cem": 7 * Scale, "dan": 50 * Scale}
	shared.want(t,
		"1 bob 13 (4.333/3 4.333/3 4.333/3)",
		"1 cem 13 (2/1 3/1 1/1)",
		"3 ada 12.333 (4.333/3 4.333/3 3.667/3)",
		"3 ece 12.333 (4.667/3 4.667/3 3/3)",
		"- dan",
	)
}

// The tie rule reads the criteria in their list's order, one after the other:
// ada and bob are equal on Fikir, bob is ahead on Teknik.
func TestRubricTieGoesOnToTheNextCriterion(t *testing.T) {
	t.Parallel()
	panel{
		config:   `{"preset": "devpost"}`,
		criteria: []string{"Fikir", "Teknik", "Tasarım"},
		entrants: []string{"ada", "bob", "cem"},
		cards:    []string{"ali ada 4 3 5", "ali bob 4 5 3", "ali cem 4 5 3"},
	}.want(t, "1 bob 12 (4/1 5/1 3/1)", "1 cem 12 (4/1 5/1 3/1)", "3 ada 12 (4/1 3/1 5/1)")
}

// weighted: Teknik 0.5, Sunum 0.3, Fikir 0.2, on 1–10. Five judges give ada
//
//	Teknik  1 6 7 9 10   mean 33/5 = 6.6   median 7   trimmed 22/3 = 7.333
//	Sunum   5 6 6 6 9    mean 32/5 = 6.4   median 6   trimmed 6
//	Fikir   8 8 8 8 8    8                 8          8
//
//	mean     3.3 + 1.92 + 1.6    = 6.82
//	median   3.5 + 1.8 + 1.6     = 6.9
//	trimmed  3.6667 + 1.8 + 1.6  = 7.067
func TestRubricWeightedGoldenTable(t *testing.T) {
	t.Parallel()
	p := panel{
		criteria: []string{`Teknik {"weight": 0.5}`, `Sunum {"weight": 0.3, "scale": [1, 10]}`, `Fikir {"weight": 0.2}`},
		entrants: []string{"ada"},
		cards:    []string{"ali ada 10 6 8", "can ada 1 9 8", "efe ada 7 5 8", "nil ada 9 6 8", "suz ada 6 6 8"},
	}
	for config, want := range map[string]string{
		`{"preset": "weighted"}`:                              "1 ada 6.82 (6.6/5 6.4/5 8/5)",
		`{"preset": "weighted", "aggregate": "median"}`:       "1 ada 6.9 (7/5 6/5 8/5)",
		`{"preset": "weighted", "aggregate": "trimmed_mean"}`: "1 ada 7.067 (7.333/5 6/5 8/5)",
	} {
		p.config = config
		p.want(t, want)
	}
	// Two judges: the median is their mean, and trimming would leave nothing,
	// so it is the mean too. 7.5 and 8.25 make 7.875.
	p.criteria, p.cards = []string{"Teknik"}, []string{"ali ada 7.5", "can ada 8.25"}
	for _, how := range []string{"mean", "median", "trimmed_mean"} {
		p.config = `{"preset": "weighted", "aggregate": "` + how + `"}`
		p.want(t, "1 ada 7.875 (7.875/2)")
	}
	// Three: trimming leaves the middle one.
	p.config, p.cards = `{"preset": "weighted", "aggregate": "trimmed_mean"}`, []string{"ali ada 1", "can ada 4", "efe ada 10"}
	p.want(t, "1 ada 4 (4/3)")
}

// A strict judge and a generous one on one criterion:
//
//	       ada  bob  cem   mean  SD
//	ali     2    4    6     4    1.63299
//	can     8    9    7     8    0.81650
//
//	zscore ali  -1.225  0      1.225    minmax ali  0    0.5  1
//	zscore can   0      1.225 -1.225    minmax can  0.5  1    0
//
//	zscore mean  -0.6125 = -0.612 (half up), 0.6125 = 0.613, 0
func TestRubricNormalizationGoldenTable(t *testing.T) {
	t.Parallel()
	p := panel{
		criteria: []string{"Genel"}, entrants: []string{"ada", "bob", "cem"},
		cards: []string{"ali ada 2", "ali bob 4", "ali cem 6", "can ada 8", "can bob 9", "can cem 7"},
	}
	p.config = `{"preset": "weighted", "normalization": "none"}`
	p.want(t, "1 bob 6.5 (6.5/2)", "1 cem 6.5 (6.5/2)", "3 ada 5 (5/2)")
	p.config = `{"preset": "weighted", "normalization": "zscore"}`
	p.want(t, "1 bob 0.613 (0.613/2)", "2 cem 0 (0/2)", "3 ada -0.612 (-0.612/2)")
	p.config = `{"preset": "weighted", "normalization": "minmax"}`
	p.want(t, "1 bob 0.75 (0.75/2)", "2 cem 0.5 (0.5/2)", "3 ada 0.25 (0.25/2)")
}

// A judge whose points say nothing about who is better moves nobody: one who
// gave everybody the same, and one who scored a single Entrant, are the middle
// of the scale, never a division by nothing.
func TestRubricNormalizationOfAJudgeWithoutADifference(t *testing.T) {
	t.Parallel()
	p := panel{
		criteria: []string{"Genel"}, entrants: []string{"ada", "bob", "cem"},
		cards: []string{"ali ada 2", "ali bob 6", "can ada 9", "can bob 9", "efe cem 10"},
	}
	p.config = `{"preset": "weighted", "normalization": "zscore"}`
	p.want(t, "1 bob 0.5 (0.5/2)", "2 cem 0 (0/1)", "3 ada -0.5 (-0.5/2)")
	p.config = `{"preset": "weighted", "normalization": "minmax"}`
	p.want(t, "1 bob 0.75 (0.75/2)", "2 cem 0.5 (0.5/1)", "3 ada 0.25 (0.25/2)")
}

// The z-score is its exact value rounded half up, against a computation with
// 200 bits.
func TestZScoreIsExactlyRounded(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(17, 17))
	for range 2000 {
		values := make([]Points, 2+r.IntN(8))
		for i := range values {
			values[i] = Points(r.IntN(9)+1) * Scale
			if r.IntN(3) == 0 {
				values[i] = Points(r.IntN(10_000))
			}
		}
		got := normalize(NormalizeZScore, values)
		n, sum, squares := int64(len(values)), int64(0), int64(0)
		for _, v := range values {
			sum, squares = sum+int64(v), squares+int64(v)*int64(v)
		}
		variance := n*squares - sum*sum
		for i, v := range values {
			want := Points(0)
			if variance > 0 {
				d := new(big.Float).SetPrec(200).SetInt64(1000 * (n*int64(v) - sum))
				d.Quo(d, new(big.Float).SetPrec(200).Sqrt(new(big.Float).SetPrec(200).SetInt64(variance)))
				near, _ := d.Add(d, big.NewFloat(0.5)).Float64()
				want = Points(math.Floor(near))
			}
			if got[i] != want {
				t.Fatalf("%v: z-score of %s is %s, want %s", values, v, got[i], want)
			}
		}
	}
	// -0.5 and 2 with a standard deviation of 4, to the thousandth.
	if got := normalize(NormalizeZScore, []Points{0, 0, 0, 0, 10 * Scale}); !slices.Equal(got, []Points{-500, -500, -500, -500, 2000}) {
		t.Errorf("z-scores %v", got)
	}
}

// mlh-stack: each judge picks three, for 3, 2 and 1 points.
//
//	ada 3+2+3 = 8, bob 2+3 = 5, cem 1+2 = 3, dan 1; ece was seen and not picked
func TestRubricStackGoldenTable(t *testing.T) {
	t.Parallel()
	p := panel{
		config:   `{"preset": "mlh-stack", "minJudges": 2}`,
		entrants: []string{"ada", "bob", "cem", "dan", "ece", "fay"},
		cards: []string{
			"ali ada 1", "ali bob 2", "ali cem 3", "ali ece -",
			"can bob 1", "can ada 2", "can dan 3", "can ece -",
			"efe ada 1", "efe cem 2", "efe bob -",
		},
	}
	p.want(t, "1 ada 8", "2 bob 5", "3 cem 3", "4 dan 1 ?", "5 ece 0", "- fay")
	// Five picks give 5 points for the first.
	p.config, p.cards = `{"preset": "mlh-stack", "picks": 5}`, []string{"ali ada 1", "can bob 5", "ali bob 2"}
	p.want(t, "1 ada 5", "1 bob 5", "- cem", "- dan", "- ece", "- fay")
	// With fewer picks since, one past them does not count.
	p.config = `{"preset": "mlh-stack", "picks": 1}`
	p.want(t, "1 ada 1", "- bob", "- cem", "- dan", "- ece", "- fay")
	// Nor do points given while the Stage had criteria.
	in := p.input(t)
	in.Judged = append(in.Judged, JudgeScore{JudgeID: named("jüri efe"), EntrantID: named("cem"), Points: map[uuid.UUID]Points{named("Teknik"): 4 * Scale}})
	if got := p.rows(t, in); !slices.Contains(got, "- cem") {
		t.Errorf("rows %q", got)
	}
}

func TestRubricSheet(t *testing.T) {
	t.Parallel()
	in := panel{criteria: []string{`Teknik {"weight": 0.5, "scale": [0, 5]}`, "Sunum"}}.input(t)
	bare := panel{criteria: []string{"Teknik", "Sunum"}}.input(t)
	for config, tc := range map[string]struct {
		items []Item
		picks int
		on    []Criterion
	}{
		`{"preset": "weighted"}`:              {in.Items, 0, []Criterion{{Weight: 500, Low: 0, High: 5000}, {Weight: 1000, Low: 1000, High: 10_000}}},
		`{"preset": "devpost"}`:               {bare.Items, 0, []Criterion{{Weight: 1000, Low: 1000, High: 5000}, {Weight: 1000, Low: 1000, High: 5000}}},
		`{"preset": "mlh-stack"}`:             {nil, 3, nil},
		`{"preset": "mlh-stack", "picks": 5}`: {in.Items, 5, nil},
	} {
		picks, on, err := Rubric{}.Sheet(json.RawMessage(config), tc.items)
		if err != nil || picks != tc.picks || !slices.Equal(on, tc.on) {
			t.Errorf("%s: %d picks, %+v, %v", config, picks, on, err)
		}
	}
}

// A criterion added or rescaled after somebody judged: what they gave outside
// it does not count, and the Entrant is judged again in part.
func TestRubricCountsWhatFitsTheCriterion(t *testing.T) {
	t.Parallel()
	p := panel{
		config:   `{"preset": "weighted", "minJudges": 1}`,
		criteria: []string{`Teknik {"scale": [1, 5]}`, "Sunum"},
		entrants: []string{"ada", "bob", "cem"},
		cards:    []string{"ali ada 5 10", "can ada 7 8", "ali bob 4 -", "can cem 9 -"},
	}
	p.want(t, "1 ada 14 (5/1 9/2) ?", "2 bob 4 (4/1 0/0) ?", "- cem")
	// Points of nobody: an Entrant who is out, a question of another Stage.
	in := p.input(t)
	in.Entrants = in.Entrants[1:]
	in.Judged[2].Points[named("başka")] = 3 * Scale
	if got := p.rows(t, in); !slices.Equal(got, []string{"1 bob 4 (4/1 0/0) ?", "- ada", "- cem"}) {
		t.Errorf("rows %q", got)
	}
	// And a normalization reads the counted ones alone: can gave ada's Teknik
	// 7, outside the scale, so ali's 5 and 4 are all there is.
	p.config = `{"preset": "weighted", "normalization": "minmax"}`
	p.want(t, "1 ada 1.5 (1/1 0.5/2) ?", "2 bob 0 (0/1 0/0) ?", "- cem")
}

func TestRubricStandingsWithoutCriteriaOrCards(t *testing.T) {
	t.Parallel()
	for name, p := range map[string]panel{
		"no cards":    {config: jam.config, criteria: jam.criteria, entrants: []string{"ada"}},
		"no criteria": {config: jam.config, entrants: []string{"ada"}, cards: []string{"ali ada"}},
	} {
		if got := p.rows(t, p.input(t)); !slices.Equal(got, []string{"- ada"}) {
			t.Errorf("%s: %q", name, got)
		}
	}
	in := jam.input(t)
	in.Config = json.RawMessage(`{"preset": "x"}`)
	if _, err := (Rubric{}).Standings(in); err == nil {
		t.Error("an unknown preset has standings")
	}
}

func refusedOrNone(t *testing.T, err error) []string {
	t.Helper()
	if err == nil {
		return nil
	}
	return refusedSettings(t, err)
}

func TestRubricValidate(t *testing.T) {
	t.Parallel()
	for config, want := range map[string][]string{
		`{"preset": "devpost"}`: nil,
		`{"preset": "weighted", "aggregate": "median", "normalization": "zscore", "minJudges": 3}`: nil,
		`{"preset": "mlh-stack", "picks": 5, "minJudges": 2, "tieChain": ["shared"]}`:              nil,
		`{}`:                         {"preset"},
		`{"preset": "icpc", "x": 1}`: {"preset"},
		`{"preset": "devpost", "aggregate": "x"}`:                                              {"aggregate"},
		`{"preset": "devpost", "minJudges": 0}`:                                                {"minJudges"},
		`{"preset": "devpost", "minJudges": 101}`:                                              {"minJudges"},
		`{"preset": "devpost", "minJudges": 1.5}`:                                              {"minJudges"},
		`{"preset": "devpost", "picks": 3}`:                                                    {"picks"},
		`{"preset": "devpost", "normalization": "max", "tieChain": ["last_accepted"], "y": 1}`: {"normalization", "tieChain", "y"},
		`{"preset": "mlh-stack", "picks": 0}`:                                                  {"picks"},
		`{"preset": "mlh-stack", "picks": 11}`:                                                 {"picks"},
		`{"preset": "mlh-stack", "aggregate": "mean", "tieChain": ["higher_item"]}`:            {"tieChain", "aggregate"},
	} {
		if got := refusedOrNone(t, Rubric{}.Validate(json.RawMessage(config))); !slices.Equal(got, want) {
			t.Errorf("%s: refused %v, want %v", config, got, want)
		}
	}
	for _, c := range []struct {
		preset, item string
		want         []string
	}{
		{"weighted", `{}`, nil},
		{"weighted", `{"weight": 0.3, "scale": [1, 10]}`, nil},
		{"weighted", `{"weight": 1000, "scale": [0, 0.5]}`, nil},
		{"weighted", `{"weight": 0}`, []string{"weight"}},
		{"weighted", `{"weight": 1001}`, []string{"weight"}},
		{"weighted", `{"weight": null, "scale": [5, 5], "points": 3}`, []string{"weight", "scale", "points"}},
		{"weighted", `{"scale": [1]}`, []string{"scale"}},
		{"weighted", `{"scale": [1, 2, 3]}`, []string{"scale"}},
		{"weighted", `{"scale": [-1, 5]}`, []string{"scale"}},
		{"weighted", `{"scale": [0, 1001]}`, []string{"scale"}},
		{"devpost", `{}`, nil},
		{"devpost", `{"weight": 2}`, []string{"weight"}},
	} {
		if got := refusedOrNone(t, Rubric{}.ValidateItem(json.RawMessage(`{"preset": "`+c.preset+`"}`), json.RawMessage(c.item))); !slices.Equal(got, c.want) {
			t.Errorf("%s %s: refused %v, want %v", c.preset, c.item, got, c.want)
		}
	}
	// Picking has no criteria.
	if err := (Rubric{}).ValidateItem(json.RawMessage(`{"preset": "mlh-stack"}`), json.RawMessage(`{}`)); err == nil {
		t.Error("mlh-stack takes a criterion")
	}
}
