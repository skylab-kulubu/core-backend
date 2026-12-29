package scoring

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// contest is a Stage on paper: Entrants and questions by name, submissions in
// minutes and seconds from the start.
type contest struct {
	config string
	// questions are "A", "A=100" or, with subtasks, "A=30,70", in order.
	questions []string
	entrants  []string
	// runs are "ada A + 12:30": who, question, what became of it (+ accepted,
	// - rejected, ! compile error, or "30,0" rejected with what each subtask
	// gave) and the contest's time of it.
	runs []string
	// bonus are the points of a bonus, or of a penalty when negative.
	bonus map[string]Points
	// noStart leaves the Stage without a start.
	noStart bool
}

var contestStart = time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

func (c contest) id(name string) uuid.UUID { return uuid.NewSHA1(uuid.Nil, []byte(name)) }

func (c contest) input(t *testing.T) Input {
	t.Helper()
	in := Input{Config: json.RawMessage(c.config)}
	if !c.noStart {
		in.StartsAt = contestStart
	}
	for _, q := range c.questions {
		key, points, given := strings.Cut(q, "=")
		config := `{}`
		if strings.Contains(points, ",") {
			config = `{"subtasks": [` + points + `]}`
		} else if given {
			config = `{"points": ` + points + `}`
		}
		in.Items = append(in.Items, Item{ID: c.id("question " + key), Key: key, Config: json.RawMessage(config)})
	}
	for _, name := range c.entrants {
		in.Entrants = append(in.Entrants, c.id(name))
	}
	verdicts := map[string]Verdict{"+": Accepted, "-": Rejected, "!": CompileError}
	for _, run := range c.runs {
		f := strings.Fields(run)
		if len(f) != 4 {
			t.Fatalf("run %q", run)
		}
		verdict, plain := verdicts[f[2]]
		var subtasks []Points
		if !plain {
			verdict = Rejected
			for _, p := range strings.Split(f[2], ",") {
				got, err := ParsePoints(p)
				if err != nil {
					t.Fatalf("run %q: %v", run, err)
				}
				subtasks = append(subtasks, got)
			}
		}
		after, err := time.ParseDuration(strings.Replace(f[3], ":", "m", 1) + "s")
		if err != nil {
			t.Fatalf("run %q: %v", run, err)
		}
		in.Entries = append(in.Entries, Entry{
			EntrantID: c.id(f[0]), ItemID: c.id("question " + f[1]), Source: SourceManual, Verdict: verdict, Subtasks: subtasks, OccurredAt: contestStart.Add(after),
		})
	}
	for _, name := range slices.Sorted(maps.Keys(c.bonus)) {
		in.Adjustments = append(in.Adjustments, Adjustment{EntrantID: c.id(name), Value: c.bonus[name], OccurredAt: contestStart})
	}
	return in
}

// ranked is the table the input gives, and the Entrants' names by id.
func (c contest) ranked(t *testing.T, in Input) []Ranked {
	t.Helper()
	if err := (Problems{}).Validate(in.Config); err != nil {
		t.Fatal(err)
	}
	standings, err := Problems{}.Standings(in)
	if err != nil {
		t.Fatal(err)
	}
	chain, err := Problems{}.TieChain(in.Config)
	if err != nil {
		t.Fatal(err)
	}
	return Rank(standings, chain, nil)
}

type goldenRow struct {
	rank int
	name string
	// score is "3 160" with a penalty time, "3 88:22" with one in seconds.
	score string
	// items are one word per question: "+2@90" solved with the second
	// submission in the 90th minute, "-2" two rejected ones, "." none; with
	// subtasks what they gave, "30/40-2" and "30/70+2".
	items string
}

func (c contest) want(t *testing.T, golden []goldenRow) {
	t.Helper()
	in := c.input(t)
	got := c.ranked(t, in)
	names := map[uuid.UUID]string{}
	for _, name := range c.entrants {
		names[c.id(name)] = name
	}
	if len(got) != len(golden) {
		t.Errorf("%d rows, want %d", len(got), len(golden))
	}
	// The golden table lists a shared place by name, core by id.
	byName := slices.Clone(got)
	slices.SortStableFunc(byName, func(a, b Ranked) int {
		return cmp.Or(cmp.Compare(a.Rank, b.Rank), strings.Compare(names[a.EntrantID], names[b.EntrantID]))
	})
	for i, r := range byName {
		row := goldenRow{rank: r.Rank, name: names[r.EntrantID], score: r.Score.String(), items: words(r.Items)}
		// The Items' shares add up to the row's penalty time, and are there
		// only with it.
		var share *int64
		for _, item := range r.Items {
			if item.PenaltyTime != nil {
				share = new(*cmp.Or(share, new(int64(0))) + *item.PenaltyTime)
			}
			if (item.PenaltyTime != nil) != (item.Solved && r.PenaltyTime != nil) {
				t.Errorf("%s %s: penalty time %v of a row's %v", names[r.EntrantID], item.Key, item.PenaltyTime, r.PenaltyTime)
			}
		}
		if share != nil && *share != *r.PenaltyTime {
			t.Errorf("%s: the questions' penalty times add up to %d, not %d", names[r.EntrantID], *share, *r.PenaltyTime)
		}
		if r.PenaltyTime != nil {
			row.score += fmt.Sprintf(" %d", *r.PenaltyTime)
		}
		if r.PenaltySeconds != nil {
			row.score += fmt.Sprintf(" %d:%02d", *r.PenaltySeconds/60, *r.PenaltySeconds%60)
		}
		if i < len(golden) && row != golden[i] {
			t.Errorf("row %d = %+v, want %+v", i+1, row, golden[i])
		}
	}
	// The table is the ledger's, not its order's.
	for range 25 {
		shuffled := in
		shuffled.Entries, shuffled.Entrants, shuffled.Adjustments = slices.Clone(in.Entries), slices.Clone(in.Entrants), slices.Clone(in.Adjustments)
		rand.Shuffle(len(in.Entries), func(i, j int) {
			shuffled.Entries[i], shuffled.Entries[j] = shuffled.Entries[j], shuffled.Entries[i]
		})
		rand.Shuffle(len(in.Entrants), func(i, j int) {
			shuffled.Entrants[i], shuffled.Entrants[j] = shuffled.Entrants[j], shuffled.Entrants[i]
		})
		rand.Shuffle(len(in.Adjustments), func(i, j int) {
			shuffled.Adjustments[i], shuffled.Adjustments[j] = shuffled.Adjustments[j], shuffled.Adjustments[i]
		})
		if again := c.ranked(t, shuffled); !reflect.DeepEqual(again, got) {
			t.Fatalf("another order of the ledger gives %+v, want %+v", again, got)
		}
	}
}

