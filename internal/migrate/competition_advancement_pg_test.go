package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	competitionAdvancementVersion         = "20261225200000"
	competitionAdvancementValidateVersion = "20261225200100"
	competitionAdvancementDown            = competitionAdvancementVersion + "_competition_advancement.down.sql"
)

// An advancement goes from one Stage of a Competition to another one, says
// what its rule needs and is only taken back, once; a Stage has one live
// advancement from it and one to it. The rows of the release before stay as
// they are and it writes as it did. Down refuses while there is, or was, a
// second Stage; without one the rules before are back.
func TestCompetitionAdvancementMigration(t *testing.T) {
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
	refused := func(what, constraint string, err error) {
		t.Helper()
		if _, got := pgCode(err); got != constraint {
			t.Errorf("%s: %v, want a violation of %s", what, err, constraint)
		}
	}
	down := func(what string) {
		t.Helper()
		if err := exec(readDown(t, competitionAdvancementDown)); err == nil || !strings.Contains(err.Error(), "several stages exist") {
			t.Fatalf("down with %s: %v", what, err)
		}
	}

	// Down with one Stage, a row the release before writes, and up again.
	must(readDown(t, competitionAdvancementDown))
	event := `INSERT INTO competition_audit_events (id, competition_id, kind, data) VALUES (gen_random_uuid(), $1, $2, '{}')`
	refused("a new kind after down", "competition_audit_events_kind_check", exec(event, r.competition, "stage_added"))
	must(event, r.competition, "updated")
	must(`INSERT INTO competition_submissions (id, competition_id, stage_id, entrant_id, source, value) VALUES (gen_random_uuid(), $1, $2, $3, 'manual', 1)`,
		r.competition, r.stage, r.entrant)
	must(`DELETE FROM schema_migrations WHERE version IN (` + competitionAdvancementVersion + `, ` + competitionAdvancementValidateVersion + `)`)
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, competitionAdvancementVersion) || !recorded(t, pool, competitionAdvancementValidateVersion) {
		t.Fatalf("up again: %v", err)
	}
	var untouched bool
	if err := pool.QueryRow(ctx, `SELECT c.composite IS NULL AND s.weight IS NULL AND s.archived_at IS NULL
		FROM competitions c JOIN competition_stages s ON s.competition_id = c.id WHERE c.id = $1`, r.competition).Scan(&untouched); err != nil || !untouched {
		t.Fatalf("the rows there were: untouched = %t, %v", untouched, err)
	}
	must(event, r.competition, "status")

	refused("the first Stage archived", "competition_stages_archived_check", exec(`UPDATE competition_stages SET archived_at = now() WHERE id = $1`, r.stage))
	refused("a weight over 100 percent", "competition_stages_weight_check", exec(`UPDATE competition_stages SET weight = 100001 WHERE id = $1`, r.stage))
	refused("the default rule written out", "competitions_composite_check", exec(`UPDATE competitions SET composite = '{"kind": "last_stage"}' WHERE id = $1`, r.competition))
	refused("a rule without a kind", "competitions_composite_check", exec(`UPDATE competitions SET composite = '{}' WHERE id = $1`, r.competition))

	second, third, other, otherStage := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	stage := `INSERT INTO competition_stages (id, competition_id, position, strategy) VALUES ($1, $2, $3, 'manual')`
	must(stage, second, r.competition, 2)
	down("a second Stage")
	must(stage, third, r.competition, 3)
	must(`INSERT INTO competitions (id, event_id, name) VALUES ($1, $2, 'Başka')`, other, r.event)
	must(stage, otherStage, other, 1)

	advance := func(from, to uuid.UUID, rule string, n, threshold *int, reason string) (uuid.UUID, error) {
		id := uuid.New()
		return id, exec(`INSERT INTO competition_advancements (id, competition_id, stage_id, to_stage_id, rule, top_n, threshold, reason)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, id, r.competition, from, to, rule, n, threshold, reason)
	}
	for _, bad := range []struct {
		what, constraint string
		from, to         uuid.UUID
		rule             string
		n, threshold     *int
		reason           string
	}{
		{"an unknown rule", "competition_advancements_rule_check", r.stage, second, "random", nil, nil, "x"},
		{"top_n without its n", "competition_advancements_rule_params_check", r.stage, second, "top_n", nil, nil, "x"},
		{"manual with a threshold", "competition_advancements_rule_params_check", r.stage, second, "manual", nil, new(1), "x"},
		{"the first 0", "competition_advancements_top_n_check", r.stage, second, "top_n", new(0), nil, "x"},
		{"no reason", "competition_advancements_reason_check", r.stage, second, "manual", nil, nil, " "},
		{"to the same Stage", "competition_advancements_stages_check", second, second, "manual", nil, nil, "x"},
		{"to a Stage of another Competition", "competition_advancements_to_stage_id_competition_id_fkey", r.stage, otherStage, "manual", nil, nil, "x"},
	} {
		_, err := advance(bad.from, bad.to, bad.rule, bad.n, bad.threshold, bad.reason)
		refused(bad.what, bad.constraint, err)
	}
	made, err := advance(r.stage, second, "top_n", new(1), nil, "İlk 1")
	if err != nil {
		t.Fatal(err)
	}
	_, err = advance(r.stage, third, "manual", nil, nil, "x")
	refused("a second one from the Stage", "competition_advancements_live_key", err)
	_, err = advance(third, second, "manual", nil, nil, "x")
	refused("a second one to the Stage", "competition_advancements_live_target_key", err)

	passed := `INSERT INTO competition_advancement_entrants (advancement_id, competition_id, entrant_id, position) VALUES ($1, $2, $3, $4)`
	refused("place 0", "competition_advancement_entrants_position_check", exec(passed, made, r.competition, r.entrant, 0))
	refused("an Entrant of no Competition", "competition_advancement_entrants_entrant_id_competition_id_fkey", exec(passed, made, r.competition, uuid.New(), 1))
	must(passed, made, r.competition, r.entrant, 1)
	refused("who advanced edited", "competition_ledger_append_only", exec(`UPDATE competition_advancement_entrants SET position = 2`))
	refused("who advanced deleted", "competition_ledger_append_only", exec(`DELETE FROM competition_advancement_entrants`))

	refused("an edited advancement", "competition_ledger_append_only", exec(`UPDATE competition_advancements SET top_n = 2`))
	refused("a deleted advancement", "competition_ledger_append_only", exec(`DELETE FROM competition_advancements`))
	refused("taken back without a reason", "competition_advancements_revocation_check", exec(`UPDATE competition_advancements SET revoked_at = now()`))
	must(`UPDATE competition_advancements SET revoked_at = now(), revoke_reason = 'Yanlış sayı', revoked_basis = 'leader'`)
	refused("taken back twice", "competition_ledger_append_only", exec(`UPDATE competition_advancements SET revoke_reason = 'Başka'`))
	if _, err := advance(r.stage, second, "threshold", nil, new(1000), "1 ve üstü"); err != nil {
		t.Fatalf("again after it was taken back: %v", err)
	}
	down("an advancement")
}

// Down also refuses when all that is left of several Stages is a published
// version made of them, or their row in the lifecycle record.
func TestCompetitionAdvancementDownKeepsTheRecord(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	r := seedCompetition(t, ctx, pool)
	for _, sql := range []string{
		`INSERT INTO competition_results (id, competition_id, stage_id, version, strategy, actor_basis, standings_hash, composite)
			SELECT gen_random_uuid(), competition_id, id, 1, strategy, 'leader', repeat('a', 64), '{"kind": "rank_points"}' FROM competition_stages WHERE id = $1`,
		`INSERT INTO competition_audit_events (id, competition_id, kind, data) SELECT gen_random_uuid(), competition_id, 'stage_added', '{}' FROM competition_stages WHERE id = $1`,
	} {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, sql, r.stage); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		if _, err := tx.Exec(ctx, readDown(t, competitionAdvancementDown)); err == nil || !strings.Contains(err.Error(), "several stages exist") {
			t.Fatalf("down after %s: %v", sql, err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
