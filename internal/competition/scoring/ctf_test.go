package scoring

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// What CTFd's code gives (CTFd/plugins/dynamic_challenges/decay.py of the
// club's fork of 3.8.2), run with these numbers: ceil(initial - decay*(n-1))
// and ceil(((minimum-initial)/decay²)*(n-1)² + initial), at least minimum. No
// solve and the first one are worth the same.
func TestCTFValueGoldenTable(t *testing.T) {
	t.Parallel()
	solves := []int{0, 1, 2, 3, 4, 5, 8, 10, 15, 20, 21, 22, 30, 31, 40}
	for value, want := range map[string][]Points{
		`{"type":"dynamic","initial":500,"minimum":100,"decay":20,"function":"linear"}`:      {500, 500, 480, 460, 440, 420, 360, 320, 220, 120, 100, 100, 100, 100, 100},
		`{"type":"dynamic","initial":100,"minimum":30,"decay":15}`:                           {100, 100, 85, 70, 55, 40, 30, 30, 30, 30, 30, 30, 30, 30, 30},
		`{"type":"dynamic","initial":500,"minimum":100,"decay":20,"function":"logarithmic"}`: {500, 500, 499, 496, 491, 484, 451, 419, 304, 139, 100, 100, 100, 100, 100},
		`{"type":"dynamic","initial":500,"minimum":50,"decay":30,"function":"logarithmic"}`:  {500, 500, 500, 498, 496, 492, 476, 460, 402, 320, 300, 280, 80, 50, 50},
		`{"type":"dynamic","initial":1000,"minimum":1,"decay":7,"function":"logarithmic"}`:   {1000, 1000, 980, 919, 817, 674, 1, 1, 1, 1, 1, 1, 1, 1, 1},
		`{"type":"static","points":75}`:                                                      {75, 75, 75, 75, 75, 75, 75, 75, 75, 75, 75, 75, 75, 75, 75},
		// The largest numbers there may be.
		`{"type":"dynamic","initial":1000000,"minimum":1,"decay":10000,"function":"logarithmic"}`: {1000000, 1000000, 1000000, 1000000, 1000000, 1000000, 1000000, 1000000, 999999, 999997, 999997, 999996, 999992, 999992, 999985},
	} {
		task, err := ReadTask(json.RawMessage(`{"preset":"ctfd-dynamic"}`), json.RawMessage(`{"value":`+value+`}`))
		if err != nil {
			t.Fatalf("%s: %v", value, err)
		}
		for i, n := range solves {
			if got := task.Worth(n); got != want[i]*Scale {
				t.Errorf("%s after %d solves: %s, want %d", value, n, got, want[i])
			}
		}
	}
}

// ctfTable are the rows of the contest's table: place, name, score, and what
// each task gave.
func ctfTable(t *testing.T, c contest, in Input) []string {
	t.Helper()
	if err := (CTF{}).Validate(in.Config); err != nil {
		t.Fatal(err)
	}
	standings, err := CTF{}.Standings(in)
	if err != nil {
		t.Fatal(err)
	}
	chain, err := CTF{}.TieChain(in.Config)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range Rank(standings, chain, nil) {
		for _, name := range c.entrants {
			if c.id(name) != r.EntrantID {
				continue
			}
			var gave []string
			for _, item := range r.Items {
				gave = append(gave, item.Points.String())
			}
			out = append(out, fmt.Sprintf("%d %s %s (%s)", r.Rank, name, r.Score, strings.Join(gave, " ")))
		}
	}
	return out
}

func tasks(in Input, configs ...string) Input {
	for i, config := range configs {
		in.Items[i].Config = json.RawMessage(config)
	}
	return in
}

