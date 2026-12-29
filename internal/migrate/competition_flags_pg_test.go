package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	competitionFlagsVersion = "20261228220000"
	competitionFlagsDown    = competitionFlagsVersion + "_competition_flags.down.sql"
)

// Flags, hints and attempts (docs/competition-flags.md): up runs again over
// itself, and each row has what its kind says. Down refuses while one of them
// exists, drops the tables without, and up brings them back; the ledger is not
// touched.
func TestCompetitionFlagsMigration(t *testing.T) {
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
	tables := []string{"competition_flag_counts", "competition_flag_attempts", "competition_hint_openings", "competition_item_hints", "competition_item_secrets"}
	again := func(want int) {
		t.Helper()
		var got int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public' AND table_name = ANY($1)`, tables).Scan(&got); err != nil || got != want {
			t.Fatalf("%d tables (%v), want %d", got, err, want)
		}
		must(`DELETE FROM schema_migrations WHERE version = ` + competitionFlagsVersion)
		if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, competitionFlagsVersion) {
			t.Fatalf("up again: %v", err)
		}
	}
	again(len(tables))

	item, stage, other := uuid.New(), uuid.New(), uuid.New()
	must(`INSERT INTO competition_items (id, stage_id, position, key) VALUES ($1, $2, 1, 'web')`, item, r.stage)
	must(`INSERT INTO competitions (id, event_id, name) VALUES ($1, $2, 'Başka')`, other, r.event)
	must(`INSERT INTO competition_stages (id, competition_id, position, strategy) VALUES ($1, $2, 2, 'ctf')`, stage, r.competition)
	const (
		secret  = `INSERT INTO competition_item_secrets (id, item_id, position, kind, case_insensitive, key_id, secret) VALUES (gen_random_uuid(), $1, $2, $3, false, decode(repeat('ab', $4), 'hex'), decode(repeat('ab', $5), 'hex'))`
		hint    = `INSERT INTO competition_item_hints (id, item_id, position, cost, body) VALUES ($1, $2, 1, $3, $4)`
		opening = `INSERT INTO competition_hint_openings (hint_id, entrant_id, opened_at) VALUES ($1, $2, now())`
		attempt = `INSERT INTO competition_flag_attempts (id, competition_id, stage_id, item_id, entrant_id, submitted_at, correct) VALUES (gen_random_uuid(), $1, $2, $3, $4, now(), false)`
		count   = `INSERT INTO competition_flag_counts (item_id, entrant_id, wrong) VALUES ($1, $2, $3)`
	)
	opened := uuid.New()
	must(secret, item, 1, "static", 8, 32)
	must(secret, item, 2, "regex", 8, 29)
	must(hint, opened, item, 0, "Başlığa bakın")
	must(opening, opened, r.entrant)
	must(attempt, r.competition, r.stage, item, r.entrant)
	must(count, item, r.entrant, 1)
	for _, c := range []struct {
		name, sql string
		args      []any
	}{
		{"competition_item_secrets_position_key", secret, []any{item, 2, "static", 8, 32}},
		{"competition_item_secrets_position_check", secret, []any{item, 0, "static", 8, 32}},
		{"competition_item_secrets_kind_check", secret, []any{item, 3, "plain", 8, 32}},
		{"competition_item_secrets_key_check", secret, []any{item, 3, "static", 7, 32}},
		{"competition_item_secrets_secret_check", secret, []any{item, 3, "static", 8, 31}},
		{"competition_item_secrets_secret_check", secret, []any{item, 3, "regex", 8, 28}},
		{"competition_item_hints_cost_check", hint, []any{uuid.New(), item, -1, "x"}},
		{"competition_item_hints_body_check", hint, []any{uuid.New(), item, 1, "  "}},
		{"competition_hint_openings_pkey", opening, []any{opened, r.entrant}},
		{"competition_flag_attempts_stage_fkey", attempt, []any{other, r.stage, item, r.entrant}},
		{"competition_flag_attempts_item_fkey", attempt, []any{r.competition, stage, item, r.entrant}},
		{"competition_flag_attempts_entrant_fkey", attempt, []any{r.competition, r.stage, item, uuid.New()}},
		{"competition_flag_counts_pkey", count, []any{item, r.entrant, 1}},
		{"competition_flag_counts_wrong_check", count, []any{item, r.entrant, 0}},
	} {
		if _, name := pgCode(exec(c.sql, c.args...)); name != c.name {
			t.Errorf("violates %q, want %s", name, c.name)
		}
	}

	for _, table := range tables {
		if err := exec(readDown(t, competitionFlagsDown)); err == nil || !strings.Contains(err.Error(), "refusing") {
			t.Fatalf("down before %s is empty: %v", table, err)
		}
		must(`DELETE FROM ` + table)
	}
	must(readDown(t, competitionFlagsDown))
	must(readDown(t, competitionFlagsDown))
	again(0)
}