func words(items []ItemResult) string {
	var out []string
	for _, i := range items {
		if i.Subtasks != nil && i.Attempts > 0 {
			var gave []string
			for _, p := range i.Subtasks {
				gave = append(gave, p.String())
			}
			sign := "-"
			if i.Solved {
				sign = "+"
			}
			out = append(out, strings.Join(gave, "/")+sign+fmt.Sprint(i.Attempts))
			continue
		}
		switch {
		case i.Solved && i.Minute != nil:
			out = append(out, "+"+Points(i.Attempts*Scale).String()+"@"+Points(*i.Minute*Scale).String())
		case i.Solved:
			out = append(out, "+"+Points(i.Attempts*Scale).String())
		case i.Attempts > 0:
			out = append(out, "-"+Points(i.Attempts*Scale).String())
		default:
			out = append(out, ".")
		}
	}
	return strings.Join(out, " ")
}

// Worked out by hand. A gives 100, B 200, C 300, D half a point.
//
//	bora   A+B+C = 600, the last one in minute 120: ahead of ada
//	ada    A+B+C = 600, the last one in minute 150
//	cem    B+C+D = 500.5; the rejected and the accepted run of B after its
//	       first accepted one change nothing
//	fulya  C = 300 and a bonus of 100; the last one in minute 2
//	deniz  A+C = 400, the last one in 110:00
//	ece    A+C = 400, the last one in 110:00 too: shares deniz's place
//	gizem  A = 100, less a penalty of 100
//	hakan  two rejected runs and a compile error: 0. Nothing accepted comes
//	       after something accepted, at the same score.
//	irem   no run: no score, not in the table
func TestProblemsFixedGoldenTable(t *testing.T) {
	t.Parallel()
	contest{
		config:    `{"preset": "fixed"}`,
		questions: []string{"A=100", "B=200", "C=300", "D=0.5"},
		entrants:  []string{"ada", "bora", "cem", "deniz", "ece", "fulya", "gizem", "hakan", "irem"},
		runs: []string{
			"ada A + 10:00", "ada B + 60:00", "ada C + 150:00",
			"bora C + 30:59", "bora B - 40:00", "bora B + 90:00", "bora A + 120:00",
			"cem B + 20:00", "cem B - 21:00", "cem B + 70:00", "cem C ! 60:00", "cem C + 75:00", "cem D + 76:00",
			"deniz A + 5:00", "deniz C - 100:00", "deniz C + 110:00", "deniz D - 111:00",
			"ece C + 5:00", "ece A + 110:00",
			"fulya C + 2:00",
			"gizem A + 1:00",
			"hakan A - 3:00", "hakan A ! 4:00", "hakan A - 5:00",
		},
		bonus: map[string]Points{"fulya": 100_000, "gizem": -100_000},
	}.want(t, []goldenRow{
		{1, "bora", "600", "+1@120 +2@90 +1@30 ."},
		{2, "ada", "600", "+1@10 +1@60 +1@150 ."},
		{3, "cem", "500.5", ". +1@20 +1@75 +1@76"},
		{4, "fulya", "400", ". . +1@2 ."},
		{5, "deniz", "400", "+1@5 . +2@110 -1"},
		{5, "ece", "400", "+1@110 . +1@5 ."},
		{7, "gizem", "0", "+1@1 . . ."},
		{8, "hakan", "0", "-2 . . ."},
	})
}

// Without the rule equal scores share their place, whatever their times. A
// question without points gives one, and no start leaves the minutes out.
func TestProblemsFixedSharesWithoutTheTieRule(t *testing.T) {
	t.Parallel()
	contest{
		config:    `{"preset": "fixed", "tieChain": ["shared"]}`,
		questions: []string{"A", "B"},
		entrants:  []string{"ada", "bora"},
		runs:      []string{"ada A + 10:00", "bora B - 5:00", "bora B + 90:00"},
		noStart:   true,
	}.want(t, []goldenRow{{1, "ada", "1", "+1 ."}, {1, "bora", "1", ". +2"}})
}

