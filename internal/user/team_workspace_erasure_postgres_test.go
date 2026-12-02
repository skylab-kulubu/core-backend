package user_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Account erasure in the team workspace (docs/team-workspace.md, ADR 0096
// karar 15): the person's absence notices and wrong code records go; their
// attendance rows stay as counts without them; every record they wrote
// forgets them. Another person's rows stay as they are.
func TestAnonymizationEmptiesTheTeamWorkspace(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	users := user.NewPostgresStore(pool)
	person, other := uuid.New(), uuid.New()
	for id, email := range map[uuid.UUID]string{person: "kisi@example.test", other: "baska@example.test"} {
		if _, _, err := user.NewService(users).Ensure(ctx, id, user.Profile{Email: email}); err != nil {
			t.Fatal(err)
		}
	}
	series, meeting := uuid.New(), uuid.New()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO team_meeting_series (id, team_group_id, title, weekday, start_time, duration_minutes, starts_on, created_by, updated_by, archived_by, archived_at)
			VALUES ($1, gen_random_uuid(), 'Haftalık', 2, '18:00', 90, '2026-12-01', $2, $2, $2, now())`, []any{series, person}},
		{`INSERT INTO team_meetings (id, team_group_id, series_id, occurrence_date, title, starts_at, ends_at, status, created_by, updated_by,
				opened_at, opened_by, code_secret, closed_at, closed_by)
			VALUES ($1, gen_random_uuid(), $2, '2026-12-01', 'Haftalık', now(), now() + interval '1 hour', 'closed', $3, $3, now(), $3, '\x01', now(), $3)`,
			[]any{meeting, series, person}},
		{`INSERT INTO team_meeting_attendance (id, meeting_id, user_id, status, source, marked_by, marked_at) VALUES
			(gen_random_uuid(), $1, $2, 'present', 'code', $2, now()),
			(gen_random_uuid(), $1, $3, 'late', 'manual', $2, now())`, []any{meeting, person, other}},
		{`INSERT INTO team_meeting_attendance_changes (id, meeting_id, user_id, old_status, new_status, changed_by, basis, changed_at) VALUES
			(gen_random_uuid(), $1, $3, 'absent', 'late', $2, 'leader', now()),
			(gen_random_uuid(), $1, $2, NULL, 'present', $3, 'leader', now())`, []any{meeting, person, other}},
		{`INSERT INTO team_absence_notices (meeting_id, user_id, note, created_at, updated_at) VALUES ($1, $2, 'yol', now(), now()), ($1, $3, 'sınav', now(), now())`,
			[]any{meeting, person, other}},
		{`INSERT INTO team_checkin_failures (user_id, failed_at) VALUES ($1, now()), ($2, now())`, []any{person, other}},
	} {
		if _, err := pool.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := users.RequestDeletion(ctx, person, nil); err != nil {
		t.Fatal(err)
	}
	if err := users.AnonymizeAccount(ctx, person, time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}
	var named, rows, notices, failures, changesNamed, actors int
	if err := pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM team_meeting_attendance WHERE user_id = $1 OR marked_by = $1)
		     + (SELECT count(*) FROM team_meeting_attendance_changes WHERE user_id = $1 OR changed_by = $1),
		       (SELECT count(*) FROM team_meeting_attendance),
		       (SELECT count(*) FROM team_absence_notices),
		       (SELECT count(*) FROM team_checkin_failures),
		       (SELECT count(*) FROM team_meeting_attendance_changes WHERE user_id = $2),
		       (SELECT count(*) FROM team_meeting_series WHERE created_by = $1 OR updated_by = $1 OR archived_by = $1)
		     + (SELECT count(*) FROM team_meetings WHERE created_by = $1 OR updated_by = $1 OR opened_by = $1 OR closed_by = $1)`,
		person, other).Scan(&named, &rows, &notices, &failures, &changesNamed, &actors); err != nil {
		t.Fatal(err)
	}
	if named != 0 || rows != 2 || notices != 1 || failures != 1 || changesNamed != 1 || actors != 0 {
		t.Fatalf("named %d rows %d notices %d failures %d other's changes %d actors %d", named, rows, notices, failures, changesNamed, actors)
	}
}
