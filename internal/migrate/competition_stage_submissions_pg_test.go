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
	stageSubmissionsVersion = "20261226100000"
	stageSubmissionsDown    = stageSubmissionsVersion + "_competition_stage_submissions.down.sql"
)

// undoStageSubmissions rolls back the Competition submissions, whose triggers
// use the Media attachments' function, the predictions, whose triggers do too,
// and the judging, whose scores name their versions, so that an older down
// migration can run; applying again brings them back.
func undoStageSubmissions(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, down := range []string{predictionsDown, judgingDown, stageSubmissionsDown} {
		if _, err := pool.Exec(context.Background(), readDown(t, down)); err != nil {
			t.Fatalf("%s: %v", down, err)
		}
	}
	if _, err := pool.Exec(context.Background(), `DELETE FROM schema_migrations WHERE version IN (`+stageSubmissionsVersion+`, `+judgingVersion+`, `+predictionsVersion+`)`); err != nil {
		t.Fatal(err)
	}
}

// What an Entrant hands in for a Stage (docs/competition-submissions.md): up
// runs again over itself; a version is one per number, with what its rules
// say, its file attached in the role competition_submission and detached when
// it goes; an account being deleted is named in no row, and clearing one name
// does not check the other. Down refuses while something was handed in, and
// drops the tables without (the role tables lose only its rows); up again.
func TestStageSubmissionsMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	r := seedCompetition(t, ctx, pool)
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	must := func(sql string, args ...any) {
		t.Helper()
		if err := exec(sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	fits := func() (own, legacy, other bool) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT media_purpose_fits_role('core', 'competition_submission', 'competition_submission'),
			media_purpose_fits_role('core', 'competition_submission', 'legacy'), media_purpose_fits_role('core', 'team_resource', 'team_resource')`,
			pgx.QueryExecModeSimpleProtocol).Scan(&own, &legacy, &other); err != nil {
			t.Fatal(err)
		}
		return own, legacy, other
	}
	again := func(want int) {
		t.Helper()
		var got int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public'
			AND table_name LIKE 'competition\_submission\_%'`).Scan(&got); err != nil || got != want {
			t.Fatalf("%d tables (%v), want %d", got, err, want)
		}
		must(`DELETE FROM schema_migrations WHERE version = ` + stageSubmissionsVersion)
		if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, stageSubmissionsVersion) {
			t.Fatalf("up again: %v", err)
		}
		if own, legacy, other := fits(); !own || legacy || !other {
			t.Fatalf("fits %v, legacy %v, team_resource %v", own, legacy, other)
		}
	}
	again(3)

	settings := `INSERT INTO competition_submission_settings (stage_id, competition_id, opens_at, closes_at, accepts_links, accepts_files, max_files, max_file_mib, file_types, updated_by)
		VALUES ($1, $2, now(), now() + interval '1 day', $3, $4, $5, $6, $7, $8)`
	version := `INSERT INTO competition_submission_versions (id, competition_id, stage_id, entrant_id, version, links, submitted_by, submitted_as, submitted_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())`
	first, file, pdf := uuid.New(), uuid.New(), []string{"application/pdf"}
	must(settings, r.stage, r.competition, true, true, 3, 50, pdf, r.user)
	must(version, first, r.competition, r.stage, r.entrant, 1, []string{"https://github.com/x/y"}, r.user, "entrant")
	must(`INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status)
		VALUES ($1, 'oyun.zip', 'application/zip', $2, 8, 'FILE', 'competition_submission', 'pending')`, file, "files/"+file.String())
	must(`INSERT INTO competition_submission_files (version_id, media_id, position) VALUES ($1, $2, 0)`, first, file)
	attached := func() (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM media_attachments WHERE media_id = $1 AND owner_service = 'core'
			AND owner_type = 'competition_submission' AND role = 'competition_submission' AND owner_id = $2`, file, first.String()).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := attached(); n != 1 {
		t.Fatalf("%d attachments of the file", n)
	}
	other := uuid.New()
	must(`INSERT INTO competitions (id, event_id, name) VALUES ($1, $2, 'Başka')`, other, r.event)
	many := make([]string, 6)
	for _, c := range []struct {
		name, sql string
		args      []any
	}{
		{"competition_submission_settings_pkey", settings, []any{r.stage, r.competition, true, false, 1, 1, pdf, nil}},
		{"competition_submission_settings_stage_fkey", settings, []any{uuid.New(), r.competition, true, false, 1, 1, pdf, nil}},
		{"competition_submission_settings_window_check", `UPDATE competition_submission_settings SET opens_at = closes_at`, nil},
		{"competition_submission_settings_accepts_check", `UPDATE competition_submission_settings SET accepts_links = false, accepts_files = false`, nil},
		{"competition_submission_settings_files_check", `UPDATE competition_submission_settings SET file_types = '{}'`, nil},
		{"competition_submission_settings_files_check", `UPDATE competition_submission_settings SET max_file_mib = 51`, nil},
		{"competition_submission_versions_version_key", version, []any{uuid.New(), r.competition, r.stage, r.entrant, 1, []string{}, nil, "entrant"}},
		{"competition_submission_versions_stage_fkey", version, []any{uuid.New(), other, r.stage, r.entrant, 2, []string{}, nil, "entrant"}},
		{"competition_submission_versions_as_check", version, []any{uuid.New(), r.competition, r.stage, r.entrant, 2, []string{}, nil, "leader"}},
		{"competition_submission_versions_links_check", version, []any{uuid.New(), r.competition, r.stage, r.entrant, 2, many, nil, "entrant"}},
		{"competition_submission_versions_status_check", `UPDATE competition_submission_versions SET status = 'late'`, nil},
		{"competition_submission_versions_removed_check", `UPDATE competition_submission_versions SET content_removed_at = now()`, nil},
	} {
		if _, name := pgCode(exec(c.sql, c.args...)); name != c.name {
			t.Errorf("violates %q, want %s", name, c.name)
		}
	}

	leaving := uuid.New()
	must(`INSERT INTO users (id, email) VALUES ($1, 'leaving@example.test')`, leaving)
	must(`UPDATE competition_submission_versions SET submitted_by = $1, status_by = $1`, leaving)
	must(`UPDATE competition_submission_settings SET updated_by = $1`, leaving)
	must(`UPDATE users SET account_state = 'deletion_pending' WHERE id = $1`, leaving)
	for _, sql := range []string{
		`UPDATE competition_submission_versions SET submitted_by = $1`, `UPDATE competition_submission_versions SET status_by = $1`,
		`UPDATE competition_submission_settings SET updated_by = $1`,
	} {
		if code, name := pgCode(exec(sql, leaving)); code != "23514" || name != "active_account_reference" {
			t.Errorf("%s: %s %s", sql, code, name)
		}
	}
	must(`UPDATE competition_submission_versions SET submitted_by = NULL`)
	must(`UPDATE competition_submission_versions SET status_by = NULL`)
	must(`UPDATE competition_submission_settings SET updated_by = NULL`)

	if err := exec(readDown(t, stageSubmissionsDown)); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("down with a submission: %v", err)
	}
	must(`DELETE FROM competition_submission_files`)
	if n := attached(); n != 0 {
		t.Fatalf("%d attachments after the file went", n)
	}
	must(`DELETE FROM competition_submission_versions`)
	must(readDown(t, judgingDown))
	must(readDown(t, stageSubmissionsDown))
	must(readDown(t, stageSubmissionsDown))
	if own, _, other := fits(); own || !other {
		t.Fatalf("after down: competition_submission %v, team_resource %v", own, other)
	}
	again(0)
}