// Worked out by hand from the ICPC rules (docs/competitions.md "The ICPC
// rules"): the minutes of the solved questions, and 20 for each rejected run
// before the accepted one.
//
//	cem    3 solved: 6, 15 + 2x20 and 99 = 160, the last one in minute 99
//	ada    3 solved: 10, 30 + 20 and 100 = 160, the last one in minute 100:
//	       after cem
//	bora   3 solved: 20, 40 and 100 = 160, the last one in minute 100 too,
//	       half a minute later: the rules count whole minutes, so a tie
//	deniz  3 solved: 50, 55 and 60 = 165: behind, although it was done first
//	jale   1 solved in minute 0 and a bonus of 1: 2 and no penalty
//	ece    2 solved: 1 and 2 = 3. Five rejected runs of C, which it never
//	       solved, and a compile error cost nothing.
//	fulya  2 solved: 1 and 2 = 3; what it sent to A after it was accepted
//	       changes nothing. A tie with ece.
//	leyla  1 solved in minute 250 after a rejected run: 270
//	kerem  nothing solved and a bonus of 1: after leyla, who solved one,
//	       though it has no penalty
//	gizem  nothing solved: 0, and no penalty for its rejected runs
//	hakan  nothing solved, a compile error only: 0 as well
//	irem   no run: no score, not in the table
func TestProblemsICPCGoldenTable(t *testing.T) {
	t.Parallel()
	contest{
		config:    `{"preset": "icpc"}`,
		questions: []string{"A", "B", "C"},
		entrants:  []string{"ada", "bora", "cem", "deniz", "ece", "fulya", "gizem", "hakan", "irem", "jale", "kerem", "leyla"},
		runs: []string{
			"ada A + 10:59", "ada B - 20:00", "ada B + 30:00", "ada C + 100:00",
			"bora A + 20:00", "bora B + 40:00", "bora C + 100:30",
			"cem A + 6:00", "cem B - 7:00", "cem B - 14:59", "cem B + 15:00", "cem C + 99:59",
			"deniz A + 50:00", "deniz B + 55:00", "deniz C + 60:00",
			"ece A ! 0:30", "ece A + 1:00", "ece B + 2:00", "ece C - 10:00", "ece C - 20:00", "ece C - 30:00", "ece C - 40:00", "ece C - 50:00",
			"fulya A + 1:00", "fulya A - 1:30", "fulya A - 1:40", "fulya B + 2:59", "fulya A + 200:00",
			"gizem A - 1:00", "gizem A - 2:00", "gizem B ! 3:00",
			"hakan A ! 299:00",
			"jale A + 0:59",
			"kerem A - 5:00",
			"leyla B - 249:00", "leyla B + 250:00",
		},
		bonus: map[string]Points{"jale": 1_000, "kerem": 1_000},
	}.want(t, []goldenRow{
		{1, "cem", "3 160", "+1@6 +3@15 +1@99"},
		{2, "ada", "3 160", "+1@10 +2@30 +1@100"},
		{2, "bora", "3 160", "+1@20 +1@40 +1@100"},
		{4, "deniz", "3 165", "+1@50 +1@55 +1@60"},
		{5, "jale", "2 0", "+1@0 . ."},
		{6, "ece", "2 3", "+1@1 +1@2 -5"},
		{6, "fulya", "2 3", "+1@1 +1@2 ."},
		{8, "leyla", "1 270", ". +2@250 ."},
		{9, "kerem", "1 0", "-1 . ."},
		{10, "gizem", "0 0", "-2 . ."},
		{10, "hakan", "0 0", ". . ."},
	})
}

// The same three with other settings: 5 minutes a rejected run, a compile
// error is one, and only the penalty time breaks a tie.
//
//	ada   A 10 + 5 (the compile error), B 20 = 35
//	bora  A 5, B 20 + 2x5 = 35: a tie, although the last one was earlier
//	cem   A 1, B 30 = 31
func TestProblemsICPCSettings(t *testing.T) {
	t.Parallel()
	contest{
		config:    `{"preset": "icpc", "penaltyMinutes": 5, "compileErrorPenalty": true, "tieChain": ["penalty_time"]}`,
		questions: []string{"A", "B"},
		entrants:  []string{"ada", "bora", "cem"},
		runs: []string{
			"ada A ! 9:00", "ada A + 10:00", "ada B + 20:59", "ada B ! 21:00",
			"bora A + 5:00", "bora B - 6:00", "bora B - 7:00", "bora B + 20:00",
			"cem A + 1:00", "cem B + 30:00",
		},
	}.want(t, []goldenRow{
		{1, "cem", "2 31", "+1@1 +1@30"},
		{2, "ada", "2 35", "+2@10 +1@20"},
		{2, "bora", "2 35", "+1@5 +3@20"},
	})
}

// The two examples of AtCoder's own rules (docs/competitions.md "The AtCoder
// rules"): 11:03 and a rejected run before it is 16:03; the three rejected
// runs of a question that was never solved cost nothing.
func TestProblemsAtCoderExamples(t *testing.T) {
	t.Parallel()
	contest{
		config:    `{"preset": "atcoder"}`,
		questions: []string{"A", "B", "C", "D"},
		entrants:  []string{"one", "two"},
		runs: []string{
			"one A + 4:33", "one B - 10:22", "one B + 11:03",
			"two A + 2:05", "two B + 10:56", "two C - 31:03", "two C - 45:37", "two C - 51:43", "two D + 88:22",
		},
	}.want(t, []goldenRow{
		{1, "two", "3 88:22", "+1@2 +1@10 -3 +1@88"},
		{2, "one", "2 16:03", "+1@4 +2@11 . ."},
	})
}

// Worked out by hand from the same rules: the last question's time and 5
// minutes for each rejected run of a solved one.
//
//	cem    600, the last one at 45:19
//	irem   600, the last one at 45:19.9: the rules count seconds, a tie
//	ada    600, 40:20 + 5:00 = 45:20, a second behind
//	bora   600, 35:20 + 2x5:00 = 45:20: a tie, although it was done first
//	ece    600, 50:00; the order the questions were solved in is no matter
//	deniz  500 with the hardest question alone and first
//	fulya  100, 1:00; a compile error and the three rejected runs of B,
//	       which it never solved, cost nothing
//	hakan  nothing solved and a bonus of 100: after fulya
//	gizem  nothing solved
func TestProblemsAtCoderGoldenTable(t *testing.T) {
	t.Parallel()
	contest{
		config:    `{"preset": "atcoder"}`,
		questions: []string{"A=100", "B=200", "C=300", "D=500"},
		entrants:  []string{"ada", "bora", "cem", "deniz", "ece", "fulya", "gizem", "hakan", "irem"},
		runs: []string{
			"ada A + 1:10", "ada B - 5:00", "ada B + 10:30", "ada C + 40:20", "ada C - 41:00",
			"bora A + 2:00", "bora B + 3:00", "bora C - 20:00", "bora C - 30:00", "bora C + 35:20",
			"cem A + 1:00", "cem B + 2:00", "cem C + 45:19",
			"deniz D + 0:30",
			"ece C + 5:00", "ece B + 6:00", "ece A + 50:00",
			"fulya A ! 0:10", "fulya A + 1:00", "fulya B - 2:00", "fulya B - 3:00", "fulya B - 4:00",
			"gizem D - 1:00",
			"hakan A - 1:00",
			"irem A + 1:00", "irem B + 2:00", "irem C + 45:19.9",
		},
		bonus: map[string]Points{"hakan": 100_000},
	}.want(t, []goldenRow{
		{1, "cem", "600 45:19", "+1@1 +1@2 +1@45 ."},
		{1, "irem", "600 45:19", "+1@1 +1@2 +1@45 ."},
		{3, "ada", "600 45:20", "+1@1 +2@10 +1@40 ."},
		{3, "bora", "600 45:20", "+1@2 +1@3 +3@35 ."},
		{5, "ece", "600 50:00", "+1@50 +1@6 +1@5 ."},
		{6, "deniz", "500 0:30", ". . . +1@0"},
		{7, "fulya", "100 1:00", "+1@1 -3 . ."},
		{8, "hakan", "100 0:00", "-1 . . ."},
		{9, "gizem", "0 0:00", ". . . -1"},
	})
}

