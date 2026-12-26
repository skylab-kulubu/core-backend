package competition_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
)

func TestServiceTiebreakLapsesForANewcomer(t *testing.T) {
	t.Parallel()
	runTiebreakLapses(t, newFixture(t, memoryStore))
}

func TestPostgresTiebreakLapsesForANewcomer(t *testing.T) {
	f, _ := postgresFixture(t)
	runTiebreakLapses(t, f)
}

func TestServiceTiebreakHoldsForWhoIsLeft(t *testing.T) {
	t.Parallel()
	runTiebreakHolds(t, newFixture(t, memoryStore))
}

func TestPostgresTiebreakHoldsForWhoIsLeft(t *testing.T) {
	f, _ := postgresFixture(t)
	runTiebreakHolds(t, f)
}

func TestServicePublishedResultOutlivesALapsedTiebreak(t *testing.T) {
	t.Parallel()
	runPublishedLapse(t, newFixture(t, memoryStore))
}

func TestPostgresPublishedResultOutlivesALapsedTiebreak(t *testing.T) {
	f, _ := postgresFixture(t)
	runPublishedLapse(t, f)
}

// decide writes a tiebreak for the Entrant over whoever it is tied with.
func (f fixture) decide(t *testing.T, c competition.Competition, entrant uuid.UUID, key string) competition.Adjustment {
	t.Helper()
	a, err := f.svc.Adjust(t.Context(), agcLeader, c.ID, competition.AdjustmentInput{
		EntrantID: entrant, Kind: competition.AdjustmentTiebreak, Reason: "Ani ölüm turu", RequestKey: key,
	})
	if err != nil {
		t.Fatal(err)
	}
	if a.Lapsed == nil || *a.Lapsed {
		t.Fatalf("a new decision has lapsed: %+v", a)
	}
	return a
}

