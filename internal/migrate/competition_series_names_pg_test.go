package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	seriesNamesVersion         = "20261224750000"
	seriesNamesValidateVersion = "20261224750100"
	seriesNamesDown            = seriesNamesVersion + "_competition_series_hidden_names.down.sql"
)

// An Entrant of the release before is not marked, and its rows are written as
// they were. Down refuses while a name is hidden in a Series or the record
// says one was shown again; without them Apply brings it back.
func TestCompetitionSeriesHiddenNamesMigration(t *testing.T) {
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
	if err := exec(readDown(t, seriesNamesDown)); err != nil {
		t.Fatalf("down without a hidden name: %v", err)
	}
	shown := `INSERT INTO competition_audit_events (id, competition_id, kind, data) VALUES (gen_random_uuid(), $1, 'name_shown', '{}')`
	if err := exec(shown, r.competition); err == nil {
		t.Error("after down a name shown again is recorded")
	}
	if err := exec(strings.Replace(shown, "name_shown", "award_given", 1), r.competition); err != nil {
		t.Errorf("down took the other kinds too: %v", err)
	}
	if err := exec(readDown(t, seriesNamesDown)); err != nil {
		t.Fatalf("down twice: %v", err)
	}
	if err := exec(`DELETE FROM schema_migrations WHERE version IN (` + seriesNamesVersion + `, ` + seriesNamesValidateVersion + `)`); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, seriesNamesVersion) || !recorded(t, pool, seriesNamesValidateVersion) {
		t.Fatalf("up again: %v", err)
	}
	if err := exec(`INSERT INTO competition_entrants (id, competition_id) VALUES ($1, $2)`, uuid.New(), r.competition); err != nil {
		t.Errorf("an entrant of the release before: %v", err)
	}
	var marked int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM competition_entrants WHERE name_hidden_in_series`).Scan(&marked); err != nil || marked != 0 {
		t.Errorf("%d entrants marked, %v", marked, err)
	}

	refused := func(what string) {
		t.Helper()
		if err := exec(readDown(t, seriesNamesDown)); err == nil || !strings.Contains(err.Error(), "names hidden in a series exist") {
			t.Errorf("down with %s: %v", what, err)
		}
	}
	if err := exec(`UPDATE competition_entrants SET name_hidden_in_series = true WHERE id = $1`, r.entrant); err != nil {
		t.Fatal(err)
	}
	refused("a hidden name")
	if err := exec(`UPDATE competition_entrants SET name_hidden_in_series = false WHERE id = $1`, r.entrant); err != nil {
		t.Fatal(err)
	}
	if err := exec(shown, r.competition); err != nil {
		t.Fatal(err)
	}
	refused("a name shown again")
}
