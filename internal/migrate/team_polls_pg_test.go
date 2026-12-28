package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	teamPollsVersion = "20261222190000"
	teamPollsDown    = teamPollsVersion + "_team_polls.down.sql"
)

// A Team's polls (docs/team-workspace.md "Polls"): the up migration runs
// again over itself; a vote is one per person and option and of a known
// value; a close comes with the number of voters; down refuses while a poll
// is kept and drops the tables once there is none; up again.
func TestTeamPollsMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	again := func(want int) {
		t.Helper()
		var got int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public' AND table_name LIKE 'team\_poll%'`).Scan(&got); err != nil || got != want {
			t.Fatalf("%d poll tables (%v), want %d", got, err, want)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+teamPollsVersion); err != nil {
			t.Fatal(err)
		}
		if err := migrate.Apply(ctx, pool); err != nil {
			t.Fatal(err)
		}
		if !recorded(t, pool, teamPollsVersion) {
			t.Fatal("not recorded")
		}
	}
	again(5)
	if _, err := pool.Exec(ctx, `
		WITH p AS (INSERT INTO team_polls (id, team_group_id, title, kind, closes_at)
			VALUES ('00000000-0000-0000-0000-0000000000c1', gen_random_uuid(), 'Proje', 'ideas', now()) RETURNING id)
		INSERT INTO team_poll_options (id, poll_id, position, title) SELECT '00000000-0000-0000-0000-0000000000c2', id, 0, 'Drone' FROM p`); err != nil {
		t.Fatal(err)
	}
	vote := `INSERT INTO team_poll_votes (option_id, user_id, value) VALUES ('00000000-0000-0000-0000-0000000000c2', '00000000-0000-0000-0000-0000000000c3', `
	if _, err := pool.Exec(ctx, vote+`1)`); err != nil {
		t.Fatal(err)
	}
	for name, statement := range map[string]string{
		"team_poll_votes_pkey":           vote + `0)`,
		"team_poll_votes_value_check":    vote + `2)`,
		"team_polls_closed_check":        `UPDATE team_polls SET closed_at = now()`,
		"team_polls_kind_check":          `UPDATE team_polls SET kind = 'ranked'`,
		"team_poll_options_position_key": `INSERT INTO team_poll_options (id, poll_id, position, title) SELECT gen_random_uuid(), id, 0, 'x' FROM team_polls`,
		"team_poll_option_totals_check":  `INSERT INTO team_poll_option_totals SELECT id, -1, 0, 0 FROM team_poll_options`,
		"team_poll_options_poll_id_fkey": `INSERT INTO team_poll_options (id, poll_id, position, title) VALUES (gen_random_uuid(), gen_random_uuid(), 0, 'x')`,
		"team_polls_weights_check":       `UPDATE team_polls SET weight_support = 101`,
		"team_poll_options_title_check":  `UPDATE team_poll_options SET title = ''`,
		"team_polls_visibility_check":    `UPDATE team_polls SET result_visibility = 'never'`,
	} {
		if _, err := pool.Exec(ctx, statement); err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := pool.Exec(ctx, readDown(t, teamPollsDown)); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("down with a poll kept: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM team_polls`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, readDown(t, teamPollsDown)); err != nil {
		t.Fatal(err)
	}
	again(0)
}
