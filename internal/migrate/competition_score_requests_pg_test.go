package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const scoreRequestsVersion = "20261223190000"

// A score's request digest is a digest, one per Entrant of a request, and
// never edited. Down refuses while a row has one; without one it takes the
// column off and Apply brings it back.
func TestCompetitionScoreRequestsMigration(t *testing.T) {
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
	// Each row is revoked: one live score per Entrant is another rule.
	insert := func(hash *string) (uuid.UUID, error) {
		id := uuid.New()
		return id, exec(`INSERT INTO competition_submissions (id, competition_id, stage_id, entrant_id, source, value, recorded_by, request_hash, revoked_at, revoke_reason)
			VALUES ($1, $2, $3, $4, 'manual', 30000, $5, $6, now(), 'Hatalı')`, id, r.competition, r.stage, r.entrant, r.user, hash)
	}
	for range 2 {
		if _, err := insert(nil); err != nil {
			t.Fatal(err)
		}
	}
	down := readDown(t, scoreRequestsVersion+"_competition_score_requests.down.sql")
	if err := exec(down); err != nil {
		t.Fatalf("down without a key: %v", err)
	}
	if err := exec(`DELETE FROM schema_migrations WHERE version = ` + scoreRequestsVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, scoreRequestsVersion) {
		t.Fatalf("up again: %v", err)
	}

	one, two, plain := strings.Repeat("a", 64), strings.Repeat("b", 64), "3f0e8e0a"
	row, err := insert(&one)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := insert(&one); err == nil {
		t.Error("one key twice for an Entrant accepted")
	}
	if _, err := insert(&two); err != nil {
		t.Errorf("another key: %v", err)
	}
	if _, err := insert(&plain); err == nil {
		t.Error("a plain key accepted")
	}
	if err := exec(`UPDATE competition_submissions SET request_hash = NULL WHERE id = $1`, row); err == nil {
		t.Error("the key changed")
	}
	if err := exec(down); err == nil || !strings.Contains(err.Error(), "with a request key exist") {
		t.Fatalf("down with a key: %v", err)
	}
}
