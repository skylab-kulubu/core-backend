package competition_test

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
)

func TestServiceAdjustments(t *testing.T) {
	t.Parallel()
	runAdjustments(t, newFixture(t, memoryStore))
}

func TestPostgresAdjustments(t *testing.T) {
	f, _ := postgresFixture(t)
	runAdjustments(t, f)
}

// scoredEntrants are three guests of a new Competition with points.
func (f fixture) scoredEntrants(t *testing.T, points ...float64) (competition.Competition, []uuid.UUID) {
	t.Helper()
	c := f.create(t)
	tickets := make([]uuid.UUID, len(points))
	for i := range points {
		tickets[i] = f.guest(t, "Yarışmacı", string(rune('A'+i))).ID
	}
	added, err := f.svc.AddEntrants(t.Context(), agcLeader, c.ID, tickets)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]uuid.UUID, len(added))
	for i, e := range added {
		ids[i] = e.ID
		if _, err := f.svc.SetScore(t.Context(), agcLeader, c.ID, competition.ScoreInput{EntrantID: e.ID, Points: pts(points[i])}); err != nil {
			t.Fatal(err)
		}
	}
	return c, ids
}

// ranks are the Entrants' ranks on the leaderboard, 0 without one.
func (f fixture) ranks(t *testing.T, c competition.Competition, entrants []uuid.UUID) []int {
	t.Helper()
	board, err := f.svc.Leaderboard(t.Context(), agcLeader, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]int, len(entrants))
	for i, id := range entrants {
		for _, row := range board.Rows {
			if row.EntrantID == id && row.Rank != nil {
				out[i] = *row.Rank
			}
		}
	}
	return out
}

func runAdjustments(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c, e := f.scoredEntrants(t, 60, 60, 50)
	adjust := func(entrant uuid.UUID, kind string, points float64) (competition.Adjustment, error) {
		in := competition.AdjustmentInput{EntrantID: entrant, Kind: kind, Reason: " Gerekçe "}
		if points != 0 {
			p := pts(points)
			in.Points = &p
		}
		return f.svc.Adjust(ctx, agcLeader, c.ID, in)
	}
	wantRanks := func(step string, want ...int) {
		t.Helper()
		if got := f.ranks(t, c, e); !slices.Equal(got, want) {
			t.Fatalf("%s: ranks %v, want %v", step, got, want)
		}
	}
	wantRanks("before", 1, 1, 3)

	// A tiebreak orders the tied, and only them.
	if _, err := adjust(e[2], competition.AdjustmentTiebreak, 0); !errors.Is(err, competition.ErrNotTied) {
		t.Fatalf("a tiebreak of an untied entrant: %v", err)
	}
	decision, err := adjust(e[1], competition.AdjustmentTiebreak, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(decision.AheadOf, []uuid.UUID{e[0]}) || decision.Points != nil || decision.Reason != "Gerekçe" ||
		decision.Basis != "leader" || decision.RecordedBy == nil || decision.RecordedBy.String() != agcLeader.ID {
		t.Fatalf("decision %+v", decision)
	}
	wantRanks("after the tiebreak", 2, 1, 3)
	if _, err := adjust(e[0], competition.AdjustmentTiebreak, 0); !errors.Is(err, competition.ErrNotTied) {
		t.Fatalf("a tie already decided: %v", err)
	}

	// A penalty takes the winner behind the third; the decision has nothing
	// to decide any more.
	penalty, err := adjust(e[1], competition.AdjustmentPenalty, 20.5)
	if err != nil || penalty.Points == nil || *penalty.Points != pts(20.5) {
		t.Fatalf("penalty %+v %v", penalty, err)
	}
	wantRanks("after the penalty", 1, 3, 2)
	if _, err := adjust(e[1], competition.AdjustmentBonus, 5); err != nil {
		t.Fatal(err)
	}
	board, err := f.svc.Leaderboard(ctx, agcLeader, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	last := board.Rows[2]
	if last.EntrantID != e[1] || *last.Score != pts(44.5) || last.Adjustments == nil || *last.Adjustments != pts(-15.5) || last.EntryID == nil {
		t.Errorf("adjusted row %+v", last)
	}
	if board.Rows[0].Adjustments != nil {
		t.Errorf("a row without adjustments says %v", *board.Rows[0].Adjustments)
	}
	// Correcting the score keeps the adjustments on it.
	if _, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: e[1], ReplacesID: last.EntryID, Points: pts(80), Reason: "Yanlış"}); err != nil {
		t.Fatal(err)
	}
	wantRanks("after the correction", 2, 1, 3)

	// Revoked, it no longer counts; the row stays, with who and why.
	revoked, err := f.svc.RevokeAdjustment(ctx, ykMember, c.ID, penalty.ID, "İtiraz haklı")
	if err != nil || revoked.RevokedAt == nil || revoked.RevokeReason != "İtiraz haklı" || revoked.RevokedBasis != "privileged" || revoked.Basis != "leader" {
		t.Fatalf("revoked %+v %v", revoked, err)
	}
	if _, err := f.svc.RevokeAdjustment(ctx, ykMember, c.ID, penalty.ID, "Yine"); !errors.Is(err, competition.ErrConflict) {
		t.Errorf("revoked twice: %v", err)
	}
	if _, err := f.svc.RevokeAdjustment(ctx, ykMember, c.ID, uuid.New(), "Yok"); !errors.Is(err, competition.ErrNotFound) {
		t.Errorf("an unknown adjustment: %v", err)
	}
	board, err = f.svc.Leaderboard(ctx, agcLeader, c.ID)
	if err != nil || *board.Rows[0].Score != pts(85) || *board.Rows[0].Adjustments != pts(5) {
		t.Errorf("after the revocation %+v %v", board.Rows, err)
	}
	list, err := f.svc.Adjustments(ctx, agcLeader, c.ID)
	if err != nil || len(list) != 3 || list[0].ID != decision.ID || list[1].RevokedAt == nil {
		t.Errorf("list %+v %v", list, err)
	}

	// Another Competition's adjustment is not found here.
	other := f.create(t)
	if _, err := f.svc.RevokeAdjustment(ctx, ykMember, other.ID, decision.ID, "Başka"); !errors.Is(err, competition.ErrNotFound) {
		t.Errorf("through another competition: %v", err)
	}
	// A cancelled one takes neither.
	if _, err := f.svc.Cancel(ctx, agcLeader, c.ID, "İptal"); err != nil {
		t.Fatal(err)
	}
	if _, err := adjust(e[0], competition.AdjustmentBonus, 1); !errors.Is(err, competition.ErrStatus) {
		t.Errorf("adjust a cancelled competition: %v", err)
	}
	if _, err := f.svc.RevokeAdjustment(ctx, agcLeader, c.ID, decision.ID, "Geç"); !errors.Is(err, competition.ErrStatus) {
		t.Errorf("revoke in a cancelled competition: %v", err)
	}
}