// With 10 minutes a rejected run, a compile error one of them, and the
// earlier last question breaking what is still equal:
//
//	bora  10:00 + 2x10:00 = 30:00, done first
//	ada   20:00 + 10:00 = 30:00
func TestProblemsAtCoderSettings(t *testing.T) {
	t.Parallel()
	contest{
		config:    `{"preset": "atcoder", "penaltyMinutes": 10, "compileErrorPenalty": true, "tieChain": ["penalty_time", "last_accepted"]}`,
		questions: []string{"A"},
		entrants:  []string{"ada", "bora"},
		runs:      []string{"ada A ! 1:00", "ada A + 20:00", "bora A - 1:00", "bora A - 2:00", "bora A + 10:00"},
	}.want(t, []goldenRow{{1, "bora", "1 30:00", "+3@10"}, {2, "ada", "1 30:00", "+2@20"}})
}

// Four rows of the final standings of Codeforces round 2279 (150 minutes), as
// the site's own API gives them: times to the second, rejected submissions
// and what each question gave.
func TestProblemsDecayIsCodeforces(t *testing.T) {
	t.Parallel()
	c := contest{
		config:    `{"preset": "decay", "durationMinutes": 150}`,
		questions: []string{"A=750", "B=1000", "C=1250", "D=1750", "E=2250", "F=3000"},
		entrants:  []string{"1st", "2nd", "60th", "300th"},
		runs: []string{
			"1st A + 16:29", "1st B + 28:20", "1st C + 36:20", "1st D + 60:12", "1st E + 94:34", "1st F + 132:02",
			"2nd A + 7:15", "2nd B + 14:27", "2nd C + 18:55", "2nd D + 44:55", "2nd E - 79:00", "2nd E + 80:10",
			"60th A + 15:19", "60th B + 27:38", "60th C + 42:29", "60th D - 80:00", "60th D - 81:00", "60th D + 85:22",
			"300th A + 31:06", "300th B + 56:17", "300th C + 67:36", "300th D - 100:00",
		},
	}
	c.want(t, []goldenRow{
		{1, "1st", "7450", "+1@16 +1@28 +1@36 +1@60 +1@94 +1@132"},
		{2, "2nd", "5996", "+1@7 +1@14 +1@18 +1@44 +2@80 ."},
		{3, "60th", "3884", "+1@15 +1@27 +1@42 +3@85 . ."},
		{4, "300th", "2479", "+1@31 +1@56 +1@67 -1 . ."},
	})
	for i, want := range [][]Points{{712, 911, 1106, 1414, 1574, 1733}, {734, 956, 1178, 1504, 1624, 0}, {714, 914, 1082, 1174, 0, 0}, {676, 821, 982, 0, 0, 0}} {
		for q, item := range c.ranked(t, c.input(t))[i].Items {
			if item.Points != want[q]*Scale {
				t.Errorf("row %d %s = %s, want %d", i+1, item.Key, item.Points, want[q])
			}
		}
	}
	// And single questions of rounds of 120, 150 and 180 minutes.
	for _, q := range []struct {
		duration, points, second int64
		rejected                 int
		want                     Points
	}{
		{120, 2500, 6129, 4, 1280}, {120, 750, 5027, 3, 351}, {120, 750, 6848, 4, 225}, {120, 500, 3958, 5, 150},
		{150, 2250, 8077, 3, 1136}, {150, 2250, 8284, 5, 1007}, {150, 1250, 6179, 12, 375}, {150, 1250, 8926, 10, 375},
		{180, 500, 320, 0, 494}, {180, 1750, 1593, 1, 1579}, {180, 2750, 10707, 3, 1295}, {180, 1250, 5845, 14, 375},
	} {
		c, err := readProblems(fmt.Appendf(nil, `{"preset": "decay", "durationMinutes": %d}`, q.duration))
		if err != nil {
			t.Fatal(err)
		}
		if got := c.decayed(Points(q.points*Scale), q.second/60, q.rejected); got != q.want*Scale {
			t.Errorf("%+v = %s", q, got)
		}
	}
}

// Worked out by hand: in a contest of two hours a question loses a 250th of
// its points each minute, 50 for each rejected run, and keeps 30 %.
//
//	ada    A 500 - 10x2 = 480, B 1000 - 60x4 - 2x50 = 660: 1140
//	bora   A 500 in minute 0, B 1000 - 90x4 = 640: 1140, a tie
//	deniz  A 500 - 5x2 = 490; neither the compile error nor what came after
//	       the accepted run costs anything
//	cem    A 500 - 249x2 = 2, so 150; B 1000 - 100x4 - 10x50 = 100, so 300
//	fulya  A 500 - 100x2 = 300 and a bonus of 50
//	ece    nothing solved: 0
func TestProblemsDecayGoldenTable(t *testing.T) {
	t.Parallel()
	contest{
		config:    `{"preset": "decay"}`,
		questions: []string{"A=500", "B=1000"},
		entrants:  []string{"ada", "bora", "cem", "deniz", "ece", "fulya"},
		runs: []string{
			"ada A + 10:59", "ada B - 20:00", "ada B - 30:00", "ada B + 60:00",
			"bora A + 0:30", "bora B + 90:00",
			"cem B - 1:00", "cem B - 2:00", "cem B - 3:00", "cem B - 4:00", "cem B - 5:00", "cem B - 6:00", "cem B - 7:00", "cem B - 8:00",
			"cem B - 9:00", "cem B - 10:00", "cem B + 100:00", "cem A + 249:00",
			"deniz A ! 4:00", "deniz A + 5:00", "deniz A - 6:00", "deniz A + 100:00",
			"ece A - 1:00", "ece A - 2:00",
			"fulya A + 100:00",
		},
		bonus: map[string]Points{"fulya": 50_000},
	}.want(t, []goldenRow{
		{1, "ada", "1140", "+1@10 +3@60"},
		{1, "bora", "1140", "+1@0 +1@90"},
		{3, "deniz", "490", "+1@5 ."},
		{4, "cem", "450", "+1@249 +11@100"},
		{5, "fulya", "350", "+1@100 ."},
		{6, "ece", "0", "-2 ."},
	})
}

