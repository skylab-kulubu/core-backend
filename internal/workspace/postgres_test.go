package workspace

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
)

// The series job plans from the series as it read it. An edit that
// committed meanwhile (its updated_at moved) brought the days to the new
// fields itself, so the job's stale plan makes nothing; a plan from the
// series as it stands now makes its days.
func TestMaterializeDropsAPlanOfAnEditedSeries(t *testing.T) {
	t.Parallel()
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	store := NewPostgresStore(pool)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	team, by := uuid.New(), uuid.New()
	created, err := store.CreateSeries(ctx, Series{
		ID: uuid.New(), TeamGroupID: team, Title: "Haftalık", Weekday: 2, StartTime: "18:00", DurationMinutes: 60,
		StartsOn: "2026-12-01", LeadersIncluded: true, CreatedBy: &by, CreatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	plan := func(s Series) []Meeting {
		var out []Meeting
		for _, o := range occurrences(s, now, now.Add(Horizon), now) {
			day := o.Day
			out = append(out, Meeting{ID: uuid.New(), TeamGroupID: team, OccurrenceDate: &day, Title: s.Title,
				StartsAt: o.StartsAt, EndsAt: o.EndsAt, LateAfterMinutes: DefaultLateAfter, LeadersIncluded: s.LeadersIncluded, CreatedAt: now})
		}
		return out
	}
	// The job read the series; an edit to Wednesday commits before the
	// job writes.
	stale := plan(created)
	edit := created
	edit.Weekday = 3
	edited, err := store.UpdateSeries(ctx, edit, plan(edit), by, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if made, err := store.Materialize(ctx, created, stale); err != nil || made != 0 {
		t.Fatalf("the stale plan made %d meetings (%v)", made, err)
	}
	all, err := store.ListMeetings(ctx, MeetingFilter{Teams: []uuid.UUID{team}})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if isoWeekday(m.StartsAt.In(Istanbul)) != 3 {
			t.Fatalf("a meeting of the old weekday: %+v", m)
		}
	}
	if len(all) != len(plan(edit)) {
		t.Fatalf("%d meetings, want the edit's %d", len(all), len(plan(edit)))
	}
	// A plan from the series as it stands makes nothing twice, and nothing
	// at all once the series is archived.
	if made, err := store.Materialize(ctx, edited, plan(edited)); err != nil || made != 0 {
		t.Fatalf("the current plan made %d meetings again (%v)", made, err)
	}
	if err := store.ArchiveSeries(ctx, team, edited.ID, by, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if made, err := store.Materialize(ctx, edited, plan(edited)); err != nil || made != 0 {
		t.Fatalf("an archived series made %d meetings (%v)", made, err)
	}
}
