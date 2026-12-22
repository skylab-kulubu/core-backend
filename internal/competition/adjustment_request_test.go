package competition_test

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

func TestServiceAdjustmentRequests(t *testing.T) {
	t.Parallel()
	runAdjustmentRequests(t, newFixture(t, memoryStore))
}

func TestPostgresAdjustmentRequests(t *testing.T) {
	f, _ := postgresFixture(t)
	runAdjustmentRequests(t, f)
}

func runAdjustmentRequests(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c, e := f.scoredEntrants(t, 60, 60)
	ten := pts(10)
	in := competition.AdjustmentInput{EntrantID: e[0], Kind: competition.AdjustmentPenalty, Points: &ten, Reason: "Geç teslim", RequestKey: "bir"}
	count := func(step string, want int) {
		t.Helper()
		if list, err := f.svc.Adjustments(ctx, agcLeader, c.ID); err != nil || len(list) != want {
			t.Fatalf("%s: %d rows, want %d: %v", step, len(list), want, err)
		}
	}

	first, err := f.svc.Adjust(ctx, agcLeader, c.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	again, err := f.svc.Adjust(ctx, agcLeader, c.ID, in)
	if err != nil || again.ID != first.ID || !again.RecordedAt.Equal(first.RecordedAt) {
		t.Fatalf("the same request again %+v %v, want %+v", again, err, first)
	}
	count("one key twice", 1)
	board, err := f.svc.Leaderboard(ctx, agcLeader, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range board.Rows {
		score, raw := pts(60), pts(60)
		if row.EntrantID == e[0] {
			score = pts(50)
		}
		if row.Score == nil || *row.Score != score || row.RawScore == nil || *row.RawScore != raw {
			t.Errorf("row %+v, want score %v and raw %v", row, score, raw)
		}
	}

	// The key is for that adjustment, of that person, in that Competition.
	for name, change := range map[string]func(*competition.AdjustmentInput){
		"entrant": func(i *competition.AdjustmentInput) { i.EntrantID = e[1] },
		"kind":    func(i *competition.AdjustmentInput) { i.Kind = competition.AdjustmentBonus },
		"points":  func(i *competition.AdjustmentInput) { p := pts(11); i.Points = &p },
		"reason":  func(i *competition.AdjustmentInput) { i.Reason = "Başka" },
	} {
		other := in
		change(&other)
		if _, err := f.svc.Adjust(ctx, agcLeader, c.ID, other); !errors.Is(err, competition.ErrIdempotencyConflict) {
			t.Errorf("the key for another %s: %v", name, err)
		}
	}
	if _, err := f.svc.Adjust(ctx, agcMember, c.ID, in); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("the key by someone without the right: %v", err)
	}
	count("refused", 1)
	if got, err := f.svc.Adjust(ctx, ykMember, c.ID, in); err != nil || got.ID == first.ID {
		t.Fatalf("someone else's same key %+v %v", got, err)
	}
	in.RequestKey = "iki"
	if got, err := f.svc.Adjust(ctx, agcLeader, c.ID, in); err != nil || got.ID == first.ID {
		t.Fatalf("another key %+v %v", got, err)
	}
	in.RequestKey = ""
	for range 2 {
		if _, err := f.svc.Adjust(ctx, agcLeader, c.ID, in); err != nil {
			t.Fatal(err)
		}
	}
	count("another person, another key, no key twice", 5)

	in.RequestKey = strings.Repeat("k", 129)
	var tooLong *ticket.InvalidError
	if _, err := f.svc.Adjust(ctx, agcLeader, c.ID, in); !errors.As(err, &tooLong) || tooLong.Code != ticket.CodeRequestKeyTooLong {
		t.Errorf("too long a key: %v", err)
	}

	// A retry finds its row whatever happened since: revoked, the Entrant
	// withdrawn, the Competition cancelled.
	if _, err := f.svc.RevokeAdjustment(ctx, agcLeader, c.ID, first.ID, "İtiraz"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Withdraw(ctx, agcLeader, c.ID, e[0], "Hastalandı"); err != nil {
		t.Fatal(err)
	}
	in.RequestKey = "üç"
	if _, err := f.svc.Adjust(ctx, agcLeader, c.ID, in); !errors.Is(err, competition.ErrEntrantStatus) {
		t.Errorf("a penalty for a withdrawn entrant: %v", err)
	}
	if _, err := f.svc.Cancel(ctx, agcLeader, c.ID, "İptal"); err != nil {
		t.Fatal(err)
	}
	in.RequestKey = "bir"
	if got, err := f.svc.Adjust(ctx, agcLeader, c.ID, in); err != nil || got.ID != first.ID || got.RevokedAt == nil {
		t.Errorf("the first request after all that %+v %v", got, err)
	}
	count("at the end", 5)
}

func TestServiceRepeatedTiebreak(t *testing.T) {
	t.Parallel()
	runRepeatedTiebreak(t, newFixture(t, memoryStore))
}

func TestPostgresRepeatedTiebreak(t *testing.T) {
	f, _ := postgresFixture(t)
	runRepeatedTiebreak(t, f)
}

// A repeated decision gets its row only for the tie that row decided, also
// once those Entrants are no longer tied.
func runRepeatedTiebreak(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c, e := f.scoredEntrants(t, 60, 60, 60, 50)
	decide := func(seen []uuid.UUID) (competition.Adjustment, error) {
		return f.svc.Adjust(ctx, agcLeader, c.ID, competition.AdjustmentInput{
			EntrantID: e[1], Kind: competition.AdjustmentTiebreak, Reason: "Ani ölüm turu", SeenAheadOf: seen, RequestKey: "karar",
		})
	}
	first, err := decide([]uuid.UUID{e[0], e[2]})
	if err != nil {
		t.Fatal(err)
	}
	for name, seen := range map[string][]uuid.UUID{
		"as sent": {e[0], e[2]}, "in another order": {e[2], e[0]}, "without the list": nil,
	} {
		if got, err := decide(seen); err != nil || got.ID != first.ID {
			t.Errorf("%s: %+v %v, want %v", name, got, err, first.ID)
		}
	}
	for name, seen := range map[string][]uuid.UUID{
		"fewer": {e[0]}, "more": {e[0], e[2], e[3]}, "someone else": {e[0], e[3]}, "nobody": {},
	} {
		if _, err := decide(seen); !errors.Is(err, competition.ErrIdempotencyConflict) {
			t.Errorf("the key for another tie, %s: %v", name, err)
		}
	}
	if list, err := f.svc.Adjustments(ctx, agcLeader, c.ID); err != nil || len(list) != 1 {
		t.Errorf("rows %+v %v", list, err)
	}
}

func TestServiceTiebreakOfAChangedTie(t *testing.T) {
	t.Parallel()
	runChangedTie(t, newFixture(t, memoryStore))
}

func TestPostgresTiebreakOfAChangedTie(t *testing.T) {
	f, _ := postgresFixture(t)
	runChangedTie(t, f)
}

func runChangedTie(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c, e := f.scoredEntrants(t, 60, 60, 60, 50)
	decide := func(entrant uuid.UUID, seen []uuid.UUID) (competition.Adjustment, error) {
		return f.svc.Adjust(ctx, agcLeader, c.ID, competition.AdjustmentInput{
			EntrantID: entrant, Kind: competition.AdjustmentTiebreak, Reason: "Ani ölüm turu", SeenAheadOf: seen,
		})
	}
	for name, seen := range map[string][]uuid.UUID{
		"fewer":        {e[0]},
		"more":         {e[0], e[2], e[3]},
		"someone else": {e[0], e[3]},
		"nobody":       {},
	} {
		var changed *competition.TieChangedError
		if _, err := decide(e[1], seen); !errors.As(err, &changed) || !errors.Is(err, competition.ErrTieChanged) {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(changed.AheadOf) != 2 || !slices.Contains(changed.AheadOf, e[0]) || !slices.Contains(changed.AheadOf, e[2]) {
			t.Errorf("%s: tied now %v", name, changed.AheadOf)
		}
	}
	if list, err := f.svc.Adjustments(ctx, agcLeader, c.ID); err != nil || len(list) != 0 {
		t.Fatalf("decisions written: %+v %v", list, err)
	}
	if got := f.ranks(t, c, e); !slices.Equal(got, []int{1, 1, 1, 4}) {
		t.Fatalf("ranks %v", got)
	}
	decision, err := decide(e[1], []uuid.UUID{e[2], e[0]})
	if err != nil || len(decision.AheadOf) != 2 {
		t.Fatalf("the tie as seen, in another order: %+v %v", decision, err)
	}

	// Someone who reaches the score later is in no decision: it shares the
	// first rank with the winner until another one is written.
	ten := pts(10)
	if _, err := f.svc.Adjust(ctx, agcLeader, c.ID, competition.AdjustmentInput{EntrantID: e[3], Kind: competition.AdjustmentBonus, Points: &ten, Reason: "Ek görev"}); err != nil {
		t.Fatal(err)
	}
	if got := f.ranks(t, c, e); !slices.Equal(got, []int{3, 1, 3, 1}) {
		t.Errorf("a later one in the tie: ranks %v", got)
	}
	if _, err := decide(e[1], nil); err != nil {
		t.Fatal(err)
	}
	if got := f.ranks(t, c, e); !slices.Equal(got, []int{2, 1, 2, 2}) {
		t.Errorf("decided over the later one: ranks %v", got)
	}
}

// One request sent several times at once: one row, and all get it.
func TestPostgresConcurrentSameAdjustmentRequest(t *testing.T) {
	f, _ := postgresFixture(t)
	c, e := f.scoredEntrants(t, 60)
	ten := pts(10)
	ids, errs := make([]uuid.UUID, 8), make([]error, 8)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			a, err := f.svc.Adjust(t.Context(), agcLeader, c.ID, competition.AdjustmentInput{
				EntrantID: e[0], Kind: competition.AdjustmentPenalty, Points: &ten, Reason: "Geç teslim", RequestKey: "tek",
			})
			ids[i], errs[i] = a.ID, err
		})
	}
	wg.Wait()
	for i := range ids {
		if errs[i] != nil || ids[i] != ids[0] {
			t.Errorf("request %d: %v %v, want %v", i, ids[i], errs[i], ids[0])
		}
	}
	if list, err := f.svc.Adjustments(t.Context(), agcLeader, c.ID); err != nil || len(list) != 1 {
		t.Errorf("rows %+v %v", list, err)
	}
}