// Every setting another: an hour, so a 125th of the points a minute, 10 a
// rejected run, a compile error one of them, nothing kept.
//
//	ada   100 - 10x0.8 - 10 = 82, done first
//	bora  100 - 23x0.8 = 81.6, but the drop of 18.4 is 18: 82
//	cem   100 - 125x0.8 = 0
func TestProblemsDecaySettings(t *testing.T) {
	t.Parallel()
	contest{
		config: `{"preset": "decay", "attemptPenalty": 10, "minimumPercent": 0, "durationMinutes": 60, "compileErrorPenalty": true,
			"tieChain": ["last_accepted"]}`,
		questions: []string{"A=100"},
		entrants:  []string{"ada", "bora", "cem"},
		runs:      []string{"ada A ! 1:00", "ada A + 10:00", "bora A + 23:59", "cem A + 125:00"},
	}.want(t, []goldenRow{{1, "ada", "82", "+2@10"}, {2, "bora", "82", "+1@23"}, {3, "cem", "0", "+1@125"}})
}

// The largest settings there are do not overflow, and a question that gives
// less than a point keeps its share.
func TestProblemsDecayLimits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		config   string
		points   Points
		minute   int64
		rejected int
		want     Points
	}{
		{`{"preset":"decay","durationMinutes":20160}`, MaxPoints, 41_999, 0, MaxPoints * 3 / 10},
		{`{"preset":"decay","durationMinutes":20160,"attemptPenalty":0}`, MaxPoints, 21_000, 1 << 30, MaxPoints / 2},
		{`{"preset":"decay","attemptPenalty":1000000000}`, MaxPoints, 0, 1 << 30, MaxPoints * 3 / 10},
		{`{"preset":"decay"}`, MaxPoints, 1 << 40, 0, MaxPoints * 3 / 10},
		{`{"preset":"decay"}`, 5, 0, 1, 2}, // 0.0015 is 0.002
	} {
		c, err := readProblems(json.RawMessage(tc.config))
		if err != nil {
			t.Fatal(err)
		}
		if got := c.decayed(tc.points, tc.minute, tc.rejected); got != tc.want {
			t.Errorf("%+v = %s", tc, got)
		}
	}
}

// The example of the IOI's own rules (docs/competitions.md "The IOI rules"):
// 30 and 10 points for the two subtasks, then 0 and 40, are 70.
func TestProblemsIOIExample(t *testing.T) {
	t.Parallel()
	contest{
		config:    `{"preset": "ioi"}`,
		questions: []string{"A=30,70"},
		entrants:  []string{"one"},
		runs:      []string{"one A 30,10 10:00", "one A 0,40 20:00"},
		noStart:   true,
	}.want(t, []goldenRow{{1, "one", "70", "30/40-2"}})
}

// Worked out by hand from the same rules: the best of every submission for
// each subtask, and no time. B is in one piece, 100 points.
//
//	bora   A accepted: 100; B a plain rejected run: 0; C 10.5 + 39.5 and then
//	       the last 50: solved by two runs, none of which solved it: 200
//	ada    A 30 + 40 = 70, B 100: 170
//	cem    the same, B an hour later and A the other way round: a tie
//	deniz  B 33.335 rounds to 33.34 and 33.334 to 33.33: the better one
//	fulya  no subtask and a bonus of 10
//	ece    a compile error only: 0
//	gizem  no run: no score, not in the table
func TestProblemsIOIGoldenTable(t *testing.T) {
	t.Parallel()
	contest{
		config:    `{"preset": "ioi"}`,
		questions: []string{"A=30,70", "B", "C=10.5,39.5,50"},
		entrants:  []string{"ada", "bora", "cem", "deniz", "ece", "fulya", "gizem"},
		runs: []string{
			"ada A 30,10 10:00", "ada A 0,40 20:00", "ada B + 30:00", "ada A 0,0 40:00",
			"bora A + 5:00", "bora B - 6:00", "bora C 10.5,39.5,0 7:00", "bora C 0,0,50 8:00",
			"cem A 0,40 1:00", "cem A 30,10 2:00", "cem A 0,0 3:00", "cem B + 90:00",
			"deniz B 33.335 1:00", "deniz B 33.334 2:00", "deniz B ! 3:00",
			"ece A ! 1:00",
			"fulya A 0,0 1:00",
		},
		bonus: map[string]Points{"fulya": 10_000},
	}.want(t, []goldenRow{
		{1, "bora", "200", "30/70+1 0-1 10.5/39.5/50+2"},
		{2, "ada", "170", "30/40-3 100+1 ."},
		{2, "cem", "170", "30/40-3 100+1 ."},
		{4, "deniz", "33.34", ". 33.34-2 ."},
		{5, "fulya", "10", "0/0-1 . ."},
		{6, "ece", "0", ". . ."},
	})
}

// The subtasks were changed after the submissions: what each got counts up
// to what the subtask gives now, and one that is new has none of it. An
// accepted one has them all, whatever they are.
func TestProblemsIOIOtherSubtasksLater(t *testing.T) {
	t.Parallel()
	for question, want := range map[string]string{"A=20,70": "20/10-1", "A=30,10,60": "30/10/0-1", "A=40,60": "30/10-1", "A": "30-1"} {
		c := contest{config: `{"preset": "ioi"}`, questions: []string{question}, entrants: []string{"ada", "bora"}, runs: []string{"ada A 30,10 1:00", "bora A + 1:00"}}
		got := c.ranked(t, c.input(t))
		if words(got[1].Items) != want || !got[0].Items[0].Solved || got[0].Score != 100_000 && question != "A=20,70" {
			t.Errorf("%s: %s, want %s; accepted %s", question, words(got[1].Items), want, words(got[0].Items))
		}
	}
}

