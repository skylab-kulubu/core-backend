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
	teamLearningVersion = "20261223150000"
	teamLearningDown    = teamLearningVersion + "_team_learning.down.sql"
)

// undoTeamLearning rolls back the courses and resources, whose triggers use
// the Media attachments' function, so that an older down migration can run;
// applying again brings them back.
func undoTeamLearning(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), readDown(t, teamLearningDown)); err != nil {
		t.Fatalf("team learning down: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `DELETE FROM schema_migrations WHERE version = `+teamLearningVersion); err != nil {
		t.Fatal(err)
	}
}

// A Team's courses and resources (docs/team-workspace.md "Learning" and
// "Resources"): up runs again over itself; a person completes a module once,
// while any number of rows without a person stay; a resource has what its
// kind says; its file is attached in the role team_resource and detached
// when it goes; down refuses while a course or a resource is kept and drops
// them once there is none (the role tables lose only its rows); up again.
func TestTeamLearningMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	fits := func() (own, legacy, other bool) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT media_purpose_fits_role('core', 'team_resource', 'team_resource'),
			media_purpose_fits_role('core', 'team_resource', 'legacy'), media_purpose_fits_role('core', 'team_submission', 'team_submission')`,
			pgx.QueryExecModeSimpleProtocol).Scan(&own, &legacy, &other); err != nil {
			t.Fatal(err)
		}
		return own, legacy, other
	}
	again := func(want int) {
		t.Helper()
		var got int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public'
			AND table_name IN ('team_courses', 'team_course_scope', 'team_course_modules', 'team_module_progress', 'team_resources', 'team_resource_scope')`).Scan(&got); err != nil || got != want {
			t.Fatalf("%d tables (%v), want %d", got, err, want)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+teamLearningVersion); err != nil {
			t.Fatal(err)
		}
		if err := migrate.Apply(ctx, pool); err != nil {
			t.Fatal(err)
		}
		if !recorded(t, pool, teamLearningVersion) {
			t.Fatal("not recorded")
		}
		if own, legacy, other := fits(); !own || legacy || !other {
			t.Fatalf("fits %v, legacy %v, team_submission %v", own, legacy, other)
		}
	}
	again(6)

	course, module, person, mediaID, file := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	run := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	run(`INSERT INTO team_courses (id, team_group_id, title) VALUES ($1, gen_random_uuid(), 'Derin öğrenme')`, course)
	run(`INSERT INTO team_course_modules (id, course_id, position, title) VALUES ($1, $2, 1, 'CNN')`, module, course)
	progress := `INSERT INTO team_module_progress (id, module_id, user_id, completed_at, source) VALUES (gen_random_uuid(), $1, $2, now(), $3)`
	run(progress, module, person, "manual")
	run(progress, module, nil, "task")
	run(progress, module, nil, "import")
	run(`INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status)
		VALUES ($1, 'ders.pdf', 'application/pdf', $2, 8, 'FILE', 'team_resource', 'pending')`, mediaID, "files/"+mediaID.String())
	resource := `INSERT INTO team_resources (id, team_group_id, kind, title, url, note, media_id) VALUES ($1, gen_random_uuid(), $2, 'x', $3, $4, $5)`
	run(resource, file, "file", "", "", mediaID)
	run(resource, uuid.New(), "link", "https://x.test", "", nil)
	run(resource, uuid.New(), "note", "", "not", nil)
	attached := func() (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM media_attachments
			WHERE media_id = $1 AND owner_service = 'core' AND owner_type = 'team_resource' AND role = 'team_resource' AND owner_id = $2`, mediaID, file.String()).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := attached(); n != 1 {
		t.Fatalf("%d attachments of the file", n)
	}
	for _, c := range []struct {
		name, sql string
		args      []any
	}{
		{"team_module_progress_person_idx", progress, []any{module, person, "task"}},
		{"team_module_progress_source_check", progress, []any{module, uuid.New(), "leader"}},
		{"team_module_progress_module_id_fkey", progress, []any{uuid.New(), uuid.New(), "manual"}},
		{"team_course_modules_completion_check", `UPDATE team_course_modules SET completion = 'import'`, nil},
		{"team_course_modules_title_check", `UPDATE team_course_modules SET title = ''`, nil},
		{"team_courses_title_check", `UPDATE team_courses SET title = repeat('x', 121)`, nil},
		{"team_courses_summary_check", `UPDATE team_courses SET summary = repeat('x', 5001)`, nil},
		{"team_resources_media_key", resource, []any{uuid.New(), "file", "", "", mediaID}},
		{"team_resources_kind_check", resource, []any{uuid.New(), "video", "", "", nil}},
		{"team_resources_content_check", resource, []any{uuid.New(), "file", "", "", nil}},
		{"team_resources_content_check", resource, []any{uuid.New(), "link", "https://x.test", "not", nil}},
		{"team_resources_content_check", `UPDATE team_resources SET media_id = NULL WHERE kind = 'file'`, nil},
		{"team_resources_text_check", `UPDATE team_resources SET tags = array_fill('x'::text, ARRAY[11])`, nil},
	} {
		if _, err := pool.Exec(ctx, c.sql, c.args...); err == nil || !strings.Contains(err.Error(), c.name) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	run(`UPDATE team_resources SET media_id = NULL, file_removed_at = now() WHERE id = $1`, file)
	if n := attached(); n != 0 {
		t.Fatalf("%d attachments after the file went", n)
	}

	down := func(refused string) {
		t.Helper()
		if _, err := pool.Exec(ctx, readDown(t, teamLearningDown)); err == nil || !strings.Contains(err.Error(), "refusing") {
			t.Fatalf("down with %s kept: %v", refused, err)
		}
	}
	down("both")
	run(`DELETE FROM team_courses`)
	down("a resource")
	run(`DELETE FROM team_resources`)
	run(readDown(t, teamLearningDown))
	if own, _, other := fits(); own || !other {
		t.Fatalf("after down: team_resource %v, team_submission %v", own, other)
	}
	again(0)
}
