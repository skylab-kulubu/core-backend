package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	verdictSubtasksVersion         = "20261224400200"
	verdictSubtasksValidateVersion = "20261224400300"
	verdictSubtasksDown            = verdictSubtasksVersion + "_competition_verdict_subtasks.down.sql"
)

// Only a rejected verdict has subtasks, one number or more and none below
// zero; the release before writes its rows without them. Down refuses while
// a row has some; without one the column is gone and Apply brings it back.
func TestCompetitionVerdictSubtasksMigration(t *testing.T) {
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
	item := uuid.New()
	if err := exec(`INSERT INTO competition_items (id, stage_id, position, key) VALUES ($1, $2, 1, 'A')`, item, r.stage); err != nil {
		t.Fatal(err)
	}
	// As the release before writes one.
	plain := func() error {
		return exec(`INSERT INTO competition_submissions (id, competition_id, stage_id, entrant_id, source, item_id, verdict)
			VALUES (gen_random_uuid(), $1, $2, $3, 'manual', $4, 'rejected')`, r.competition, r.stage, r.entrant, item)
	}
	if err := plain(); err != nil {
		t.Fatal(err)
	}
	if err := exec(readDown(t, verdictSubtasksDown)); err != nil {
		t.Fatalf("down without subtasks: %v", err)
	}
	if err := plain(); err != nil {
		t.Errorf("a verdict after down: %v", err)
	}
	if err := exec(`DELETE FROM schema_migrations WHERE version IN (` + verdictSubtasksVersion + `, ` + verdictSubtasksValidateVersion + `)`); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, verdictSubtasksVersion) || !recorded(t, pool, verdictSubtasksValidateVersion) {
		t.Fatalf("up again: %v", err)
	}

	write := func(verdict, subtasks string) error {
		return exec(`INSERT INTO competition_submissions (id, competition_id, stage_id, entrant_id, source, item_id, verdict, subtasks)
			VALUES (gen_random_uuid(), $1, $2, $3, 'manual', $4, $5, $6::text::bigint[])`, r.competition, r.stage, r.entrant, item, verdict, subtasks)
	}
	fifty := strings.TrimSuffix(strings.Repeat("0,", 50), ",")
	for _, ok := range []string{"{30000,0}", "{0}", "{" + fifty + "}"} {
		if err := write("rejected", ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range [][2]string{
		{"accepted", "{30000}"}, {"compile_error", "{0}"}, {"rejected", "{}"}, {"rejected", "{-1}"}, {"rejected", "{1,NULL}"}, {"rejected", "{0," + fifty + "}"},
	} {
		if _, got := pgCode(write(bad[0], bad[1])); got != "competition_submissions_subtasks_check" {
			t.Errorf("%s %s: refused by %q", bad[0], bad[1], got)
		}
	}
	if _, got := pgCode(exec(`INSERT INTO competition_submissions (id, competition_id, stage_id, entrant_id, source, value, subtasks)
		VALUES (gen_random_uuid(), $1, $2, $3, 'manual', 5000, '{5000}')`, r.competition, r.stage, r.entrant)); got != "competition_submissions_subtasks_check" {
		t.Errorf("a score with subtasks: refused by %q", got)
	}
	if _, got := pgCode(exec(`UPDATE competition_submissions SET subtasks = '{1}' WHERE verdict = 'rejected'`)); got != "competition_ledger_append_only" {
		t.Errorf("edited subtasks: refused by %q", got)
	}
	if err := exec(readDown(t, verdictSubtasksDown)); err == nil || !strings.Contains(err.Error(), "verdicts with subtask points exist") {
		t.Fatalf("down with subtasks: %v", err)
	}
}

// These came after later versions. A database that has those already runs them
// last, an empty one in their order: both end with the same schema.
func TestLateMigrationsInEitherOrder(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	schema := func() string {
		t.Helper()
		var out string
		if err := pool.QueryRow(ctx, `
			SELECT string_agg(line, E'\n' ORDER BY line) FROM (
				SELECT concat_ws(' ', 'column', table_name, column_name, udt_name, is_nullable, column_default)
				FROM information_schema.columns WHERE table_schema = 'public'
				UNION ALL
				SELECT concat_ws(' ', 'constraint', conrelid::regclass, conname, convalidated, pg_get_constraintdef(oid))
				FROM pg_constraint WHERE connamespace = 'public'::regnamespace
				UNION ALL
				SELECT concat_ws(' ', 'index', indexdef) FROM pg_indexes WHERE schemaname = 'public'
				UNION ALL
				SELECT concat_ws(' ', 'trigger', pg_get_triggerdef(oid)) FROM pg_trigger WHERE NOT tgisinternal
			) lines (line)`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	inOrder := schema()
	for _, late := range []struct {
		name            string
		downs, versions []string
	}{
		{"the subtasks of a verdict", []string{verdictSubtasksDown}, []string{verdictSubtasksVersion, verdictSubtasksValidateVersion}},
		{"the News e-mail", []string{newsMailVersion + "_news_mail.down.sql"}, []string{newsMailVersion, newsMailValidateVersion}},
		// The several Stages, the decisions on submissions, their removal, the
		// judging and the competitors' own teams came last and hold the imports'
		// kinds or widen what those hold: they go with them.
		{"the imports", []string{teamSignupDown, judgingRecordDown, submissionRemovedDown, submissionDecisionsDown, competitionAdvancementDown, competitionImportKindsDown, competitionImportsDown},
			[]string{competitionImportsVersion, competitionImportsValidateVersion, competitionImportKindsVersion, competitionImportKindsValidateVersion,
				competitionAdvancementVersion, competitionAdvancementValidateVersion, submissionDecisionsVersion, submissionDecisionsValidateVersion,
				submissionRemovedVersion, submissionRemovedValidateVersion, judgingRecordVersion, judgingRecordValidateVersion, teamSignupVersion, teamSignupValidateVersion}},
		{"the sites a News asks", []string{newsSurfacePinsDown, newsSurfaceRequestsDown}, []string{newsSurfaceRequestsVersion, newsSurfacePinsVersion}},
		{"who sees a table", []string{competitionVisibilityDown}, []string{competitionVisibilityVersion}},
	} {
		t.Run(late.name, func(t *testing.T) {
			for _, down := range late.downs {
				if _, err := pool.Exec(ctx, readDown(t, down)); err != nil {
					t.Fatalf("%s: %v", down, err)
				}
			}
			if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version IN (`+strings.Join(late.versions, ", ")+`)`); err != nil {
				t.Fatal(err)
			}
			if schema() == inOrder {
				t.Fatal("still there")
			}
			if err := migrate.Apply(ctx, pool); err != nil {
				t.Fatalf("after the later versions: %v", err)
			}
			for _, version := range late.versions {
				if !recorded(t, pool, version) {
					t.Errorf("%s did not run", version)
				}
			}
			if last := schema(); last != inOrder {
				t.Errorf("run last:\n%s\nin order:\n%s", last, inOrder)
			}
		})
	}
}
