package competition_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/optional"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
)

// solving is a running Competition whose first Stage tasks solved by their flags
// score.
type solving struct {
	several
	pool  *pgxpool.Pool
	flags *competition.Flags
}

func newSolving(t *testing.T, names ...string) solving {
	t.Helper()
	f, pool := postgresFixture(t)
	s := solvingOf(t, f, pool)
	s.several = s.fixture.several(t, names...)
	s.change(t, `{"preset":"ctfd-dynamic"}`)
	return s
}

// solvingOf are the tasks of f's Competitions, of none yet.
func solvingOf(t *testing.T, f fixture, pool *pgxpool.Pool) solving {
	t.Helper()
	s := solving{pool: pool}
	f.svc = competition.NewService(f.store, f.events, authz.NewAuthorizer(authz.DefaultPolicy()), competition.WithFlags())
	s.flags = s.keyed(t, f, "a")
	s.fixture = f
	return s
}

// keyed are the tasks as a core with that key serves them.
func (s solving) keyed(t *testing.T, f fixture, secret string, opts ...competition.Option) *competition.Flags {
	t.Helper()
	key, err := competition.NewFlagKey(bytes.Repeat([]byte(secret), competition.FlagKeyBytes))
	if err != nil {
		t.Fatal(err)
	}
	return competition.NewFlags(f.store, f.events, authz.NewAuthorizer(authz.DefaultPolicy()), competition.NewPostgresFlags(s.pool, key), opts...)
}

func (s solving) change(t *testing.T, config string) {
	t.Helper()
	if _, err := s.svc.UpdateStage(t.Context(), agcLeader, s.id, s.first, competition.StageInput{Strategy: new("ctf"), Config: json.RawMessage(config), Reason: "CTF"}); err != nil {
		t.Fatal(err)
	}
}

func (s solving) alone(t *testing.T) solving {
	t.Helper()
	if _, err := s.svc.ArchiveStage(t.Context(), agcLeader, s.id, s.final, "Tek aşama"); err != nil {
		t.Fatal(err)
	}
	return s
}

// shown makes the first Stage's table visible as said.
func (s solving) shown(t *testing.T, in competition.StageInput) {
	t.Helper()
	in.Reason = "Tablo"
	if _, err := s.svc.UpdateStage(t.Context(), agcLeader, s.id, s.first, in); err != nil {
		t.Fatal(err)
	}
}

// task is a new one whose flag is its key in braces.
func (s solving) task(t *testing.T, key, config string) uuid.UUID {
	t.Helper()
	item, err := s.svc.CreateItem(t.Context(), agcLeader, s.id, s.first, competition.ItemInput{Key: &key, Name: new("Görev " + key), Config: json.RawMessage(config)})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.flags.SetFlags(t.Context(), agcLeader, s.id, s.first, item.ID, []competition.Flag{{Type: competition.FlagStatic, Flag: "sky{" + key + "}"}})
	if err != nil || !task.Ready || len(task.Flags) != 1 {
		t.Fatalf("%s: %+v, %v", key, task, err)
	}
	return item.ID
}

func (s solving) hints(t *testing.T, item uuid.UUID, hints ...competition.Hint) []competition.TaskHint {
	t.Helper()
	task, err := s.flags.SetHints(t.Context(), agcLeader, s.id, s.first, item, hints)
	if err != nil {
		t.Fatal(err)
	}
	return task.Hints
}

func (s solving) try(t *testing.T, name string, item uuid.UUID, flag string) (competition.FlagResult, error) {
	t.Helper()
	return s.flags.Try(t.Context(), s.people[name], s.id, s.first, item, flag)
}

func (s solving) solve(t *testing.T, name string, item uuid.UUID, flag string) {
	t.Helper()
	if got, err := s.try(t, name, item, flag); err != nil || !got.Correct {
		t.Fatalf("%s: %+v, %v", name, got, err)
	}
}

func (s solving) open(t *testing.T, name string, item, hint uuid.UUID) (competition.MyHint, error) {
	t.Helper()
	return s.flags.OpenHint(t.Context(), s.people[name], s.id, s.first, item, hint)
}

func (s solving) mine(t *testing.T, name string) competition.MyTasks {
	t.Helper()
	mine, err := s.flags.Mine(t.Context(), s.people[name], s.id, s.first)
	if err != nil {
		t.Fatal(err)
	}
	return mine
}

// worth is what the tasks give in a person's eyes.
func (s solving) worth(t *testing.T, name string) string {
	t.Helper()
	var out []string
	for _, task := range s.mine(t, name).Tasks {
		if task.Points == nil {
			out = append(out, task.Key+" ?")
		} else {
			out = append(out, fmt.Sprintf("%s %v", task.Key, *task.Points))
		}
	}
	return strings.Join(out, ", ")
}