func TestProblemsValidSubtasks(t *testing.T) {
	t.Parallel()
	ioi, item := `{"preset":"ioi"}`, `{"subtasks":[30,70]}`
	for _, tc := range []struct {
		config, item string
		verdict      Verdict
		scores       []Points
		want         bool
	}{
		{ioi, item, Rejected, nil, true},
		{ioi, item, Accepted, nil, true},
		{`{"preset":"fixed"}`, `{}`, Rejected, nil, true},
		{ioi, item, Rejected, []Points{30_000, 10_500}, true},
		{ioi, item, Rejected, []Points{0, 0}, true},
		{ioi, `{}`, Rejected, []Points{99_990}, true},
		{ioi, item, Rejected, []Points{30_000, 70_000}, false}, // is accepted
		{ioi, item, Rejected, []Points{29_996, 70_000}, false}, // and so is this: 30 when rounded
		{ioi, item, Rejected, []Points{29_994, 70_000}, true},  // 29.99
		{ioi, item, Accepted, []Points{30_000, 70_000}, false},
		{ioi, item, CompileError, []Points{0, 0}, false},
		{ioi, item, Rejected, []Points{30_000}, false},
		{ioi, item, Rejected, []Points{30_000, 0, 0}, false},
		{ioi, item, Rejected, []Points{30_001, 0}, false},
		{ioi, item, Rejected, []Points{-1, 0}, false},
		{`{"preset":"fixed"}`, `{}`, Rejected, []Points{1}, false},
	} {
		if got := (Problems{}).ValidSubtasks(json.RawMessage(tc.config), json.RawMessage(tc.item), tc.verdict, tc.scores); got != tc.want {
			t.Errorf("%+v = %t", tc, got)
		}
	}
}

// Without a start there is nothing to count the times from.
func TestProblemsNeedsAStart(t *testing.T) {
	t.Parallel()
	for preset, want := range map[string]bool{"icpc": true, "atcoder": true, "decay": true, "ioi": false, "fixed": false, "": false} {
		config := `{"preset": "` + preset + `"}`
		if got := (Problems{}).NeedsStart(json.RawMessage(config)); got != want {
			t.Errorf("NeedsStart(%s) = %t", config, got)
		}
		c := contest{config: config, questions: []string{"A"}, entrants: []string{"ada"}, runs: []string{"ada A + 10:00"}, noStart: true}
		if _, err := (Problems{}).Standings(c.input(t)); preset != "" && (err != nil) != want {
			t.Errorf("%s without a start: %v", preset, err)
		}
	}
}

// The rejected run of the accepted one's own moment came before it; the next
// microsecond's did not.
func TestProblemsRejectedAtTheAcceptedMoment(t *testing.T) {
	t.Parallel()
	c := contest{config: `{"preset": "fixed"}`, questions: []string{"A"}, entrants: []string{"ada"}, runs: []string{"ada A + 10:00", "ada A - 10:00"}}
	c.want(t, []goldenRow{{1, "ada", "1", "+2@10"}})
	in := c.input(t)
	in.Entries[1].OccurredAt = in.Entries[1].OccurredAt.Add(time.Microsecond)
	if got := c.ranked(t, in); words(got[0].Items) != "+1@10" {
		t.Errorf("a run after the accepted one counts: %s", words(got[0].Items))
	}
}

// A row counts on a live question, of an active Entrant, up to AsOf; a typed
// in score never does.
func TestProblemsReadsItsOwnRowsOnly(t *testing.T) {
	t.Parallel()
	c := contest{config: `{"preset": "fixed"}`, questions: []string{"A=5"}, entrants: []string{"ada"}, runs: []string{
		"ada A + 10:00", "ada B + 1:00", "bora A + 1:00",
	}}
	in := c.input(t)
	in.Entries = append(in.Entries, Entry{EntrantID: c.id("ada"), Source: SourceManual, Value: 90_000, OccurredAt: contestStart})
	if got := c.ranked(t, in); len(got) != 1 || got[0].Score != 5_000 {
		t.Fatalf("standings %+v", got)
	}
	in.AsOf = contestStart.Add(10 * time.Minute)
	if got := c.ranked(t, in); len(got) != 1 {
		t.Errorf("a run of AsOf itself does not count: %+v", got)
	}
	in.AsOf = in.AsOf.Add(-time.Microsecond)
	if got := c.ranked(t, in); len(got) != 0 {
		t.Errorf("a run after AsOf counts: %+v", got)
	}
}

func TestManualLeavesVerdictsOut(t *testing.T) {
	t.Parallel()
	e := ids(2)
	got, err := Manual{}.Standings(Input{Entrants: e, Entries: []Entry{
		{EntrantID: e[0], Source: SourceManual, Value: 30_000},
		{EntrantID: e[1], Source: SourceManual, Verdict: Accepted, ItemID: uuid.New()},
	}})
	if err != nil || len(got) != 1 || got[0].EntrantID != e[0] || got[0].Items != nil {
		t.Fatalf("standings %+v, %v", got, err)
	}
}

func TestProblemsRefusesOverflow(t *testing.T) {
	t.Parallel()
	c := contest{config: `{"preset": "fixed"}`, questions: []string{"A=1000000000"}, entrants: []string{"ada"}, runs: []string{"ada A + 1:00"},
		bonus: map[string]Points{"ada": 1<<63 - 1}}
	if _, err := (Problems{}).Standings(c.input(t)); err == nil {
		t.Fatal("an overflowing sum is a score")
	}
}

func refusedSettings(t *testing.T, err error) []string {
	t.Helper()
	var refused *SettingError
	if !errors.As(err, &refused) || !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("err = %v, want a SettingError", err)
	}
	return refused.Fields
}

