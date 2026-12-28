package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	teamWorkspaceMeetingsVersion = "20261201120000"
	teamWorkspaceMeetingsDown    = teamWorkspaceMeetingsVersion + "_team_workspace_meetings.down.sql"
)

// The team workspace's meetings (docs/team-workspace.md): the up migration
// runs again over itself (its fingerprint records it); down refuses while a
// meeting is kept and drops the four tables once they are empty, and up
// makes them again.
func TestTeamWorkspaceMeetingsMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	tables := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `
			SELECT (to_regclass('public.team_meeting_series') IS NOT NULL)::int + (to_regclass('public.team_meeting_series_scope') IS NOT NULL)::int
				+ (to_regclass('public.team_meetings') IS NOT NULL)::int + (to_regclass('public.team_meeting_scope') IS NOT NULL)::int`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := tables(); n != 4 {
		t.Fatalf("%d tables", n)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+teamWorkspaceMeetingsVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if !recorded(t, pool, teamWorkspaceMeetingsVersion) {
		t.Fatal("not recorded")
	}

	// One meeting per series and day; a cancelled meeting carries when.
	if _, err := pool.Exec(ctx, `
		INSERT INTO team_meeting_series (id, team_group_id, title, weekday, start_time, duration_minutes, starts_on)
		VALUES ('00000000-0000-0000-0000-0000000000a1', gen_random_uuid(), 'Haftalık', 2, '18:00', 90, '2026-12-01')`); err != nil {
		t.Fatal(err)
	}
	insert := `INSERT INTO team_meetings (id, team_group_id, series_id, occurrence_date, title, starts_at, ends_at)
		VALUES (gen_random_uuid(), gen_random_uuid(), '00000000-0000-0000-0000-0000000000a1', '2026-12-01', 'Haftalık',
			'2026-12-01T15:00:00Z', '2026-12-01T16:30:00Z')`
	if _, err := pool.Exec(ctx, insert); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, insert); err == nil || !strings.Contains(err.Error(), "team_meetings_occurrence_idx") {
		t.Fatalf("a second meeting of the same day: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE team_meetings SET status = 'cancelled'`); err == nil || !strings.Contains(err.Error(), "team_meetings_cancelled_check") {
		t.Fatalf("cancelled without when: %v", err)
	}

	if _, err := pool.Exec(ctx, readDown(t, teamWorkspaceMeetingsDown)); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("down with meetings kept: %v", err)
	}
	if n := tables(); n != 4 {
		t.Fatalf("a refused down dropped tables: %d left", n)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM team_meetings; DELETE FROM team_meeting_series`); err != nil {
		t.Fatal(err)
	}
	// The minutes (20261222180000) and the attendance (20261201130000)
	// refer to the meetings: their downs go first, as a rollback runs them.
	if _, err := pool.Exec(ctx, readDown(t, teamMeetingMinutesDown)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, readDown(t, teamMeetingAttendanceDown)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, readDown(t, teamWorkspaceMeetingsDown)); err != nil {
		t.Fatal(err)
	}
	if n := tables(); n != 0 {
		t.Fatalf("after down: %d tables", n)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version IN (`+teamWorkspaceMeetingsVersion+`, `+teamMeetingAttendanceVersion+`, `+teamMeetingMinutesVersion+`, `+teamPersonRemovedVersion+`)`); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if n := tables(); n != 4 {
		t.Fatalf("up again: %d tables", n)
	}
}
