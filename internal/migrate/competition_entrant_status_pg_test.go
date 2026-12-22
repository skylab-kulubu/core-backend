package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	entrantStatusVersion         = "20261223120000"
	entrantStatusValidateVersion = "20261223121000"
)

// Who changed an Entrant's status is an active account and is forgotten
// with it; a ledger row's restoration names its reason, and neither changes
// later. Down refuses while either is there; without them it takes the
// columns off and Apply brings them back.
func TestCompetitionEntrantStatusMigration(t *testing.T) {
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
	down := readDown(t, entrantStatusVersion+"_competition_entrant_status.down.sql")
	if err := exec(down); err != nil {
		t.Fatalf("down without a change: %v", err)
	}
	if err := exec(`DELETE FROM schema_migrations WHERE version IN (` + entrantStatusVersion + `, ` + entrantStatusValidateVersion + `)`); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, entrantStatusVersion) ||
		!recorded(t, pool, entrantStatusValidateVersion) {
		t.Fatalf("up again: %v", err)
	}

	revoked := uuid.New()
	if err := exec(`INSERT INTO competition_submissions (id, competition_id, stage_id, entrant_id, source, value, revoked_at, revoke_reason)
		VALUES ($1, $2, $3, $4, 'manual', 30000, now(), 'yanlış')`, revoked, r.competition, r.stage, r.entrant); err != nil {
		t.Fatal(err)
	}
	restore := func(reason *string) (uuid.UUID, error) {
		id := uuid.New()
		return id, exec(`INSERT INTO competition_submissions (id, competition_id, stage_id, entrant_id, source, value, restores_id, restore_reason)
			VALUES ($1, $2, $3, $4, 'manual', 30000, $5, $6)`, id, r.competition, r.stage, r.entrant, revoked, reason)
	}
	if _, err := restore(nil); err == nil {
		t.Error("a restoration without a reason accepted")
	}
	reason := "Doğruymuş"
	row, err := restore(&reason)
	if err != nil {
		t.Fatal(err)
	}
	if _, constraint := pgCode(exec(`UPDATE competition_submissions SET restore_reason = 'başka' WHERE id = $1`, row)); constraint != "competition_ledger_append_only" {
		t.Errorf("the restoration's reason changed: %s", constraint)
	}
	if err := exec(down); err == nil || !strings.Contains(err.Error(), "restored scores exist") {
		t.Fatalf("down with a restored score: %v", err)
	}

	if err := exec(`UPDATE competition_entrants SET status = 'withdrawn', status_reason = 'gelemedi', status_changed_at = now(),
		status_changed_by = $2, status_basis = 'leader' WHERE id = $1`, r.entrant, r.user); err != nil {
		t.Fatal(err)
	}
	if err := exec(`UPDATE competition_entrants SET status_basis = 'everyone' WHERE id = $1`, r.entrant); err == nil {
		t.Error("an unknown basis accepted")
	}
	if err := exec(`DELETE FROM users WHERE id = $1`, r.user); err != nil {
		t.Fatalf("purge who changed it: %v", err)
	}
	var by *uuid.UUID
	var status string
	if err := pool.QueryRow(ctx, `SELECT status_changed_by, status FROM competition_entrants WHERE id = $1`, r.entrant).Scan(&by, &status); err != nil ||
		by != nil || status != "withdrawn" {
		t.Fatalf("after the purge: %v %s %v", by, status, err)
	}
}
