package competition_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/optional"
)

var stageStart = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func minute(n int) *time.Time { return new(stageStart.Add(time.Duration(n) * time.Minute)) }

func sent(at *time.Time) optional.Field[time.Time] {
	if at == nil {
		return optional.Field[time.Time]{Set: true, Null: true}
	}
	return optional.Field[time.Time]{Set: true, Value: *at}
}

// problems is a Competition whose Stage is scored by the questions A (100
// points) and B (200), from stageStart on, with n guests.
type problems struct {
	fixture
	id, stage uuid.UUID
	a, b      competition.Item
	entrants  []uuid.UUID
}

func (f fixture) problems(t *testing.T, n int) problems {
	t.Helper()
	c := f.create(t)
	pr := problems{fixture: f, id: c.ID, stage: c.Stages[0].ID}
	var tickets []uuid.UUID
	for i := range n {
		tickets = append(tickets, f.guest(t, "Yarışmacı", string(rune('A'+i))).ID)
	}
	added, err := f.svc.AddEntrants(t.Context(), agcLeader, c.ID, tickets)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range added {
		pr.entrants = append(pr.entrants, e.ID)
	}
	got, err := pr.set(t, competition.StageInput{Strategy: new("problems"), Config: json.RawMessage(`{"preset": "fixed"}`), StartsAt: sent(minute(0))})
	if err != nil {
		t.Fatal(err)
	}
	if st := got.Stages[0]; st.Strategy != "problems" || st.ConfigVersion != 2 || !st.StartsAt.Equal(stageStart) || st.EndsAt != nil {
		t.Fatalf("stage %+v", st)
	}
	pr.a = pr.item(t, competition.ItemInput{Key: new("A"), Name: new(" Köprüler "), Config: json.RawMessage(`{"points": 100}`)})
	pr.b = pr.item(t, competition.ItemInput{Key: new("B"), Config: json.RawMessage(`{"points": 200}`)})
	return pr
}

func (pr problems) set(t *testing.T, in competition.StageInput) (competition.Competition, error) {
	return pr.svc.UpdateStage(t.Context(), agcLeader, pr.id, pr.stage, in)
}

func (pr problems) item(t *testing.T, in competition.ItemInput) competition.Item {
	t.Helper()
	item, err := pr.svc.CreateItem(t.Context(), agcLeader, pr.id, pr.stage, in)
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func (pr problems) edit(t *testing.T, item uuid.UUID, in competition.ItemInput) (competition.Item, error) {
	return pr.svc.UpdateItem(t.Context(), agcLeader, pr.id, pr.stage, item, in)
}

func (pr problems) verdict(t *testing.T, entrant int, item competition.Item, verdict scoring.Verdict, at int) competition.Entry {
	t.Helper()
	row, err := pr.svc.AddVerdict(t.Context(), agcLeader, pr.id, pr.stage, competition.VerdictInput{
		EntrantID: pr.entrants[entrant], ItemID: item.ID, Verdict: verdict, OccurredAt: minute(at),
	})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// table is the leaderboard as "rank score question...": "1 300 A1 B2" solved
// A with the first submission and B with the second, "b2" has two rejected
// ones on B. By Entrant's index; "" is not ranked.
func (pr problems) table(t *testing.T) []string {
	t.Helper()
	board, err := pr.svc.Leaderboard(t.Context(), agcLeader, pr.id)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(pr.entrants))
	for _, row := range board.Rows {
		if row.EntryID != nil && board.Strategy != "manual" {
			t.Errorf("a manual score to correct on a %s board: %+v", board.Strategy, row)
		}
		if row.Rank != nil {
			out[slices.Index(pr.entrants, row.EntrantID)] = fmt.Sprintf("%d %s%s", *row.Rank, *row.Score, did(row.Items))
		} else if row.Items != nil {
			t.Errorf("results of an Entrant without a score: %+v", row)
		}
	}
	return out
}

func did(items []scoring.ItemResult) string {
	out := ""
	for _, i := range items {
		switch {
		case i.Solved:
			out += fmt.Sprintf(" %s%d", i.Key, i.Attempts)
		case i.Attempts > 0:
			out += fmt.Sprintf(" %s%d", strings.ToLower(i.Key), i.Attempts)
		}
	}
	return out
}

func wantTable(t *testing.T, step string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: table %q, want %q", step, got, want)
	}
}

func wantFields(t *testing.T, err error, reason competition.InvalidReason, fields ...string) {
	t.Helper()
	wantInvalidReason(t, err, reason)
	var setting *competition.SettingError
	if !errors.As(err, &setting) || !slices.Equal(setting.Fields, fields) {
		t.Errorf("%v names %+v, want %v", err, setting, fields)
	}
}

func TestServiceVerdictsToResult(t *testing.T) {
	t.Parallel()
	runVerdictsToResult(t, newFixture(t, memoryStore))
}

func TestPostgresVerdictsToResult(t *testing.T) {
	f, _ := postgresFixture(t)
	runVerdictsToResult(t, f)
}

