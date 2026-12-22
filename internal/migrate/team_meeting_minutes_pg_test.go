package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	teamMeetingMinutesVersion = "20261222180000"
	teamMeetingMinutesDown    = teamMeetingMinutesVersion + "_team_meeting_minutes.down.sql"
)

// A team meeting's minutes (docs/team-workspace.md "Minutes"): the up
// migration runs again over itself; the text is bounded; down refuses while
// minutes are kept and drops the table once it is empty; up again.
func TestTeamMeetingMinutesMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	again := func(present bool) {
		t.Helper()
		var got bool
		if err := pool.QueryRow(ctx, `SELECT to_regclass('public.team_meeting_minutes') IS NOT NULL`).Scan(&got); err != nil || got != present {
			t.Fatalf("the table is there: %v (%v), want %v", got, err, present)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+teamMeetingMinutesVersion); err != nil {
			t.Fatal(err)
		}
		if err := migrate.Apply(ctx, pool); err != nil {
			t.Fatal(err)
		}
		if !recorded(t, pool, teamMeetingMinutesVersion) {
			t.Fatal("not recorded")
		}
	}
	again(true)
	if _, err := pool.Exec(ctx, `INSERT INTO team_meetings (id, team_group_id, title, starts_at, ends_at)
		VALUES ('00000000-0000-0000-0000-0000000000b1', gen_random_uuid(), 'Haftalık', now(), now() + interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	insert := `INSERT INTO team_meeting_minutes (meeting_id, notes, decisions) VALUES ('00000000-0000-0000-0000-0000000000b1', $1, $2)`
	for name, args := range map[string][]any{
		"team_meeting_minutes_notes_check":     {strings.Repeat("ş", 20001), []string{}},
		"team_meeting_minutes_decisions_check": {"", make([]string, 51)},
	} {
		if _, err := pool.Exec(ctx, insert, args...); err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := pool.Exec(ctx, insert, "not", []string{"karar"}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, readDown(t, teamMeetingMinutesDown)); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("down with minutes kept: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM team_meetings`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, readDown(t, teamMeetingMinutesDown)); err != nil {
		t.Fatal(err)
	}
	again(false)
}
