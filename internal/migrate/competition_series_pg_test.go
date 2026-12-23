package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	competitionSeriesVersion         = "20261224000000"
	competitionSeriesValidateVersion = "20261224000100"
	competitionSeriesDown            = competitionSeriesVersion + "_competition_series.down.sql"
)

// A Series keeps the setting its rule needs and an address of its own; an
// audit row is a Competition's or a Series', never both or neither. The
// release before writes its rows as it did. Down refuses while a Series
// exists; without one Apply brings it back.
func TestCompetitionSeriesMigration(t *testing.T) {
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
	ofCompetition := `INSERT INTO competition_audit_events (id, competition_id, kind, data) VALUES (gen_random_uuid(), $1, 'created', '{}')`
	if err := exec(ofCompetition, r.competition); err != nil {
		t.Fatal(err)
	}
	if err := exec(readDown(t, competitionSeriesDown)); err != nil {
		t.Fatalf("down without a series: %v", err)
	}
	if err := exec(`DELETE FROM schema_migrations WHERE version IN (` + competitionSeriesVersion + `, ` + competitionSeriesValidateVersion + `)`); err != nil {
		t.Fatal(err)
	}
	if err := exec(`INSERT INTO competition_audit_events (id, kind, data) VALUES (gen_random_uuid(), 'created', '{}')`); err == nil {
		t.Error("after down an audit row of nothing is accepted")
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, competitionSeriesVersion) ||
		!recorded(t, pool, competitionSeriesValidateVersion) {
		t.Fatalf("up again: %v", err)
	}

	series := uuid.New()
	if err := exec(`INSERT INTO competition_series (id, slug, name, owner_team, created_by) VALUES ($1, 'agc', 'AGC', 'AGC', $2)`, series, r.user); err != nil {
		t.Fatal(err)
	}
	if err := exec(`UPDATE competitions SET series_id = $2 WHERE id = $1`, r.competition, series); err != nil {
		t.Fatal(err)
	}
	if err := exec(ofCompetition, r.competition); err != nil {
		t.Errorf("a competition's row: %v", err)
	}
	if err := exec(`INSERT INTO competition_audit_events (id, series_id, kind, data) VALUES (gen_random_uuid(), $1, 'created', '{}')`, series); err != nil {
		t.Errorf("a series' row: %v", err)
	}
	period := `INSERT INTO competition_series_periods (id, series_id, slug, name, starts_on, ends_on) VALUES (gen_random_uuid(), $1, 'guz', 'Güz', `
	if err := exec(period+`'2026-09-01', '2027-01-31')`, series); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"a row of both":            exec(`INSERT INTO competition_audit_events (id, competition_id, series_id, kind, data) VALUES (gen_random_uuid(), $1, $2, 'created', '{}')`, r.competition, series),
		"a row of neither":         exec(`INSERT INTO competition_audit_events (id, kind, data) VALUES (gen_random_uuid(), 'created', '{}')`),
		"a taken slug":             exec(`INSERT INTO competition_series (id, slug, name, owner_team) VALUES (gen_random_uuid(), 'agc', 'x', 'AGC')`),
		"best_n without its count": exec(`UPDATE competition_series SET aggregation = 'best_n' WHERE id = $1`, series),
		"rank_points without any":  exec(`UPDATE competition_series SET aggregation = 'rank_points' WHERE id = $1`, series),
		"an unknown rule":          exec(`UPDATE competition_series SET tie_rule = 'coin' WHERE id = $1`, series),
		"a period's slug twice":    exec(period+`'2028-09-01', '2029-01-31')`, series),
		"a period backward":        exec(strings.Replace(period, "'guz'", "'bahar'", 1)+`'2028-09-02', '2028-09-01')`, series),
		"deleting the series":      exec(`DELETE FROM competition_series WHERE id = $1`, series),
		"an unknown series":        exec(`UPDATE competitions SET series_id = gen_random_uuid() WHERE id = $1`, r.competition),
	} {
		if err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := exec(readDown(t, competitionSeriesDown)); err == nil || !strings.Contains(err.Error(), "competition series exist") {
		t.Fatalf("down with a series: %v", err)
	}
}
