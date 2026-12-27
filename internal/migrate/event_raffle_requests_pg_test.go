package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const raffleRequestsVersion = "20261226320000"

// One raffle per drawer and key of an Event. Down refuses while a raffle has
// a key; without one it takes the column off and Apply brings it back.
func TestEventRaffleRequestsMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	artlab, sanq := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{artlab, sanq} {
		if err := exec(`INSERT INTO events (id, name, location, owner_team) VALUES ($1, 'Etkinlik', 'YTÜ', 'WEBLAB')`, id); err != nil {
			t.Fatal(err)
		}
	}
	const columns = `id, event_id, title, criteria, eligible_ticket_ids, eligible_count, winner_count, alternate_count, list_hash, seed, algorithm, drawn_by`
	const values = `gen_random_uuid(), $1, 'Çekiliş', '{}', ARRAY[gen_random_uuid()], 1, 1, 0, repeat('0', 64), repeat('0', 64), 'sky-raffle-v1', $2`
	// The release before names no key: its raffles are not in the way of a
	// rollback.
	lead, other := uuid.New(), uuid.New()
	for range 2 {
		if err := exec(`INSERT INTO event_raffles (`+columns+`) VALUES (`+values+`)`, artlab, lead); err != nil {
			t.Fatal(err)
		}
	}
	down := readDown(t, raffleRequestsVersion+"_event_raffle_requests.down.sql")
	if err := exec(down); err != nil {
		t.Fatalf("down without a key: %v", err)
	}
	if err := exec(`DELETE FROM schema_migrations WHERE version = ` + raffleRequestsVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, raffleRequestsVersion) {
		t.Fatalf("up again: %v", err)
	}

	insert := func(event, by uuid.UUID, hash string) error {
		return exec(`INSERT INTO event_raffles (`+columns+`, request_hash) VALUES (`+values+`, $3)`, event, by, hash)
	}
	one, two := strings.Repeat("a", 64), strings.Repeat("b", 64)
	if err := insert(artlab, lead, one); err != nil {
		t.Fatal(err)
	}
	if err := insert(artlab, lead, one); err == nil {
		t.Error("one key twice accepted")
	}
	if err := insert(artlab, lead, "3f0e8e0a"); err == nil {
		t.Error("a plain key accepted")
	}
	for name, err := range map[string]error{
		"another key": insert(artlab, lead, two), "another person's": insert(artlab, other, one), "another Event's": insert(sanq, lead, one),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := exec(down); err == nil || !strings.Contains(err.Error(), "with a request key exist") {
		t.Fatalf("down with a key: %v", err)
	}
}
