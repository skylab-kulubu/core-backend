package membershipterm_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/membership"
	"github.com/skylab-kulubu/core-backend/internal/membershipterm"
	"github.com/skylab-kulubu/core-backend/internal/season"
)

// The club membership's days are on the same Season as the management terms'
// end, and neither moves the other: a longer or shorter membership year
// leaves every term where it ended, and new terms end where they did.
func TestAMembershipYearMovesNoTerm(t *testing.T) {
	f := newFixture(t, membershipterm.ModeApply)
	ctx := context.Background()
	by := uuid.New()
	if _, err := f.pool.Exec(ctx, `INSERT INTO users (id, email, first_name, last_name) VALUES ($1, 'yekta@example.test', 'Yekta', 'Test')`, by); err != nil {
		t.Fatal(err)
	}
	seasons := season.NewPostgresStore(f.pool)
	start := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	year, err := seasons.Create(ctx, season.Season{Name: "2026-2027", StartDate: &start, EndDate: &seasonEnd, Active: true})
	if err != nil {
		t.Fatal(err)
	}
	f.config.Seasons = seasons
	if f.svc, err = membershipterm.NewService(f.config); err != nil {
		t.Fatal(err)
	}
	f.svc.UseMemberships(f.identity)
	years := membership.NewPostgresStore(f.pool, f.clock)

	if run := f.run(t, membershipterm.ModeApply); run.Backfilled != 5 {
		t.Fatalf("the first run %+v", run)
	}
	for _, last := range []membership.Day{"2027-08-31", "2027-02-28"} {
		if _, _, err := years.SetYear(ctx, year.ID, membership.YearSettings{StartsOn: "2026-09-01", EndsOn: last, FeeKurus: 2000}, by); err != nil {
			t.Fatal(err)
		}
		if run := f.run(t, membershipterm.ModeApply); run.Backfilled != 0 || run.Dated != 0 || run.Ended != 0 || run.Expired != 0 || !run.SeasonFound {
			t.Fatalf("after a membership year to %s: %+v", last, run)
		}
		for _, term := range f.open(t) {
			if term.EndsAt == nil || !term.EndsAt.Equal(termEnd) {
				t.Fatalf("after a membership year to %s: %+v", last, term)
			}
		}
	}
	// A new Leader's term ends with the Season, not with the membership.
	if err := f.dir.AddMember(ctx, gWeblabL.String(), f.people.newcomer); err != nil {
		t.Fatal(err)
	}
	if run := f.run(t, membershipterm.ModeApply); run.Backfilled != 1 {
		t.Fatalf("the new Leader's run %+v", run)
	}
	if term := f.termOf(t, f.people.newcomer, gWeblabL); term.EndsAt == nil || !term.EndsAt.Equal(termEnd) {
		t.Fatalf("the new Leader's term %+v", term)
	}
}