func TestServiceAdjustmentOfAnUnscoredEntrantWaits(t *testing.T) {
	t.Parallel()
	f := newFixture(t, memoryStore)
	ctx := t.Context()
	c := f.create(t)
	added, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{f.guest(t, "Ada", "Lovelace").ID})
	if err != nil {
		t.Fatal(err)
	}
	bonus := pts(10)
	if _, err := f.svc.Adjust(ctx, agcLeader, c.ID, competition.AdjustmentInput{EntrantID: added[0].ID, Kind: competition.AdjustmentBonus, Points: &bonus, Reason: "Ek görev"}); err != nil {
		t.Fatal(err)
	}
	row := func() competition.LeaderboardRow {
		t.Helper()
		board, err := f.svc.Leaderboard(ctx, agcLeader, c.ID)
		if err != nil || len(board.Rows) != 1 {
			t.Fatalf("board %+v %v", board, err)
		}
		return board.Rows[0]
	}
	if got := row(); got.Rank != nil || got.Score != nil || got.Adjustments == nil || *got.Adjustments != bonus {
		t.Errorf("without a score %+v", got)
	}
	if _, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: added[0].ID, Points: pts(30)}); err != nil {
		t.Fatal(err)
	}
	if got := row(); got.Score == nil || *got.Score != pts(40) {
		t.Errorf("with a score %+v", got)
	}
}