func (f fixture) bonus(t *testing.T, c competition.Competition, entrant uuid.UUID, points float64) competition.Adjustment {
	t.Helper()
	p := pts(points)
	a, err := f.svc.Adjust(t.Context(), agcLeader, c.ID, competition.AdjustmentInput{EntrantID: entrant, Kind: competition.AdjustmentBonus, Points: &p, Reason: "Ek görev"})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// wantTie checks the ranks, the Entrants whose tie has to be decided again and
// the tiebreaks that no longer count.
func (f fixture) wantTie(t *testing.T, step string, c competition.Competition, e []uuid.UUID, ranks []int, reopened []uuid.UUID, lapsed ...uuid.UUID) {
	t.Helper()
	if got := f.ranks(t, c, e); !slices.Equal(got, ranks) {
		t.Errorf("%s: ranks %v, want %v", step, got, ranks)
	}
	board, err := f.svc.Leaderboard(t.Context(), agcLeader, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range board.Rows {
		if row.TieReopened != slices.Contains(reopened, row.EntrantID) {
			t.Errorf("%s: %s tieReopened %v", step, row.DisplayName, row.TieReopened)
		}
	}
	list, err := f.svc.Adjustments(t.Context(), agcLeader, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list {
		if a.Lapsed == nil || *a.Lapsed != slices.Contains(lapsed, a.ID) {
			t.Errorf("%s: %s of %v has not lapsed as it should: %+v", step, a.Kind, a.EntrantID, a)
		}
	}
}

func runTiebreakLapses(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c, e := f.scoredEntrants(t, 60, 60, 60, 50)
	first := f.decide(t, c, e[1], "karar")
	second := f.decide(t, c, e[2], "")
	f.wantTie(t, "decided", c, e, []int{3, 1, 2, 4}, nil)

	// The fourth reaches the score: nobody is ahead of anybody by decisions
	// that were not about it, and the rows stay.
	mistake := f.bonus(t, c, e[3], 10)
	f.wantTie(t, "a newcomer", c, e, []int{1, 1, 1, 1}, e, first.ID, second.ID)
	again, err := f.svc.Adjust(ctx, agcLeader, c.ID, competition.AdjustmentInput{
		EntrantID: e[1], Kind: competition.AdjustmentTiebreak, Reason: "Ani ölüm turu", RequestKey: "karar",
	})
	if err != nil || again.ID != first.ID || again.Lapsed == nil || !*again.Lapsed || again.RevokedAt != nil {
		t.Errorf("the first decision's request again %+v %v", again, err)
	}
	if got := warned(f.preview(t, c.ID), competition.WarningSharedRanks); len(got) != 4 {
		t.Errorf("the preview warns of %v", got)
	}

	// A score that was a mistake takes nothing away.
	if _, err := f.svc.RevokeAdjustment(ctx, agcLeader, c.ID, mistake.ID, "Yanlış kişi"); err != nil {
		t.Fatal(err)
	}
	f.wantTie(t, "the newcomer's score taken back", c, e, []int{3, 1, 2, 4}, nil)

	// Decided again, the old decisions are over also once the newcomer is.
	f.bonus(t, c, e[3], 10)
	third := f.decide(t, c, e[3], "")
	if len(third.AheadOf) != 3 {
		t.Errorf("decided over %v", third.AheadOf)
	}
	f.wantTie(t, "the newcomer won", c, e, []int{2, 2, 2, 1}, e[:3], first.ID, second.ID)
	if _, err := f.svc.Withdraw(ctx, agcLeader, c.ID, e[3], "Hastalandı"); err != nil {
		t.Fatal(err)
	}
	f.wantTie(t, "and withdrew", c, e, []int{1, 1, 1, 0}, e[:3], first.ID, second.ID)
	f.decide(t, c, e[0], "")
	f.decide(t, c, e[2], "")
	f.wantTie(t, "decided anew", c, e, []int{1, 3, 2, 0}, nil, first.ID, second.ID)
}

func runTiebreakHolds(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c, e := f.scoredEntrants(t, 60, 60, 60)
	f.decide(t, c, e[1], "")
	f.decide(t, c, e[2], "")
	for name, tc := range map[string]struct {
		out  int
		want []int
	}{
		"the last":   {0, []int{0, 1, 2}},
		"the winner": {1, []int{2, 0, 1}},
		"the second": {2, []int{2, 1, 0}},
	} {
		if _, err := f.svc.Withdraw(ctx, agcLeader, c.ID, e[tc.out], "Hastalandı"); err != nil {
			t.Fatal(err)
		}
		f.wantTie(t, name+" withdrew", c, e, tc.want, nil)
		if _, err := f.svc.Reinstate(ctx, agcLeader, c.ID, e[tc.out], "İyileşti"); err != nil {
			t.Fatal(err)
		}
		f.wantTie(t, name+" is back", c, e, []int{3, 1, 2}, nil)
	}
	// By its score too.
	f.bonus(t, c, e[1], 5)
	f.wantTie(t, "the winner has more", c, e, []int{3, 1, 2}, nil)
}

// A published result stays as it is when a decision it was made with lapses,
// for the organizers and for the person; only a new version says otherwise.
func runPublishedLapse(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	winner, loser, newcomer := f.registered(t, "Ada", "Lovelace"), f.registered(t, "Linus", "Torvalds"), f.registered(t, "Grace", "Hopper")
	c := f.create(t)
	added, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{loser.ID, winner.ID, newcomer.ID})
	if err != nil {
		t.Fatal(err)
	}
	e := make([]uuid.UUID, len(added))
	for i, points := range []float64{60, 60, 50} {
		e[i] = added[i].ID
		if _, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: e[i], Points: pts(points)}); err != nil {
			t.Fatal(err)
		}
	}
	decision := f.decide(t, c, e[1], "")
	f.run(t, c)
	f.publish(t, c.ID, "")
	published := f.result(t, c.ID, 1)
	places := func(version int) []int {
		t.Helper()
		out := make([]int, len(e))
		for _, row := range f.result(t, c.ID, version).Rows {
			out[slices.Index(e, row.EntrantID)] = row.Rank
		}
		return out
	}
	mine := func() competition.MyResult {
		t.Helper()
		list, err := f.svc.Mine(ctx, authz.Principal{ID: loser.OwnerID.String()})
		if err != nil || len(list) != 1 || list[0].Result == nil {
			t.Fatalf("mine %+v %v", list, err)
		}
		return *list[0].Result
	}
	before := mine()
	if got := places(1); !slices.Equal(got, []int{2, 1, 3}) || before.Rank != 2 {
		t.Fatalf("published places %v, the loser's %+v", got, before)
	}

	f.bonus(t, c, e[2], 10)
	f.wantTie(t, "after the publication", c, e, []int{1, 1, 1}, e, decision.ID)
	if got := f.result(t, c.ID, 1); !reflect.DeepEqual(got, published) {
		t.Errorf("the published version changed: %+v, was %+v", got, published)
	}
	if got := mine(); got != before {
		t.Errorf("the person's result changed: %+v, was %+v", got, before)
	}
	versions, err := f.svc.Results(ctx, agcLeader, c.ID)
	if err != nil || len(versions) != 1 {
		t.Errorf("versions %+v %v", versions, err)
	}
	if got := f.get(t, c.ID); !got.UnpublishedChanges || got.LatestResult == nil || got.LatestResult.Version != 1 {
		t.Errorf("the organizer is not told of the change: %+v", got)
	}

	f.publish(t, c.ID, "Eşitlik yeniden açıldı")
	if first, second := places(1), places(2); !slices.Equal(first, []int{2, 1, 3}) || !slices.Equal(second, []int{1, 1, 1}) {
		t.Errorf("versions say %v and %v", first, second)
	}
}
