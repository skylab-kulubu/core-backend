package smallgroup

import (
	"math/rand/v2"
	"reflect"
	"testing"
)

func TestThreshold(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		n             int64
		few, withheld bool
	}{{0, true, false}, {1, true, true}, {9, true, true}, {10, false, false}, {11, false, false}} {
		if Few(c.n) != c.few || Withheld(c.n) != c.withheld {
			t.Errorf("%d: few %t, withheld %t", c.n, Few(c.n), Withheld(c.n))
		}
	}
}

func TestPart(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		total, part int64
		given       bool
	}{
		{0, 0, true}, {40, 0, true}, {40, 9, false}, {40, 10, true}, {40, 30, true},
		// The rest of the total is what is small.
		{40, 31, false}, {40, 40, true},
		{5, 5, false}, {5, 0, true},
	} {
		got := Part(c.total, c.part)
		if (got != nil) != c.given || got != nil && *got != c.part {
			t.Errorf("%d of %d: %v", c.part, c.total, got)
		}
	}
}

func TestRows(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		rows  []Row
		want  []Row
		given bool
	}{
		{"no row", nil, []Row{}, true},
		{"zeros", []Row{{"a", 0}}, []Row{}, true},
		{"none small", []Row{{"b", 10}, {"a", 40}, {"c", 10}}, []Row{{"a", 40}, {"b", 10}, {"c", 10}}, true},
		{"one small row takes the smallest left with it", []Row{{"a", 40}, {"b", 12}, {"c", 9}}, []Row{{"a", 40}, {Other, 21}}, true},
		{"two small rows of 10", []Row{{"a", 40}, {"b", 12}, {"c", 9}, {"d", 1}}, []Row{{"a", 40}, {"b", 12}, {Other, 10}}, true},
		{"two small rows of 9", []Row{{"a", 40}, {"b", 12}, {"c", 5}, {"d", 4}}, []Row{{"a", 40}, {Other, 21}}, true},
		{"one small row beside one", []Row{{"a", 40}, {"b", 9}}, nil, false},
		{"small rows only", []Row{{"a", 9}, {"b", 9}}, nil, false},
		{"one small row", []Row{{"a", 9}}, nil, false},
		{"one row", []Row{{"a", 10}}, []Row{{"a", 10}}, true},
		{"its own other", []Row{{Other, 30}, {"a", 12}}, []Row{{"a", 12}, {Other, 30}}, true},
		{"its own other alone", []Row{{Other, 30}}, []Row{{Other, 30}}, true},
		{"its own other is small", []Row{{"a", 40}, {"b", 12}, {Other, 9}}, []Row{{"a", 40}, {Other, 21}}, true},
		{"its own other takes the small ones", []Row{{"a", 40}, {Other, 30}, {"b", 3}}, []Row{{"a", 40}, {Other, 33}}, true},
	} {
		got, given := Rows(c.rows)
		if given != c.given || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v %t, want %v %t", c.name, got, given, c.want, c.given)
		}
	}
}

func TestSeries(t *testing.T) {
	t.Parallel()
	const hidden = -1
	for _, c := range []struct {
		name     string
		counts   []int64
		want     []int64
		withheld bool
	}{
		{"none", nil, []int64{}, false},
		{"zeros are given", []int64{0, 10, 0}, []int64{0, 10, 0}, false},
		{"one small day takes the smallest other with it", []int64{40, 0, 9, 12}, []int64{40, 0, hidden, hidden}, true},
		{"two small days of 10", []int64{40, 9, 1, 12}, []int64{40, hidden, hidden, 12}, true},
		{"two small days of 9", []int64{40, 5, 4, 12}, []int64{40, hidden, hidden, hidden}, true},
		{"small days only", []int64{9, 0, 9}, []int64{hidden, 0, hidden}, true},
		{"one small day alone", []int64{0, 9}, nil, true},
		{"two that are few together", []int64{5, 4}, nil, true},
	} {
		got, withheld := Series(c.counts)
		var plain []int64
		if got != nil {
			plain = []int64{}
		}
		for _, n := range got {
			if n == nil {
				plain = append(plain, hidden)
			} else {
				plain = append(plain, *n)
			}
		}
		if withheld != c.withheld || !reflect.DeepEqual(plain, c.want) {
			t.Errorf("%s: %v %t, want %v %t", c.name, plain, withheld, c.want, c.withheld)
		}
	}
}

// Whatever the counts, what is given taken from the total leaves nothing, or
// two counts and at least Min.
func TestNothingIsFoundBySubtraction(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(1, 2))
	names := []string{"a", "b", "c", "d", "e", "", Other}
	for range 20000 {
		var rows []Row
		var counts []int64
		small := map[string]int64{}
		var total int64
		for _, name := range names[:1+r.IntN(len(names))] {
			n := r.Int64N(25)
			rows, counts, total = append(rows, Row{name, n}), append(counts, n), total+n
			if Withheld(n) {
				small[name] = n
			}
		}
		if shown, ok := Rows(rows); ok {
			var sum int64
			for _, s := range shown {
				sum += s.Count
				if Withheld(s.Count) {
					t.Fatalf("%v: shows %v", rows, shown)
				}
				if n, was := small[s.Name]; was && s.Name != Other {
					t.Fatalf("%v: shows %q, which is %d", rows, s.Name, n)
				}
				if s.Name == Other && len(small) == 1 && small[Other] == 0 {
					// One small row: something else is in there with it.
					for _, n := range small {
						if s.Count-n < Min {
							t.Fatalf("%v: %v gives %d away", rows, shown, n)
						}
					}
				}
			}
			if sum != total {
				t.Fatalf("%v: %v adds up to %d, not %d", rows, shown, sum, total)
			}
		}
		if shown, withheld := Series(counts); shown != nil {
			rest, hidden := total, 0
			for i, n := range shown {
				if n == nil {
					hidden++
					continue
				}
				if *n != counts[i] || Withheld(*n) {
					t.Fatalf("%v: shows %d", counts, *n)
				}
				rest -= *n
			}
			if withheld != (hidden > 0) || hidden == 1 || hidden > 0 && rest < Min || hidden == 0 && rest != 0 {
				t.Fatalf("%v: %d withheld, %d left", counts, hidden, rest)
			}
		}
	}
}
