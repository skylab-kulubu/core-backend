package competition_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

func TestServiceTableAndImportedVerdicts(t *testing.T) {
	t.Parallel()
	runTableAndImportedVerdicts(t, newFixture(t, memoryStore))
}

func TestPostgresTableAndImportedVerdicts(t *testing.T) {
	f, _ := postgresFixture(t)
	runTableAndImportedVerdicts(t, f)
}

func TestServiceTableAndImportedTotals(t *testing.T) {
	t.Parallel()
	runTableAndImportedTotals(t, newFixture(t, memoryStore))
}

func TestPostgresTableAndImportedTotals(t *testing.T) {
	f, _ := postgresFixture(t)
	runTableAndImportedTotals(t, f)
}

func (f fixture) takeBack(t *testing.T, id, importID uuid.UUID) {
	t.Helper()
	if _, err := f.svc.RevertImport(t.Context(), agcLeader, id, importID, "Yanlış dosya"); err != nil {
		t.Fatal(err)
	}
}

// ahead says whether the organizers' table of asOf, nil for now, may have what
// the public one has not.
func (f fixture) ahead(t *testing.T, id uuid.UUID, asOf *time.Time) bool {
	t.Helper()
	board, err := f.svc.LeaderboardAt(t.Context(), agcLeader, id, nil, asOf)
	if err != nil {
		t.Fatal(err)
	}
	return board.AheadOfPublic
}