func TestProblemsValidate(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{`{"preset":"fixed"}`, `{"preset":"fixed","tieChain":[]}`, `{"preset":"fixed","tieChain":["last_accepted","shared"]}`,
		`{"preset":"icpc"}`, `{"preset":"icpc","penaltyMinutes":0,"compileErrorPenalty":true,"tieChain":["last_accepted","penalty_time","shared"]}`, `{"preset":"icpc","penaltyMinutes":1000}`,
		`{"preset":"atcoder"}`, `{"preset":"atcoder","penaltyMinutes":0,"compileErrorPenalty":true,"tieChain":["penalty_time","last_accepted"]}`,
		`{"preset":"ioi"}`, `{"preset":"decay"}`, `{"preset":"decay","attemptPenalty":0,"minimumPercent":100,"durationMinutes":1,"compileErrorPenalty":true,"tieChain":["last_accepted"]}`} {
		if err := (Problems{}).Validate(json.RawMessage(ok)); err != nil {
			t.Errorf("Validate(%s) = %v", ok, err)
		}
	}
	for bad, fields := range map[string][]string{
		``:                    {"preset"},
		`null`:                {"preset"},
		`{}`:                  {"preset"},
		`[]`:                  nil,
		`{"preset":"kattis"}`: {"preset"},
		`{"preset":"ioi","tieChain":["shared"],"penaltyMinutes":0}`: {"penaltyMinutes", "tieChain"},
		`{"preset":"Fixed"}`:                                                              {"preset"},
		`{"preset":null}`:                                                                 {"preset"},
		`{"preset":"fixed","tieChain":null}`:                                              {"tieChain"},
		`{"preset":"fixed","tieChain":["higher_item"]}`:                                   {"tieChain"},
		`{"preset":"fixed","tieChain":["fewer_submissions"]}`:                             {"tieChain"},
		`{"preset":"fixed","tieChain":["shared","last_accepted"]}`:                        {"tieChain"},
		`{"preset":"fixed","tieChain":["last_accepted","last_accepted"]}`:                 {"tieChain"},
		`{"preset":"fixed","tieChain":["penalty_time"]}`:                                  {"tieChain"},
		`{"preset":"fixed","penaltyMinutes":20}`:                                          {"penaltyMinutes"},
		`{"preset":"icpc","penaltyMinutes":-1}`:                                           {"penaltyMinutes"},
		`{"preset":"icpc","penaltyMinutes":1001}`:                                         {"penaltyMinutes"},
		`{"preset":"icpc","penaltyMinutes":2.5}`:                                          {"penaltyMinutes"},
		`{"preset":"icpc","penaltyMinutes":null}`:                                         {"penaltyMinutes"},
		`{"preset":"icpc","compileErrorPenalty":1}`:                                       {"compileErrorPenalty"},
		`{"preset":"icpc","tieChain":["higher_item"]}`:                                    {"tieChain"},
		`{"preset":"atcoder","penaltyMinutes":1001}`:                                      {"penaltyMinutes"},
		`{"preset":"decay","attemptPenalty":-1,"minimumPercent":101,"durationMinutes":0}`: {"attemptPenalty", "minimumPercent", "durationMinutes"},
		`{"preset":"decay","minimumPercent":-1,"durationMinutes":20161}`:                  {"minimumPercent", "durationMinutes"},
		`{"preset":"decay","penaltyMinutes":5}`:                                           {"penaltyMinutes"},
		`{"preset":"decay","tieChain":["penalty_time"]}`:                                  {"tieChain"},
		`{"preset":"fixed","durationMinutes":120}`:                                        {"durationMinutes"},
		`{"preset":"fixed","tieChain":"shared","b":1,"a":1}`:                              {"tieChain", "a", "b"},
		`{"preset":1,"tieChain":"shared","b":1,"a":1}`:                                    {"preset"},
	} {
		if got := refusedSettings(t, (Problems{}).Validate(json.RawMessage(bad))); !slices.Equal(got, fields) {
			t.Errorf("Validate(%s) names %v, want %v", bad, got, fields)
		}
	}
}

func TestProblemsValidateItem(t *testing.T) {
	t.Parallel()
	fixed := json.RawMessage(`{"preset":"fixed"}`)
	for _, ok := range []string{``, `{}`, `{"points":100}`, `{"points":0.125}`, `{"points":1000000000}`} {
		if err := (Problems{}).ValidateItem(fixed, json.RawMessage(ok)); err != nil {
			t.Errorf("ValidateItem(%s) = %v", ok, err)
		}
	}
	for bad, fields := range map[string][]string{
		`{"points":0}`:          {"points"},
		`{"points":-1}`:         {"points"},
		`{"points":"5"}`:        {"points"},
		`{"points":null}`:       {"points"},
		`{"points":0.0001}`:     {"points"},
		`{"points":1000000001}`: {"points"},
		`{"point":5}`:           {"point"},
		`5`:                     nil,
	} {
		if got := refusedSettings(t, (Problems{}).ValidateItem(fixed, json.RawMessage(bad))); !slices.Equal(got, fields) {
			t.Errorf("ValidateItem(%s) names %v, want %v", bad, got, fields)
		}
	}
}