func (s solving) count(t *testing.T, sql string, args ...any) (n int) {
	t.Helper()
	if err := s.pool.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// earlier moves everything that was tried and won so far that much back. The
// ledger refuses it otherwise.
func (s solving) earlier(t *testing.T, by string) {
	t.Helper()
	for _, sql := range []string{
		`ALTER TABLE competition_submissions DISABLE TRIGGER competition_submissions_append_only`,
		`UPDATE competition_flag_attempts SET submitted_at = submitted_at - '` + by + `'::interval`,
		`UPDATE competition_submissions SET occurred_at = occurred_at - '` + by + `'::interval, recorded_at = recorded_at - '` + by + `'::interval`,
		`ALTER TABLE competition_submissions ENABLE TRIGGER competition_submissions_append_only`,
	} {
		if _, err := s.pool.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
}

func wantFlagRefusal(t *testing.T, what string, err error, want competition.FlagRefusal) {
	t.Helper()
	var refusal competition.FlagRefusal
	if !errors.As(err, &refusal) || refusal != want {
		t.Errorf("%s: %v, want %s", what, err, want)
	}
}

// From the tasks to the published result, and no flag in plain text anywhere.
func TestPostgresFlagsFromTheTasksToTheResult(t *testing.T) {
	s := newSolving(t, "Ada", "Grace", "Alan").alone(t)
	ctx := t.Context()
	web, kripto := s.task(t, "web-1", `{}`), s.task(t, "kripto-1", `{"value":{"type":"static","points":200},"maxAttempts":3}`)
	hints := s.hints(t, kripto, competition.Hint{Cost: 50, Text: "Anahtar üç harfli."}, competition.Hint{Text: "Ücretsiz ipucu."})

	mine := s.mine(t, "Ada")
	if !mine.CanTry || mine.EntrantID != s.entrants["Ada"] || len(mine.Tasks) != 2 || !mine.Tasks[0].Ready || mine.Tasks[0].AttemptsLeft != nil || *mine.Tasks[1].AttemptsLeft != 3 {
		t.Fatalf("Ada reads %+v", mine)
	}
	// While the table is hidden a value that says how many solved it is too.
	if got, want := s.worth(t, "Ada"), "web-1 ?, kripto-1 200"; got != want {
		t.Errorf("while the table is hidden: %s, want %s", got, want)
	}
	s.shown(t, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	if got, want := s.worth(t, "Ada"), "web-1 500, kripto-1 200"; got != want {
		t.Errorf("before anyone solved it: %s, want %s", got, want)
	}

	if got, err := s.try(t, "Ada", web, "sky{WEB-1}"); err != nil || got.Correct || got.AttemptsLeft != nil {
		t.Fatalf("a wrong one: %+v, %v", got, err)
	}
	s.solve(t, "Ada", web, "  sky{web-1}\n")
	s.earlier(t, "10 minutes")
	s.solve(t, "Grace", web, "sky{web-1}")
	// What Ada won drops with Grace's solve.
	if got, want := s.table(t, s.first), "1 Ada 480, 1 Grace 480, - Alan"; got != want && got != "1 Ada 480, 2 Grace 480, - Alan" {
		t.Errorf("after two solves: %s, want %s", got, want)
	}
	if got, want := s.worth(t, "Alan"), "web-1 480, kripto-1 200"; got != want {
		t.Errorf("after two solves: %s, want %s", got, want)
	}
	_, err := s.try(t, "Ada", web, "sky{web-1}")
	wantFlagRefusal(t, "once more", err, competition.TaskSolved)

	// A hint takes its cost off the score, the free one nothing.
	hint, err := s.open(t, "Grace", kripto, hints[0].ID)
	if err != nil || hint.Text == nil || *hint.Text != "Anahtar üç harfli." {
		t.Fatalf("the hint: %+v, %v", hint, err)
	}
	if again, err := s.open(t, "Grace", kripto, hints[0].ID); err != nil || *again.Text != *hint.Text {
		t.Errorf("the hint again: %+v, %v", again, err)
	}
	if _, err := s.open(t, "Alan", kripto, hints[1].ID); err != nil {
		t.Errorf("a free hint: %v", err)
	}
	_, err = s.open(t, "Alan", kripto, hints[0].ID)
	wantFlagRefusal(t, "a hint that costs more than the score", err, competition.HintTooDear)
	if got, want := s.table(t, s.first), "1 Ada 480, 2 Grace 430, - Alan"; got != want {
		t.Errorf("after a hint: %s, want %s", got, want)
	}
	for _, task := range s.mine(t, "Alan").Tasks {
		if task.ItemID == kripto && (task.Hints[0].Text != nil || task.Hints[1].Text == nil) {
			t.Errorf("Alan reads %+v", task.Hints)
		}
	}
	adjustments, err := s.svc.Adjustments(ctx, agcLeader, s.id)
	if err != nil || len(adjustments) != 1 || adjustments[0].Kind != competition.AdjustmentHint || *adjustments[0].Points != pts(50) || adjustments[0].RecordedBy != nil ||
		adjustments[0].EntrantID != s.entrants["Grace"] {
		t.Fatalf("what the hint cost: %+v, %v", adjustments, err)
	}
	s.solve(t, "Grace", kripto, "sky{kripto-1}")
	_, err = s.open(t, "Grace", kripto, hints[1].ID)
	wantFlagRefusal(t, "a hint of a solved task", err, competition.TaskSolved)
	entries, err := s.svc.Entries(ctx, agcLeader, s.id)
	if err != nil || len(entries) != 3 {
		t.Fatalf("the ledger: %+v, %v", entries, err)
	}
	for _, e := range entries {
		if e.Source != scoring.SourceNative || e.Verdict != scoring.Accepted || e.RecordedBy != nil || e.Points != nil {
			t.Errorf("a solve is %+v", e)
		}
	}

	// The organizers see what was tried but not the text, and who set what.
	tried, err := s.flags.Attempts(ctx, agcLeader, s.id, s.first, s.entrants["Ada"])
	if err != nil || len(tried.Attempts) != 2 || !tried.Attempts[0].Correct || tried.Attempts[1].Correct || len(tried.Wrong) != 1 || tried.Wrong[0] != (competition.WrongFlags{ItemID: web, Wrong: 1}) {
		t.Fatalf("Ada tried %+v, %v", tried, err)
	}
	tasks, err := s.flags.Tasks(ctx, agcLeader, s.id, s.first)
	if err != nil || len(tasks) != 2 || tasks[1].Hints[0].OpenedBy != 1 || tasks[1].Hints[1].OpenedBy != 1 {
		t.Fatalf("the tasks: %+v, %v", tasks, err)
	}
	history, err := s.svc.History(ctx, agcLeader, s.id)
	if err != nil {
		t.Fatal(err)
	}
	if raw := asJSON(t, history); !strings.Contains(raw, "items.flags") || !strings.Contains(raw, "items.hints") || strings.Contains(raw, "üç harfli") {
		t.Errorf("the history: %s", raw)
	}
	for _, text := range []string{"sky{web-1}", "sky{kripto-1}", "sky{WEB-1}"} {
		if tables := testpostgres.TablesHolding(t, s.pool, text); len(tables) != 0 {
			t.Errorf("%s is in %v", text, tables)
		}
	}

	if _, err := s.svc.Close(ctx, agcLeader, s.id); err != nil {
		t.Fatal(err)
	}
	if mine := s.mine(t, "Ada"); mine.CanTry || mine.TryRefusal != competition.FlagsStatus || len(mine.Tasks) != 2 {
		t.Errorf("once it is closed: %+v", mine)
	}
	result := s.publish(t, s.id, "")
	if len(result.Rows) != 2 || result.Rows[0].DisplayName != "Grace Işık" || result.Rows[0].Score != pts(630) || result.Rows[1].Score != pts(480) {
		t.Fatalf("the result: %+v", result.Rows)
	}
	if got, want := s.worth(t, "Ada"), "web-1 ?, kripto-1 200"; got != want {
		t.Errorf("once it is published: %s, want %s", got, want)
	}
}

// Who may try what, when and how often.
func TestPostgresFlagRules(t *testing.T) {
	s := newSolving(t, "Ada", "Grace")
	ctx := t.Context()
	web, kripto := s.task(t, "web-1", `{"maxAttempts":2}`), s.task(t, "kripto-1", `{}`)
	hint := s.hints(t, web, competition.Hint{Text: "Ücretsiz"})[0].ID
	outsider := authz.Principal{ID: s.registered(t, "Hedy", "Lamarr").OwnerID.String()}
	for name, who := range map[string]authz.Principal{"who does not compete": outsider, "an organizer": agcLeader} {
		if _, err := s.flags.Try(ctx, who, s.id, s.first, web, "sky{web-1}"); !errors.Is(err, competition.ErrNotFound) {
			t.Errorf("%s tries: %v", name, err)
		}
		if _, err := s.flags.OpenHint(ctx, who, s.id, s.first, web, hint); !errors.Is(err, competition.ErrNotFound) {
			t.Errorf("%s opens a hint: %v", name, err)
		}
		if _, err := s.flags.Mine(ctx, who, s.id, s.first); !errors.Is(err, competition.ErrNotFound) {
			t.Errorf("%s reads: %v", name, err)
		}
	}
	if _, err := s.flags.Tasks(ctx, s.people["Ada"], s.id, s.first); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("a competitor reads the organizers' tasks: %v", err)
	}
	if _, err := s.try(t, "Ada", uuid.New(), "x"); !errors.Is(err, competition.ErrItemNotFound) {
		t.Errorf("a task that is none: %v", err)
	}
	if _, err := s.open(t, "Ada", kripto, hint); !errors.Is(err, competition.ErrHintNotFound) {
		t.Errorf("another task's hint: %v", err)
	}

	// The task's own limit.
	for left := range 2 {
		if got, err := s.try(t, "Ada", web, "yanlış"); err != nil || got.Correct || *got.AttemptsLeft != 1-left {
			t.Fatalf("wrong flag %d: %+v, %v", left, got, err)
		}
	}
	_, err := s.try(t, "Ada", web, "sky{web-1}")
	wantFlagRefusal(t, "after the last one", err, competition.AttemptsUsed)
	s.solve(t, "Grace", web, "sky{web-1}")

	// Wrong ones of a minute count together, on any task; a right one does not
	// and is refused all the same until the minute is over.
	s.change(t, `{"preset":"ctfd-dynamic","wrongPerMinute":3}`)
	if got, err := s.try(t, "Ada", kripto, "yanlış"); err != nil || got.Correct {
		t.Fatalf("the third in a minute: %+v, %v", got, err)
	}
	var hasty *competition.FlagRateError
	if _, err := s.try(t, "Ada", kripto, "sky{kripto-1}"); !errors.As(err, &hasty) || hasty.RetryAfter <= 0 || hasty.RetryAfter > time.Minute {
		t.Fatalf("the fourth in a minute: %v", err)
	}
	if n := s.count(t, `SELECT count(*) FROM competition_flag_attempts WHERE entrant_id = $1`, s.entrants["Ada"]); n != 3 {
		t.Errorf("%d are kept, want 3: a refused one is none", n)
	}
	s.earlier(t, "61 seconds")
	s.solve(t, "Ada", kripto, "sky{kripto-1}")

	// Only between the Stage's dates, and the tasks are nobody's before.
	window := func(startsAt, endsAt string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, `UPDATE competition_stages SET starts_at = now() + $2::interval, ends_at = now() + $3::interval WHERE id = $1`, s.first, startsAt, endsAt); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(what string, want competition.FlagRefusal, tasks int) {
		t.Helper()
		_, err := s.try(t, "Grace", kripto, "sky{kripto-1}")
		wantFlagRefusal(t, what, err, want)
		_, err = s.open(t, "Grace", web, hint)
		wantFlagRefusal(t, what+", a hint", err, want)
		if mine := s.mine(t, "Grace"); mine.CanTry || mine.TryRefusal != want || len(mine.Tasks) != tasks {
			t.Errorf("%s: %+v", what, mine)
		}
	}
	window("1 hour", "2 hours")
	refused("before it starts", competition.FlagsNotOpen, 0)
	window("-2 hours", "-1 hour")
	refused("after it ended", competition.FlagsClosed, 2)
	if _, err := s.pool.Exec(ctx, `UPDATE competition_stages SET starts_at = NULL, ends_at = NULL`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE competitions SET status = 'open' WHERE id = $1`, s.id); err != nil {
		t.Fatal(err)
	}
	refused("before it runs", competition.FlagsStatus, 0)
	if _, err := s.pool.Exec(ctx, `UPDATE competitions SET status = 'running' WHERE id = $1`, s.id); err != nil {
		t.Fatal(err)
	}

	// An archived task is none.
	if _, err := s.svc.UpdateItem(ctx, agcLeader, s.id, s.first, kripto, competition.ItemInput{Archived: new(true), Reason: "Bozuk"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.try(t, "Grace", kripto, "sky{kripto-1}"); !errors.Is(err, competition.ErrItemNotFound) {
		t.Errorf("an archived task: %v", err)
	}
	if mine := s.mine(t, "Grace"); len(mine.Tasks) != 1 {
		t.Errorf("with an archived task: %+v", mine.Tasks)
	}

	// A Stage scored by hand has none.
	if _, err := s.flags.Tasks(ctx, agcLeader, s.id, s.final); !errors.Is(err, competition.ErrNotFlagged) {
		t.Errorf("the tasks of a Stage without: %v", err)
	}
	if _, err := s.flags.SetFlags(ctx, agcLeader, s.id, s.final, web, nil); !errors.Is(err, competition.ErrNotFlagged) {
		t.Errorf("a flag in a Stage without: %v", err)
	}
	if _, err := s.flags.SetFlags(ctx, agcLeader, s.id, s.first, kripto, nil); !errors.Is(err, competition.ErrItemNotFound) {
		t.Errorf("a flag on an archived task: %v", err)
	}
}

// A task can be solved only while its flags are stored with core's key; what
// was solved stays so.
func TestPostgresFlagsOfAnotherKey(t *testing.T) {
	s := newSolving(t, "Ada", "Grace")
	ctx := t.Context()
	web := s.task(t, "web-1", `{}`)
	s.solve(t, "Ada", web, "sky{web-1}")
	s.flags = s.keyed(t, s.fixture, "b")
	_, err := s.try(t, "Grace", web, "sky{web-1}")
	wantFlagRefusal(t, "with another key", err, competition.TaskNotReady)
	if tasks, err := s.flags.Tasks(ctx, agcLeader, s.id, s.first); err != nil || tasks[0].Ready || len(tasks[0].Flags) != 1 {
		t.Errorf("the task: %+v, %v", tasks, err)
	}
	if mine := s.mine(t, "Ada"); mine.Tasks[0].Ready || mine.Tasks[0].SolvedAt == nil {
		t.Errorf("Ada reads %+v", mine.Tasks)
	}
	// Either of several flags will do, and the new ones take the old one's place.
	if _, err := s.flags.SetFlags(ctx, agcLeader, s.id, s.first, web, []competition.Flag{
		{Type: competition.FlagStatic, Flag: "yeni"}, {Type: competition.FlagRegex, Flag: `sky\{\d+\}`, CaseInsensitive: true}}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.try(t, "Grace", web, "sky{web-1}"); err != nil || got.Correct {
		t.Errorf("the old flag: %+v, %v", got, err)
	}
	s.solve(t, "Grace", web, "SKY{42}")
	if tables := testpostgres.TablesHolding(t, s.pool, `sky\{`); len(tables) != 0 {
		t.Errorf("the pattern is in %v", tables)
	}
	if task, err := s.flags.SetFlags(ctx, agcLeader, s.id, s.first, web, []competition.Flag{}); err != nil || task.Ready || len(task.Flags) != 0 {
		t.Errorf("without a flag: %+v, %v", task, err)
	}
}

// A team solves together: one solve, one count of wrong flags, one price for a
// hint, whoever is first.
func TestPostgresATeamSolvesOnce(t *testing.T) {
	s := newSolving(t, "Alan")
	ctx := t.Context()
	c := s.createMode(t, competition.CreateInput{EntrantMode: competition.ModeTeam})
	ada, grace := s.registered(t, "Ada", "Işık"), s.registered(t, "Grace", "Işık")
	team := s.team(t, c.ID, "Kediler", ada.ID, grace.ID)
	s.run(t, c)
	s.id, s.first = c.ID, c.Stages[0].ID
	s.people = map[string]authz.Principal{"Ada": {ID: ada.OwnerID.String()}, "Grace": {ID: grace.OwnerID.String()}}
	s.change(t, `{"preset":"ctfd-dynamic","wrongPerMinute":60}`)
	web, kripto := s.task(t, "web-1", `{}`), s.task(t, "kripto-1", `{"maxAttempts":4}`)
	hint := s.hints(t, kripto, competition.Hint{Cost: 30, Text: "Üç harfli"})[0].ID

	together := func(do func(name string) error) []error {
		t.Helper()
		errs := make([]error, 10)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() { errs[i] = do([]string{"Ada", "Grace"}[i%2]) })
		}
		wg.Wait()
		return errs
	}
	taken := func(errs []error, refusal competition.FlagRefusal) (n int) {
		t.Helper()
		for _, err := range errs {
			if err == nil {
				n++
			} else {
				wantFlagRefusal(t, "one too many", err, refusal)
			}
		}
		return n
	}
	if n := taken(together(func(name string) error { _, err := s.try(t, name, web, "sky{web-1}"); return err }), competition.TaskSolved); n != 1 {
		t.Errorf("solved %d times", n)
	}
	if n := s.count(t, `SELECT count(*) FROM competition_submissions WHERE competition_id = $1`, s.id); n != 1 {
		t.Errorf("%d solves in the ledger", n)
	}
	if n := taken(together(func(name string) error { _, err := s.try(t, name, kripto, "yanlış"); return err }), competition.AttemptsUsed); n != 4 {
		t.Errorf("%d wrong flags were taken, want 4", n)
	}
	if n := s.count(t, `SELECT wrong FROM competition_flag_counts WHERE item_id = $1 AND entrant_id = $2`, kripto, team.ID); n != 4 {
		t.Errorf("%d are counted, want 4", n)
	}
	for _, err := range together(func(name string) error { _, err := s.open(t, name, kripto, hint); return err }) {
		if err != nil {
			t.Errorf("the hint: %v", err)
		}
	}
	if n := s.count(t, `SELECT count(*) FROM competition_adjustments WHERE competition_id = $1`, s.id); n != 1 {
		t.Errorf("the hint was paid %d times", n)
	}
	if a, g := s.mine(t, "Ada"), s.mine(t, "Grace"); a.Tasks[1].Hints[0].Text == nil || asJSON(t, a) != asJSON(t, g) {
		t.Errorf("Ada reads %+v, Grace %+v", a, g)
	}
	// Who of them it was is nowhere.
	for _, who := range []uuid.UUID{*ada.OwnerID, *grace.OwnerID} {
		for _, table := range testpostgres.TablesHolding(t, s.pool, who.String()) {
			if strings.HasPrefix(table, "competition") {
				t.Errorf("%s names a member", table)
			}
		}
	}
	if board, err := s.svc.LeaderboardAt(ctx, agcLeader, s.id, &s.first, nil); err != nil || *board.Rows[0].Score != pts(470) {
		t.Errorf("the table: %+v, %v", board, err)
	}
}

// What an Entrant opened stays as it was paid for.
func TestPostgresHints(t *testing.T) {
	s := newSolving(t, "Ada")
	ctx := t.Context()
	web := s.task(t, "web-1", `{}`)
	hints := s.hints(t, web, competition.Hint{Text: "Birinci"}, competition.Hint{Cost: 10, Text: " İkinci "}, competition.Hint{Text: "Üçüncü"})
	if len(hints) != 3 || hints[1].Text != "İkinci" || hints[1].Cost != 10 {
		t.Fatalf("%+v", hints)
	}
	if _, err := s.open(t, "Ada", web, hints[0].ID); err != nil {
		t.Fatal(err)
	}
	keep := func(h competition.TaskHint) competition.Hint {
		return competition.Hint{ID: &h.ID, Cost: h.Cost, Text: h.Text}
	}
	changed := keep(hints[0])
	changed.Text = "Başka"
	dearer := keep(hints[0])
	dearer.Cost = 5
	for what, list := range map[string][]competition.Hint{"left out": {keep(hints[1])}, "changed": {changed}, "dearer": {dearer}} {
		if _, err := s.flags.SetHints(ctx, agcLeader, s.id, s.first, web, list); !errors.Is(err, competition.ErrHintOpened) {
			t.Errorf("an open hint %s: %v", what, err)
		}
	}
	if _, err := s.flags.SetHints(ctx, agcLeader, s.id, s.first, web, []competition.Hint{keep(hints[0]), {ID: new(uuid.New()), Text: "x"}}); !errors.Is(err, competition.ErrHintNotFound) {
		t.Errorf("a hint of nobody's: %v", err)
	}
	// The others move, change, go and come around it.
	second := keep(hints[1])
	second.Cost = 20
	after := s.hints(t, web, second, competition.Hint{Text: "Yeni"}, keep(hints[0]))
	if len(after) != 3 || after[0].ID != hints[1].ID || after[0].Cost != 20 || after[1].Text != "Yeni" || after[2].ID != hints[0].ID || after[2].OpenedBy != 1 {
		t.Errorf("%+v", after)
	}
	if mine := s.mine(t, "Ada"); len(mine.Tasks[0].Hints) != 3 || mine.Tasks[0].Hints[0].Text != nil || mine.Tasks[0].Hints[2].Text == nil {
		t.Errorf("Ada reads %+v", mine.Tasks[0].Hints)
	}
}

// An organizer who competes neither sets a flag nor reads a hint or what
// anybody tried, until a result is published.
func TestPostgresFlagsOfAnOrganizerWhoCompetes(t *testing.T) {
	s := newSolving(t, "Ada", "Grace").alone(t)
	ctx := t.Context()
	web := s.task(t, "web-1", `{}`)
	s.hints(t, web, competition.Hint{Text: "Üç harfli"})
	who := s.people["Ada"]
	who.Groups = agcLeader.Groups
	reads := func() map[string]error {
		_, tasks := s.flags.Tasks(ctx, who, s.id, s.first)
		_, attempts := s.flags.Attempts(ctx, who, s.id, s.first, s.entrants["Grace"])
		return map[string]error{"the tasks": tasks, "the attempts": attempts}
	}
	writes := func() map[string]error {
		_, flags := s.flags.SetFlags(ctx, who, s.id, s.first, web, []competition.Flag{{Type: competition.FlagStatic, Flag: "kolay"}})
		_, hints := s.flags.SetHints(ctx, who, s.id, s.first, web, nil)
		return map[string]error{"the flags": flags, "the hints": hints}
	}
	for what, err := range reads() {
		if !errors.Is(err, competition.ErrCompetesHere) {
			t.Errorf("reads %s: %v", what, err)
		}
	}
	s.solve(t, "Grace", web, "sky{web-1}")
	if _, err := s.svc.Close(ctx, agcLeader, s.id); err != nil {
		t.Fatal(err)
	}
	s.publish(t, s.id, "")
	for what, err := range reads() {
		if err != nil {
			t.Errorf("reads %s once it is published: %v", what, err)
		}
	}
	for what, err := range writes() {
		if !errors.Is(err, competition.ErrCompetesHere) {
			t.Errorf("writes %s: %v", what, err)
		}
	}
	// Flags are taken again while it runs again.
	if _, err := s.svc.Reopen(ctx, agcLeader, s.id); err != nil {
		t.Fatal(err)
	}
	for what, err := range reads() {
		if !errors.Is(err, competition.ErrCompetesHere) {
			t.Errorf("reads %s once it runs again: %v", what, err)
		}
	}
}

// Nor does one who tried to stop competing, whichever way they came in.
func TestPostgresAnOrganizerDoesNotStopSolving(t *testing.T) {
	g := newSignup(t)
	ctx := t.Context()
	c, err := g.svc.Get(ctx, agcLeader, g.id)
	if err != nil {
		t.Fatal(err)
	}
	s := solvingOf(t, g.fixture, g.pool)
	s.id, s.first = g.id, c.Stages[0].ID
	s.change(t, `{"preset":"ctfd-dynamic"}`)
	web := s.task(t, "web-1", `{}`)
	s.hints(t, web, competition.Hint{Text: "Üç harfli"})
	ada := g.someone(t, "Ada")
	s.people = map[string]authz.Principal{"Ada": ada}
	team := g.opened(t, ada, "Kediler").Team.ID
	organizers := g.competingOrganizers(t)
	if _, err := s.svc.Start(ctx, agcLeader, s.id); err != nil {
		t.Fatal(err)
	}
	s.solve(t, "Ada", web, "sky{web-1}")
	closedToThem(t, organizers, map[string]func(authz.Principal) error{
		"the hints": func(p authz.Principal) error {
			_, err := s.flags.Tasks(ctx, p, s.id, s.first)
			return err
		},
		"what a team tried": func(p authz.Principal) error {
			_, err := s.flags.Attempts(ctx, p, s.id, s.first, team)
			return err
		},
	})
	refusedThem(t, organizers, map[string]func(authz.Principal) error{
		"sets a flag": func(p authz.Principal) error {
			_, err := s.flags.SetFlags(ctx, p, s.id, s.first, web, []competition.Flag{{Type: competition.FlagStatic, Flag: "kolay"}})
			return err
		},
		"sets a hint": func(p authz.Principal) error {
			_, err := s.flags.SetHints(ctx, p, s.id, s.first, web, nil)
			return err
		},
	})
}

// What a hint cost goes with its task and comes back with it, in the table a
// moment ago too.
func TestPostgresTheHintOfAnArchivedTask(t *testing.T) {
	s := newSolving(t, "Ada", "Grace").alone(t)
	ctx := t.Context()
	web, kripto, pwn := s.task(t, "web-1", `{"value":{"type":"static","points":300}}`), s.task(t, "kripto-1", `{}`), s.task(t, "pwn-1", `{}`)
	paid := s.hints(t, kripto, competition.Hint{Cost: 100, Text: "Üç harfli"})[0].ID
	dear := s.hints(t, pwn, competition.Hint{Cost: 250, Text: "Yığına bakın"})[0].ID
	s.solve(t, "Ada", web, "sky{web-1}")
	if _, err := s.open(t, "Ada", kripto, paid); err != nil {
		t.Fatal(err)
	}
	late := pts(5)
	if _, err := s.svc.Adjust(ctx, agcLeader, s.id, competition.AdjustmentInput{StageID: &s.first, EntrantID: s.entrants["Ada"], Kind: competition.AdjustmentPenalty, Points: &late, Reason: "Geç geldi"}); err != nil {
		t.Fatal(err)
	}
	archived := func(yes bool) {
		t.Helper()
		if _, err := s.svc.UpdateItem(ctx, agcLeader, s.id, s.first, kripto, competition.ItemInput{Archived: &yes, Reason: "Bozuk"}); err != nil {
			t.Fatal(err)
		}
	}
	stands := func(what, table string, adjusted float64) {
		t.Helper()
		if got := s.table(t, s.first); got != table {
			t.Errorf("%s: %s, want %s", what, got, table)
		}
		board, err := s.svc.LeaderboardAt(ctx, agcLeader, s.id, &s.first, nil)
		if err != nil || board.Rows[0].Adjustments == nil || *board.Rows[0].Adjustments != -pts(adjusted) || *board.Rows[0].RawScore != pts(300) {
			t.Errorf("%s: %+v, %v", what, board.Rows, err)
		}
	}
	stands("with its task", "1 Ada 195, - Grace", 105)
	_, err := s.open(t, "Ada", pwn, dear)
	wantFlagRefusal(t, "a hint the rest does not pay for", err, competition.HintTooDear)
	before := pause()
	archived(true)
	stands("with its task archived", "1 Ada 295, - Grace", 5)
	then, err := s.svc.LeaderboardAt(ctx, agcLeader, s.id, &s.first, &before)
	if err != nil || *then.Rows[0].Score != pts(195) {
		t.Errorf("the table before that: %+v, %v", then, err)
	}
	if list, err := s.svc.Adjustments(ctx, agcLeader, s.id); err != nil || len(list) != 2 || list[0].RevokedAt != nil {
		t.Errorf("it stays in the list: %+v, %v", list, err)
	}
	archived(false)
	stands("with its task brought back", "1 Ada 195, - Grace", 105)
	// What it gives back pays for another hint.
	archived(true)
	if _, err := s.open(t, "Ada", pwn, dear); err != nil {
		t.Errorf("a hint the rest pays for: %v", err)
	}
}

// An organizer who sets the flags while somebody tries one holds up nobody, and
// no try is lost or told twice.
func TestPostgresTheFlagsChangeMeanwhile(t *testing.T) {
	s := newSolving(t, "Ada")
	s.change(t, `{"preset":"ctfd-dynamic","wrongPerMinute":60}`)
	web := s.task(t, "web-1", `{}`)
	const times = 20
	var group sync.WaitGroup
	group.Go(func() {
		for i := range times {
			flags := []competition.Flag{{Type: competition.FlagRegex, Flag: fmt.Sprintf(`sky\{%d+\}`, i)}, {Type: competition.FlagStatic, Flag: "sky{web-1}"}}
			if _, err := s.flags.SetFlags(t.Context(), agcLeader, s.id, s.first, web, flags); err != nil {
				t.Errorf("set %d: %v", i, err)
			}
		}
	})
	group.Go(func() {
		for i := range times {
			if got, err := s.flags.Try(t.Context(), s.people["Ada"], s.id, s.first, web, "yanlış"); err != nil || got.Correct {
				t.Errorf("try %d: %+v, %v", i, got, err)
			}
		}
	})
	group.Wait()
	if n := s.count(t, `SELECT count(*) FROM competition_flag_attempts`); n != times {
		t.Errorf("%d tries are kept, want %d", n, times)
	}
	s.solve(t, "Ada", web, "sky{web-1}")
}

// A solve an organizer takes back is none, for the values too: the Entrant may
// solve the task again, and it can be brought back.
func TestPostgresATakenBackSolve(t *testing.T) {
	s := newSolving(t, "Ada", "Grace")
	ctx := t.Context()
	web := s.task(t, "web-1", `{}`)
	s.solve(t, "Ada", web, "sky{web-1}")
	s.solve(t, "Grace", web, "sky{web-1}")
	entries, err := s.svc.Entries(ctx, agcLeader, s.id)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(entries, func(e competition.Entry) bool { return e.EntrantID == s.entrants["Ada"] })
	if _, err := s.svc.Revoke(ctx, agcLeader, s.id, entries[at].ID, "Bayrağı paylaşmış"); err != nil {
		t.Fatal(err)
	}
	if got, want := s.table(t, s.first), "1 Grace 500, - Ada"; got != want {
		t.Errorf("taken back: %s, want %s", got, want)
	}
	if mine := s.mine(t, "Ada"); mine.Tasks[0].SolvedAt != nil {
		t.Errorf("Ada reads %+v", mine.Tasks)
	}
	if back, err := s.svc.RestoreEntry(ctx, agcLeader, s.id, entries[at].ID, nil, "Yanlış anlaşılma"); err != nil || back.Verdict != scoring.Accepted {
		t.Fatalf("brought back: %+v, %v", back, err)
	}
	_, err = s.try(t, "Ada", web, "sky{web-1}")
	wantFlagRefusal(t, "brought back", err, competition.TaskSolved)
	if got, want := s.table(t, s.first), "1 Ada 480, 2 Grace 480"; got != want {
		t.Errorf("brought back: %s, want %s", got, want)
	}
}

// The value of a task says no more than the table does: a frozen one shows what
// it was then.
func TestPostgresTaskValuesFollowTheTable(t *testing.T) {
	s := newSolving(t, "Ada", "Grace", "Alan").alone(t)
	web := s.task(t, "web-1", `{}`)
	s.solve(t, "Ada", web, "sky{web-1}")
	s.solve(t, "Grace", web, "sky{web-1}")
	freeze := pause()
	s.shown(t, competition.StageInput{Visibility: new(competition.VisibilityParticipants)})
	if got := s.worth(t, "Alan"); got != "web-1 480" {
		t.Errorf("live: %s", got)
	}
	// They see no table while the public pages are off, or the Event is not
	// published; of a draft they see nothing.
	on := s.flags
	s.flags = s.keyed(t, s.fixture, "a", competition.WithPublic(nil))
	if got := s.worth(t, "Alan"); got != "web-1 ?" {
		t.Errorf("without the public pages: %s", got)
	}
	s.flags = on
	becomes := func(status string) {
		t.Helper()
		if _, err := s.pool.Exec(t.Context(), `UPDATE events SET status = $1, cancelled_at = CASE $1 WHEN 'cancelled' THEN now() END`, status); err != nil {
			t.Fatal(err)
		}
	}
	becomes("cancelled")
	if got := s.worth(t, "Alan"); got != "web-1 ?" {
		t.Errorf("its Event cancelled: %s", got)
	}
	becomes("draft")
	_, err := s.flags.Mine(t.Context(), s.people["Alan"], s.id, s.first)
	wantErr(t, "its Event a draft", err, competition.ErrNotFound)
	becomes("published")
	s.shown(t, competition.StageInput{Visibility: new(competition.VisibilityFrozen), FreezeAt: optional.Field[time.Time]{Set: true, Value: freeze}})
	s.solve(t, "Alan", web, "sky{web-1}")
	if got := s.worth(t, "Alan"); got != "web-1 480" {
		t.Errorf("frozen: %s", got)
	}
	s.shown(t, competition.StageInput{Visibility: new(competition.VisibilityHidden)})
	if got := s.worth(t, "Alan"); got != "web-1 ?" {
		t.Errorf("hidden: %s", got)
	}
}

// Off (COMPETITION_CTF), no Stage is made one of tasks, and one that is keeps
// its table.
func TestPostgresFlagsOff(t *testing.T) {
	s := newSolving(t, "Ada")
	ctx := t.Context()
	web := s.task(t, "web-1", `{}`)
	s.solve(t, "Ada", web, "sky{web-1}")
	off := competition.NewService(s.store, s.events, authz.NewAuthorizer(authz.DefaultPolicy()))
	if slices.Contains(off.Strategies(), scoring.StrategyCTF) || !slices.Contains(s.svc.Strategies(), scoring.StrategyCTF) {
		t.Errorf("offered: %v while off, %v while on", off.Strategies(), s.svc.Strategies())
	}
	if _, err := off.UpdateStage(ctx, agcLeader, s.id, s.final, competition.StageInput{Strategy: new("ctf"), Config: json.RawMessage(`{}`), Reason: "x"}); err == nil {
		t.Error("a Stage was made one of tasks while they are off")
	}
	if board, err := off.LeaderboardAt(ctx, agcLeader, s.id, &s.first, nil); err != nil || len(board.Rows) != 1 || *board.Rows[0].Score != pts(500) {
		t.Errorf("the table while they are off: %+v, %v", board, err)
	}
}
