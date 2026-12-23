package competition_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

func TestServiceEntrantStatus(t *testing.T) {
	t.Parallel()
	runEntrantStatus(t, newFixture(t, memoryStore))
}

func TestPostgresEntrantStatus(t *testing.T) {
	f, _ := postgresFixture(t)
	runEntrantStatus(t, f)
}

type entrantChange func(ctx context.Context, p authz.Principal, id, entrantID uuid.UUID, reason string) (competition.Entrant, error)

// scored is a Competition with one guest Entrant that has 60 points.
func (f fixture) scored(t *testing.T) (competition.Competition, ticket.Ticket, uuid.UUID, competition.Entry) {
	t.Helper()
	c, tk := f.create(t), f.guest(t, "Ada", "Lovelace")
	added, err := f.svc.AddEntrants(t.Context(), agcLeader, c.ID, []uuid.UUID{tk.ID})
	if err != nil {
		t.Fatal(err)
	}
	entry, err := f.svc.SetScore(t.Context(), agcLeader, c.ID, competition.ScoreInput{EntrantID: added[0].ID, Points: pts(60)})
	if err != nil {
		t.Fatal(err)
	}
	return c, tk, added[0].ID, entry
}

func runEntrantStatus(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c, tk, entrant, _ := f.scored(t)
	changes := map[string]entrantChange{"withdraw": f.svc.Withdraw, "disqualify": f.svc.Disqualify, "reinstate": f.svc.Reinstate}

	// Every change from every status: what is not allowed changes nothing.
	for i, step := range []struct {
		change, status string
		err            error
	}{
		{"reinstate", competition.EntrantActive, competition.ErrEntrantStatus},
		{"withdraw", competition.EntrantWithdrawn, nil},
		{"withdraw", competition.EntrantWithdrawn, competition.ErrEntrantStatus},
		{"disqualify", competition.EntrantDisqualified, nil},
		{"disqualify", competition.EntrantDisqualified, competition.ErrEntrantStatus},
		{"withdraw", competition.EntrantDisqualified, competition.ErrEntrantStatus},
		{"reinstate", competition.EntrantActive, nil},
		{"disqualify", competition.EntrantDisqualified, nil},
		{"reinstate", competition.EntrantActive, nil},
		{"withdraw", competition.EntrantWithdrawn, nil},
	} {
		reason := fmt.Sprintf("Neden %d", i)
		got, err := changes[step.change](ctx, agcLeader, c.ID, entrant, " "+reason+" ")
		if !errors.Is(err, step.err) {
			t.Fatalf("step %d, %s: %v, want %v", i, step.change, err, step.err)
		}
		if err == nil && (got.Status != step.status || got.StatusReason != reason || got.StatusChangedAt == nil || got.StatusBasis != "leader" ||
			got.StatusChangedBy == nil || got.StatusChangedBy.String() != agcLeader.ID || got.DisplayName != "Ada Lovelace") {
			t.Fatalf("step %d, %s: %+v", i, step.change, got)
		}
		all, err := f.svc.Entrants(ctx, agcLeader, c.ID)
		if err != nil || len(all) != 1 || all[0].Status != step.status {
			t.Fatalf("step %d, %s: entrants %+v %v", i, step.change, all, err)
		}
	}

	// Out of the standings, its scores kept; it takes no new one.
	board, err := f.svc.Leaderboard(ctx, agcLeader, c.ID)
	if err != nil || len(board.Rows) != 0 {
		t.Errorf("a withdrawn entrant on the board: %+v %v", board.Rows, err)
	}
	if _, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: entrant, Points: pts(1)}); !errors.Is(err, competition.ErrUnknownEntrant) {
		t.Errorf("score a withdrawn entrant: %v", err)
	}
	if _, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{tk.ID}); !errors.Is(err, competition.ErrTicketTaken) {
		t.Errorf("add a withdrawn entrant again: %v", err)
	}
	if _, err := f.svc.Reinstate(ctx, ykMember, c.ID, entrant, "Geldi"); err != nil {
		t.Fatal(err)
	}
	board, err = f.svc.Leaderboard(ctx, agcLeader, c.ID)
	if err != nil || len(board.Rows) != 1 || board.Rows[0].Score == nil || *board.Rows[0].Score != pts(60) {
		t.Errorf("back without its score: %+v %v", board.Rows, err)
	}

	// The history has the seven that happened, the refused ones not.
	history, err := f.svc.History(ctx, agcLeader, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	rows := slices.DeleteFunc(history, func(e competition.HistoryEvent) bool { return e.Kind != audit.EntrantStatus })
	if len(rows) != 7 || rows[0].Data.EntrantID == nil || *rows[0].Data.EntrantID != entrant || rows[0].Data.From != competition.EntrantWithdrawn ||
		rows[0].Data.To != competition.EntrantActive || rows[0].Data.Reason != "Geldi" || rows[0].Basis != "privileged" {
		t.Errorf("history %+v", rows)
	}

	// A reason, the right Competition and its status.
	if _, err := f.svc.Withdraw(ctx, agcLeader, c.ID, entrant, "  "); !errors.Is(err, competition.ErrReasonRequired) {
		t.Errorf("without a reason: %v", err)
	}
	other := f.create(t)
	if _, err := f.svc.Withdraw(ctx, agcLeader, other.ID, entrant, "x"); !errors.Is(err, competition.ErrNotFound) {
		t.Errorf("through another competition: %v", err)
	}
	if _, err := f.svc.Close(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Disqualify(ctx, agcLeader, c.ID, entrant, "İtiraz"); err != nil {
		t.Errorf("after the competition closed: %v", err)
	}

	// Its Ticket cancelled meanwhile: it does not come back.
	if _, _, err := f.tickets.(ticket.StatusStore).Cancel(ctx, tk.ID, ticket.CancelledByOperator, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Reinstate(ctx, agcLeader, c.ID, entrant, "x"); !errors.Is(err, competition.ErrEntrantTicket) {
		t.Errorf("reinstated without a ticket: %v", err)
	}
	if _, err := f.svc.Cancel(ctx, agcLeader, c.ID, "İptal"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Reinstate(ctx, agcLeader, c.ID, entrant, "x"); !errors.Is(err, competition.ErrStatus) {
		t.Errorf("in a cancelled competition: %v", err)
	}
}

func TestServiceRestoresARevokedScore(t *testing.T) {
	t.Parallel()
	runRestoreEntry(t, newFixture(t, memoryStore))
}

func TestPostgresRestoresARevokedScore(t *testing.T) {
	f, _ := postgresFixture(t)
	runRestoreEntry(t, f)
}

func runRestoreEntry(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c, _, entrant, first := f.scored(t)
	restore := func(entry uuid.UUID, replaces *uuid.UUID, reason string) (competition.Entry, error) {
		return f.svc.RestoreEntry(ctx, agcLeader, c.ID, entry, replaces, reason)
	}
	if _, err := restore(first.ID, nil, "x"); !errors.Is(err, competition.ErrConflict) {
		t.Errorf("a live row: %v", err)
	}
	if _, err := restore(uuid.New(), nil, "x"); !errors.Is(err, competition.ErrNotFound) {
		t.Errorf("an unknown row: %v", err)
	}
	if _, err := f.svc.Revoke(ctx, agcLeader, c.ID, first.ID, "Yanlışlıkla"); err != nil {
		t.Fatal(err)
	}
	if _, err := restore(first.ID, nil, " "); !errors.Is(err, competition.ErrReasonRequired) {
		t.Errorf("without a reason: %v", err)
	}

	// No live score: the row's points are written again.
	back, err := restore(first.ID, nil, "Doğruymuş")
	if err != nil || back.ID == first.ID || back.Points == nil || *back.Points != pts(60) || back.RestoresID == nil || *back.RestoresID != first.ID ||
		back.RestoreReason != "Doğruymuş" || back.ReplacesID != nil || back.RevokedAt != nil || back.Basis != "leader" {
		t.Fatalf("restored %+v %v", back, err)
	}

	// A live score is replaced only by who names it.
	changed := func(step string, err error) {
		t.Helper()
		var got *competition.ScoreChangedError
		if !errors.As(err, &got) || got.Current == nil || got.Current.ID != back.ID {
			t.Errorf("%s: %v", step, err)
		}
	}
	_, err = restore(first.ID, nil, "x")
	changed("over an unseen score", err)
	_, err = restore(first.ID, &first.ID, "x")
	changed("naming an older score", err)
	corrected, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: entrant, ReplacesID: &back.ID, Points: pts(10), Reason: "Düzeltme"})
	if err != nil {
		t.Fatal(err)
	}
	undone, err := restore(back.ID, &corrected.ID, "Düzeltme yanlıştı")
	if err != nil || *undone.Points != pts(60) || undone.ReplacesID == nil || *undone.ReplacesID != corrected.ID {
		t.Fatalf("restored over the live score %+v %v", undone, err)
	}
	ledger, err := f.svc.Entries(ctx, agcLeader, c.ID)
	if err != nil || len(ledger) != 4 {
		t.Fatalf("ledger %+v %v", ledger, err)
	}
	for _, row := range ledger {
		if (row.RevokedAt == nil) != (row.ID == undone.ID) {
			t.Errorf("row %+v", row)
		}
		if row.ID == corrected.ID && (row.RevokeReason != "Düzeltme yanlıştı" || row.RestoreReason != "") {
			t.Errorf("the replaced row %+v", row)
		}
	}

	// An Entrant that is out takes none back.
	if _, err := f.svc.Withdraw(ctx, agcLeader, c.ID, entrant, "Gelemedi"); err != nil {
		t.Fatal(err)
	}
	if _, err := restore(first.ID, &undone.ID, "x"); !errors.Is(err, competition.ErrUnknownEntrant) {
		t.Errorf("of a withdrawn entrant: %v", err)
	}
}

// Nobody decides about their own Entrant, a Leader neither; with the Team's
// setting off a member decides about none.
func TestServiceEntrantChangesAreNotOnesOwn(t *testing.T) {
	t.Parallel()
	f := newFixture(t, memoryStore)
	ctx := t.Context()
	c := f.create(t)
	mine := f.registered(t, "Ayşe", "Işık")
	added, err := f.svc.AddEntrants(ctx, ykMember, c.ID, []uuid.UUID{mine.ID})
	if err != nil {
		t.Fatal(err)
	}
	entrant := added[0].ID
	entry, err := f.svc.SetScore(ctx, ykMember, c.ID, competition.ScoreInput{EntrantID: entrant, Points: pts(60)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Revoke(ctx, ykMember, c.ID, entry.ID, "Hatalı"); err != nil {
		t.Fatal(err)
	}
	leader := authz.Principal{ID: mine.OwnerID.String(), Groups: agcLeader.Groups}
	for name, tc := range map[string]struct {
		as   authz.Principal
		want error
	}{
		"the entrant, a Leader": {leader, competition.ErrOwnEntrant},
		"a member":              {agcMember, competition.ErrForbidden},
	} {
		for change, do := range map[string]entrantChange{"withdraw": f.svc.Withdraw, "disqualify": f.svc.Disqualify, "reinstate": f.svc.Reinstate} {
			if _, err := do(ctx, tc.as, c.ID, entrant, "x"); !errors.Is(err, tc.want) {
				t.Errorf("%s, %s: %v, want %v", name, change, err, tc.want)
			}
		}
		if _, err := f.svc.RestoreEntry(ctx, tc.as, c.ID, entry.ID, nil, "x"); !errors.Is(err, tc.want) {
			t.Errorf("%s, restore: %v, want %v", name, err, tc.want)
		}
	}
}

// A write that read the status before a cancellation landed waits for the
// cancellation and is refused: no row lands in a cancelled Competition.
func TestPostgresWritesDoNotOutrunACancellation(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	c, _, entrant, live := f.scored(t)
	second := f.guest(t, "Grace", "Hopper")
	added, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{second.ID})
	if err != nil {
		t.Fatal(err)
	}
	unscored := added[0].ID
	revoked, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: unscored, Points: pts(20)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Revoke(ctx, agcLeader, c.ID, revoked.ID, "Hatalı"); err != nil {
		t.Fatal(err)
	}
	bonus := pts(5)
	adjusted, err := f.svc.Adjust(ctx, agcLeader, c.ID, competition.AdjustmentInput{EntrantID: entrant, Kind: competition.AdjustmentBonus, Points: &bonus, Reason: "Ek görev"})
	if err != nil {
		t.Fatal(err)
	}
	third := f.guest(t, "Alan", "Turing")
	rows := func() (n string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT concat_ws(' ',
			(SELECT count(*) FROM competition_entrants), (SELECT count(*) FROM competition_entrants WHERE status = 'active'),
			(SELECT count(*) FROM competition_submissions), (SELECT count(*) FROM competition_submissions WHERE revoked_at IS NULL),
			(SELECT count(*) FROM competition_adjustments), (SELECT count(*) FROM competition_adjustments WHERE revoked_at IS NULL))`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := rows()
	for _, w := range []struct {
		name  string
		write func() error
	}{
		{"add an entrant", func() error {
			_, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{third.ID})
			return err
		}},
		{"score", func() error {
			_, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: unscored, Points: pts(30)})
			return err
		}},
		{"scores", func() error {
			_, err := f.svc.SetScores(ctx, agcLeader, c.ID, competition.ScoresInput{Items: []competition.ScoreItem{{EntrantID: unscored, Points: pts(30)}}})
			return err
		}},
		{"add who came", func() error {
			_, err := f.svc.AddEntrantsFromAttendance(ctx, agcLeader, c.ID, competition.AttendanceAll)
			return err
		}},
		{"revoke", func() error { _, err := f.svc.Revoke(ctx, agcLeader, c.ID, live.ID, "x"); return err }},
		{"restore", func() error { _, err := f.svc.RestoreEntry(ctx, agcLeader, c.ID, revoked.ID, nil, "x"); return err }},
		{"withdraw", func() error { _, err := f.svc.Withdraw(ctx, agcLeader, c.ID, entrant, "x"); return err }},
		{"adjust", func() error {
			_, err := f.svc.Adjust(ctx, agcLeader, c.ID, competition.AdjustmentInput{EntrantID: entrant, Kind: competition.AdjustmentBonus, Points: &bonus, Reason: "x"})
			return err
		}},
		{"revoke an adjustment", func() error {
			_, err := f.svc.RevokeAdjustment(ctx, agcLeader, c.ID, adjusted.ID, "x")
			return err
		}},
	} {
		cancel, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cancel.Exec(ctx, `UPDATE competitions SET status = 'cancelled', cancel_reason = 'İptal' WHERE id = $1`, c.ID); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- w.write() }()
		// The write passed its first look at the status and waits.
		deadline := time.Now().Add(20 * time.Second)
		for waiting := false; !waiting; {
			if err := cancel.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks l JOIN pg_stat_activity a USING (pid)
				WHERE NOT l.granted AND a.datname = current_database())`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if !waiting && time.Now().After(deadline) {
				_ = cancel.Rollback(ctx)
				t.Fatalf("%s did not wait for the cancellation: %v", w.name, <-done)
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := cancel.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, competition.ErrStatus) {
			t.Errorf("%s: %v, want ErrStatus", w.name, err)
		}
		if after := rows(); after != before {
			t.Errorf("%s: rows %s, before %s", w.name, after, before)
		}
		if _, err := pool.Exec(ctx, `UPDATE competitions SET status = 'running', cancel_reason = '' WHERE id = $1`, c.ID); err != nil {
			t.Fatal(err)
		}
	}
}
