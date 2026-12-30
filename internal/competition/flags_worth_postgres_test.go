package competition_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/optional"
)

// readCost is what was sent to the database, and how many rows came back.
type readCost struct{ queries, rows atomic.Int64 }

func (r *readCost) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	r.queries.Add(1)
	return ctx
}

func (r *readCost) TraceQueryEnd(_ context.Context, _ *pgx.Conn, end pgx.TraceQueryEndData) {
	r.rows.Add(end.CommandTag.RowsAffected())
}

// costOfMine is what one look at the tasks costs the person.
func (s solving) costOfMine(t *testing.T, name string) (queries, rows int64) {
	t.Helper()
	cost := new(readCost)
	config := s.pool.Config()
	config.ConnConfig.Tracer = cost
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s.pool = pool
	if _, err := s.keyed(t, s.fixture, "a").Mine(t.Context(), s.people[name], s.id, s.first); err != nil {
		t.Fatal(err)
	}
	return cost.queries.Load(), cost.rows.Load()
}

// A look at the tasks reads no more the more was solved: a number for each task,
// and nobody's solves.
func TestPostgresTheTasksCostTheSameHoweverManySolvedThem(t *testing.T) {
	names := []string{"Alan"}
	for i := range 12 {
		names = append(names, fmt.Sprintf("Ada%c", 'a'+i))
	}
	s := newSolving(t, names...).alone(t)
	s.shown(t, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	tasks := []uuid.UUID{s.task(t, "web-1", `{}`), s.task(t, "web-2", `{}`)}
	queries, rows := s.costOfMine(t, "Alan")
	for _, name := range names[1:] {
		s.solve(t, name, tasks[0], "sky{web-1}")
		s.solve(t, name, tasks[1], "sky{web-2}")
	}
	if got, want := s.worth(t, "Alan"), "web-1 280, web-2 280"; got != want {
		t.Fatalf("after 24 solves: %s, want %s", got, want)
	}
	afterQueries, afterRows := s.costOfMine(t, "Alan")
	t.Logf("%d queries, %d rows; after 24 solves %d queries, %d rows", queries, rows, afterQueries, afterRows)
	if afterQueries != queries || afterRows > rows+int64(len(tasks)) {
		t.Errorf("%d queries and %d rows before any solve, %d and %d after 24", queries, rows, afterQueries, afterRows)
	}
}

// agrees checks what the tasks give in a person's eyes: as want says, and as
// many Entrants solved them as in the table of the moment the Entrants see.
func (s solving) agrees(t *testing.T, stage uuid.UUID, name, what, want string) {
	t.Helper()
	ctx := t.Context()
	table, err := s.svc.LeaderboardAt(ctx, agcLeader, s.id, &stage, s.board(t, stage).Public.AsOf)
	if err != nil {
		t.Fatal(err)
	}
	solves := map[uuid.UUID]int{}
	for _, row := range table.Rows {
		for _, r := range row.Items {
			if r.Solved {
				solves[r.ItemID]++
			}
		}
	}
	mine, err := s.flags.Mine(ctx, s.people[name], s.id, stage)
	if err != nil {
		t.Fatal(err)
	}
	task, err := scoring.ReadTask(json.RawMessage(`{"preset":"ctfd-dynamic"}`), json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, seen := range mine.Tasks {
		if seen.Points == nil {
			t.Errorf("%s: %s has no value", what, seen.Key)
			continue
		}
		if *seen.Points != task.Worth(solves[seen.ItemID]) {
			t.Errorf("%s: %s gives %s, solved by %d in the table", what, seen.Key, *seen.Points, solves[seen.ItemID])
		}
		got = append(got, fmt.Sprintf("%s %s", seen.Key, *seen.Points))
	}
	if got := strings.Join(got, ", "); got != want {
		t.Errorf("%s: %s, want %s", what, got, want)
	}
}

// The values are counted without the table, and are the table's: whoever is out
// of it, or a solve that is, does not count, and in a frozen or an ended one what
// was so then does.
func TestPostgresTaskValuesAreTheTables(t *testing.T) {
	s := newSolving(t, "Ada", "Grace", "Alan", "Linus").alone(t)
	ctx := t.Context()
	s.shown(t, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	a, b, c := s.task(t, "a", `{}`), s.task(t, "b", `{}`), s.task(t, "c", `{}`)
	agrees := func(what, want string) {
		t.Helper()
		s.agrees(t, s.first, "Alan", what, want)
	}
	becomes := func(change func(context.Context, competition.Service, uuid.UUID) (competition.Entrant, error), name string) {
		t.Helper()
		if _, err := change(ctx, s.svc, s.entrants[name]); err != nil {
			t.Fatal(err)
		}
	}
	withdrawn := func(ctx context.Context, svc competition.Service, id uuid.UUID) (competition.Entrant, error) {
		return svc.Withdraw(ctx, agcLeader, s.id, id, "Gelmedi")
	}
	disqualified := func(ctx context.Context, svc competition.Service, id uuid.UUID) (competition.Entrant, error) {
		return svc.Disqualify(ctx, agcLeader, s.id, id, "Bayrağı paylaşmış")
	}
	reinstated := func(ctx context.Context, svc competition.Service, id uuid.UUID) (competition.Entrant, error) {
		return svc.Reinstate(ctx, agcLeader, s.id, id, "Yanlış anlaşılma")
	}
	entry := func(name string, item uuid.UUID) uuid.UUID {
		t.Helper()
		entries, err := s.svc.Entries(ctx, agcLeader, s.id)
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(entries, func(e competition.Entry) bool {
			return e.EntrantID == s.entrants[name] && e.ItemID != nil && *e.ItemID == item && e.RevokedAt == nil
		})
		if at < 0 {
			t.Fatalf("%s did not solve it", name)
		}
		return entries[at].ID
	}
	revoke := func(id uuid.UUID) {
		t.Helper()
		if _, err := s.svc.Revoke(ctx, agcLeader, s.id, id, "Bayrağı paylaşmış"); err != nil {
			t.Fatal(err)
		}
	}
	typed := func(name string, item uuid.UUID, at *time.Time) {
		t.Helper()
		if _, err := s.svc.AddVerdict(ctx, agcLeader, s.id, s.first, competition.VerdictInput{EntrantID: s.entrants[name], ItemID: item, Verdict: scoring.Accepted, OccurredAt: at}); err != nil {
			t.Fatal(err)
		}
	}

	agrees("nobody", "a 500, b 500, c 500")
	for _, name := range []string{"Ada", "Grace", "Linus"} {
		s.solve(t, name, a, "sky{a}")
	}
	s.solve(t, "Ada", b, "sky{b}")
	agrees("solved", "a 460, b 500, c 500")
	becomes(withdrawn, "Linus")
	agrees("one withdrew", "a 480, b 500, c 500")
	becomes(reinstated, "Linus")
	agrees("and came back", "a 460, b 500, c 500")
	becomes(disqualified, "Linus")
	agrees("one is disqualified", "a 480, b 500, c 500")
	becomes(reinstated, "Linus")
	taken := entry("Ada", a)
	revoke(taken)
	agrees("a solve is taken back", "a 480, b 500, c 500")
	if _, err := s.svc.RestoreEntry(ctx, agcLeader, s.id, taken, nil, "Yanlış anlaşılma"); err != nil {
		t.Fatal(err)
	}
	agrees("and brought back", "a 460, b 500, c 500")
	now := time.Now().Add(-time.Second)
	typed("Grace", b, &now)
	agrees("typed in", "a 460, b 480, c 500")
	typed("Grace", b, &now)
	agrees("twice", "a 460, b 480, c 500")
	file := "Ad Soyad;Soru;Sonuç;Zaman\nLinus Işık;b;Kabul;" + now.UTC().Format(time.RFC3339) + "\n"
	if got := s.importNow(t, s.id, competition.ImportInput{Format: competition.ImportCSV, File: []byte(file)}); got.Written != 1 {
		t.Fatalf("import %+v", got)
	}
	agrees("imported", "a 460, b 460, c 500")

	// c is not in the table when it freezes, and back in it later.
	s.solve(t, "Ada", c, "sky{c}")
	s.solve(t, "Grace", c, "sky{c}")
	archived := func(yes bool) {
		t.Helper()
		if _, err := s.svc.UpdateItem(ctx, agcLeader, s.id, s.first, c, competition.ItemInput{Archived: &yes, Reason: "Bozuk"}); err != nil {
			t.Fatal(err)
		}
	}
	archived(true)
	agrees("without c", "a 460, b 460")
	freeze := pause()
	s.shown(t, competition.StageInput{Visibility: new(competition.VisibilityFrozen), FreezeAt: optional.Field[time.Time]{Set: true, Value: freeze}})
	agrees("frozen", "a 460, b 460")
	archived(false)
	becomes(withdrawn, "Ada")
	revoke(entry("Grace", a))
	s.solve(t, "Alan", a, "sky{a}")
	agrees("frozen, whatever comes after", "a 460, b 460, c 500")
	s.shown(t, competition.StageInput{Visibility: new(competition.VisibilityFrozen), FreezeAt: optional.Field[time.Time]{Set: true, Value: time.Now().Add(time.Hour)}})
	agrees("before it freezes", "a 480, b 480, c 500")
	s.shown(t, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	agrees("live again", "a 480, b 480, c 500")

	if _, err := s.svc.Close(ctx, agcLeader, s.id); err != nil {
		t.Fatal(err)
	}
	pause()
	revoke(entry("Alan", a))
	agrees("closed, whatever comes after", "a 480, b 480, c 500")
}

// Who is not in a later Stage any more does not count there either.
func TestPostgresTaskValuesOfALaterStage(t *testing.T) {
	s := newSolving(t, "Ada", "Grace", "Alan")
	ctx := t.Context()
	web := s.task(t, "web-1", `{}`)
	s.solve(t, "Ada", web, "sky{web-1}")
	if _, err := s.svc.UpdateStage(ctx, agcLeader, s.id, s.final, competition.StageInput{Strategy: new("ctf"), Config: json.RawMessage(`{"preset":"ctfd-dynamic"}`), Visibility: new(competition.VisibilityLive), Reason: "Final"}); err != nil {
		t.Fatal(err)
	}
	last := s
	last.first = s.final
	pwn := last.task(t, "pwn-1", `{}`)
	everyone := s.advance(t, s.first, competition.AdvanceInput{Rule: competition.AdvanceManual, EntrantIDs: s.ids("Ada", "Grace", "Alan")})
	for _, name := range []string{"Ada", "Grace", "Alan"} {
		last.solve(t, name, pwn, "sky{pwn-1}")
	}
	s.agrees(t, s.final, "Alan", "all three", "pwn-1 460")
	if _, err := s.svc.RevokeAdvancement(ctx, agcLeader, s.id, everyone.ID, "Yanlış liste"); err != nil {
		t.Fatal(err)
	}
	s.advance(t, s.first, competition.AdvanceInput{Rule: competition.AdvanceManual, EntrantIDs: s.ids("Ada", "Alan")})
	s.agrees(t, s.final, "Alan", "without Grace", "pwn-1 480")
}