// An import reaches the live table, and so does taking it back. A frozen table
// and the one after the closing know an imported row by when core wrote it:
// the source's time, long before the freeze, brings none in, and a row that
// was there stays when its import is taken back.
func runTableAndImportedVerdicts(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	// A table that is kept is not dropped by an import, as by no score: how
	// fast a frozen one is answered would tell of it.
	kept := competition.NewPublic(f.store.(competition.PublicStore), time.Hour, competition.WithLiveTTL(time.Hour))
	f.svc = competition.NewService(kept.Watch(f.store), f.events, authz.NewAuthorizer(authz.DefaultPolicy()))
	pr := f.problems(t, 2)
	c := f.get(t, pr.id)
	f.run(t, c)
	entrants, err := f.svc.Entrants(ctx, agcLeader, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	mapping := fmt.Appendf(nil, "handle;ticketId\na;%s\nb;%s\n", entrants[0].Members[0].TicketID, entrants[1].Members[0].TicketID)
	gym := func(rows ...[5]any) competition.ImportInput {
		return competition.ImportInput{Format: competition.ImportCodeforces, File: codeforces(rows...), Mapping: mapping}
	}
	fromKept := func() string {
		t.Helper()
		board, err := kept.Leaderboard(ctx, c.Slug)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(board)
		if err != nil {
			t.Fatal(err)
		}
		return shownTable(t, string(raw))
	}
	wantAhead := func(what string, asOf *time.Time, want bool) {
		t.Helper()
		if got := f.ahead(t, c.ID, asOf); got != want {
			t.Errorf("%s: ahead %t, want %t", what, got, want)
		}
	}

	pr.verdict(t, 0, pr.a, scoring.Accepted, 5)
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	const alone, both = "1 Yarışmacı A 100", "1 Yarışmacı B 200, 2 Yarışmacı A 100"
	wantSeen(t, "before the import", f.seen(t, c.Slug), "live: "+alone)
	wantSeen(t, "kept", fromKept(), "live: "+alone)
	wantAhead("one without a score", nil, true)

	solvedB := [5]any{"b", "B", "OK", 10, "CONTESTANT"}
	first := f.importNow(t, c.ID, gym(solvedB))
	wantSeen(t, "imported", f.seen(t, c.Slug), "live: "+both)
	wantSeen(t, "kept until its time is up", fromKept(), "live: "+alone)
	wantAhead("the same rows live", nil, false)
	f.takeBack(t, c.ID, first.ID)
	wantSeen(t, "taken back", f.seen(t, c.Slug), "live: "+alone)
	wantAhead("without a score again", nil, true)

	second := f.importNow(t, c.ID, gym(solvedB))
	at := pause()
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityFrozen), FreezeAt: sent(&at)})
	frozen := f.open(t, c.Slug)
	wantSeen(t, "frozen", shownTable(t, frozen), "frozen: "+both)
	wantSeen(t, "kept, frozen", fromKept(), "frozen: "+both)
	wantAhead("the moment of the freeze", &at, false)

	var third competition.Import
	for _, step := range []struct {
		what string
		do   func()
	}{
		{"an import of what happened before the freeze", func() {
			third = f.importNow(t, c.ID, gym(solvedB, [5]any{"a", "B", "OK", 1, "CONTESTANT"}, [5]any{"b", "A", "WRONG_ANSWER", 2, "CONTESTANT"}))
			if third.Written != 2 {
				t.Fatalf("written %+v", third)
			}
		}},
		{"an earlier import taken back", func() { f.takeBack(t, c.ID, second.ID) }},
		{"a row of it brought back", func() {
			rows, err := f.svc.Entries(ctx, agcLeader, c.ID)
			if err != nil {
				t.Fatal(err)
			}
			at := slices.IndexFunc(rows, func(row competition.Entry) bool { return row.ImportID != nil && *row.ImportID == second.ID })
			if _, err := f.svc.RestoreEntry(ctx, agcLeader, c.ID, rows[at].ID, nil, "Doğruydu"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		step.do()
		if got := f.open(t, c.Slug); got != frozen {
			t.Fatalf("%s reached the frozen table:\n%s\nwas\n%s", step.what, got, frozen)
		}
		wantAhead(step.what, nil, true)
		wantAhead(step.what+", as of the freeze", &at, false)
	}

	const now = "1 Yarışmacı A 300, 2 Yarışmacı B 200"
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	wantSeen(t, "opened", f.seen(t, c.Slug), "live: "+now)
	wantAhead("opened", nil, false)
	pause()
	if _, err := f.svc.Close(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	pause()
	wantSeen(t, "closed", f.seen(t, c.Slug), "ended: "+now)
	f.importNow(t, c.ID, gym([5]any{"b", "A", "OK", 3, "CONTESTANT"}))
	wantSeen(t, "imported after the end", f.seen(t, c.Slug), "ended: "+now)
	f.takeBack(t, c.ID, third.ID)
	wantSeen(t, "taken back after the end", f.seen(t, c.Slug), "ended: "+now)
	wantAhead("after the end", nil, true)
	// The publication reads the ledger as it is.
	f.publish(t, c.ID, "")
	wantSeen(t, "published", f.seen(t, c.Slug), "published: 1 Yarışmacı B 300, 2 Yarışmacı A 100")
}

// The source's place of an imported total orders the frozen table only by the
// rule of its moment, and no public answer tells the place or the import.
func runTableAndImportedTotals(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c := f.create(t)
	var guests []uuid.UUID
	for _, name := range []string{"Ada", "Grace", "Linus"} {
		guests = append(guests, f.guest(t, name, "Yılmaz").ID)
	}
	if _, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, guests); err != nil {
		t.Fatal(err)
	}
	f.run(t, c)
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	csv := func(rows ...string) competition.ImportInput {
		return competition.ImportInput{Format: competition.ImportCSV, File: []byte("ad;puan;derece;zaman\n" + strings.Join(rows, "\n") + "\n")}
	}
	made := f.importNow(t, c.ID, csv("Ada Yılmaz;300;2;2026-12-01 13:30", "Grace Yılmaz;300;1;2026-12-01 13:30"))
	tied := func(state, raw string) {
		t.Helper()
		// Which of the two comes first is their ids' alone.
		if got := shownTable(t, raw); got != state+": 1 Ada Yılmaz 300, 1 Grace Yılmaz 300" && got != state+": 1 Grace Yılmaz 300, 1 Ada Yılmaz 300" {
			t.Errorf("%s, want both first", got)
		}
	}
	live := f.open(t, c.Slug)
	tied("live", live)
	for _, private := range []string{made.ID.String(), "import", "externalRank"} {
		if strings.Contains(live, private) {
			t.Errorf("the table tells %q: %s", private, live)
		}
	}
	at := pause()
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityFrozen), FreezeAt: sent(&at)})
	frozen := f.open(t, c.Slug)
	tied("frozen", frozen)

	still := func(what string) {
		t.Helper()
		if got := f.open(t, c.Slug); got != frozen {
			t.Fatalf("%s reached the frozen table:\n%s\nwas\n%s", what, got, frozen)
		}
	}
	if _, err := f.svc.UpdateStage(ctx, agcLeader, c.ID, c.Stages[0].ID, competition.StageInput{
		Config: json.RawMessage(`{"tieChain": ["external_rank", "shared"]}`), Reason: "Eşitlik kaynaktaki sırayla",
	}); err != nil {
		t.Fatal(err)
	}
	still("the source's places")
	f.importNow(t, c.ID, csv("Linus Yılmaz;500;1;2026-12-01 13:30"))
	still("a total from before the freeze")
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	wantSeen(t, "opened", f.seen(t, c.Slug), "live: 1 Linus Yılmaz 500, 2 Grace Yılmaz 300, 3 Ada Yılmaz 300")

	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityFrozen), FreezeAt: sent(&at)})
	// The first row is the total imported last: typed over.
	f.correct(t, c.ID, 50)
	still("a correction of an imported total")
	f.takeBack(t, c.ID, made.ID)
	still("the import taken back")
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	wantSeen(t, "what is left", f.seen(t, c.Slug), "live: 1 Linus Yılmaz 50")
}
