package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	competitionResultsVersion = "20261223210000"
	competitionResultsDown    = competitionResultsVersion + "_competition_results.down.sql"
)

// A published result is never edited or deleted: its publisher is forgotten
// with their account and a row loses its name once, nothing else. Down
// refuses while a result exists; without one it drops everything, and Apply
// brings it back.
func TestCompetitionResultsMigration(t *testing.T) {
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
	undoCertificateAwards(t, pool)
	// The teams' members in a result came later: they go first.
	if err := exec(readDown(t, competitionTeamsDown)); err != nil {
		t.Fatal(err)
	}
	if err := exec(readDown(t, competitionResultsDown)); err != nil {
		t.Fatalf("down without a result: %v", err)
	}
	if err := exec(`DELETE FROM schema_migrations WHERE version IN (` + competitionResultsVersion + `, ` + competitionTeamsVersion + `, ` + competitionTeamsValidateVersion + `)`); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, competitionResultsVersion) {
		t.Fatalf("up again: %v", err)
	}
	var public bool
	if err := pool.QueryRow(ctx, `SELECT public_results FROM competitions WHERE id = $1`, r.competition).Scan(&public); err != nil || !public {
		t.Fatalf("public_results %v %v", public, err)
	}

	if err := exec(`UPDATE competition_entrants SET name_hidden = true WHERE id = $1`, r.entrant); err != nil {
		t.Fatal(err)
	}
	if err := exec(readDown(t, competitionResultsDown)); err == nil || !strings.Contains(err.Error(), "hidden entrant names exist") {
		t.Fatalf("down with a hidden name: %v", err)
	}

	hash := strings.Repeat("a", 64)
	result := uuid.New()
	insert := func(id uuid.UUID, version int, basis, reason, hash string, by any) error {
		return exec(`INSERT INTO competition_results (id, competition_id, version, stage_id, strategy, published_by, actor_basis, reason, standings_hash)
			VALUES ($1, $2, $3, $4, 'manual', $5, $6, $7, $8)`, id, r.competition, version, r.stage, by, basis, reason, hash)
	}
	if err := insert(result, 1, "leader", "", hash, r.user); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"the same version":            insert(uuid.New(), 1, "leader", "", hash, nil),
		"a correction without reason": insert(uuid.New(), 2, "leader", " ", hash, nil),
		"an unknown basis":            insert(uuid.New(), 2, "everyone", "Neden", hash, nil),
		"no digest":                   insert(uuid.New(), 2, "leader", "Neden", "", nil),
	} {
		if err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	row := func(position int, entrant uuid.UUID, name any, state string) error {
		return exec(`INSERT INTO competition_result_rows (result_id, position, rank, entrant_id, display_name, name_state, score)
			VALUES ($1, $2, 1, $3, $4, $5, 50500)`, result, position, entrant, name, state)
	}
	if err := row(1, r.entrant, nil, "shown"); err == nil {
		t.Error("a shown row without a name accepted")
	}
	if err := row(1, r.entrant, "Ada", "erased"); err == nil {
		t.Error("an erased row with its name accepted")
	}
	if err := row(1, r.entrant, "Ada", "shown"); err != nil {
		t.Fatal(err)
	}
	if err := row(2, r.entrant, "Ada", "shown"); err == nil {
		t.Error("an Entrant twice accepted")
	}

	refused := func(name, constraint, q string) {
		t.Helper()
		if _, got := pgCode(exec(q)); got != constraint {
			t.Errorf("%s: %q, want %q", name, got, constraint)
		}
	}
	other := uuid.New()
	if err := exec(`INSERT INTO users (id, email) VALUES ($1, 'other@example.test')`, other); err != nil {
		t.Fatal(err)
	}
	const resultGuard, rowGuard = "competition_results_append_only", "competition_result_rows_append_only"
	refused("edit a version", resultGuard, `UPDATE competition_results SET reason = 'x'`)
	refused("redate a version", resultGuard, `UPDATE competition_results SET published_at = now() - interval '1 day'`)
	refused("another publisher", resultGuard, `UPDATE competition_results SET published_by = '`+other.String()+`'`)
	refused("edit and forget the publisher", resultGuard, `UPDATE competition_results SET published_by = NULL, version = 3`)
	refused("delete a version", resultGuard, `DELETE FROM competition_results`)
	refused("rescore", rowGuard, `UPDATE competition_result_rows SET score = 1`)
	refused("rename", rowGuard, `UPDATE competition_result_rows SET display_name = 'Bob'`)
	refused("rescore with the name gone", rowGuard, `UPDATE competition_result_rows SET display_name = NULL, name_state = 'erased', rank = 2`)
	refused("delete a row", rowGuard, `DELETE FROM competition_result_rows`)
	if err := exec(`UPDATE competition_result_rows SET display_name = NULL, name_state = 'hidden'`); err != nil {
		t.Fatalf("hide the name: %v", err)
	}
	refused("bring the name back", rowGuard, `UPDATE competition_result_rows SET display_name = 'Ada', name_state = 'shown'`)

	if err := exec(`DELETE FROM users WHERE id = $1`, r.user); err != nil {
		t.Fatalf("purge the publisher: %v", err)
	}
	var by *uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT published_by FROM competition_results WHERE id = $1`, result).Scan(&by); err != nil || by != nil {
		t.Fatalf("after the purge: %v %v", by, err)
	}
	if err := exec(readDown(t, competitionResultsDown)); err == nil || !strings.Contains(err.Error(), "published competition results exist") {
		t.Fatalf("down with a result: %v", err)
	}
}