func TestProblemsValidateSubtasks(t *testing.T) {
	t.Parallel()
	ioi := json.RawMessage(`{"preset":"ioi"}`)
	fifty := `{"subtasks":[` + strings.Repeat("1,", MaxSubtasks-1) + `1]}`
	for _, ok := range []string{`{}`, `{"subtasks":[100]}`, `{"subtasks":[10.25,89.75]}`, `{"subtasks":[999999999,1]}`, fifty} {
		if err := (Problems{}).ValidateItem(ioi, json.RawMessage(ok)); err != nil {
			t.Errorf("ValidateItem(%s) = %v", ok, err)
		}
	}
	for bad, fields := range map[string][]string{
		`{"subtasks":[]}`:                     {"subtasks"},
		`{"subtasks":null}`:                   {"subtasks"},
		`{"subtasks":[null]}`:                 {"subtasks"},
		`{"subtasks":100}`:                    {"subtasks"},
		`{"subtasks":[30,0]}`:                 {"subtasks"},
		`{"subtasks":[30,null]}`:              {"subtasks"},
		`{"subtasks":[0.125]}`:                {"subtasks"},
		`{"subtasks":[1000000000,1]}`:         {"subtasks"},
		strings.Replace(fifty, "[", "[1,", 1): {"subtasks"},
		`{"points":100}`:                      {"points"},
	} {
		if got := refusedSettings(t, (Problems{}).ValidateItem(ioi, json.RawMessage(bad))); !slices.Equal(got, fields) {
			t.Errorf("ValidateItem(%s) names %v, want %v", bad, got, fields)
		}
	}
	if got := refusedSettings(t, (Problems{}).ValidateItem(json.RawMessage(`{"preset":"fixed"}`), json.RawMessage(`{"subtasks":[1]}`))); !slices.Equal(got, []string{"subtasks"}) {
		t.Errorf("subtasks by the fixed preset name %v", got)
	}
}

// An ICPC question is worth what any other is.
func TestProblemsICPCItemsHaveNoPoints(t *testing.T) {
	t.Parallel()
	icpc := json.RawMessage(`{"preset":"icpc"}`)
	if err := (Problems{}).ValidateItem(icpc, json.RawMessage(`{}`)); err != nil {
		t.Error(err)
	}
	if got := refusedSettings(t, (Problems{}).ValidateItem(icpc, json.RawMessage(`{"points":1}`))); !slices.Equal(got, []string{"points"}) {
		t.Errorf("points in icpc name %v", got)
	}
}

// A form is built from what a strategy says of itself, so that has to be what
// the strategy takes: its presets, and a schema of the settings it knows.
func TestDescriptionsMatchTheStrategies(t *testing.T) {
	t.Parallel()
	if got := Keys(); !slices.Equal(got, []string{"ctf", "manual", "metric", "problems", "rubric"}) {
		t.Fatalf("Keys() = %v", got)
	}
	for _, key := range Keys() {
		strategy, _ := Lookup(key)
		d := strategy.Describe()
		var schema struct {
			Properties map[string]struct {
				OneOf []struct {
					Const string `json:"const"`
				} `json:"oneOf"`
			} `json:"properties"`
			AdditionalProperties *bool `json:"additionalProperties"`
		}
		if err := json.Unmarshal(d.ConfigSchema, &schema); err != nil || d.Title == "" || schema.AdditionalProperties == nil || *schema.AdditionalProperties {
			t.Fatalf("%s: schema %+v, title %q, %v", key, schema, d.Title, err)
		}
		var offered []string
		for _, preset := range schema.Properties["preset"].OneOf {
			offered = append(offered, preset.Const)
		}
		var presets []string
		for _, p := range d.Presets {
			presets = append(presets, p.Key)
			var config map[string]json.RawMessage
			if err := json.Unmarshal(p.Config, &config); err != nil {
				t.Fatalf("%s %s: %v", key, p.Key, err)
			}
			for name := range config {
				if _, ok := schema.Properties[name]; !ok {
					t.Errorf("%s %s: %s is not in the schema", key, p.Key, name)
				}
			}
			if err := strategy.Validate(p.Config); err != nil || p.Title == "" {
				t.Errorf("%s %s: %v", key, p.Key, err)
			}
			// The preset spells its defaults out: the same table without them.
			bare, _ := json.Marshal(map[string]string{"preset": p.Key})
			want, _ := strategy.TieChain(p.Config)
			if got, err := strategy.TieChain(bare); err != nil || !slices.Equal(got, want) {
				t.Errorf("%s %s: tie chain %v without the setting, %v with it, %v", key, p.Key, got, want, err)
			}
		}
		if !slices.Equal(offered, presets) {
			t.Errorf("%s: the schema offers %v, the presets are %v", key, offered, presets)
		}
		items, ok := strategy.(ItemStrategy)
		if ok != (d.ItemSchema != nil) {
			t.Errorf("%s: takes Items %t, item schema %s", key, ok, d.ItemSchema)
		}
		if !ok {
			continue
		}
		// A preset's own item schema has what an Item takes by it and no
		// more; the strategy's has what any of them takes.
		some := map[string]map[string]string{
			"problems": {"points": `{"points":5}`, "subtasks": `{"subtasks":[30,70]}`},
			"ctf":      {"value": `{"value":{"type":"static","points":100}}`, "maxAttempts": `{"maxAttempts":5}`},
			"rubric":   {"weight": `{"weight":0.3}`, "scale": `{"scale":[1,10]}`},
		}[key]
		if got := itemSettings(t, d.ItemSchema); !slices.Equal(got, slices.Sorted(maps.Keys(some))) {
			t.Errorf("%s: an Item has %v", key, got)
		}
		for _, p := range d.Presets {
			takes := itemSettings(t, p.ItemSchema)
			for name, config := range some {
				if err := items.ValidateItem(p.Config, json.RawMessage(config)); (err == nil) != slices.Contains(takes, name) {
					t.Errorf("%s %s: the item schema has %v, but %s is %v", key, p.Key, takes, config, err)
				}
			}
			if verdicts, ok := items.(VerdictStrategy); p.NeedsStart != (ok && verdicts.NeedsStart(p.Config)) {
				t.Errorf("%s %s: needs a start: %t", key, p.Key, p.NeedsStart)
			}
		}
	}
}

// itemSettings are the names of the settings in an item schema, sorted.
func itemSettings(t *testing.T, raw json.RawMessage) []string {
	t.Helper()
	var schema struct {
		Description          string                     `json:"description"`
		Properties           map[string]json.RawMessage `json:"properties"`
		AdditionalProperties *bool                      `json:"additionalProperties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil || schema.Description == "" || schema.AdditionalProperties == nil || *schema.AdditionalProperties {
		t.Fatalf("item schema %s: %v", raw, err)
	}
	return slices.Sorted(maps.Keys(schema.Properties))
}

func TestRegisterRefusesAKeyTwice(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a second strategy took the key")
		}
	}()
	Register(Manual{})
}
