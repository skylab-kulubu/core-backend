package scoring

import (
	"encoding/json"
	"errors"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestParsePoints(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]Points{
		"30": 30_000, "0": 0, "-2": -2_000, "50.5": 50_500, "0.125": 125, "-0.001": -1, "60.10": 60_100,
		"1000000000": MaxPoints,
	} {
		got, err := ParsePoints(raw)
		if err != nil || got != want {
			t.Errorf("ParsePoints(%q) = %d, %v; want %d", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "-", "1.2345", "1e3", "abc", "1.", ".5", "+3", "1000000000.001", "-1000000000.001", "99999999999999999999", "1 "} {
		if got, err := ParsePoints(raw); !errors.Is(err, ErrInvalidPoints) {
			t.Errorf("ParsePoints(%q) = %d, %v; want ErrInvalidPoints", raw, got, err)
		}
	}
}

func TestPointsJSON(t *testing.T) {
	t.Parallel()
	for p, want := range map[Points]string{30_000: "30", 50_500: "50.5", 125: "0.125", -1: "-0.001", 0: "0", -2_100: "-2.1"} {
		got, err := json.Marshal(p)
		if err != nil || string(got) != want {
			t.Errorf("Marshal(%d) = %s, %v; want %s", p, got, err, want)
		}
		var back Points
		if err := json.Unmarshal(got, &back); err != nil || back != p {
			t.Errorf("Unmarshal(%s) = %d, %v", got, back, err)
		}
	}
	var p Points
	for _, raw := range []string{`"30"`, `null`, `1e3`, `true`, `30.0001`} {
		if err := json.Unmarshal([]byte(raw), &p); err == nil {
			t.Errorf("Unmarshal(%s) accepted", raw)
		}
	}
}

func TestManualValidate(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{``, `null`, `{}`, ` { } `, `{"tieChain":[]}`, `{"tieChain":["shared"]}`} {
		if err := (Manual{}).Validate(json.RawMessage(ok)); err != nil {
			t.Errorf("Validate(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{`[]`, `{"columns":["Tur 1"]}`, `3`, `{`, `{"tieChain":["higher_item"]}`,
		`{"tieChain":["coin_flip"]}`, `{"tieChain":["shared","shared"]}`, `{"tieChain":"shared"}`} {
		if err := (Manual{}).Validate(json.RawMessage(bad)); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("Validate(%q) = %v, want ErrInvalidConfig", bad, err)
		}
	}
}

func ids(n int) []uuid.UUID {
	out := make([]uuid.UUID, n)
	for i := range out {
		out[i] = uuid.New()
	}
	return out
}

func TestManualSumsManualEntriesOfActiveEntrants(t *testing.T) {
	t.Parallel()
	e := ids(4)
	at := time.Date(2026, 10, 12, 18, 0, 0, 0, time.UTC)
	in := Input{
		Entrants: e[:3],
		Entries: []Entry{
			{EntrantID: e[0], Source: SourceManual, Value: 30_000, OccurredAt: at},
			{EntrantID: e[0], Source: SourceManual, Value: 20_500, OccurredAt: at},
			{EntrantID: e[1], Source: SourceManual, Value: 60_000, OccurredAt: at},
			// Not a manual row: the manual strategy does not read it.
			{EntrantID: e[1], Source: "native", Value: 1_000_000, OccurredAt: at},
			// e[2] has no entry: not in the standings.
			// e[3] is not an active Entrant: never counted.
			{EntrantID: e[3], Source: SourceManual, Value: 90_000, OccurredAt: at},
		},
	}
	got, err := Manual{}.Standings(in)
	if err != nil {
		t.Fatal(err)
	}
	want := map[uuid.UUID]Points{e[0]: 50_500, e[1]: 60_000}
	if len(got) != len(want) {
		t.Fatalf("standings %+v", got)
	}
	for _, s := range got {
		if want[s.EntrantID] != s.Score || len(s.TieKeys) != 0 {
			t.Errorf("standing %+v, want score %d", s, want[s.EntrantID])
		}
	}
}

// A row recorded after AsOf never counts (a later freeze of the scores
// builds on it).
func TestManualIgnoresEntriesAfterAsOf(t *testing.T) {
	t.Parallel()
	e := ids(1)
	asOf := time.Date(2026, 10, 12, 18, 0, 0, 0, time.UTC)
	got, err := Manual{}.Standings(Input{
		Entrants: e,
		AsOf:     asOf,
		Entries: []Entry{
			{EntrantID: e[0], Source: SourceManual, Value: 30_000, OccurredAt: asOf},
			{EntrantID: e[0], Source: SourceManual, Value: 20_000, OccurredAt: asOf.Add(time.Second)},
		},
	})
	if err != nil || len(got) != 1 || got[0].Score != 30_000 {
		t.Fatalf("standings %+v, %v", got, err)
	}
}

func TestManualRefusesOverflow(t *testing.T) {
	t.Parallel()
	e := ids(1)
	entries := make([]Entry, 0, 10)
	for range 10 {
		entries = append(entries, Entry{EntrantID: e[0], Source: SourceManual, Value: Points(1 << 62)})
	}
	if _, err := (Manual{}).Standings(Input{Entrants: e, Entries: entries}); err == nil {
		t.Fatal("overflowing sum accepted")
	}
}

func TestRankSharesRankOnEqualScores(t *testing.T) {
	t.Parallel()
	e := ids(5)
	got := Rank([]Standing{
		{EntrantID: e[0], Score: 30_000},
		{EntrantID: e[1], Score: 60_000},
		{EntrantID: e[2], Score: 60_000},
		{EntrantID: e[3], Score: 50_000},
		{EntrantID: e[4], Score: 30_000},
	}, nil, nil)
	ranks := make([]int, len(got))
	scores := make([]Points, len(got))
	for i, r := range got {
		ranks[i], scores[i] = r.Rank, r.Score
	}
	if !slices.Equal(ranks, []int{1, 1, 3, 4, 4}) || !slices.Equal(scores, []Points{60_000, 60_000, 50_000, 30_000, 30_000}) {
		t.Fatalf("ranks %v scores %v", ranks, scores)
	}
}

// ranksOf are the ranks of ids in got, in ids' order.
func ranksOf(got []Ranked, ids []uuid.UUID) []int {
	out := make([]int, len(ids))
	for i, id := range ids {
		for _, r := range got {
			if r.EntrantID == id {
				out[i] = r.Rank
			}
		}
	}
	return out
}

func TestRankReadsTheTieChainAfterTheScore(t *testing.T) {
	t.Parallel()
	e := ids(4)
	standings := []Standing{
		{EntrantID: e[0], Score: 3, TieKeys: map[TieRule]int64{HigherItem: -120, FewerSubmissions: 5}},
		{EntrantID: e[1], Score: 3, TieKeys: map[TieRule]int64{HigherItem: -100, FewerSubmissions: 1}},
		{EntrantID: e[2], Score: 3, TieKeys: map[TieRule]int64{HigherItem: -120, FewerSubmissions: 5}},
		{EntrantID: e[3], Score: 2, TieKeys: map[TieRule]int64{HigherItem: -900}},
	}
	for name, tc := range map[string]struct {
		chain []TieRule
		want  []int
	}{
		"empty":                 {nil, []int{1, 1, 1, 4}},
		"shared":                {[]TieRule{Shared}, []int{1, 1, 1, 4}},
		"higher item":           {[]TieRule{HigherItem, FewerSubmissions}, []int{1, 3, 1, 4}},
		"fewer submissions":     {[]TieRule{FewerSubmissions, HigherItem}, []int{2, 1, 2, 4}},
		"higher item, no other": {[]TieRule{HigherItem, Shared}, []int{1, 3, 1, 4}},
	} {
		if got := ranksOf(Rank(standings, tc.chain, nil), e); !slices.Equal(got, tc.want) {
			t.Errorf("%s: ranks %v, want %v", name, got, tc.want)
		}
	}
}

// A decision orders only Entrants that are tied, after the chain, and only
// while everyone in the tie is one it was about.
func TestRankAppliesDecisionsToTheirOwnTieOnly(t *testing.T) {
	t.Parallel()
	e := ids(5)
	a, b, c, d, x := e[0], e[1], e[2], e[3], e[4]
	over := func(w uuid.UUID, o ...uuid.UUID) TieDecision { return TieDecision{Winner: w, Over: o} }
	abc := []uuid.UUID{a, b, c}
	for name, tc := range map[string]struct {
		tied      []uuid.UUID // at 60; d is at 50 unless it is one of them
		decisions []TieDecision
		want      []int // the ranks of a, b, c, d and x, 0 for who is not in it
		reopened  bool
		lapsed    []bool
	}{
		"none":  {abc, nil, []int{1, 1, 1, 4, 0}, false, nil},
		"b won": {abc, []TieDecision{over(b, a, c)}, []int{2, 1, 2, 4, 0}, false, []bool{false}},
		"b won, then c": {abc, []TieDecision{over(b, a, c), over(c, a)},
			[]int{3, 1, 2, 4, 0}, false, []bool{false, false}},
		"never past another score": {abc, []TieDecision{over(d, a, b, c)}, []int{1, 1, 1, 4, 0}, false, []bool{false}},
		"one not in the standings": {abc, []TieDecision{over(uuid.New(), a), over(a, uuid.New())},
			[]int{1, 1, 1, 4, 0}, false, []bool{false, false}},

		// Somebody none of them knows is in the tie: everyone is equal.
		"c came after b won over a": {abc, []TieDecision{over(b, a)}, []int{1, 1, 1, 4, 0}, true, []bool{true}},
		"x came after two decisions": {[]uuid.UUID{a, b, c, x}, []TieDecision{over(b, a, c), over(c, a)},
			[]int{1, 1, 1, 5, 1}, true, []bool{true, true}},
		"x came, and won": {[]uuid.UUID{a, b, c, x}, []TieDecision{over(b, a, c), over(c, a), over(x, a, b, c)},
			[]int{2, 2, 2, 5, 1}, true, []bool{true, true, false}},
		"x came, and all is decided again": {[]uuid.UUID{a, b, x}, []TieDecision{over(b, a), over(x, a, b), over(a, b)},
			[]int{2, 3, 0, 4, 1}, false, []bool{true, false, false}},

		// Somebody is gone: what was decided between the others holds.
		"a is gone": {[]uuid.UUID{b, c}, []TieDecision{over(b, a, c), over(c, a)}, []int{0, 1, 2, 3, 0}, false, []bool{false, false}},
		"b is gone": {[]uuid.UUID{a, c}, []TieDecision{over(b, a, c), over(c, a)}, []int{2, 0, 1, 3, 0}, false, []bool{false, false}},
		"c is gone": {[]uuid.UUID{a, b}, []TieDecision{over(b, a, c), over(c, a)}, []int{2, 1, 0, 3, 0}, false, []bool{false, false}},
		"b is gone, a and c were never told apart": {[]uuid.UUID{a, c}, []TieDecision{over(b, a, c)}, []int{1, 0, 1, 3, 0}, false, []bool{false}},
		// d left before c won over a, and is back: b's decision knows it.
		"d is back": {[]uuid.UUID{a, b, c, d}, []TieDecision{over(b, a, c, d), over(c, a)},
			[]int{2, 1, 2, 2, 0}, true, []bool{false, true}},

		// A later decision replaces an earlier one, also once its own
		// newcomer is gone.
		"decided anew for a": {[]uuid.UUID{a, b}, []TieDecision{over(b, a), over(a, b, c)}, []int{1, 2, 0, 3, 0}, false, []bool{true, false}},
		"x won and is gone":  {[]uuid.UUID{a, b}, []TieDecision{over(b, a), over(x, a, b)}, []int{1, 1, 0, 3, 0}, true, []bool{true, false}},
		// b's own decision was revoked: c's did not know b in the tie.
		"without the first": {abc, []TieDecision{over(c, a)}, []int{1, 1, 1, 4, 0}, true, []bool{true}},
	} {
		var standings []Standing
		for _, id := range tc.tied {
			standings = append(standings, Standing{EntrantID: id, Score: 60})
		}
		if !slices.Contains(tc.tied, d) {
			standings = append(standings, Standing{EntrantID: d, Score: 50})
		}
		got := Rank(standings, nil, tc.decisions)
		if ranks := ranksOf(got, e); !slices.Equal(ranks, tc.want) {
			t.Errorf("%s: ranks %v, want %v", name, ranks, tc.want)
		}
		for i, r := range got {
			shares := slices.ContainsFunc(got, func(o Ranked) bool { return o.EntrantID != r.EntrantID && o.Rank == r.Rank })
			if r.TieReopened != (tc.reopened && shares) {
				t.Errorf("%s: row %d reopened %v", name, i, r.TieReopened)
			}
		}
		if lapsed := Lapsed(standings, nil, tc.decisions); !slices.Equal(lapsed, tc.lapsed) {
			t.Errorf("%s: lapsed %v, want %v", name, lapsed, tc.lapsed)
		}
	}
}

func TestManualAddsBonusesAndPenalties(t *testing.T) {
	t.Parallel()
	e := ids(4)
	at := time.Date(2026, 10, 12, 18, 0, 0, 0, time.UTC)
	in := Input{
		Entrants: e[:3],
		AsOf:     at,
		Entries: []Entry{
			{EntrantID: e[0], Source: SourceManual, Value: 60_000, OccurredAt: at},
			{EntrantID: e[1], Source: SourceManual, Value: 50_000, OccurredAt: at},
			{EntrantID: e[3], Source: SourceManual, Value: 90_000, OccurredAt: at},
		},
		Adjustments: []Adjustment{
			{EntrantID: e[0], Value: -20_000, OccurredAt: at},
			{EntrantID: e[1], Value: 5_500, OccurredAt: at},
			{EntrantID: e[1], Value: 1_000, OccurredAt: at.Add(time.Second)}, // after AsOf
			{EntrantID: e[2], Value: 10_000, OccurredAt: at},                 // no score yet
			{EntrantID: e[3], Value: 10_000, OccurredAt: at},                 // not active
		},
	}
	standings, err := Manual{}.Standings(in)
	if err != nil {
		t.Fatal(err)
	}
	got := Rank(standings, nil, nil)
	if len(got) != 2 || got[0].EntrantID != e[1] || got[0].Score != 55_500 || got[1].EntrantID != e[0] || got[1].Score != 40_000 {
		t.Fatalf("the penalty did not change the order: %+v", got)
	}
}

// The input's order never changes the result.
func TestRankAndManualDoNotDependOnInputOrder(t *testing.T) {
	t.Parallel()
	e := ids(8)
	var entries []Entry
	for i, id := range e {
		entries = append(entries, Entry{EntrantID: id, Source: SourceManual, Value: Points((i % 3) * 10_000)})
	}
	want, err := Manual{}.Standings(Input{Entrants: e, Entries: entries})
	if err != nil {
		t.Fatal(err)
	}
	wantRanked := Rank(want, nil, nil)
	r := rand.New(rand.NewPCG(1, 2))
	for range 20 {
		shuffledE := slices.Clone(e)
		shuffledEntries := slices.Clone(entries)
		r.Shuffle(len(shuffledE), func(i, j int) { shuffledE[i], shuffledE[j] = shuffledE[j], shuffledE[i] })
		r.Shuffle(len(shuffledEntries), func(i, j int) { shuffledEntries[i], shuffledEntries[j] = shuffledEntries[j], shuffledEntries[i] })
		got, err := Manual{}.Standings(Input{Entrants: shuffledE, Entries: shuffledEntries})
		if err != nil {
			t.Fatal(err)
		}
		gotRanked := Rank(got, nil, nil)
		if len(gotRanked) != len(wantRanked) {
			t.Fatalf("len %d want %d", len(gotRanked), len(wantRanked))
		}
		for i := range gotRanked {
			if gotRanked[i].EntrantID != wantRanked[i].EntrantID || gotRanked[i].Rank != wantRanked[i].Rank || gotRanked[i].Score != wantRanked[i].Score {
				t.Fatalf("order-dependent result at %d: %+v vs %+v", i, gotRanked[i], wantRanked[i])
			}
		}
	}
}
