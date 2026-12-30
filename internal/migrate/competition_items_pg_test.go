package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	competitionItemsVersion         = "20261224400000"
	competitionItemsValidateVersion = "20261224400100"
	competitionItemsDown            = competitionItemsVersion + "_competition_items.down.sql"
)

// A verdict is on a question of its own Stage and needs no value; an Entrant
// has many, and still one live score. The release before writes and corrects
// scores as it did. Down refuses while a question exists; without one the
// rules before are back, and Apply brings the new ones again.
func TestCompetitionItemsMigration(t *testing.T) {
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
	refused := func(what, constraint string, err error) {
		t.Helper()
		if _, got := pgCode(err); got != constraint {
			t.Errorf("%s: %v, want a violation of %s", what, err, constraint)
		}
	}
	// As the release before writes one.
	score := func(points int) error {
		return exec(`INSERT INTO competition_submissions (id, competition_id, stage_id, entrant_id, source, value) VALUES (gen_random_uuid(), $1, $2, $3, 'manual', $4)`,
			r.competition, r.stage, r.entrant, points)
	}
	noValue := `INSERT INTO competition_submissions (id, competition_id, stage_id, entrant_id, source) VALUES (gen_random_uuid(), $1, $2, $3, 'manual')`

	if err := score(30000); err != nil {
		t.Fatal(err)
	}
	for _, down := range []string{competitionFlagsDown, verdictSubtasksDown, competitionItemsDown} {
		if err := exec(readDown(t, down)); err != nil {
			t.Fatalf("%s without a question: %v", down, err)
		}
	}
	refused("a second live score after down", "competition_submissions_live_manual_idx", score(50000))
	refused("a manual row without a value after down", "competition_submissions_check", exec(noValue, r.competition, r.stage, r.entrant))
	if err := exec(`DELETE FROM schema_migrations WHERE version IN (` + competitionItemsVersion + `, ` + competitionItemsValidateVersion + `, ` +
		verdictSubtasksVersion + `, ` + verdictSubtasksValidateVersion + `, ` + competitionFlagsVersion + `)`); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, competitionItemsVersion) || !recorded(t, pool, competitionItemsValidateVersion) {
		t.Fatalf("up again: %v", err)
	}
	refused("a second live score", "competition_submissions_live_manual_idx", score(50000))
	refused("a manual row that says nothing", "competition_submissions_manual_says", exec(noValue, r.competition, r.stage, r.entrant))

	item := func(stage uuid.UUID, key string, archived bool) (uuid.UUID, error) {
		id := uuid.New()
		return id, exec(`INSERT INTO competition_items (id, stage_id, position, key, archived_at) VALUES ($1, $2, 1, $3, CASE WHEN $4 THEN now() END)`,
			id, stage, key, archived)
	}
	a, err := item(r.stage, "A", false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = item(r.stage, "a", false)
	refused("a key twice, its case aside", "competition_items_live_key_idx", err)
	if _, err := item(r.stage, "a", true); err != nil {
		t.Errorf("an archived question's key: %v", err)
	}
	_, err = item(r.stage, "ş", false)
	refused("a key outside a-z", "competition_items_key_check", err)

	verdict := func(stage uuid.UUID, on *uuid.UUID, what string) error {
		return exec(`INSERT INTO competition_submissions (id, competition_id, stage_id, entrant_id, source, item_id, verdict)
			VALUES (gen_random_uuid(), $1, $2, $3, 'manual', $4, $5)`, r.competition, stage, r.entrant, on, what)
	}
	for _, what := range []string{"rejected", "rejected", "accepted", "compile_error"} {
		if err := verdict(r.stage, &a, what); err != nil {
			t.Errorf("%s beside a live score: %v", what, err)
		}
	}
	refused("an unknown verdict", "competition_submissions_verdict_check", verdict(r.stage, &a, "maybe"))
	refused("a verdict on nothing", "competition_submissions_verdict_has_item", verdict(r.stage, nil, "accepted"))
	other := uuid.New()
	if err := exec(`INSERT INTO competition_stages (id, competition_id, position, strategy) VALUES ($1, $2, 2, 'problems')`, other, r.competition); err != nil {
		t.Fatal(err)
	}
	refused("a verdict on another Stage's question", "competition_submissions_item_id_fkey", verdict(other, &a, "accepted"))
	refused("an edited verdict", "competition_ledger_append_only",
		exec(`UPDATE competition_submissions SET verdict = 'accepted' WHERE verdict = 'rejected'`))

	if err := exec(readDown(t, competitionItemsDown)); err == nil || !strings.Contains(err.Error(), "competition questions exist") {
		t.Fatalf("down with a question: %v", err)
	}
}
