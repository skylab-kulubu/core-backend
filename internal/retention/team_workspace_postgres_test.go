package retention_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/retention"
)

// The team workspace's rules (ADR 0096 and
// ADR-0062): an absence notice goes 30 days after its meeting, a
// manager's change a year after it, a wrong code a day after it, and a
// person's attendance row loses the person once two Seasons after the
// meeting's have ended; the row stays as a count. The dry run counts what
// apply then changes; a second apply finds nothing.
func TestTeamWorkspaceRules(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	day := 24 * time.Hour
	at := func(ago time.Duration) time.Time { return testNow.Add(-ago) }
	// The meeting's Season ended two years ago; two Seasons began after it
	// and both ended; the current one has no end. An archived one ended
	// too but counts for nothing.
	old, next, after, current, archived := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	season := func(id uuid.UUID, start time.Time, end *time.Time) {
		exec(t, pool, `INSERT INTO seasons (id, name, start_date, end_date) VALUES ($1, $2, $3, $4)`, id, id.String(), start, end)
	}
	end := func(ago time.Duration) *time.Time { e := at(ago); return &e }
	season(old, at(3*365*day), end(2*365*day))
	season(next, at(2*365*day-60*day), end(365*day))
	season(after, at(300*day), end(30*day))
	season(current, at(25*day), nil)
	exec(t, pool, `INSERT INTO seasons (id, name, start_date, end_date, archived_at) VALUES ($1, 'gone', $2, $3, $3)`,
		archived, at(400*day), at(100*day))
	team := uuid.New()
	meeting := func(season *uuid.UUID, starts time.Time) uuid.UUID {
		t.Helper()
		id := uuid.New()
		exec(t, pool, `INSERT INTO team_meetings (id, team_group_id, season_id, title, starts_at, ends_at, status, opened_at, code_secret, closed_at)
			VALUES ($1, $2, $3, 'Haftalık', $4::timestamptz, $4::timestamptz + interval '1 hour', 'closed', $4::timestamptz, '\x00', $4::timestamptz + interval '2 hours')`, id, team, season, starts)
		return id
	}
	inOld := meeting(&old, at(2*365*day+30*day))
	// No Season: counted from its start; one Season began after it and
	// ended, the current one has not.
	noSeason := meeting(nil, at(500*day))
	recent := meeting(&current, at(10*day))
	person := uuid.New()
	row := func(meetingID uuid.UUID) uuid.UUID {
		id := uuid.New()
		exec(t, pool, `INSERT INTO team_meeting_attendance (id, meeting_id, user_id, status, source, marked_by, marked_at)
			VALUES ($1, $2, $3, 'present', 'code', $3, now())`, id, meetingID, person)
		return id
	}
	oldRow, noSeasonRow, recentRow := row(inOld), row(noSeason), row(recent)
	exec(t, pool, `INSERT INTO team_absence_notices (meeting_id, user_id, note, created_at, updated_at) VALUES
		($1, $3, 'sınav', now(), now()), ($2, $3, 'yol', now(), now())`, inOld, recent, person)
	exec(t, pool, `INSERT INTO team_meeting_attendance_changes (id, meeting_id, user_id, old_status, new_status, changed_by, basis, changed_at) VALUES
		($1, $3, $4, NULL, 'present', $4, 'leader', $5), ($2, $3, $4, 'absent', 'late', $4, 'leader', $6)`,
		uuid.New(), uuid.New(), recent, person, at(366*day), at(10*day))
	// Wrong codes: one two days old goes, one of an hour ago stays. The
	// rule deletes whatever TEAM_WORKSPACE says (no workspace runs here).
	exec(t, pool, `INSERT INTO team_checkin_failures (user_id, failed_at) VALUES ($1, $2), ($1, $3)`, person, at(2*day), at(time.Hour))

	// A repeated request is told from a new one for 30 days.
	for ago, hash := range map[time.Duration]string{31 * day: strings.Repeat("a", 64), 29 * day: strings.Repeat("b", 64)} {
		exec(t, pool, `INSERT INTO team_action_item_requests (meeting_id, user_id, request_hash, body_hash, task_id, created_at)
			VALUES ($1, $2, $3, $3, $4, $5)`, recent, person, hash, uuid.New(), at(ago))
	}

	now := testNow
	s := sweeper(pool, dryRunConfig(), &now, nil)
	only := func(mode retention.Mode, rule string) retention.RuleResult {
		t.Helper()
		report, err := s.Run(ctx, retention.RunOptions{Mode: mode, Trigger: retention.TriggerCLI, Rule: rule})
		if err != nil || report.Status != retention.RunOK {
			t.Fatalf("%s %s: %v %+v", mode, rule, err, report)
		}
		return results(report)[rule]
	}
	for rule, n := range map[string]int64{"team_absence_notes": 1, "team_attendance_changes_age": 1, "team_attendance_people": 1, "team_checkin_failures_age": 1, "team_action_item_requests_age": 1} {
		if r := only(retention.ModeDryRun, rule); r.Matched != n || r.Changed != 0 {
			t.Fatalf("%s dry run %+v", rule, r)
		}
		if r := only(retention.ModeApply, rule); r.Matched != n || r.Changed != n {
			t.Fatalf("%s apply %+v", rule, r)
		}
		if r := only(retention.ModeApply, rule); r.Matched != 0 {
			t.Fatalf("%s second apply %+v", rule, r)
		}
	}
	for id, want := range map[uuid.UUID]bool{oldRow: false, noSeasonRow: true, recentRow: true} {
		if named := scalar[bool](t, pool, `SELECT user_id IS NOT NULL AND person_removed_at IS NULL FROM team_meeting_attendance WHERE id = $1 AND (user_id IS NULL) = (person_removed_at IS NOT NULL)`, id); named != want {
			t.Errorf("row %s named %v, want %v", id, named, want)
		}
	}
	if got := scalar[int](t, pool, `SELECT count(*) FROM team_meeting_attendance`); got != 3 {
		t.Fatalf("%d attendance rows: a row was deleted", got)
	}
	if got := scalar[string](t, pool, `SELECT string_agg(note, ',') FROM team_absence_notices`); got != "yol" {
		t.Fatalf("notices left %q", got)
	}
	if got := scalar[string](t, pool, `SELECT string_agg(new_status, ',') FROM team_meeting_attendance_changes`); got != "late" {
		t.Fatalf("changes left %q", got)
	}
	if got := scalar[int](t, pool, `SELECT count(*) FROM team_checkin_failures WHERE failed_at = $1`, at(time.Hour)); got != 1 {
		t.Fatalf("the recent wrong code: %d rows", got)
	}
	if got := scalar[int](t, pool, `SELECT count(*) FROM team_checkin_failures`); got != 1 {
		t.Fatalf("%d wrong code rows left", got)
	}
	if got := scalar[string](t, pool, `SELECT string_agg(left(request_hash, 1), ',') FROM team_action_item_requests`); got != "b" {
		t.Fatalf("requests left %q", got)
	}
}