// A penalty and a withdrawal at the same time: once the withdrawal is in,
// the penalty that waited for it is not written.
func TestPostgresAdjustmentDoesNotOutrunAWithdrawal(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	c, e := f.scoredEntrants(t, 60, 60)
	withdrawal, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer withdrawal.Rollback(ctx) //nolint:errcheck // committed below
	for _, q := range []struct {
		sql string
		id  uuid.UUID
	}{
		{`SELECT 1 FROM competitions WHERE id = $1 FOR NO KEY UPDATE`, c.ID},
		{`UPDATE competition_entrants SET status = 'withdrawn', status_reason = 'Hastalandı' WHERE id = $1`, e[0]},
	} {
		if _, err := withdrawal.Exec(ctx, q.sql, q.id); err != nil {
			t.Fatal(err)
		}
	}
	ten := pts(10)
	done := make(chan error, 1)
	go func() {
		_, err := f.svc.Adjust(ctx, agcLeader, c.ID, competition.AdjustmentInput{EntrantID: e[0], Kind: competition.AdjustmentPenalty, Points: &ten, Reason: "Geç teslim"})
		done <- err
	}()
	deadline := time.Now().Add(20 * time.Second)
	for waiting := false; !waiting; {
		if err := withdrawal.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks l JOIN pg_stat_activity a USING (pid)
			WHERE NOT l.granted AND a.datname = current_database())`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if !waiting && time.Now().After(deadline) {
			t.Fatal("the penalty did not wait for the withdrawal")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := withdrawal.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, competition.ErrEntrantStatus) {
		t.Errorf("the penalty: %v", err)
	}
	if list, err := f.svc.Adjustments(ctx, agcLeader, c.ID); err != nil || len(list) != 0 {
		t.Errorf("written: %+v %v", list, err)
	}
}
