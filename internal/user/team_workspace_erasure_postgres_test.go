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

// Account erasure in the team workspace (docs/team-workspace.md, ADR
// 0096): the person's absence notices and wrong code records go; their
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

// Account erasure in team tasks (ADR 0096): the person's
// submissions (with their files' links: the Media are detached), the
// conversation under their assignment, every entry they wrote elsewhere
// and their naming in a task go; their assignment stays as a count
// without them; every record they wrote forgets them. Another person's
// assignment, submission and own words stay.
func TestAnonymizationEmptiesTheTeamTasks(t *testing.T) {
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
	task, mine, theirs, mySub, theirSub, file := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO team_tasks (id, team_group_id, title, due_at, submission_type, status, published_at, created_by, updated_by, archived_by, archived_at, created_at, updated_at)
			VALUES ($1, gen_random_uuid(), 'Ödev', now(), 'file', 'published', now(), $2, $2, $2, now(), now(), now())`, []any{task, person}},
		{`INSERT INTO team_task_people (task_id, user_id) VALUES ($1, $2), ($1, $3)`, []any{task, person, other}},
		{`INSERT INTO team_task_assignments (id, task_id, user_id, status, reviewed_by, updated_by, created_at, updated_at) VALUES
			($1, $3, $4, 'accepted', $5, $5, now(), now()), ($2, $3, $5, 'accepted', $4, $4, now(), now())`, []any{mine, theirs, task, person, other}},
		{`INSERT INTO team_task_submissions (id, assignment_id, version, kind, body, late, submitted_at) VALUES
			($1, $3, 1, 'file', 'benim notum', false, now()), ($2, $4, 1, 'file', 'onun notu', false, now())`, []any{mySub, theirSub, mine, theirs}},
		{`INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status, uploaded_by)
			VALUES ($1, 'odev.pdf', 'application/pdf', $2, 8, 'FILE', 'team_submission', 'pending', $3)`, []any{file, "files/" + file.String(), person}},
		{`INSERT INTO team_task_submission_files (submission_id, media_id, position) VALUES ($1, $2, 0)`, []any{mySub, file}},
		{`INSERT INTO team_task_comments (id, assignment_id, author_id, body, created_at) VALUES
			(gen_random_uuid(), $1, $2, 'benim sorum', now()), (gen_random_uuid(), $1, $3, 'cevap', now()),
			(gen_random_uuid(), $4, $2, 'yorumum', now()), (gen_random_uuid(), $4, $3, 'kendi notu', now())`, []any{mine, person, other, theirs}},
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
	var named, assignments, submissions, comments, people, actors int
	var status string
	if err := pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM team_task_assignments WHERE user_id = $1 OR reviewed_by = $1 OR updated_by = $1)
		     + (SELECT count(*) FROM team_task_comments WHERE author_id = $1)
		     + (SELECT count(*) FROM team_task_people WHERE user_id = $1),
		       (SELECT count(*) FROM team_task_assignments),
		       (SELECT count(*) FROM team_task_submissions),
		       (SELECT count(*) FROM team_task_comments),
		       (SELECT count(*) FROM team_task_people),
		       (SELECT count(*) FROM team_tasks WHERE created_by = $1 OR updated_by = $1 OR archived_by = $1),
		       (SELECT status FROM media WHERE id = $2)`, person, file).
		Scan(&named, &assignments, &submissions, &comments, &people, &actors, &status); err != nil {
		t.Fatal(err)
	}
	// Left: both assignments (one without a person), the other's
	// submission, the other's own entry in their thread, their naming.
	if named != 0 || assignments != 2 || submissions != 1 || comments != 1 || people != 1 || actors != 0 || status != "detached" {
		t.Fatalf("named %d assignments %d submissions %d comments %d people %d actors %d file %s",
			named, assignments, submissions, comments, people, actors, status)
	}
	var theirStatus string
	if err := pool.QueryRow(ctx, `SELECT status FROM team_task_assignments WHERE id = $1 AND user_id = $2`, theirs, other).Scan(&theirStatus); err != nil || theirStatus != "accepted" {
		t.Fatalf("the other's assignment: %s %v", theirStatus, err)
	}
}

// Account erasure in the Teams' status updates: an update stays without who
// wrote it; a note that names the person, or holds an address of theirs, is
// emptied whoever wrote it, and one that names somebody else stays.
func TestAnonymizationEmptiesTheTeamStatusUpdates(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	users := user.NewPostgresStore(pool)
	person, other := uuid.New(), uuid.New()
	for id, profile := range map[uuid.UUID]user.Profile{
		person: {Email: "kisi@example.test", FirstName: "Işıl", LastName: "Kaya"},
		other:  {Email: "baska@example.test", FirstName: "Deniz", LastName: "Ak"},
	} {
		if _, _, err := user.NewService(users).Ensure(ctx, id, profile); err != nil {
			t.Fatal(err)
		}
	}
	for note, by := range map[string]uuid.UUID{
		"Plan yolunda": person, "ISIL KAYA ayrıldı": other, "Yazışma: Kisi@Example.test": other, "Deniz Ak ile Işıl ders veriyor": other,
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO team_status_updates (id, team_group_id, status, note, written_by, written_at)
			VALUES (gen_random_uuid(), gen_random_uuid(), 'on_track', $1, $2, now())`, note, by); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := users.RequestDeletion(ctx, person, nil); err != nil {
		t.Fatal(err)
	}
	if err := users.AnonymizeAccount(ctx, person, time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := pool.QueryRow(ctx, `SELECT string_agg(note || '|' || CASE WHEN written_by IS NULL THEN '-' ELSE 'other' END, ', ' ORDER BY note COLLATE "C", written_by)
		FROM team_status_updates WHERE written_by IS DISTINCT FROM $1`, person).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "|other, |other, Deniz Ak ile Işıl ders veriyor|other, Plan yolunda|-"; got != want {
		t.Fatalf("%s, want %s", got, want)
	}
}
