package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	competitionAwardsVersion         = "20261224200000"
	competitionAwardsValidateVersion = "20261224200100"
	competitionAwardsDown            = competitionAwardsVersion + "_competition_awards.down.sql"
)

// An Award has places or is given by hand, to an Entrant of its own
// Competition; a published row keeps the ones it got. The release before
// publishes without them. Down refuses while one exists; without one Apply
// brings it back.
func TestCompetitionAwardsMigration(t *testing.T) {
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
	award := `INSERT INTO competition_awards (id, competition_id, title, kind, rank_from, rank_to, position) VALUES ($1, $2, `
	audit := `INSERT INTO competition_audit_events (id, competition_id, kind, data) VALUES (gen_random_uuid(), $1, $2, '{}')`
	undoCertificateAwards(t, pool)
	if err := exec(readDown(t, competitionAwardsDown)); err != nil {
		t.Fatalf("down without an award: %v", err)
	}
	if err := exec(`DELETE FROM schema_migrations WHERE version IN (` + competitionAwardsVersion + `, ` + competitionAwardsValidateVersion + `)`); err != nil {
		t.Fatal(err)
	}
	if err := exec(audit, r.competition, "award_given"); err == nil {
		t.Error("after down an award's audit row is accepted")
	}
	result := uuid.New()
	if err := exec(`INSERT INTO competition_results (id, competition_id, version, stage_id, strategy, actor_basis, standings_hash)
		VALUES ($1, $2, 1, $3, 'manual', 'leader', repeat('a', 64))`, result, r.competition, r.stage); err != nil {
		t.Fatal(err)
	}
	// What the release before writes, before and after the migration.
	row := `INSERT INTO competition_result_rows (result_id, position, rank, entrant_id, display_name, score) VALUES ($1, 1, 1, $2, 'Ada', 5)`
	if err := exec(row, result, r.entrant); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, competitionAwardsVersion) ||
		!recorded(t, pool, competitionAwardsValidateVersion) {
		t.Fatalf("up again: %v", err)
	}
	var awards string
	if err := pool.QueryRow(ctx, `SELECT awards::text FROM competition_result_rows WHERE result_id = $1`, result).Scan(&awards); err != nil || awards != "[]" {
		t.Errorf("a row from before: %q %v", awards, err)
	}
	if err := exec(audit, r.competition, "award_given"); err != nil {
		t.Errorf("an award's audit row: %v", err)
	}
	if err := exec(readDown(t, competitionAwardsDown)); err == nil || !strings.Contains(err.Error(), "competition awards exist") {
		t.Fatalf("down with an award's audit row: %v", err)
	}

	first, manual := uuid.New(), uuid.New()
	if err := exec(award+`'Birincilik', 'rank_range', 1, 1, 1)`, first, r.competition); err != nil {
		t.Fatal(err)
	}
	if err := exec(award+`'En iyi tasarım', 'manual', NULL, NULL, 2)`, manual, r.competition); err != nil {
		t.Fatal(err)
	}
	give := `INSERT INTO competition_award_recipients (award_id, competition_id, entrant_id) VALUES ($1, $2, $3)`
	if err := exec(give, manual, r.competition, r.entrant); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"no title":                  exec(award+`' ', 'manual', NULL, NULL, 3)`, uuid.New(), r.competition),
		"an unknown kind":           exec(award+`'x', 'random', NULL, NULL, 3)`, uuid.New(), r.competition),
		"a range without its end":   exec(award+`'x', 'rank_range', 1, NULL, 3)`, uuid.New(), r.competition),
		"a range backward":          exec(award+`'x', 'rank_range', 3, 2, 3)`, uuid.New(), r.competition),
		"a manual one with a range": exec(award+`'x', 'manual', 1, 1, 3)`, uuid.New(), r.competition),
		"given twice":               exec(give, manual, r.competition, r.entrant),
		"given to nobody":           exec(give, manual, r.competition, uuid.New()),
		"another competition's":     exec(give, manual, uuid.New(), r.entrant),
		"a published row changed":   exec(`UPDATE competition_result_rows SET awards = '[{"title":"x"}]' WHERE result_id = $1`, result),
		"deleting a given award":    exec(`DELETE FROM competition_awards WHERE id = $1`, manual),
	} {
		if err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	err := exec(`INSERT INTO competition_result_rows (result_id, position, rank, entrant_id, display_name, score, awards)
		VALUES ($1, 2, 2, $2, 'Ada', 5, '{}')`, result, r.entrant)
	if _, constraint := pgCode(err); constraint != "competition_result_rows_awards_check" {
		t.Errorf("awards that are no list: %v", err)
	}
}
