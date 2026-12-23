package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const adjustmentWritesVersion = "20261223110000"

// An adjustment keeps its writer's basis for good, its revoker's from the
// revocation on, and whom a tiebreak decides over; ahead_of is a tiebreak's
// only. Down refuses while a row exists; without one it takes the columns
// off and Apply brings them back.
func TestCompetitionAdjustmentWritesMigration(t *testing.T) {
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
	columns := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns
			WHERE table_name = 'competition_adjustments' AND column_name IN ('actor_basis', 'revoked_basis', 'ahead_of')`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	down := readDown(t, adjustmentWritesVersion+"_competition_adjustment_writes.down.sql")
	if err := exec(down); err != nil {
		t.Fatalf("down without a row: %v", err)
	}
	if err := exec(`DELETE FROM schema_migrations WHERE version = ` + adjustmentWritesVersion); err != nil {
		t.Fatal(err)
	}
	if n := columns(); n != 0 {
		t.Fatalf("after down: %d columns", n)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, adjustmentWritesVersion) || columns() != 3 {
		t.Fatalf("up again: %v", err)
	}

	insert := func(kind string, aheadOf []uuid.UUID, basis string) (uuid.UUID, error) {
		id := uuid.New()
		return id, exec(`INSERT INTO competition_adjustments (id, competition_id, stage_id, entrant_id, kind, value, ahead_of, reason, actor_basis)
			VALUES ($1, $2, $3, $4, $5, 0, $6, 'Gerekçe', $7)`, id, r.competition, r.stage, r.entrant, kind, aheadOf, basis)
	}
	row, err := insert("tiebreak", []uuid.UUID{uuid.New()}, "leader")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := insert("bonus", []uuid.UUID{uuid.New()}, "leader"); err == nil {
		t.Error("a bonus with ahead_of accepted")
	}
	if _, err := insert("tiebreak", []uuid.UUID{}, "leader"); err == nil {
		t.Error("a tiebreak over nobody accepted")
	}
	if _, err := insert("bonus", nil, "everyone"); err == nil {
		t.Error("an unknown basis accepted")
	}
	for name, q := range map[string]string{
		"the writer's basis":         `UPDATE competition_adjustments SET actor_basis = 'privileged' WHERE id = $1`,
		"whom it decides over":       `UPDATE competition_adjustments SET ahead_of = NULL WHERE id = $1`,
		"a revoker without revoking": `UPDATE competition_adjustments SET revoked_basis = 'leader' WHERE id = $1`,
	} {
		if err := exec(q, row); err == nil {
			t.Errorf("%s changed", name)
		}
	}
	if err := exec(`UPDATE competition_adjustments SET revoked_at = now(), revoke_reason = 'itiraz', revoked_basis = 'privileged' WHERE id = $1`, row); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if err := exec(`UPDATE competition_adjustments SET revoked_basis = 'leader' WHERE id = $1`, row); err == nil {
		t.Error("the revoker's basis changed after the revocation")
	}
	if err := exec(down); err == nil || !strings.Contains(err.Error(), "competition adjustments exist") {
		t.Fatalf("down with a row: %v", err)
	}
}