// From the first verdict to the second published version: a revoked verdict
// does not count, one that comes back does, and a published version keeps the
// questions as they were.
func runVerdictsToResult(t *testing.T, f fixture) {
	ctx := t.Context()
	pr := f.problems(t, 4)
	if pr.a.Name != "Köprüler" || pr.a.Position != 1 || pr.b.Position != 2 {
		t.Errorf("items %+v %+v", pr.a, pr.b)
	}
	// Written out of the contest's order: the table reads the contest's.
	pr.verdict(t, 0, pr.a, scoring.Accepted, 50)
	pr.verdict(t, 0, pr.a, scoring.Rejected, 60) // after it is solved
	pr.verdict(t, 0, pr.a, scoring.Rejected, 10)
	pr.verdict(t, 0, pr.b, scoring.CompileError, 20)
	pr.verdict(t, 1, pr.a, scoring.Accepted, 40)
	wrong := pr.verdict(t, 2, pr.b, scoring.Accepted, 90)
	if wrong.Points != nil || wrong.Verdict != scoring.Accepted || *wrong.ItemID != pr.b.ID || wrong.Source != "manual" || !wrong.OccurredAt.Equal(*minute(90)) {
		t.Errorf("row %+v", wrong)
	}
	wantTable(t, "as written", pr.table(t), "3 100 A2", "2 100 A1", "1 200 B1", "")

	if _, err := f.svc.Revoke(ctx, agcLeader, pr.id, wrong.ID, "Yanlış soru"); err != nil {
		t.Fatal(err)
	}
	wantTable(t, "one revoked", pr.table(t), "2 100 A2", "1 100 A1", "", "")
	back, err := f.svc.RestoreEntry(ctx, agcLeader, pr.id, wrong.ID, nil, "Doğruymuş")
	if err != nil || back.Verdict != wrong.Verdict || *back.ItemID != pr.b.ID || !back.OccurredAt.Equal(wrong.OccurredAt) || *back.RestoresID != wrong.ID || back.RestoreReason != "Doğruymuş" {
		t.Fatalf("back %+v %v", back, err)
	}
	if _, err := f.svc.RestoreEntry(ctx, agcLeader, pr.id, wrong.ID, nil, "Bir daha"); !errors.Is(err, competition.ErrConflict) {
		t.Errorf("back twice: %v", err)
	}
	wantTable(t, "back once", pr.table(t), "3 100 A2", "2 100 A1", "1 200 B1", "")
	if _, err := f.svc.Revoke(ctx, agcLeader, pr.id, back.ID, "Yine yanlış"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.RestoreEntry(ctx, agcLeader, pr.id, wrong.ID, &back.ID, "Yerine"); !errors.Is(err, competition.ErrScoreChanged) {
		t.Errorf("in place of a verdict: %v", err)
	}

	// A bonus counts, and what the questions gave stays apart.
	if _, err := f.svc.Adjust(ctx, agcLeader, pr.id, competition.AdjustmentInput{EntrantID: pr.entrants[0], Kind: competition.AdjustmentBonus, Points: new(pts(5)), Reason: "Sunum"}); err != nil {
		t.Fatal(err)
	}
	f.run(t, f.get(t, pr.id))
	preview := f.preview(t, pr.id)
	if got := warned(preview, competition.WarningUnscoredEntrants); preview.Strategy != "problems" || !slices.Equal(got, pr.entrants[2:]) {
		t.Errorf("preview of %s, unscored %v", preview.Strategy, got)
	}
	one := f.publish(t, pr.id, "")
	check := func(step string, r competition.Result) {
		t.Helper()
		if len(r.Rows) != 2 || r.Rows[0].EntrantID != pr.entrants[0] || r.Rows[0].Score != pts(105) || r.Rows[0].RawScore != pts(100) ||
			did(r.Rows[0].Items) != " A2" || did(r.Rows[1].Items) != " A1" || len(r.Rows[0].Items) != 2 {
			t.Fatalf("%s: %+v", step, r.Rows)
		}
		a := r.Rows[0].Items[0]
		if a.ItemID != pr.a.ID || a.Points != pts(100) || *a.Minute != 50 || !a.AcceptedAt.Equal(*minute(50)) {
			t.Errorf("%s: question %+v", step, a)
		}
	}
	check("published", one)

	// A rejected submission that moves nobody is still news: the published
	// table shows how many there were.
	if f.get(t, pr.id).UnpublishedChanges {
		t.Error("changes right after the publication")
	}
	pr.verdict(t, 1, pr.a, scoring.Rejected, 5)
	if !f.get(t, pr.id).UnpublishedChanges {
		t.Error("another attempt is no change")
	}
	if _, err := pr.edit(t, pr.a.ID, competition.ItemInput{Key: new("K"), Config: json.RawMessage(`{"points": 10}`), Reason: "Puanı yanlış girilmiş"}); err != nil {
		t.Fatal(err)
	}
	two := f.publish(t, pr.id, "Düzeltme")
	if did(two.Rows[0].Items) != " K2" || two.Rows[0].Score != pts(15) || did(two.Rows[1].Items) != " K2" {
		t.Errorf("second version %+v", two.Rows)
	}
	check("the first version after it", f.result(t, pr.id, 1))
}

func TestServiceRescore(t *testing.T) {
	t.Parallel()
	runRescore(t, newFixture(t, memoryStore))
}

func TestPostgresRescore(t *testing.T) {
	f, _ := postgresFixture(t)
	runRescore(t, f)
}

// Changing how a Stage is scored once there is something to score needs a
// reason, is a new config version and a line of the history; what another
// strategy reads is kept.
func runRescore(t *testing.T, f fixture) {
	ctx := t.Context()
	pr := f.problems(t, 2)
	version := func() int { return f.get(t, pr.id).Stages[0].ConfigVersion }
	if got := version(); got != 4 {
		t.Errorf("version %d after the strategy and two questions, want 4", got)
	}
	// A draft without a row takes a change as it comes; the same setting is
	// none, however it is written.
	if _, err := pr.set(t, competition.StageInput{Config: json.RawMessage(`{ "tieChain" : ["shared"], "preset":"fixed" }`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := pr.set(t, competition.StageInput{Strategy: new("problems"), Config: json.RawMessage(`{"preset":"fixed","tieChain":["shared"]}`), StartsAt: sent(minute(0)), EndsAt: sent(nil)}); err != nil || version() != 5 {
		t.Fatalf("the same setting: %v, version %d", err, version())
	}
	pr.verdict(t, 0, pr.a, scoring.Accepted, 30)
	pr.verdict(t, 1, pr.a, scoring.Accepted, 20)
	wantTable(t, "shared", pr.table(t), "1 100 A1", "1 100 A1")

	for name, change := range map[string]func(reason string) error{
		"setting": func(r string) error {
			_, err := pr.set(t, competition.StageInput{Config: json.RawMessage(`{"preset":"fixed"}`), Reason: r})
			return err
		},
		"dates": func(r string) error {
			_, err := pr.set(t, competition.StageInput{EndsAt: sent(minute(300)), Reason: r})
			return err
		},
		"points": func(r string) error {
			_, err := pr.edit(t, pr.a.ID, competition.ItemInput{Config: json.RawMessage(`{"points":50}`), Reason: r})
			return err
		},
		"question": func(r string) error {
			_, err := pr.edit(t, pr.b.ID, competition.ItemInput{Archived: new(true), Reason: r})
			return err
		},
	} {
		before, preview := version(), f.preview(t, pr.id).BasedOn
		if err := change(" "); !errors.Is(err, competition.ErrReasonRequired) || version() != before || f.preview(t, pr.id).BasedOn != preview {
			t.Errorf("%s without a reason: %v, version %d", name, err, version())
		}
		if err := change("Kural düzeltildi"); err != nil || version() != before+1 || f.preview(t, pr.id).BasedOn == preview {
			t.Errorf("%s: %v, version %d", name, err, version())
		}
	}
	wantTable(t, "rescored", pr.table(t), "2 50 A1", "1 50 A1")
	// A name, a place in the list and a new question change no score.
	if _, err := pr.edit(t, pr.a.ID, competition.ItemInput{Name: new("Yollar"), Position: new(2)}); err != nil {
		t.Errorf("a name: %v", err)
	}
	pr.item(t, competition.ItemInput{Key: new("C")})

	// Back to typed in scores: the verdicts are kept and not read, and the
	// other way round.
	if _, err := pr.set(t, competition.StageInput{Strategy: new("manual"), Reason: "Elle puanlanacak"}); err != nil {
		t.Fatal(err)
	}
	wantTable(t, "by hand", pr.table(t), "", "")
	verdict := competition.VerdictInput{EntrantID: pr.entrants[0], ItemID: pr.a.ID, Verdict: scoring.Accepted, OccurredAt: minute(1)}
	_, err := f.svc.AddVerdict(ctx, agcLeader, pr.id, pr.stage, verdict)
	wantInvalidReason(t, err, competition.ErrStageTakesNoItems)
	_, err = f.svc.CreateItem(ctx, agcLeader, pr.id, pr.stage, competition.ItemInput{Key: new("D")})
	wantInvalidReason(t, err, competition.ErrStageTakesNoItems)
	score, err := f.svc.SetScore(ctx, agcLeader, pr.id, competition.ScoreInput{EntrantID: pr.entrants[0], Points: pts(7)})
	if err != nil {
		t.Fatal(err)
	}
	wantTable(t, "a score", pr.table(t), "1 7", "")
	if _, err := pr.set(t, competition.StageInput{Strategy: new("problems"), Config: json.RawMessage(`{"preset":"fixed"}`), Reason: "Sorularla puanlanacak"}); err != nil {
		t.Fatal(err)
	}
	wantTable(t, "by questions again", pr.table(t), "2 50 A1", "1 50 A1")
	manual := competition.ManualScore{CompetitionID: pr.id, StageID: pr.stage, EntrantID: pr.entrants[1], Points: pts(1)}
	if _, err := f.store.SetManualScore(ctx, manual); !errors.Is(err, competition.ErrStageNotManual) {
		t.Errorf("a score that raced the strategy: %v", err)
	}
	if _, err := f.store.SetManualScores(ctx, competition.ManualScores{CompetitionID: pr.id, StageID: pr.stage, Items: []competition.ScoreItem{{EntrantID: pr.entrants[1], Points: pts(1)}}}); !errors.Is(err, competition.ErrStageNotManual) {
		t.Errorf("scores that raced the strategy: %v", err)
	}
	if _, err := f.svc.Revoke(ctx, agcLeader, pr.id, score.ID, "Gerekmiyor"); err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.RestoreEntry(ctx, agcLeader, pr.id, score.ID, nil, "Geri")
	wantInvalidReason(t, err, competition.ErrStageNotManual)

	want := []string{
		"updated leader strategy,config Sorularla puanlanacak",
		"updated leader strategy,config Elle puanlanacak",
		"updated leader items",
		"updated leader items.name,items.position",
	}
	if got := lines(t, f, pr.id); !slices.Equal(got[:len(want)], want) || slices.Contains(got, "updated leader endsAt") || !slices.Contains(got, "updated leader endsAt Kural düzeltildi") {
		t.Errorf("history %q", got)
	}
	history, _ := f.svc.History(ctx, agcLeader, pr.id)
	wantChanges(t, history, `strategy: "manual" > "problems"`, `config: {} > {"preset":"fixed"}`)
	wantChanges(t, history[1:], `strategy: "problems" > "manual"`, `config: {"preset":"fixed"} > {}`)
	wantChanges(t, history[2:]) // a new question
	wantChanges(t, history[3:]) // a name and a place in the list
	for i, d := range history {
		switch strings.Join(d.Data.Fields, ",") {
		case "endsAt":
			wantChanges(t, history[i:], `endsAt: null > "2026-12-01T15:00:00Z"`)
		case "items.config":
			wantChanges(t, history[i:], `items.config: {"points":100} > {"points":50}`)
		case "items.archived":
			wantChanges(t, history[i:], `items.archived: false > true`)
		}
	}
	if d := history[3].Data; *d.StageID != pr.stage || *d.ItemID != pr.a.ID || d.ConfigVersion != version()-3 {
		t.Errorf("a question's change: %+v", d)
	}
}

// wantChanges are the first row's "field: from > to".
func wantChanges(t *testing.T, history []competition.HistoryEvent, want ...string) {
	t.Helper()
	var got []string
	for _, c := range history[0].Data.Changes {
		from, _ := json.Marshal(c.From)
		to, _ := json.Marshal(c.To)
		got = append(got, fmt.Sprintf("%s: %s > %s", c.Field, from, to))
	}
	if !slices.Equal(got, want) {
		t.Errorf("changes %q, want %q", got, want)
	}
}

func TestServiceVerdictComesBackOnce(t *testing.T) {
	t.Parallel()
	runVerdictComesBackOnce(t, newFixture(t, memoryStore))
}

func TestPostgresVerdictComesBackOnce(t *testing.T) {
	f, _ := postgresFixture(t)
	runVerdictComesBackOnce(t, f)
}

// However often a submission is revoked and brought back, one row of it
// counts at most.
func runVerdictComesBackOnce(t *testing.T, f fixture) {
	pr := f.problems(t, 1)
	revoke := func(row competition.Entry) {
		t.Helper()
		if _, err := f.svc.Revoke(t.Context(), agcLeader, pr.id, row.ID, "Yanlış"); err != nil {
			t.Fatal(err)
		}
	}
	restore := func(row competition.Entry, want error) competition.Entry {
		t.Helper()
		back, err := f.svc.RestoreEntry(t.Context(), agcLeader, pr.id, row.ID, nil, "Doğruymuş")
		if !errors.Is(err, want) {
			t.Fatalf("restore: %v, want %v", err, want)
		}
		return back
	}
	other := pr.verdict(t, 0, pr.a, scoring.Rejected, 5)
	first := pr.verdict(t, 0, pr.a, scoring.Rejected, 5)
	revoke(first)
	second := restore(first, nil)
	revoke(second)
	third := restore(second, nil)
	restore(first, competition.ErrConflict) // two rows away from the live one
	revoke(third)
	fourth := restore(first, nil)
	for _, row := range []competition.Entry{first, second, third} {
		restore(row, competition.ErrConflict)
	}
	wantTable(t, "one of its rows", pr.table(t), "1 0 a2")
	// Another submission of the same moment is its own.
	revoke(other)
	restore(other, nil)
	revoke(fourth)
	wantTable(t, "the other one", pr.table(t), "1 0 a1")
}

func TestServiceVerdictTime(t *testing.T) {
	t.Parallel()
	runVerdictTime(t, newFixture(t, memoryStore))
}

func TestPostgresVerdictTime(t *testing.T) {
	f, _ := postgresFixture(t)
	runVerdictTime(t, f)
}

// A verdict without its time is one of now only while the Stage has an end
// and the Competition is open; none is of a time to come.
func runVerdictTime(t *testing.T, f fixture) {
	pr := f.problems(t, 1)
	add := func(at *time.Time) error {
		_, err := f.svc.AddVerdict(t.Context(), agcLeader, pr.id, pr.stage, competition.VerdictInput{
			EntrantID: pr.entrants[0], ItemID: pr.a.ID, Verdict: scoring.Rejected, OccurredAt: at,
		})
		return err
	}
	ahead := func(d time.Duration) *time.Time { return new(time.Now().Add(d)) }
	wantInvalidReason(t, add(nil), competition.ErrVerdictUntimed)
	wantInvalidReason(t, add(ahead(10*time.Minute)), competition.ErrVerdictFuture)
	wantInvalidReason(t, add(ahead(365*24*time.Hour)), competition.ErrVerdictFuture)
	if err := add(ahead(2 * time.Minute)); err != nil {
		t.Errorf("a clock two minutes ahead: %v", err)
	}
	if _, err := pr.set(t, competition.StageInput{EndsAt: sent(ahead(24 * time.Hour)), Reason: "Bitiş"}); err != nil {
		t.Fatal(err)
	}
	if err := add(nil); err != nil {
		t.Errorf("now, during the Stage: %v", err)
	}
	wantInvalidReason(t, add(ahead(time.Hour)), competition.ErrVerdictFuture)
	f.run(t, f.get(t, pr.id))
	if _, err := f.svc.Close(t.Context(), agcLeader, pr.id); err != nil {
		t.Fatal(err)
	}
	wantInvalidReason(t, add(nil), competition.ErrVerdictUntimed)
	if err := add(minute(5)); err != nil {
		t.Errorf("a time, once closed: %v", err)
	}
}

func TestServicePublishedQuestions(t *testing.T) {
	t.Parallel()
	runPublishedQuestions(t, newFixture(t, memoryStore))
}

func TestPostgresPublishedQuestions(t *testing.T) {
	f, _ := postgresFixture(t)
	runPublishedQuestions(t, f)
}

// A new start is news of a published result though nobody moves: its minutes
// are other ones. And a score that is more than one value may be is read back
// as it was published.
func runPublishedQuestions(t *testing.T, f fixture) {
	pr := f.problems(t, 1)
	for _, item := range []competition.Item{pr.a, pr.b} {
		if _, err := pr.edit(t, item.ID, competition.ItemInput{Config: json.RawMessage(`{"points":1000000000}`)}); err != nil {
			t.Fatal(err)
		}
	}
	pr.verdict(t, 0, pr.a, scoring.Accepted, 47)
	pr.verdict(t, 0, pr.b, scoring.Accepted, 47)
	for range 2 {
		if _, err := f.svc.Adjust(t.Context(), agcLeader, pr.id, competition.AdjustmentInput{EntrantID: pr.entrants[0], Kind: competition.AdjustmentBonus, Points: new(scoring.MaxPoints), Reason: "Ek"}); err != nil {
			t.Fatal(err)
		}
	}
	f.run(t, f.get(t, pr.id))
	f.publish(t, pr.id, "")
	check := func(version int, minute int64) {
		t.Helper()
		row := f.result(t, pr.id, version).Rows[0]
		if row.Score != 4*scoring.MaxPoints || row.RawScore != 2*scoring.MaxPoints || *row.Adjustments != 2*scoring.MaxPoints || *row.Items[0].Minute != minute {
			t.Errorf("version %d: %+v", version, row)
		}
	}
	check(1, 47)
	if _, err := pr.set(t, competition.StageInput{StartsAt: sent(minute(30)), Reason: "Geç başladı"}); err != nil {
		t.Fatal(err)
	}
	if c := f.get(t, pr.id); !c.UnpublishedChanges || f.preview(t, pr.id).NothingToPublish {
		t.Error("other minutes are no change")
	}
	f.publish(t, pr.id, "Başlangıç düzeltildi")
	check(2, 17)
	check(1, 47)
}

func TestServiceICPC(t *testing.T) {
	t.Parallel()
	runICPC(t, newFixture(t, memoryStore))
}

func TestPostgresICPC(t *testing.T) {
	f, _ := postgresFixture(t)
	runICPC(t, f)
}

// The ICPC preset end to end: what it asks of the Stage, and a penalty time
// that is published and is news when it changes.
func runICPC(t *testing.T, f fixture) {
	ctx := t.Context()
	pr := f.problems(t, 2)
	icpc := json.RawMessage(`{"preset":"icpc"}`)
	_, err := pr.set(t, competition.StageInput{Config: icpc, StartsAt: sent(nil)})
	wantFields(t, err, competition.ErrStageNeedsStart, "startsAt")
	_, err = pr.set(t, competition.StageInput{Config: icpc})
	wantFields(t, err, competition.ErrItemConfig, "items.A.config.points")
	for _, item := range []competition.Item{pr.a, pr.b} {
		if _, err := pr.edit(t, item.ID, competition.ItemInput{Config: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pr.set(t, competition.StageInput{Config: icpc}); err != nil {
		t.Fatal(err)
	}
	_, err = pr.set(t, competition.StageInput{StartsAt: sent(nil)})
	wantFields(t, err, competition.ErrStageNeedsStart, "startsAt")

	pr.verdict(t, 0, pr.a, scoring.Rejected, 5)
	pr.verdict(t, 0, pr.a, scoring.Accepted, 30) // 30 + 20
	pr.verdict(t, 1, pr.a, scoring.Accepted, 40)
	wantTable(t, "less penalty time", pr.table(t), "2 1 A2", "1 1 A1")
	penalties := func(rows []competition.ResultRow) []int64 {
		var out []int64
		for _, row := range rows {
			out = append(out, *row.PenaltyTime)
		}
		return out
	}
	f.run(t, f.get(t, pr.id))
	if got := penalties(f.publish(t, pr.id, "").Rows); !slices.Equal(got, []int64{40, 50}) {
		t.Errorf("penalty times %v", got)
	}
	// Another cost of a rejected submission, and nobody moves.
	if _, err := pr.set(t, competition.StageInput{Config: json.RawMessage(`{"preset":"icpc","penaltyMinutes":25}`), Reason: "Kural 25 dakika"}); err != nil {
		t.Fatal(err)
	}
	if !f.get(t, pr.id).UnpublishedChanges {
		t.Error("another penalty time is no change")
	}
	if got := penalties(f.publish(t, pr.id, "Ceza süresi düzeltildi").Rows); !slices.Equal(got, []int64{40, 55}) {
		t.Errorf("penalty times %v", got)
	}
	if row := f.result(t, pr.id, 2).Rows[1]; *row.Items[0].PenaltyTime != 55 || row.Items[1].PenaltyTime != nil {
		t.Errorf("the questions' penalty times %+v", row.Items)
	}
	if got := penalties(f.result(t, pr.id, 1).Rows); !slices.Equal(got, []int64{40, 50}) {
		t.Errorf("the first version's penalty times %v", got)
	}
	board, err := f.svc.Leaderboard(ctx, agcLeader, pr.id)
	if err != nil || *board.Rows[1].PenaltyTime != 55 {
		t.Errorf("board %+v %v", board.Rows, err)
	}
}

func TestServiceClearItemConfigs(t *testing.T) {
	t.Parallel()
	runClearItemConfigs(t, newFixture(t, memoryStore))
}

func TestPostgresClearItemConfigs(t *testing.T) {
	f, _ := postgresFixture(t)
	runClearItemConfigs(t, f)
}

// A preset that takes no points comes with their removal in one write: all of
// it or none, by the rules of any other rescore, and with a line of the
// history for each question as if it were edited alone.
func runClearItemConfigs(t *testing.T, f fixture) {
	ctx := t.Context()
	pr := f.problems(t, 1)
	pr.item(t, competition.ItemInput{Key: new("C")})
	gone := pr.item(t, competition.ItemInput{Key: new("D"), Config: json.RawMessage(`{"points":5}`)})
	if _, err := pr.edit(t, gone.ID, competition.ItemInput{Archived: new(true)}); err != nil {
		t.Fatal(err)
	}
	pr.verdict(t, 0, pr.a, scoring.Accepted, 30)
	configs := func() string {
		t.Helper()
		items, err := f.svc.Items(ctx, agcLeader, pr.id, pr.stage)
		if err != nil {
			t.Fatal(err)
		}
		out := string(f.get(t, pr.id).Stages[0].Config)
		for _, item := range items {
			out += " " + item.Key + string(item.Config)
		}
		return strings.ReplaceAll(out, `": `, `":`)
	}
	const before = `{"preset":"fixed"} A{"points":100} B{"points":200} C{} D{"points":5}`
	version, history := f.get(t, pr.id).Stages[0].ConfigVersion, lines(t, f, pr.id)

	icpc := json.RawMessage(`{"preset":"icpc"}`)
	_, err := pr.set(t, competition.StageInput{Config: icpc, Reason: "ICPC"})
	wantFields(t, err, competition.ErrItemConfig, "items.A.config.points")
	_, err = pr.set(t, competition.StageInput{Config: icpc, ClearItemConfigs: true, StartsAt: sent(nil), Reason: "ICPC"})
	wantFields(t, err, competition.ErrStageNeedsStart, "startsAt")
	_, err = pr.set(t, competition.StageInput{Config: icpc, ClearItemConfigs: true, EndsAt: sent(minute(29)), Reason: "ICPC"})
	wantInvalidReason(t, err, competition.ErrStageWindow)
	// The questions were read before the last one was added or archived.
	if _, err := pr.set(t, competition.StageInput{Config: icpc, ClearItemConfigs: true, ConfigVersion: new(version - 1), Reason: "ICPC"}); !errors.Is(err, competition.ErrStageChanged) {
		t.Errorf("on an older version: %v", err)
	}
	if _, err := pr.set(t, competition.StageInput{Config: icpc, ClearItemConfigs: true}); !errors.Is(err, competition.ErrReasonRequired) {
		t.Errorf("without a reason: %v", err)
	}
	if got := configs(); got != before || f.get(t, pr.id).Stages[0].ConfigVersion != version || !slices.Equal(lines(t, f, pr.id), history) {
		t.Fatalf("a refused change left %s", got)
	}

	for i := range 2 { // the second time changes nothing
		if _, err := pr.set(t, competition.StageInput{Config: icpc, ClearItemConfigs: true, ConfigVersion: new(version + i), Reason: "ICPC"}); err != nil {
			t.Fatal(err)
		}
		if got := configs(); got != `{"preset":"icpc"} A{} B{} C{} D{"points":5}` || f.get(t, pr.id).Stages[0].ConfigVersion != version+1 {
			t.Fatalf("%s, version %d", got, f.get(t, pr.id).Stages[0].ConfigVersion)
		}
	}
	wantTable(t, "by the ICPC rules", pr.table(t), "1 1 A1")
	want := append([]string{"updated leader config ICPC", "updated leader items.config ICPC", "updated leader items.config ICPC"}, history...)
	if got := lines(t, f, pr.id); !slices.Equal(got, want) {
		t.Errorf("history %q", got)
	}
	rows, err := f.svc.History(ctx, agcLeader, pr.id)
	if err != nil {
		t.Fatal(err)
	}
	wantChanges(t, rows, `config: {"preset":"fixed"} > {"preset":"icpc"}`)
	wantChanges(t, rows[1:], `items.config: {"points":200} > {}`)
	wantChanges(t, rows[2:], `items.config: {"points":100} > {}`)
	for i, item := range []*uuid.UUID{nil, &pr.b.ID, &pr.a.ID} {
		if d := rows[i].Data; *d.StageID != pr.stage || d.ConfigVersion != version+1 || (d.ItemID == nil) != (item == nil) || item != nil && *d.ItemID != *item {
			t.Errorf("row %d: %+v", i, d)
		}
	}

	// The archived question kept its points, so it comes back without them.
	_, err = pr.edit(t, gone.ID, competition.ItemInput{Archived: new(false), Reason: "Geri"})
	wantFields(t, err, competition.ErrItemConfig, "config.points")
	if _, err := pr.edit(t, gone.ID, competition.ItemInput{Archived: new(false), Config: json.RawMessage(`{}`), Reason: "Geri"}); err != nil {
		t.Error(err)
	}
}

func TestServiceAtCoder(t *testing.T) {
	t.Parallel()
	runAtCoder(t, newFixture(t, memoryStore))
}

func TestPostgresAtCoder(t *testing.T) {
	f, _ := postgresFixture(t)
	runAtCoder(t, f)
}

// The penalty time of the AtCoder rules is in seconds, on the table and in a
// published version, and one second of it is news.
func runAtCoder(t *testing.T, f fixture) {
	pr := f.problems(t, 2)
	atCoder := json.RawMessage(`{"preset":"atcoder"}`)
	_, err := pr.set(t, competition.StageInput{Config: atCoder, StartsAt: sent(nil)})
	wantFields(t, err, competition.ErrStageNeedsStart, "startsAt")
	if _, err := pr.set(t, competition.StageInput{Config: atCoder}); err != nil {
		t.Fatal(err)
	}
	pr.verdict(t, 0, pr.a, scoring.Rejected, 5)
	pr.verdict(t, 0, pr.a, scoring.Accepted, 30)
	pr.verdict(t, 1, pr.a, scoring.Accepted, 34)
	wantTable(t, "less penalty time", pr.table(t), "2 100 A2", "1 100 A1")
	check := func(version int, want ...int64) {
		t.Helper()
		for i, row := range f.result(t, pr.id, version).Rows {
			if row.PenaltyTime != nil || *row.PenaltySeconds != want[i] {
				t.Errorf("version %d: row %d %+v, want %d s", version, i+1, row, want[i])
			}
		}
	}
	f.run(t, f.get(t, pr.id))
	f.publish(t, pr.id, "")
	check(1, 34*60, 35*60)
	if _, err := pr.set(t, competition.StageInput{StartsAt: sent(new(stageStart.Add(time.Second))), Reason: "Bir saniye geç"}); err != nil {
		t.Fatal(err)
	}
	if !f.get(t, pr.id).UnpublishedChanges {
		t.Error("another second is no change")
	}
	f.publish(t, pr.id, "Başlangıç düzeltildi")
	check(2, 34*60-1, 35*60-1)
	check(1, 34*60, 35*60)
}

func TestServiceIOI(t *testing.T) {
	t.Parallel()
	runIOI(t, newFixture(t, memoryStore))
}

func TestPostgresIOI(t *testing.T) {
	f, _ := postgresFixture(t)
	runIOI(t, f)
}

// Subtasks end to end: what each submission got is a part of its row, comes
// back with it and tells two requests apart; the best of each is on the
// table and in a published version, and is news when it changes.
func runIOI(t *testing.T, f fixture) {
	ctx := t.Context()
	pr := f.problems(t, 2)
	for _, item := range []competition.Item{pr.a, pr.b} {
		if _, err := pr.edit(t, item.ID, competition.ItemInput{Config: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pr.set(t, competition.StageInput{Config: json.RawMessage(`{"preset":"ioi"}`), StartsAt: sent(nil)}); err != nil {
		t.Fatal(err)
	}
	if _, err := pr.edit(t, pr.a.ID, competition.ItemInput{Config: json.RawMessage(`{"subtasks":[30,70]}`)}); err != nil {
		t.Fatal(err)
	}
	add := func(entrant int, key string, verdict scoring.Verdict, subtasks ...float64) (competition.Entry, error) {
		in := competition.VerdictInput{EntrantID: pr.entrants[entrant], ItemID: pr.a.ID, Verdict: verdict, OccurredAt: minute(5), RequestKey: key}
		for _, p := range subtasks {
			in.Subtasks = append(in.Subtasks, pts(p))
		}
		return f.svc.AddVerdict(ctx, agcLeader, pr.id, pr.stage, in)
	}
	for name, subtasks := range map[string][]float64{"too few": {30}, "too much": {31, 0}, "everything": {30, 70}, "less than nothing": {-1, 0}} {
		_, err := add(0, "", scoring.Rejected, subtasks...)
		if wantInvalidReason(t, err, competition.ErrVerdictSubtasks); t.Failed() {
			t.Fatal(name)
		}
	}
	_, err := add(0, "", scoring.Accepted, 30, 70)
	wantInvalidReason(t, err, competition.ErrVerdictSubtasks)

	first, err := add(0, "k", scoring.Rejected, 30, 10.5)
	if err != nil || !slices.Equal(first.Subtasks, []scoring.Points{pts(30), pts(10.5)}) {
		t.Fatalf("row %+v %v", first, err)
	}
	if again, err := add(0, "k", scoring.Rejected, 30, 10.5); err != nil || again.ID != first.ID {
		t.Errorf("the same request: %+v %v", again, err)
	}
	if _, err := add(0, "k", scoring.Rejected, 30, 10); !errors.Is(err, competition.ErrIdempotencyConflict) {
		t.Errorf("other points with the key: %v", err)
	}
	if _, err := add(0, "", scoring.Rejected, 0, 40); err != nil {
		t.Fatal(err)
	}
	if _, err := add(1, "", scoring.Rejected); err != nil {
		t.Fatal(err)
	}
	wantTable(t, "the best of each", pr.table(t), "1 70 a2", "2 0 a1")
	if _, err := f.svc.Revoke(ctx, agcLeader, pr.id, first.ID, "Yanlış"); err != nil {
		t.Fatal(err)
	}
	wantTable(t, "one revoked", pr.table(t), "1 40 a1", "2 0 a1")
	back, err := f.svc.RestoreEntry(ctx, agcLeader, pr.id, first.ID, nil, "Doğruymuş")
	if err != nil || !slices.Equal(back.Subtasks, first.Subtasks) {
		t.Fatalf("back %+v %v", back, err)
	}
	entries, err := f.svc.Entries(ctx, agcLeader, pr.id)
	if err != nil || !slices.Equal(entries[0].Subtasks, first.Subtasks) || entries[2].Subtasks != nil {
		t.Errorf("ledger %+v %v", entries, err)
	}

	f.run(t, f.get(t, pr.id))
	f.publish(t, pr.id, "")
	gave := func(version int, want ...float64) {
		t.Helper()
		row := f.result(t, pr.id, version).Rows[0]
		var got []float64
		for _, p := range row.Items[0].Subtasks {
			got = append(got, float64(p)/scoring.Scale)
		}
		if !slices.Equal(got, want) || row.Items[0].Minute != nil || row.Items[0].AcceptedAt != nil {
			t.Errorf("version %d: %+v", version, row)
		}
	}
	gave(1, 30, 40)
	// The points of the subtasks move, nobody's score does.
	if _, err := pr.edit(t, pr.a.ID, competition.ItemInput{Config: json.RawMessage(`{"subtasks":[25,75]}`), Reason: "Puanlar"}); err != nil {
		t.Fatal(err)
	}
	if _, err := add(0, "", scoring.Rejected, 0, 45); err != nil {
		t.Fatal(err)
	}
	wantTable(t, "the same score", pr.table(t), "1 70 a3", "2 0 a1")
	if !f.get(t, pr.id).UnpublishedChanges {
		t.Error("other subtasks are no change")
	}
	f.publish(t, pr.id, "Puanlar")
	gave(2, 25, 45)
	gave(1, 30, 40)
}

func TestServiceStageRefusals(t *testing.T) {
	t.Parallel()
	runStageRefusals(t, newFixture(t, memoryStore))
}

func TestPostgresStageRefusals(t *testing.T) {
	f, _ := postgresFixture(t)
	runStageRefusals(t, f)
}

func runStageRefusals(t *testing.T, f fixture) {
	ctx := t.Context()
	pr := f.problems(t, 1)
	set := func(in competition.StageInput) error { _, err := pr.set(t, in); return err }
	wantFields(t, set(competition.StageInput{Strategy: new("elo")}), competition.ErrStrategyUnknown, "strategy")
	wantFields(t, set(competition.StageInput{Config: json.RawMessage(`null`)}), competition.ErrStageConfig, "config.preset")
	wantFields(t, set(competition.StageInput{Config: json.RawMessage(`[]`)}), competition.ErrStageConfig, "config")
	wantFields(t, set(competition.StageInput{Config: json.RawMessage(`{"preset":"fixed","tieChain":["higher_item"],"x":1}`)}), competition.ErrStageConfig, "config.tieChain", "config.x")
	// The setting of the strategy before is not carried over.
	wantFields(t, set(competition.StageInput{Strategy: new("manual"), Config: json.RawMessage(`{"preset":"fixed"}`)}), competition.ErrStageConfig, "config.preset")
	wantInvalidReason(t, set(competition.StageInput{EndsAt: sent(minute(0))}), competition.ErrStageDates)
	wantInvalidReason(t, set(competition.StageInput{Reason: strings.Repeat("ş", competition.MaxReasonRunes+1)}), competition.ErrReasonTooLong)

	pr.verdict(t, 0, pr.a, scoring.Rejected, 30)
	why := "Süre düzeltildi"
	wantInvalidReason(t, set(competition.StageInput{StartsAt: sent(minute(31)), Reason: why}), competition.ErrStageWindow)
	wantInvalidReason(t, set(competition.StageInput{EndsAt: sent(minute(29)), Reason: why}), competition.ErrStageWindow)
	if err := set(competition.StageInput{StartsAt: sent(minute(29)), EndsAt: sent(minute(30)), Reason: why}); err != nil {
		t.Errorf("dates that hold it: %v", err)
	}
	add := func(change func(*competition.VerdictInput)) error {
		in := competition.VerdictInput{EntrantID: pr.entrants[0], ItemID: pr.a.ID, Verdict: scoring.Accepted, OccurredAt: minute(30)}
		change(&in)
		_, err := f.svc.AddVerdict(ctx, agcLeader, pr.id, pr.stage, in)
		return err
	}
	for name, tc := range map[string]struct {
		change func(*competition.VerdictInput)
		want   error
	}{
		"before the start":    {func(in *competition.VerdictInput) { in.OccurredAt = minute(28) }, competition.ErrVerdictTime},
		"after the end":       {func(in *competition.VerdictInput) { in.OccurredAt = new(minute(30).Add(time.Microsecond)) }, competition.ErrVerdictTime},
		"now, after the end":  {func(in *competition.VerdictInput) { in.OccurredAt = nil }, competition.ErrVerdictTime},
		"an unknown question": {func(in *competition.VerdictInput) { in.ItemID = uuid.New() }, competition.ErrUnknownItem},
		"no verdict":          {func(in *competition.VerdictInput) { in.Verdict = "ok" }, competition.ErrVerdict},
		"an unknown Entrant":  {func(in *competition.VerdictInput) { in.EntrantID = uuid.New() }, competition.ErrUnknownEntrant},
		"the last moment":     {func(in *competition.VerdictInput) { in.OccurredAt = minute(30) }, nil},
		"the first moment":    {func(in *competition.VerdictInput) { in.OccurredAt = minute(29) }, nil},
	} {
		if err := add(tc.change); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	if _, err := pr.edit(t, pr.a.ID, competition.ItemInput{Archived: new(true), Reason: why}); err != nil {
		t.Fatal(err)
	}
	wantInvalidReason(t, add(func(*competition.VerdictInput) {}), competition.ErrUnknownItem)

	other := f.create(t)
	if _, err := f.svc.UpdateStage(ctx, agcLeader, pr.id, other.Stages[0].ID, competition.StageInput{Config: json.RawMessage(`{}`)}); !errors.Is(err, competition.ErrStageNotFound) {
		t.Errorf("another Competition's Stage: %v", err)
	}
	if _, err := f.svc.Items(ctx, agcLeader, pr.id, other.Stages[0].ID); !errors.Is(err, competition.ErrStageNotFound) {
		t.Errorf("its questions: %v", err)
	}
	if err := add(func(in *competition.VerdictInput) { in.ItemID = pr.b.ID }); err != nil {
		t.Errorf("a live question: %v", err)
	}
	if _, err := f.svc.Withdraw(ctx, agcLeader, pr.id, pr.entrants[0], "Çekildi"); err != nil {
		t.Fatal(err)
	}
	if err := add(func(in *competition.VerdictInput) { in.ItemID = pr.b.ID }); !errors.Is(err, competition.ErrUnknownEntrant) {
		t.Errorf("a withdrawn Entrant: %v", err)
	}
	if _, err := f.svc.Cancel(ctx, agcLeader, pr.id, "İptal"); err != nil {
		t.Fatal(err)
	}
	if err := add(func(in *competition.VerdictInput) { in.ItemID = pr.b.ID }); !errors.Is(err, competition.ErrStatus) {
		t.Errorf("a verdict once cancelled: %v", err)
	}
	if err := set(competition.StageInput{Strategy: new("manual"), Reason: why}); !errors.Is(err, competition.ErrStatus) {
		t.Errorf("a setting once cancelled: %v", err)
	}
	if _, err := pr.edit(t, pr.b.ID, competition.ItemInput{Name: new("x")}); !errors.Is(err, competition.ErrStatus) {
		t.Errorf("a question once cancelled: %v", err)
	}
}

func TestServiceItems(t *testing.T) {
	t.Parallel()
	runItems(t, newFixture(t, memoryStore))
}

func TestPostgresItems(t *testing.T) {
	f, _ := postgresFixture(t)
	runItems(t, f)
}

func runItems(t *testing.T, f fixture) {
	ctx := t.Context()
	pr := f.problems(t, 1)
	keys := func() string {
		t.Helper()
		items, err := f.svc.Items(ctx, agcLeader, pr.id, pr.stage)
		if err != nil {
			t.Fatal(err)
		}
		out := ""
		for i, item := range items {
			if item.Position != i+1 {
				t.Errorf("%s is at %d, not %d", item.Key, item.Position, i+1)
			}
			if out += item.Key; item.ArchivedAt != nil {
				out += "-"
			}
		}
		return out
	}
	add := func(in competition.ItemInput) error {
		_, err := f.svc.CreateItem(ctx, agcLeader, pr.id, pr.stage, in)
		return err
	}
	for _, key := range []string{"", " A2", "ş", "-a", "A 1", strings.Repeat("a", 33)} {
		wantInvalidReason(t, add(competition.ItemInput{Key: &key}), competition.ErrItemKey)
	}
	wantInvalidReason(t, add(competition.ItemInput{}), competition.ErrItemKey)
	wantInvalidReason(t, add(competition.ItemInput{Key: new("a")}), competition.ErrItemKeyTaken)
	wantInvalidReason(t, add(competition.ItemInput{Key: new("C"), Name: new(strings.Repeat("ş", 201))}), competition.ErrItemName)
	wantInvalidReason(t, add(competition.ItemInput{Key: new("C"), Name: new("a\x00b")}), competition.ErrItemName)
	wantInvalidReason(t, add(competition.ItemInput{Key: new("C"), Position: new(4)}), competition.ErrItemPosition)
	wantInvalidReason(t, add(competition.ItemInput{Key: new("C"), Position: new(0)}), competition.ErrItemPosition)
	wantFields(t, add(competition.ItemInput{Key: new("C"), Config: json.RawMessage(`{"points":0,"weight":2}`)}), competition.ErrItemConfig, "config.points", "config.weight")
	if got := keys(); got != "AB" {
		t.Errorf("after the refused ones: %s", got)
	}

	c := pr.item(t, competition.ItemInput{Key: new("C"), Position: new(1)})
	if string(c.Config) != "{}" || c.Position != 1 || keys() != "CAB" {
		t.Errorf("first in the list: %+v, %s", c, keys())
	}
	moved, err := pr.edit(t, c.ID, competition.ItemInput{Position: new(3), Key: new("c"), Config: json.RawMessage(`null`)})
	if err != nil || moved.Position != 3 || moved.Key != "c" || keys() != "ABc" {
		t.Errorf("moved: %+v %v, %s", moved, err, keys())
	}
	_, err = pr.edit(t, c.ID, competition.ItemInput{Key: new("b")})
	wantInvalidReason(t, err, competition.ErrItemKeyTaken)
	_, err = pr.edit(t, uuid.New(), competition.ItemInput{Key: new("Z")})
	if !errors.Is(err, competition.ErrItemNotFound) {
		t.Errorf("an unknown question: %v", err)
	}

	// An archived question gives its key away, and comes back only with one
	// that is free.
	archived, err := pr.edit(t, pr.b.ID, competition.ItemInput{Archived: new(true)})
	if err != nil || archived.ArchivedAt == nil {
		t.Fatalf("archived %+v %v", archived, err)
	}
	b2 := pr.item(t, competition.ItemInput{Key: new("B")})
	if _, err := pr.edit(t, pr.b.ID, competition.ItemInput{Name: new("x")}); !errors.Is(err, competition.ErrItemNotFound) {
		t.Errorf("an archived question's name: %v", err)
	}
	if again, err := pr.edit(t, pr.b.ID, competition.ItemInput{Archived: new(true)}); err != nil || !again.ArchivedAt.Equal(*archived.ArchivedAt) {
		t.Errorf("archived twice: %+v %v", again, err)
	}
	_, err = pr.edit(t, pr.b.ID, competition.ItemInput{Archived: new(false)})
	wantInvalidReason(t, err, competition.ErrItemKeyTaken)
	if back, err := pr.edit(t, pr.b.ID, competition.ItemInput{Archived: new(false), Key: new("B1")}); err != nil || back.ArchivedAt != nil || back.Key != "B1" {
		t.Errorf("back under another key: %+v %v", back, err)
	}
	if _, err := pr.edit(t, b2.ID, competition.ItemInput{Archived: new(true)}); err != nil || keys() != "AB1cB-" {
		t.Errorf("list %s, %v", keys(), err)
	}

	for i := range competition.MaxItems - 4 {
		pr.item(t, competition.ItemInput{Key: new(fmt.Sprintf("Q%d", i))})
	}
	wantInvalidReason(t, add(competition.ItemInput{Key: new("son")}), competition.ErrTooManyItems)
}

func TestServiceStageAuthority(t *testing.T) {
	t.Parallel()
	f := newFixture(t, memoryStore)
	ctx := t.Context()
	pr := f.problems(t, 1)
	dk := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/DK"}}
	if items, err := f.svc.Items(ctx, dk, pr.id, pr.stage); err != nil || len(items) != 2 {
		t.Errorf("a reader's questions: %v %v", items, err)
	}
	for name, p := range map[string]authz.Principal{"reader": dk, "member": agcMember, "nobody": {}} {
		_, set := f.svc.UpdateStage(ctx, p, pr.id, pr.stage, competition.StageInput{Strategy: new("manual")})
		_, add := f.svc.CreateItem(ctx, p, pr.id, pr.stage, competition.ItemInput{Key: new("C")})
		_, edit := f.svc.UpdateItem(ctx, p, pr.id, pr.stage, pr.a.ID, competition.ItemInput{Name: new("x")})
		_, verdict := f.svc.AddVerdict(ctx, p, pr.id, pr.stage, competition.VerdictInput{EntrantID: pr.entrants[0], ItemID: pr.a.ID, Verdict: scoring.Accepted})
		for what, err := range map[string]error{"set": set, "add": add, "edit": edit, "verdict": verdict} {
			if !errors.Is(err, competition.ErrForbidden) {
				t.Errorf("%s may %s: %v", name, what, err)
			}
		}
	}
	if _, err := f.svc.Items(ctx, agcMember, pr.id, pr.stage); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("a member reads the questions: %v", err)
	}

	// Nobody writes, takes back or brings back a verdict of their own.
	mine := f.registered(t, "Ada", "Lovelace")
	added, err := f.svc.AddEntrants(ctx, agcLeader, pr.id, []uuid.UUID{mine.ID})
	if err != nil {
		t.Fatal(err)
	}
	me := authz.Principal{ID: mine.OwnerID.String(), Groups: ykMember.Groups}
	in := competition.VerdictInput{EntrantID: added[0].ID, ItemID: pr.a.ID, Verdict: scoring.Accepted, OccurredAt: minute(1)}
	if _, err := f.svc.AddVerdict(ctx, me, pr.id, pr.stage, in); !errors.Is(err, competition.ErrOwnEntrant) {
		t.Errorf("one's own verdict: %v", err)
	}
	row, err := f.svc.AddVerdict(ctx, agcLeader, pr.id, pr.stage, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Revoke(ctx, me, pr.id, row.ID, "x"); !errors.Is(err, competition.ErrOwnEntrant) {
		t.Errorf("one's own verdict taken back: %v", err)
	}
	if _, err := f.svc.Revoke(ctx, agcLeader, pr.id, row.ID, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.RestoreEntry(ctx, me, pr.id, row.ID, nil, "x"); !errors.Is(err, competition.ErrOwnEntrant) {
		t.Errorf("one's own verdict brought back: %v", err)
	}
}

func TestServiceVerdictRequests(t *testing.T) {
	t.Parallel()
	runVerdictRequests(t, newFixture(t, memoryStore))
}

func TestPostgresVerdictRequests(t *testing.T) {
	f, _ := postgresFixture(t)
	runVerdictRequests(t, f)
}

// The same key and verdict is the first one's row, whatever came since;
// another verdict with it is refused, and so are scores.
func runVerdictRequests(t *testing.T, f fixture) {
	ctx := t.Context()
	pr := f.problems(t, 2)
	send := func(change func(*competition.VerdictInput)) (competition.Entry, error) {
		in := competition.VerdictInput{EntrantID: pr.entrants[0], ItemID: pr.a.ID, Verdict: scoring.Rejected, OccurredAt: minute(5), RequestKey: "k1"}
		change(&in)
		return f.svc.AddVerdict(ctx, agcLeader, pr.id, pr.stage, in)
	}
	same := func(*competition.VerdictInput) {}
	first, err := send(same)
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*competition.VerdictInput){
		"another Entrant":  func(in *competition.VerdictInput) { in.EntrantID = pr.entrants[1] },
		"another question": func(in *competition.VerdictInput) { in.ItemID = pr.b.ID },
		"another verdict":  func(in *competition.VerdictInput) { in.Verdict = scoring.Accepted },
		"another time":     func(in *competition.VerdictInput) { in.OccurredAt = minute(6) },
	} {
		if _, err := send(change); !errors.Is(err, competition.ErrIdempotencyConflict) {
			t.Errorf("%s with the key: %v", name, err)
		}
	}
	if _, err := send(func(in *competition.VerdictInput) { in.RequestKey = strings.Repeat("k", 129) }); err == nil {
		t.Error("a key of 129 characters")
	}
	// Without a key the same verdict twice is two submissions.
	for range 2 {
		if _, err := send(func(in *competition.VerdictInput) { in.RequestKey = "" }); err != nil {
			t.Fatal(err)
		}
	}
	wantTable(t, "three rejected", pr.table(t), "1 0 a3", "")
	if _, err := f.svc.Revoke(ctx, agcLeader, pr.id, first.ID, "Yanlış"); err != nil {
		t.Fatal(err)
	}
	if _, err := pr.set(t, competition.StageInput{Strategy: new("manual"), Reason: "Elle"}); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*competition.VerdictInput){"same": same, "same, now": func(in *competition.VerdictInput) { in.OccurredAt = nil }} {
		if again, err := send(change); err != nil || again.ID != first.ID || again.RevokedAt == nil {
			t.Errorf("%s: %+v %v", name, again, err)
		}
	}
	scores := competition.ScoresInput{RequestKey: "k1", Items: []competition.ScoreItem{{EntrantID: pr.entrants[0], Points: pts(1)}}}
	if _, err := f.svc.SetScores(ctx, agcLeader, pr.id, scores); !errors.Is(err, competition.ErrIdempotencyConflict) {
		t.Errorf("scores with a verdict's key: %v", err)
	}
}

// Two of the same request at once write one row, and a verdict without a key
// never waits for another one's to be refused.
func TestPostgresConcurrentVerdicts(t *testing.T) {
	f, _ := postgresFixture(t)
	pr := f.problems(t, 1)
	var wg sync.WaitGroup
	errs := make([]error, 16)
	for i := range errs {
		wg.Go(func() {
			key := ""
			if i%2 == 0 {
				key = "k"
			}
			_, errs[i] = f.svc.AddVerdict(t.Context(), agcLeader, pr.id, pr.stage, competition.VerdictInput{
				EntrantID: pr.entrants[0], ItemID: pr.a.ID, Verdict: scoring.Rejected, OccurredAt: minute(1), RequestKey: key,
			})
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	wantTable(t, "eight without a key and one with", pr.table(t), "1 0 a9")
}

// What the release before computed for typed in scores is what this one does:
// the digest a preview names, the one a published version is compared by, and
// the row it keeps. A change here makes every published result look changed.
func TestPostgresManualResultsAreAsBefore(t *testing.T) {
	f, pool := postgresFixture(t)
	c, ids := f.scoredEntrants(t, 30, 50, 30)
	if _, err := f.svc.Adjust(t.Context(), agcLeader, c.ID, competition.AdjustmentInput{EntrantID: ids[0], Kind: competition.AdjustmentPenalty, Points: new(pts(2.5)), Reason: "Geç"}); err != nil {
		t.Fatal(err)
	}
	digest := func(lines []string) string {
		sum := sha256.Sum256([]byte(strings.Join(lines, "")))
		return hex.EncodeToString(sum[:])
	}
	stage := c.Stages[0].ID
	basedOn := []string{fmt.Sprintf("version 0\nstage %s manual 1 \"{}\"\n", stage)}
	entrants := slices.Clone(ids)
	slices.SortFunc(entrants, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	for _, id := range entrants {
		basedOn = append(basedOn, fmt.Sprintf("entrant %s active\n", id))
	}
	entries, err := f.svc.Entries(t.Context(), agcLeader, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(entries, func(a, b competition.Entry) int { return strings.Compare(a.ID.String(), b.ID.String()) })
	for _, e := range entries {
		basedOn = append(basedOn, fmt.Sprintf("entry %s true\n", e.ID))
	}
	adjustments, err := f.svc.Adjustments(t.Context(), agcLeader, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	basedOn = append(basedOn, fmt.Sprintf("adjustment %s true\n", adjustments[0].ID))
	if got := f.preview(t, c.ID).BasedOn; got != digest(basedOn) {
		t.Errorf("basedOn %s, was %s", got, digest(basedOn))
	}

	f.run(t, c)
	f.publish(t, c.ID, "")
	var hash, kept string
	if err := pool.QueryRow(t.Context(), `SELECT r.standings_hash, string_agg(w.breakdown::text, ' ' ORDER BY w.position)
		FROM competition_results r JOIN competition_result_rows w ON w.result_id = r.id WHERE r.competition_id = $1 GROUP BY r.id`, c.ID).Scan(&hash, &kept); err != nil {
		t.Fatal(err)
	}
	standings := digest([]string{
		fmt.Sprintf("%s manual\n", stage), fmt.Sprintf("1 %s 50000\n", ids[1]), fmt.Sprintf("2 %s 30000\n", ids[2]), fmt.Sprintf("3 %s 27500\n", ids[0]),
	})
	if hash != standings {
		t.Errorf("standings hash %s, was %s", hash, standings)
	}
	if want := `{"rawScore": 50} {"rawScore": 30} {"rawScore": 30, "adjustments": -2.5}`; kept != want {
		t.Errorf("breakdown %s, was %s", kept, want)
	}
	board, err := f.svc.Leaderboard(t.Context(), agcLeader, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"board": board.Rows[0], "entry": entries[0]})
	if err != nil || strings.Contains(string(raw), "items") || strings.Contains(string(raw), "itemId") || strings.Contains(string(raw), "verdict") ||
		strings.Contains(string(raw), "penalty") || strings.Contains(string(raw), "subtasks") {
		t.Errorf("a manual answer has the questions' fields: %s %v", raw, err)
	}
}
