package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	judgingVersion               = "20261226300000"
	judgingRecordVersion         = "20261226310000"
	judgingRecordValidateVersion = "20261226310100"
	judgingDown                  = judgingVersion + "_competition_judging.down.sql"
	judgingRecordDown            = judgingRecordVersion + "_competition_judging_record.down.sql"
)

// Who judges a Competition and the scores they give (docs/competition-judging.md):
// up runs again over itself; a person has one row a Competition and one live
// scorecard a submission version. A scorecard is only revoked, once, or loses
// its comment, and a recusal never changes; an account being deleted is named
// in no row, and clearing one name does not check the others. Down refuses
// while somebody judges, and drops the tables without; up again.
func TestJudgingMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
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
	again := func(want int) {
		t.Helper()
		var got int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public'
			AND table_name LIKE 'competition\_judge%'`).Scan(&got); err != nil || got != want {
			t.Fatalf("%d tables (%v), want %d", got, err, want)
		}
		must(`DELETE FROM schema_migrations WHERE version = ` + judgingVersion)
		if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, judgingVersion) {
			t.Fatalf("up again: %v", err)
		}
	}
	again(3)

	r := seedCompetition(t, ctx, pool)
	version := uuid.New()
	must(`INSERT INTO competition_submission_versions (id, competition_id, stage_id, entrant_id, version, submitted_as, submitted_at)
		VALUES ($1, $2, $3, $4, 1, 'entrant', now())`, version, r.competition, r.stage, r.entrant)
	judge := `INSERT INTO competition_judges (id, competition_id, user_id, stage_ids, assigned_by, assigned_at) VALUES ($1, $2, $3, $4, $3, now())`
	card := `INSERT INTO competition_judge_scores (id, judge_id, version_id, scores, pick, comment, recorded_at) VALUES ($1, $2, $3, $4, $5, $6, now())`
	recusal := `INSERT INTO competition_judge_recusals (id, judge_id, entrant_id, recused_at) VALUES ($1, $2, $3, now())`
	row, first := uuid.New(), uuid.New()
	must(judge, row, r.competition, r.user, []uuid.UUID{r.stage})
	must(card, first, row, version, `{"a": 7000}`, nil, "İyi")
	must(recusal, uuid.New(), row, r.entrant)
	for _, c := range []struct {
		name, sql string
		args      []any
	}{
		{"competition_judges_person_key", judge, []any{uuid.New(), r.competition, r.user, []uuid.UUID{}}},
		{"competition_judges_revoked_check", `UPDATE competition_judges SET revoked_by = user_id`, nil},
		{"competition_judges_scores_excluded_check", `UPDATE competition_judges SET scores_excluded_by = user_id`, nil},
		{"competition_judge_scores_live_key", card, []any{uuid.New(), row, version, `{}`, 1, ""}},
		{"competition_judge_scores_scores_check", card, []any{uuid.New(), row, version, `[]`, nil, ""}},
		{"competition_judge_scores_pick_check", card, []any{uuid.New(), row, version, `{}`, 0, ""}},
		{"competition_judge_scores_comment_check", card, []any{uuid.New(), row, version, `{}`, 1, strings.Repeat("ş", 2001)}},
		{"competition_judge_scores_comment_check", `UPDATE competition_judge_scores SET revoked_at = now()`, nil},
		{"competition_judge_recusals_entrant_key", recusal, []any{uuid.New(), row, r.entrant}},
		{"competition_judging_append_only", `UPDATE competition_judge_scores SET scores = '{"a": 8000}'`, nil},
		{"competition_judging_append_only", `UPDATE competition_judge_scores SET comment = 'Çok iyi'`, nil},
		{"competition_judging_append_only", `DELETE FROM competition_judge_scores`, nil},
		{"competition_judging_append_only", `UPDATE competition_judge_recusals SET recused_at = now()`, nil},
		{"competition_judging_append_only", `DELETE FROM competition_judge_recusals`, nil},
	} {
		if _, name := pgCode(exec(c.sql, c.args...)); name != c.name {
			t.Errorf("%s: violates %q, want %s", c.sql, name, c.name)
		}
	}
	// Replaced: the first is revoked and loses its comment, and is so for good.
	must(`UPDATE competition_judge_scores SET revoked_at = now(), comment = '' WHERE id = $1`, first)
	must(card, uuid.New(), row, version, `{"a": 8000}`, nil, "")
	for _, sql := range []string{`UPDATE competition_judge_scores SET revoked_at = NULL WHERE id = $1`, `UPDATE competition_judge_scores SET revoked_at = now() + interval '1 day' WHERE id = $1`} {
		if _, name := pgCode(exec(sql, first)); name != "competition_judging_append_only" {
			t.Errorf("%s: violates %q", sql, name)
		}
	}

	leaving := uuid.New()
	must(`INSERT INTO users (id, email) VALUES ($1, 'leaving@example.test')`, leaving)
	must(`UPDATE competition_judges SET user_id = $1, assigned_by = $1, revoked_by = $1, revoked_at = now(), scores_excluded_by = $1, scores_excluded_at = now()`, leaving)
	must(`UPDATE users SET account_state = 'deletion_pending' WHERE id = $1`, leaving)
	for _, column := range []string{"user_id", "assigned_by", "revoked_by", "scores_excluded_by"} {
		if code, name := pgCode(exec(`UPDATE competition_judges SET `+column+` = $1`, leaving)); code != "23514" || name != "active_account_reference" {
			t.Errorf("%s: %s %s", column, code, name)
		}
	}
	for _, column := range []string{"user_id", "assigned_by", "revoked_by", "scores_excluded_by"} {
		must(`UPDATE competition_judges SET ` + column + ` = NULL`)
	}

	if err := exec(readDown(t, judgingDown)); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("down with a judge: %v", err)
	}
	// By hand: nothing here deletes a scorecard or a recusal.
	must(`TRUNCATE competition_judges, competition_judge_scores, competition_judge_recusals`)
	must(readDown(t, judgingDown))
	must(readDown(t, judgingDown))
	again(0)
}

// The lifecycle record takes what an organizer and a judge did about the
// judging, on the judge's own basis too, and the down migration refuses while
// it has any of it.
func TestJudgingRecordMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	r := seedCompetition(t, ctx, pool)
	record := `INSERT INTO competition_audit_events (id, competition_id, kind, actor_basis, data) VALUES (gen_random_uuid(), $1, $2, $3, '{}')`
	rows := []struct{ kind, basis, refused string }{
		{"judge_assigned", "leader", "competition_audit_events_kind_check"},
		{"judge_revoked", "staff", "competition_audit_events_kind_check"},
		{"judge_recused", "judge", "competition_audit_events_kind_check"},
		{"judge_rescored", "judge", "competition_audit_events_kind_check"},
		{"judge_scores_excluded", "leader", "competition_audit_events_kind_check"},
		{"judge_scores_restored", "privileged", "competition_audit_events_kind_check"},
		{"updated", "judge", "competition_audit_events_actor_basis_check"},
	}
	if err := exec(readDown(t, judgingRecordDown)); err != nil {
		t.Fatalf("down without one: %v", err)
	}
	for _, row := range rows {
		basis := row.basis
		if row.kind != "updated" {
			basis = "leader"
		}
		if _, got := pgCode(exec(record, r.competition, row.kind, basis)); got != row.refused {
			t.Fatalf("%s by %s after down: refused by %q", row.kind, basis, got)
		}
	}
	// What the migration before it lets in stays.
	if err := exec(record, r.competition, "submission_removed", "leader"); err != nil {
		t.Fatalf("a submission emptied on request, after down: %v", err)
	}
	if err := exec(`DELETE FROM schema_migrations WHERE version IN (` + judgingRecordVersion + `, ` + judgingRecordValidateVersion + `)`); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, judgingRecordVersion) || !recorded(t, pool, judgingRecordValidateVersion) {
		t.Fatalf("up again: %v", err)
	}
	if err := exec(record, r.competition, "submission_removed", "leader"); err != nil {
		t.Fatalf("a submission emptied on request: %v", err)
	}
	for _, row := range rows {
		// Rolled back: a row of the record is never deleted.
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, record, r.competition, row.kind, row.basis); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, readDown(t, judgingRecordDown)); err == nil || !strings.Contains(err.Error(), "the lifecycle record has the judging") {
			t.Fatalf("down with %s: %v", row.kind, err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