func TestServiceRefusesABadAdjustment(t *testing.T) {
	t.Parallel()
	f := newFixture(t, memoryStore)
	c, e := f.scoredEntrants(t, 60, 60)
	ten, zero, minus, stage := pts(10), pts(0), pts(-1), uuid.New()
	for name, tc := range map[string]struct {
		in   competition.AdjustmentInput
		want error
	}{
		"kind":              {competition.AdjustmentInput{Kind: "hint", Points: &ten, Reason: "x"}, competition.ErrAdjustmentKind},
		"no points":         {competition.AdjustmentInput{Kind: "penalty", Reason: "x"}, competition.ErrAdjustmentPoints},
		"zero":              {competition.AdjustmentInput{Kind: "penalty", Points: &zero, Reason: "x"}, competition.ErrAdjustmentPoints},
		"below zero":        {competition.AdjustmentInput{Kind: "bonus", Points: &minus, Reason: "x"}, competition.ErrAdjustmentPoints},
		"tiebreak points":   {competition.AdjustmentInput{Kind: "tiebreak", Points: &ten, Reason: "x"}, competition.ErrTiebreakPoints},
		"no reason":         {competition.AdjustmentInput{Kind: "bonus", Points: &ten, Reason: "  "}, competition.ErrReasonRequired},
		"too long a reason": {competition.AdjustmentInput{Kind: "bonus", Points: &ten, Reason: strings.Repeat("ş", competition.MaxReasonRunes+1)}, competition.ErrReasonTooLong},
		"unknown stage":     {competition.AdjustmentInput{Kind: "bonus", Points: &ten, Reason: "x", StageID: &stage}, competition.ErrUnknownStage},
		"unknown entrant":   {competition.AdjustmentInput{EntrantID: uuid.New(), Kind: "bonus", Points: &ten, Reason: "x"}, competition.ErrUnknownEntrant},
	} {
		if tc.in.EntrantID == uuid.Nil {
			tc.in.EntrantID = e[0]
		}
		if _, err := f.svc.Adjust(t.Context(), agcLeader, c.ID, tc.in); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	if list, err := f.svc.Adjustments(t.Context(), agcLeader, c.ID); err != nil || len(list) != 0 {
		t.Errorf("refused adjustments written: %+v %v", list, err)
	}
}

// Nobody adjusts their own Entrant, nor takes back a decision that put it
// behind; a member of the Team without its setting adjusts nobody.
func TestServiceAdjustmentsAreNotOnesOwn(t *testing.T) {
	t.Parallel()
	f := newFixture(t, memoryStore)
	ctx := t.Context()
	c := f.create(t)
	mine, rival := f.registered(t, "Ayşe", "Işık"), f.guest(t, "Ada", "Lovelace")
	added, err := f.svc.AddEntrants(ctx, ykMember, c.ID, []uuid.UUID{mine.ID, rival.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range added {
		if _, err := f.svc.SetScore(ctx, ykMember, c.ID, competition.ScoreInput{EntrantID: e.ID, Points: pts(60)}); err != nil {
			t.Fatal(err)
		}
	}
	leader := authz.Principal{ID: mine.OwnerID.String(), Groups: agcLeader.Groups}
	ten := pts(10)
	bonus := competition.AdjustmentInput{EntrantID: added[0].ID, Kind: competition.AdjustmentBonus, Points: &ten, Reason: "x"}
	if _, err := f.svc.Adjust(ctx, leader, c.ID, bonus); !errors.Is(err, competition.ErrOwnEntrant) {
		t.Errorf("own bonus: %v", err)
	}
	if _, err := f.svc.Adjust(ctx, leader, c.ID, competition.AdjustmentInput{EntrantID: added[0].ID, Kind: competition.AdjustmentTiebreak, Reason: "x"}); !errors.Is(err, competition.ErrOwnEntrant) {
		t.Errorf("own tiebreak: %v", err)
	}
	lost, err := f.svc.Adjust(ctx, ykMember, c.ID, competition.AdjustmentInput{EntrantID: added[1].ID, Kind: competition.AdjustmentTiebreak, Reason: "Ani ölüm turu"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.RevokeAdjustment(ctx, leader, c.ID, lost.ID, "x"); !errors.Is(err, competition.ErrOwnEntrant) {
		t.Errorf("taking back the decision one lost: %v", err)
	}
	if _, err := f.svc.Adjust(ctx, agcMember, c.ID, bonus); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("a member's bonus: %v", err)
	}
	if _, err := f.svc.RevokeAdjustment(ctx, agcMember, c.ID, lost.ID, "x"); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("a member's revocation: %v", err)
	}
	if _, err := f.svc.Adjustments(ctx, agcMember, c.ID); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("a member's list: %v", err)
	}
}

// Two organizers deciding the same tie for different Entrants at once: one
// decision lands, the other finds the tie already decided.
func TestPostgresConcurrentTiebreaksOneWins(t *testing.T) {
	f, _ := postgresFixture(t)
	c, e := f.scoredEntrants(t, 60, 60)
	errs := make([]error, 8)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() {
			_, errs[i] = f.svc.Adjust(t.Context(), ykMember, c.ID, competition.AdjustmentInput{
				EntrantID: e[i%2], Kind: competition.AdjustmentTiebreak, Reason: "Ani ölüm turu",
			})
		})
	}
	wg.Wait()
	written := 0
	for i, err := range errs {
		switch {
		case err == nil:
			written++
		case !errors.Is(err, competition.ErrNotTied):
			t.Errorf("write %d: %v", i, err)
		}
	}
	if written != 1 {
		t.Errorf("%d decisions written, want 1", written)
	}
	if got := f.ranks(t, c, e); slices.Equal(got, []int{1, 1}) {
		t.Errorf("still tied: %v", got)
	}
}
