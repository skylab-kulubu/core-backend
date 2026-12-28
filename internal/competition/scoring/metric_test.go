package scoring

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// predicted is a metric Stage on paper: predictions are "ada 80 70 5" (who, the
// public score, the private one, the minute), with "*" at the end of a chosen
// one.
type predicted struct {
	config   string
	entrants []string
	sent     []string
	bonus    map[string]Points
}

var opened = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// table is the ranking as "1 ada 80 [90]", the public score beside a private
// one.
func (c predicted) table(t *testing.T, private bool, asOf time.Time) []string {
	t.Helper()
	in := Input{Config: json.RawMessage(c.config), Private: private, AsOf: asOf}
	names := map[uuid.UUID]string{}
	for _, name := range c.entrants {
		in.Entrants, names[named(name)] = append(in.Entrants, named(name)), name
	}
	for _, line := range c.sent {
		line, final := strings.CutSuffix(line, "*")
		f := strings.Fields(line)
		var minute int
		fmt.Sscan(f[3], &minute)
		in.Predictions = append(in.Predictions, Prediction{
			EntrantID: named(f[0]), Public: points(t, f[1]), Private: points(t, f[2]), SubmittedAt: opened.Add(time.Duration(minute) * time.Minute), Final: final,
		})
	}
	for name, value := range c.bonus {
		in.Adjustments = append(in.Adjustments, Adjustment{EntrantID: named(name), Value: value})
	}
	standings, err := Metric{}.Standings(in)
	if err != nil {
		t.Fatal(err)
	}
	chain, err := Metric{}.TieChain(in.Config)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, row := range Rank(standings, chain, nil) {
		line := fmt.Sprintf("%d %s %s", row.Rank, names[row.EntrantID], row.Score)
		if row.PublicScore != nil {
			line += fmt.Sprintf(" [%s]", row.PublicScore)
		}
		out = append(out, line)
	}
	return out
}

func TestMetricStandings(t *testing.T) {
	c := predicted{
		entrants: []string{"ada", "alan", "grace", "linus", "ken"},
		sent: []string{
			// Ada's best public one is not her best private one; she chose two.
			"ada 90 60 1", "ada 80 75 2*", "ada 70 72 3*", "ada 60 99 4",
			// Alan chose one: his best public one of the others counts too.
			"alan 88 74 1", "alan 70 73 2*", "alan 60 98 3",
			// Grace chose none.
			"grace 85 70 5", "grace 84 76 6", "grace 83 97 7",
			// Linus ties with Ada on the public score, later.
			"linus 90 10 9",
			// Not of the Stage.
			"hedy 100 100 1",
		},
		bonus: map[string]Points{"linus": 1000, "ken": 5000},
	}
	if got, want := c.table(t, false, time.Time{}), []string{"1 linus 91", "2 ada 90", "3 alan 88", "4 grace 85"}; !slices.Equal(got, want) {
		t.Errorf("while it runs: %v, want %v", got, want)
	}
	if got, want := c.table(t, true, time.Time{}), []string{"1 grace 76 [85]", "2 ada 75 [90]", "3 alan 74 [88]", "4 linus 11 [90]"}; !slices.Equal(got, want) {
		t.Errorf("the result: %v, want %v", got, want)
	}
	if got, want := c.table(t, false, opened.Add(2*time.Minute)), []string{"1 ada 90", "2 alan 88"}; !slices.Equal(got, want) {
		t.Errorf("as of the second minute: %v, want %v", got, want)
	}
	c.config = `{"finalSelections": 1}`
	if got, want := c.table(t, true, time.Time{}), []string{"1 ada 75 [90]", "2 alan 73 [88]", "3 grace 70 [85]", "4 linus 11 [90]"}; !slices.Equal(got, want) {
		t.Errorf("one counts: %v, want %v", got, want)
	}
}

func TestMetricTies(t *testing.T) {
	c := predicted{
		entrants: []string{"ada", "alan", "grace"},
		sent:     []string{"ada 80 70 5", "alan 80 70 4", "grace 80 70 5", "alan 10 70 1"},
	}
	if got, want := c.table(t, false, time.Time{}), []string{"1 alan 80", "2 ada 80", "2 grace 80"}; !sameRows(got, want) {
		t.Errorf("the earlier one: %v, want %v", got, want)
	}
	// Two of Alan's are worth the same: the earlier one is what he is there with.
	if got, want := c.table(t, true, time.Time{}), []string{"1 alan 70 [80]", "2 ada 70 [80]", "2 grace 70 [80]"}; !sameRows(got, want) {
		t.Errorf("the result: %v, want %v", got, want)
	}
	c.config = `{"tieChain": ["shared"]}`
	if got, want := c.table(t, false, time.Time{}), []string{"1 ada 80", "1 alan 80", "1 grace 80"}; !sameRows(got, want) {
		t.Errorf("shared: %v, want %v", got, want)
	}
}

// sameRows are the same rows, whatever the order of those with one rank.
func sameRows(got, want []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want)))
}

// An error's score is below zero: the smaller one is ahead.
func TestMetricErrorsRankTheSmallerFirst(t *testing.T) {
	c := predicted{config: `{"metric": "rmse"}`, entrants: []string{"ada", "alan"}, sent: []string{"ada -1.5 -1.2 1", "alan -0.4 -2.1 2", "ada -3 -0.1 3"}}
	if got, want := c.table(t, false, time.Time{}), []string{"1 alan -0.4", "2 ada -1.5"}; !slices.Equal(got, want) {
		t.Errorf("while it runs: %v, want %v", got, want)
	}
	if got, want := c.table(t, true, time.Time{}), []string{"1 ada -0.1 [-1.5]", "2 alan -2.1 [-0.4]"}; !slices.Equal(got, want) {
		t.Errorf("the result: %v, want %v", got, want)
	}
}

func TestMetricSettings(t *testing.T) {
	c, err := ReadMetric(nil)
	if err != nil || c.Metric != MetricAccuracy || c.PublicFraction != 300 || c.DailyLimit != 5 || c.FinalSelections != 2 || c.MaxFileMiB != MaxPredictionMiB || !slices.Equal(c.chain, []TieRule{EarlierPrediction}) {
		t.Fatalf("the defaults: %+v, %v", c, err)
	}
	for _, preset := range (Metric{}).Describe().Presets {
		if got, err := ReadMetric(preset.Config); err != nil || got.Metric != c.Metric || got.DailyLimit != c.DailyLimit || got.PublicFraction != c.PublicFraction {
			t.Errorf("the preset %s: %+v, %v", preset.Key, got, err)
		}
	}
	for config, field := range map[string]string{
		`{"metric": "auc"}`: "metric", `{"publicFraction": 0}`: "publicFraction", `{"publicFraction": 1}`: "publicFraction",
		`{"dailyLimit": 0}`: "dailyLimit", `{"dailyLimit": 101}`: "dailyLimit", `{"finalSelections": 11}`: "finalSelections",
		`{"maxFileMib": 11}`: "maxFileMib", `{"tieChain": ["penalty"]}`: "tieChain", `{"seed": "x"}`: "seed", `{"preset": "icpc"}`: "preset",
	} {
		var refused *SettingError
		if _, err := ReadMetric(json.RawMessage(config)); !errors.As(err, &refused) || !slices.Equal(refused.Fields, []string{field}) {
			t.Errorf("%s: %v", config, err)
		}
	}
}