// Worked out by hand. web is 500 points less 100 with every solve after the
// first, pwn 300 whoever solves it, misc the preset's 100. The first solver of
// a task gets 50 more.
func TestCTFGoldenTable(t *testing.T) {
	t.Parallel()
	c := contest{
		config:    `{"preset":"ctfd-static","firstBloodBonus":50}`,
		questions: []string{"web", "pwn", "misc"},
		entrants:  []string{"ada", "bora", "cem", "deniz", "ece"},
		runs: []string{
			"ada web + 10:00", "bora web + 20:00", "cem web + 30:00", "cem web + 31:00",
			"bora pwn + 40:00", "ada pwn + 50:00",
			// At the same moment both are first.
			"cem misc + 55:00", "deniz misc + 55:00",
			"ece web - 5:00",
		},
	}
	values := []string{`{"value":{"type":"dynamic","initial":500,"minimum":100,"decay":100}}`, `{"value":{"type":"static","points":300}}`, `{}`}
	in := tasks(c.input(t), values...)
	// web is worth 300 to its three solvers, the earliest of them included.
	if got, want := ctfTable(t, c, in), []string{
		"1 bora 650 (300 350 0)", "2 ada 650 (350 300 0)", "3 cem 450 (300 0 150)", "4 deniz 150 (0 0 150)", "5 ece 0 (0 0 0)",
	}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}

	t.Run("One who is out counts for nobody", func(t *testing.T) {
		in := in
		in.Entrants = slices.DeleteFunc(slices.Clone(in.Entrants), func(id uuid.UUID) bool { return id == c.id("ada") })
		if got, want := ctfTable(t, c, in), []string{"1 bora 800 (450 350 0)", "2 cem 550 (400 0 150)", "3 deniz 150 (0 0 150)", "4 ece 0 (0 0 0)"}; !slices.Equal(got, want) {
			t.Errorf("%q, want %q", got, want)
		}
	})
	t.Run("As it was", func(t *testing.T) {
		in := in
		in.AsOf = contestStart.Add(25 * time.Minute)
		if got, want := ctfTable(t, c, in), []string{"1 ada 450 (450 0 0)", "2 bora 400 (400 0 0)", "3 ece 0 (0 0 0)"}; !slices.Equal(got, want) {
			t.Errorf("%q, want %q", got, want)
		}
	})
	t.Run("What a hint cost", func(t *testing.T) {
		in := in
		in.Adjustments = []Adjustment{{EntrantID: c.id("bora"), Value: -50 * Scale, OccurredAt: contestStart}}
		if got, want := ctfTable(t, c, in)[:2], []string{"1 ada 650 (350 300 0)", "2 bora 600 (300 350 0)"}; !slices.Equal(got, want) {
			t.Errorf("%q, want %q", got, want)
		}
	})
	t.Run("In any order", func(t *testing.T) {
		in, want := in, ctfTable(t, c, in)
		in.Entries = slices.Clone(in.Entries)
		for range in.Entries {
			in.Entries = append(in.Entries[1:], in.Entries[0])
			if got := ctfTable(t, c, in); !slices.Equal(got, want) {
				t.Fatalf("%q, want %q", got, want)
			}
		}
	})
}

