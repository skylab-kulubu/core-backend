package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	teamMeetingAttendanceVersion = "20261201130000"
	teamMeetingAttendanceDown    = teamMeetingAttendanceVersion + "_team_meeting_attendance.down.sql"
)

// A team meeting's attendance (docs/team-workspace.md "Attendance"): the
// up migration runs again over itself; one named row per person, as many
// anonymous ones as there are; an open meeting holds its secret; down
// refuses while attendance is kept and drops it once empty; up again.
func TestTeamMeetingAttendanceMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	present := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `
			SELECT (SELECT count(*) FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'team_meetings'
				AND column_name IN ('opened_at', 'opened_by', 'closed_at', 'closed_by', 'code_secret'))
			+ (to_regclass('public.team_meeting_attendance') IS NOT NULL)::int + (to_regclass('public.team_meeting_attendance_changes') IS NOT NULL)::int
			+ (to_regclass('public.team_absence_notices') IS NOT NULL)::int + (to_regclass('public.team_checkin_failures') IS NOT NULL)::int`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := present(); n != 9 {
		t.Fatalf("%d of 9", n)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+teamMeetingAttendanceVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if !recorded(t, pool, teamMeetingAttendanceVersion) {
		t.Fatal("not recorded")
	}
	meeting := "00000000-0000-0000-0000-0000000000b1"
	if _, err := pool.Exec(ctx, `INSERT INTO team_meetings (id, team_group_id, title, starts_at, ends_at)
		VALUES ($1, gen_random_uuid(), 'Haftalık', now(), now() + interval '1 hour')`, meeting); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE team_meetings SET status = 'open' WHERE id = $1`, meeting); err == nil || !strings.Contains(err.Error(), "team_meetings_attendance_check") {
		t.Fatalf("open without a secret: %v", err)
	}
	insert := `INSERT INTO team_meeting_attendance (id, meeting_id, user_id, status, source, marked_at) VALUES (gen_random_uuid(), $1, $2, 'present', 'code', now())`
	if _, err := pool.Exec(ctx, insert, meeting, "00000000-0000-0000-0000-0000000000c1"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, insert, meeting, "00000000-0000-0000-0000-0000000000c1"); err == nil || !strings.Contains(err.Error(), "team_meeting_attendance_person_idx") {
		t.Fatalf("a second row of the person: %v", err)
	}
	for range 2 {
		if _, err := pool.Exec(ctx, insert, meeting, nil); err != nil {
			t.Fatalf("an anonymous row: %v", err)
		}
	}
	if _, err := pool.Exec(ctx, readDown(t, teamMeetingAttendanceDown)); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("down with attendance kept: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM team_meeting_attendance`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, readDown(t, teamMeetingAttendanceDown)); err != nil {
		t.Fatal(err)
	}
	if n := present(); n != 0 {
		t.Fatalf("after down: %d left", n)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+teamMeetingAttendanceVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if n := present(); n != 9 {
		t.Fatalf("up again: %d of 9", n)
	}
}
