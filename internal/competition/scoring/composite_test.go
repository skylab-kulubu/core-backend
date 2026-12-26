package scoring

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"testing"

	"github.com/google/uuid"
)

func ranking(scores ...Points) []Ranked {
	out := make([]Ranked, len(scores))
	for i, s := range scores {
		out[i] = Ranked{Standing: Standing{EntrantID: uuid.NewSHA1(uuid.NameSpaceOID, []byte{byte(i)}), Score: s}}
	}
	return out
}

// What each normalization makes of a Stage's scores, to the thousandth.
func TestWeighGoldenTable(t *testing.T) {
	t.Parallel()
	const p = Scale
	for _, c := range []struct {
		name, normalization string
		weight              Points
		scores, want        []Points
	}{
		{"none takes the percent of the points", NormalizeNone, 30 * p, []Points{100 * p, 50 * p, 0, -10 * p}, []Points{30 * p, 15 * p, 0, -3 * p}},
		{"none rounds the half up", NormalizeNone, 50 * p, []Points{1, 3, -1, -3}, []Points{1, 2, 0, -1}},
		{"max divides by the highest", NormalizeMax, 40 * p, []Points{300 * p, 100 * p, 0}, []Points{40 * p, 13333, 0}},
		{"max rounds the half up", NormalizeMax, 1, []Points{2 * p, p, 999}, []Points{1, 1, 0}},
		{"max gives nothing below zero", NormalizeMax, 40 * p, []Points{100 * p, -50 * p}, []Points{40 * p, 0}},
		{"max by a low highest", NormalizeMax, 50 * p, []Points{p, -500 * p}, []Points{50 * p, 0}},
		{"max gives nothing without a score above zero", NormalizeMax, 40 * p, []Points{0, 0, -5 * p}, []Points{0, 0, 0}},
		{"minmax puts the lowest at zero", NormalizeMinMax, 60 * p, []Points{90 * p, 50 * p, 30 * p}, []Points{60 * p, 20 * p, 0}},
		{"minmax with scores below zero", NormalizeMinMax, 100 * p, []Points{10 * p, 0, -10 * p}, []Points{100 * p, 50 * p, 0}},
		{"minmax gives all of it to equals", NormalizeMinMax, 60 * p, []Points{5 * p, 5 * p}, []Points{60 * p, 60 * p}},
		{"no weight gives nothing", NormalizeMinMax, 0, []Points{9 * p, p}, []Points{0, 0}},
		{"nobody", NormalizeMax, 60 * p, nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ranked := ranking(c.scores...)
			got, err := WeightedStage{Weight: c.weight, Ranking: ranked}.Weigh(c.normalization)
			if err != nil || len(got) != len(c.want) {
				t.Fatalf("%v, %v", got, err)
			}
			for i, want := range c.want {
				if got[ranked[i].EntrantID] != want {
					t.Errorf("%s of %s gives %s, want %s", c.scores[i], c.normalization, got[ranked[i].EntrantID], want)
				}
			}
		})
	}
}

func TestWeighRefuses(t *testing.T) {
	t.Parallel()
	if _, err := (WeightedStage{Weight: FullWeight, Ranking: ranking(1)}).Weigh("log"); err == nil {
		t.Error("an unknown normalization")
	}
	if _, err := (WeightedStage{Weight: 2 * FullWeight, Ranking: ranking(math.MaxInt64)}).Weigh(NormalizeNone); !errors.Is(err, errOverflow) {
		t.Errorf("a sum that does not fit: %v", err)
	}
	if _, err := Total(math.MaxInt64, 1); !errors.Is(err, errOverflow) {
		t.Errorf("a total that does not fit: %v", err)
	}
	if got, err := Total(1, 2, -4); err != nil || got != -1 {
		t.Errorf("total %d, %v", got, err)
	}
}

func TestSameScale(t *testing.T) {
	t.Parallel()
	const fixed, icpc = `{"preset":"fixed","tieChain":["last_accepted"]}`, `{"preset":"icpc","penaltyMinutes":20}`
	for _, c := range []struct {
		strategy, config, other, otherConfig string
		want                                 bool
	}{
		{"manual", `{}`, "manual", `{}`, true},
		{"manual", `{}`, "problems", fixed, false},
		{"problems", fixed, "problems", `{"preset":"fixed"}`, true},
		{"problems", icpc, "problems", `{"preset":"icpc","penaltyMinutes":10}`, true},
		{"problems", icpc, "problems", fixed, false},
		{"rubric", `{"preset":"weighted","normalization":"zscore"}`, "rubric", `{"preset":"weighted"}`, false},
		{"rubric", `{"preset":"weighted","normalization":"none"}`, "rubric", `{"preset":"weighted"}`, true},
		{"rubric", `{"preset":"weighted","normalization":"zscore","minJudges":2}`, "rubric", `{"preset":"weighted","normalization":"zscore"}`, true},
	} {
		if got := SameScale(c.strategy, json.RawMessage(c.config), c.other, json.RawMessage(c.otherConfig)); got != c.want {
			t.Errorf("%s %s and %s %s: %v", c.strategy, c.config, c.other, c.otherConfig, got)
		}
	}
}

func TestPlacePoints(t *testing.T) {
	t.Parallel()
	ranked := ranking(40, 30, 30, 10, 5)
	for i, rank := range []int{1, 2, 2, 4, 5} {
		ranked[i].Rank = rank
	}
	got := PlacePoints(ranked, []Points{25, 18, 15, 12})
	var given []Points
	for _, r := range ranked {
		given = append(given, got[r.EntrantID])
	}
	if want := []Points{25, 18, 18, 12, 0}; !slices.Equal(given, want) {
		t.Errorf("places give %v, want %v", given, want)
	}
}

func TestParseSumReadsWhatIsWritten(t *testing.T) {
	t.Parallel()
	for _, p := range []Points{0, 1, -1, 999, -1500, 50500, math.MaxInt64, -math.MaxInt64} {
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := ParseSum(json.Number(raw)); err != nil || got != p {
			t.Errorf("%s reads %d, want %d, %v", raw, got, p, err)
		}
	}
	for _, raw := range []json.Number{"", "-", "1e5", "1.2345", "a", "1.-2", "--1", "99999999999999999999"} {
		if _, err := ParseSum(raw); !errors.Is(err, ErrInvalidPoints) {
			t.Errorf("%q: %v", raw, err)
		}
	}
}
