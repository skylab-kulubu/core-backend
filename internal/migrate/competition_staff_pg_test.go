package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	competitionStaffVersion = "20261224500000"
	competitionStaffDown    = competitionStaffVersion + "_competition_staff.down.sql"
)

// A person is staff of a Competition once at a time, and again once taken
// back; an account being deleted is named nowhere in a row, and clearing one
// name does not check the others. The up migration runs again over itself;
// down refuses while a row exists and drops the table without one, up adds it
// back.
func TestCompetitionStaffMigration(t *testing.T) {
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
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	leaving := uuid.New()
	must("user", exec(`INSERT INTO users (id, email) VALUES ($1, 'leaving@example.test')`, leaving))
	grant := `INSERT INTO competition_staff (id, competition_id, user_id, granted_by) VALUES (gen_random_uuid(), $1, $2, $3)`
	revoke := `UPDATE competition_staff SET revoked_at = now(), revoked_by = $2 WHERE user_id = $1 AND revoked_at IS NULL`
	must("grant", exec(grant, r.competition, r.user, leaving))
	if code, name := pgCode(exec(grant, r.competition, r.user, nil)); code != "23505" || name != "competition_staff_live_key" {
		t.Fatalf("a second live row: %s %s", code, name)
	}
	must("revoke", exec(revoke, r.user, leaving))
	must("grant again", exec(grant, r.competition, r.user, r.user))
	if err := exec(`UPDATE competition_staff SET revoked_by = $1 WHERE revoked_at IS NULL`, r.user); err == nil {
		t.Fatal("a live row says who took it back")
	}
	if err := exec(grant, r.competition, uuid.New(), nil); err == nil {
		t.Fatal("no account was assigned")
	}

	must("deletion", exec(`UPDATE users SET account_state = 'deletion_pending' WHERE id = $1`, leaving))
	for what, err := range map[string]error{
		"an account being deleted is assigned":         exec(grant, r.competition, leaving, nil),
		"an account being deleted assigns":             exec(grant, r.competition, r.user, leaving),
		"an account being deleted takes somebody back": exec(revoke, r.user, leaving),
	} {
		if code, name := pgCode(err); code != "23514" || name != "active_account_reference" {
			t.Errorf("%s: %v", what, err)
		}
	}
	// The erasure clears the names one by one.
	must("clear the granter", exec(`UPDATE competition_staff SET granted_by = NULL WHERE granted_by = $1`, leaving))
	must("clear the revoker", exec(`UPDATE competition_staff SET revoked_by = NULL WHERE revoked_by = $1`, leaving))

	again := func() {
		t.Helper()
		must("forget", exec(`DELETE FROM schema_migrations WHERE version = `+competitionStaffVersion))
		must("up", migrate.Apply(ctx, pool))
		if !recorded(t, pool, competitionStaffVersion) {
			t.Fatal("not recorded")
		}
	}
	count := func() (n int) {
		t.Helper()
		must("count", pool.QueryRow(ctx, `SELECT count(*) FROM competition_staff`).Scan(&n))
		return n
	}
	again()
	if n := count(); n != 2 {
		t.Fatalf("%d rows after up again", n)
	}
	if err := exec(readDown(t, competitionStaffDown)); err == nil || !strings.Contains(err.Error(), "competition staff exist") {
		t.Fatalf("down with staff: %v", err)
	}
	must("no staff", exec(`DELETE FROM competition_staff`))
	must("down", exec(readDown(t, competitionStaffDown)))
	must("down twice", exec(readDown(t, competitionStaffDown)))
	again()
	if n := count(); n != 0 {
		t.Fatalf("%d rows after down and up", n)
	}
}
