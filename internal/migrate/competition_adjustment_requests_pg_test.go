package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	adjustmentRequestsVersion   = "20261223140000"
	adjustmentRequestKeyVersion = "20261223140100"
)

// One adjustment per author and key of a Competition; the key's digest is
// never edited. Down refuses while a row has one; without one it takes the
// column off and Apply brings it back.
func TestCompetitionAdjustmentRequestsMigration(t *testing.T) {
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
	insert := func(by *uuid.UUID, hash *string) (uuid.UUID, error) {
		id := uuid.New()
		return id, exec(`INSERT INTO competition_adjustments (id, competition_id, stage_id, entrant_id, kind, value, reason, recorded_by, request_hash)
			VALUES ($1, $2, $3, $4, 'penalty', 10000, 'Geç teslim', $5, $6)`, id, r.competition, r.stage, r.entrant, by, hash)
	}
	// Rows without a key are not in the way of a rollback.
	for range 2 {
		if _, err := insert(&r.user, nil); err != nil {
			t.Fatal(err)
		}
	}
	down := readDown(t, adjustmentRequestsVersion+"_competition_adjustment_requests.down.sql")
	if err := exec(readDown(t, adjustmentRequestKeyVersion+"_competition_adjustment_request_key.down.sql")); err != nil {
		t.Fatalf("the index's down: %v", err)
	}
	if err := exec(down); err != nil {
		t.Fatalf("down without a key: %v", err)
	}
	if err := exec(`DELETE FROM schema_migrations WHERE version IN (` + adjustmentRequestsVersion + `, ` + adjustmentRequestKeyVersion + `)`); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, adjustmentRequestsVersion) || !recorded(t, pool, adjustmentRequestKeyVersion) {
		t.Fatalf("up again: %v", err)
	}

	one, two, plain := strings.Repeat("a", 64), strings.Repeat("b", 64), "3f0e8e0a"
	row, err := insert(&r.user, &one)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := insert(&r.user, &one); err == nil {
		t.Error("one key twice accepted")
	}
	if _, err := insert(&r.user, &two); err != nil {
		t.Errorf("another key: %v", err)
	}
	if _, err := insert(&r.user, &plain); err == nil {
		t.Error("a plain key accepted")
	}
	if err := exec(`UPDATE competition_adjustments SET request_hash = NULL WHERE id = $1`, row); err == nil {
		t.Error("the key changed")
	}
	if err := exec(down); err == nil || !strings.Contains(err.Error(), "with a request key exist") {
		t.Fatalf("down with a key: %v", err)
	}
}
