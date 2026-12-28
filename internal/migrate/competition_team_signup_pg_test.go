package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	teamSignupVersion         = "20261228200000"
	teamSignupValidateVersion = "20261228200100"
	teamSignupDown            = teamSignupVersion + "_competition_team_signup.down.sql"
)

// The teams competitors open themselves (docs/competition-team-signup.md): up
// runs again over itself and marks no team that is there; a team has one code,
// kept as a digest that opens no other team. Down refuses while there is such a
// team or the lifecycle record has what a competitor did, and up runs again.
func TestCompetitionTeamSignupMigration(t *testing.T) {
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
	again := func() {
		t.Helper()
		must(`DELETE FROM schema_migrations WHERE version IN (` + teamSignupVersion + `, ` + teamSignupValidateVersion + `)`)
		if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, teamSignupVersion) || !recorded(t, pool, teamSignupValidateVersion) {
			t.Fatalf("up again: %v", err)
		}
	}
	again()

	r := seedCompetition(t, ctx, pool)
	var marked bool
	if err := pool.QueryRow(ctx, `SELECT opened_by_member FROM competition_entrants WHERE id = $1`, r.entrant).Scan(&marked); err != nil || marked {
		t.Fatalf("an organizer's entrant is marked: %t, %v", marked, err)
	}
	const invite = `INSERT INTO competition_team_invites (entrant_id, code_hash, expires_at) VALUES ($1, $2, now() + $3::interval)`
	digest, other := strings.Repeat("a", 64), uuid.New()
	must(`INSERT INTO competition_entrants (id, competition_id, kind, team_name) VALUES ($1, $2, 'team', 'Kediler')`, other, r.competition)
	must(invite, r.entrant, digest, "1 day")
	for _, c := range []struct {
		name string
		args []any
	}{
		{"competition_team_invites_pkey", []any{r.entrant, strings.Repeat("b", 64), "1 day"}},
		{"competition_team_invites_code_key", []any{other, digest, "1 day"}},
		{"competition_team_invites_code_hash_check", []any{other, "7K2M-9QXT-4B8C-HJ5R", "1 day"}},
		{"competition_team_invites_expiry_check", []any{other, strings.Repeat("b", 64), "-1 day"}},
	} {
		if _, name := pgCode(exec(invite, c.args...)); name != c.name {
			t.Errorf("%v: violates %q, want %s", c.args, name, c.name)
		}
	}

	// Rolled back each: a row of the record is never deleted.
	for _, c := range []struct{ sql, says string }{
		{`UPDATE competition_entrants SET opened_by_member = true WHERE kind = 'team'`, "competitors opened teams"},
		{`INSERT INTO competition_audit_events (id, competition_id, kind, actor_basis, data)
			SELECT gen_random_uuid(), id, 'member_left', 'entrant', '{}' FROM competitions`, "the lifecycle record has what a competitor did"},
	} {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, c.sql); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, readDown(t, teamSignupDown)); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("down after %s: %v", c.sql, err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	must(readDown(t, teamSignupDown))
	must(readDown(t, teamSignupDown))
	const record = `INSERT INTO competition_audit_events (id, competition_id, kind, actor_basis, data) VALUES (gen_random_uuid(), $1, 'member_left', $2, '{}')`
	if _, name := pgCode(exec(record, r.competition, "entrant")); name != "competition_audit_events_actor_basis_check" {
		t.Errorf("a competitor's row after down: refused by %q", name)
	}
	if err := exec(record, r.competition, "judge"); err != nil {
		t.Errorf("a judge's row after down: %v", err)
	}
	again()
	if err := exec(record, r.competition, "entrant"); err != nil {
		t.Errorf("a competitor's row: %v", err)
	}
}
