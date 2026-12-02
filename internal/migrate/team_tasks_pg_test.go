package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	teamTasksVersion = "20261202120000"
	teamTasksDown    = teamTasksVersion + "_team_tasks.down.sql"
)

// undoTeamTasks rolls back the team tasks migration, whose triggers use
// the Media attachments' function and whose role tables an older down
// replaces, so that an older down migration can run; applying again
// brings it back.
func undoTeamTasks(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), readDown(t, teamTasksDown)); err != nil {
		t.Fatalf("team tasks down: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `DELETE FROM schema_migrations WHERE version = `+teamTasksVersion); err != nil {
		t.Fatal(err)
	}
}

// A Team's tasks (docs/team-workspace.md "Tasks"): up runs again over
// itself; one named assignment per person, as many anonymous ones as
// there are; a submission's file is attached in the role team_submission
// and detached when its row goes; down refuses while a task is kept,
// drops it all once empty (the role tables lose only its rows); up again.
func TestTeamTasksMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	present := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT
			(to_regclass('public.team_tasks') IS NOT NULL)::int + (to_regclass('public.team_task_scope') IS NOT NULL)::int
			+ (to_regclass('public.team_task_people') IS NOT NULL)::int + (to_regclass('public.team_task_assignments') IS NOT NULL)::int
			+ (to_regclass('public.team_task_submissions') IS NOT NULL)::int + (to_regclass('public.team_task_submission_files') IS NOT NULL)::int
			+ (to_regclass('public.team_task_comments') IS NOT NULL)::int`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	fits := func() (role, legacy bool) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT media_purpose_fits_role('core', 'team_submission', 'team_submission'),
			media_purpose_fits_role('core', 'team_submission', 'legacy')`, pgx.QueryExecModeSimpleProtocol).Scan(&role, &legacy); err != nil {
			t.Fatal(err)
		}
		return role, legacy
	}
	if n := present(); n != 7 {
		t.Fatalf("%d of 7", n)
	}
	if role, legacy := fits(); !role || legacy {
		t.Fatalf("fits %v, legacy %v", role, legacy)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+teamTasksVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if !recorded(t, pool, teamTasksVersion) {
		t.Fatal("not recorded")
	}

	task, assignment, submission := uuid.New(), uuid.New(), uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO team_tasks (id, team_group_id, title, due_at, submission_type, status, published_at, created_at, updated_at)
		VALUES ($1, gen_random_uuid(), 'Ödev', now() + interval '1 day', 'file', 'published', NULL, now(), now())`, task); err == nil ||
		!strings.Contains(err.Error(), "team_tasks_status_check") {
		t.Fatalf("published without a time: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO team_tasks (id, team_group_id, title, due_at, submission_type, created_at, updated_at)
		VALUES ($1, gen_random_uuid(), 'Ödev', now() + interval '1 day', 'file', now(), now())`, task); err != nil {
		t.Fatal(err)
	}
	insert := `INSERT INTO team_task_assignments (id, task_id, user_id, created_at, updated_at) VALUES ($1, $2, $3, now(), now())`
	person := uuid.New()
	if _, err := pool.Exec(ctx, insert, assignment, task, person); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, insert, uuid.New(), task, person); err == nil || !strings.Contains(err.Error(), "team_task_assignments_person_idx") {
		t.Fatalf("a second assignment of the person: %v", err)
	}
	for range 2 {
		if _, err := pool.Exec(ctx, insert, uuid.New(), task, nil); err != nil {
			t.Fatalf("an anonymous assignment: %v", err)
		}
	}
	mediaID := uuid.New()
	if _, err := pool.Exec(ctx, `
		INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status)
		VALUES ($1, 'odev.pdf', 'application/pdf', $2, 8, 'FILE', 'team_submission', 'pending')`, mediaID, "files/"+mediaID.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO team_task_submissions (id, assignment_id, version, kind, late, submitted_at) VALUES ($1, $2, 1, 'file', false, now())`,
		submission, assignment); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO team_task_submission_files (submission_id, media_id, position) VALUES ($1, $2, 0)`, submission, mediaID); err != nil {
		t.Fatal(err)
	}
	attachments := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM media_attachments
			WHERE media_id = $1 AND owner_service = 'core' AND owner_type = 'team_task_submission' AND role = 'team_submission' AND owner_id = $2`,
			mediaID, submission.String()).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := attachments(); n != 1 {
		t.Fatalf("%d attachments of the file", n)
	}
	// The person's assignment goes (as their erasure deletes their
	// submissions): the cascade takes the file's link and its attachment.
	if _, err := pool.Exec(ctx, `DELETE FROM team_task_submissions WHERE id = $1`, submission); err != nil {
		t.Fatal(err)
	}
	if n := attachments(); n != 0 {
		t.Fatalf("%d attachments after the submission went", n)
	}

	if _, err := pool.Exec(ctx, readDown(t, teamTasksDown)); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("down with a task kept: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM team_tasks`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, readDown(t, teamTasksDown)); err != nil {
		t.Fatal(err)
	}
	if n := present(); n != 0 {
		t.Fatalf("after down: %d left", n)
	}
	if role, _ := fits(); role {
		t.Fatal("after down the role still fits")
	}
	// Another role is kept.
	var other bool
	if err := pool.QueryRow(ctx, `SELECT media_purpose_fits_role('core', 'certificate_font', 'certificate_font')`, pgx.QueryExecModeSimpleProtocol).Scan(&other); err != nil || !other {
		t.Fatalf("after down another role: %v %v", other, err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+teamTasksVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if n := present(); n != 7 {
		t.Fatalf("up again: %d of 7", n)
	}
	if role, legacy := fits(); !role || legacy {
		t.Fatalf("up again: fits %v, legacy %v", role, legacy)
	}
}