// Without the tie rule equal scores share the place, however late.
func TestCTFSharesWithoutTheTieRule(t *testing.T) {
	t.Parallel()
	c := contest{
		config: `{"preset":"ctfd-dynamic","tieChain":["shared"]}`, questions: []string{"A"}, entrants: []string{"ada", "bora"},
		runs: []string{"ada A + 10:00", "bora A + 20:00"},
	}
	got := ctfTable(t, c, c.input(t))
	slices.Sort(got)
	if want := []string{"1 ada 480 (480)", "1 bora 480 (480)"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

func TestCTFValidate(t *testing.T) {
	t.Parallel()
	wantSetting := func(t *testing.T, config string, err error, fields []string) {
		t.Helper()
		if fields == nil {
			if err != nil {
				t.Errorf("%s: %v", config, err)
			}
		} else if got := refusedSettings(t, err); !slices.Equal(got, fields) {
			t.Errorf("%s names %v, want %v", config, got, fields)
		}
	}
	for config, fields := range map[string][]string{
		`{"preset":"ctfd-static"}`: nil,
		`{"preset":"ctfd-dynamic","firstBloodBonus":10,"wrongPerMinute":3,"tieChain":["shared"]}`: nil,
		`{}`:                 {"preset"},
		`{"preset":"fixed"}`: {"preset"},
		`{"preset":"ctfd-static","firstBloodBonus":-1}`:           {"firstBloodBonus"},
		`{"preset":"ctfd-static","firstBloodBonus":0.5}`:          {"firstBloodBonus"},
		`{"preset":"ctfd-static","wrongPerMinute":0}`:             {"wrongPerMinute"},
		`{"preset":"ctfd-static","wrongPerMinute":61}`:            {"wrongPerMinute"},
		`{"preset":"ctfd-static","tieChain":["penalty_time"]}`:    {"tieChain"},
		`{"preset":"ctfd-static","penaltyMinutes":20,"flag":"x"}`: {"flag", "penaltyMinutes"},
	} {
		wantSetting(t, config, CTF{}.Validate(json.RawMessage(config)), fields)
	}
	for item, fields := range map[string][]string{
		`{}`: nil,
		`{"value":{"type":"static","points":100},"maxAttempts":0}`:                                    nil,
		`{"value":{"type":"dynamic","initial":100,"minimum":100,"decay":1,"function":"logarithmic"}}`: nil,
		`{"value":{"type":"static"}}`:                                                               {"value"},
		`{"value":{"type":"static","points":0}}`:                                                    {"value"},
		`{"value":{"type":"static","points":1.5}}`:                                                  {"value"},
		`{"value":{"type":"static","points":1000001}}`:                                              {"value"},
		`{"value":{"type":"static","points":5,"decay":1}}`:                                          {"value"},
		`{"value":{"type":"dynamic","initial":100,"minimum":101,"decay":1}}`:                        {"value"},
		`{"value":{"type":"dynamic","initial":100,"minimum":0,"decay":1}}`:                          {"value"},
		`{"value":{"type":"dynamic","initial":100,"minimum":1,"decay":0}}`:                          {"value"},
		`{"value":{"type":"dynamic","initial":100,"minimum":1,"decay":10001}}`:                      {"value"},
		`{"value":{"type":"dynamic","initial":100,"minimum":1,"decay":1,"function":"exponential"}}`: {"value"},
		`{"value":{"type":"dynamic","initial":100,"minimum":1}}`:                                    {"value"},
		`{"value":{"type":"decay"}}`:                                                                {"value"},
		`{"value":100}`:                                                                             {"value"},
		`{"value":null}`:                                                                            {"value"},
		`{"maxAttempts":-1}`:                                                                        {"maxAttempts"},
		`{"maxAttempts":1001,"points":5}`:                                                           {"maxAttempts", "points"},
	} {
		for _, preset := range []string{PresetCTFdStatic, PresetCTFdDynamic} {
			wantSetting(t, item, CTF{}.ValidateItem(json.RawMessage(`{"preset":"`+preset+`"}`), json.RawMessage(item)), fields)
		}
	}
	if (CTF{}).ValidSubtasks(nil, nil, Rejected, []Points{0}) || !(CTF{}).ValidSubtasks(nil, nil, Rejected, nil) {
		t.Error("a task has subtasks")
	}
	task, err := ReadTask(json.RawMessage(`{"preset":"ctfd-static"}`), json.RawMessage(`{"maxAttempts":4}`))
	if err != nil || task.MaxAttempts != 4 || task.WrongPerMinute != 10 || task.Dynamic() || task.Worth(0) != 100*Scale {
		t.Errorf("%+v, %v", task, err)
	}
	if task, err := ReadTask(json.RawMessage(`{"preset":"ctfd-dynamic"}`), nil); err != nil || !task.Dynamic() || task.Worth(2) != 480*Scale {
		t.Errorf("%+v, %v", task, err)
	}
}
