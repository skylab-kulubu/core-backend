package event_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
)

// The database answers the public reads as the memory store does
// (checkPublicReads): its SQL decides the statuses, the ended, the 90-day
// window, the order and the cursor.
func TestPublicReadsPostgres(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	checkPublicReads(t, event.NewPostgresStore(pool), func() uuid.UUID {
		id := uuid.New()
		if _, err := pool.Exec(ctx, `INSERT INTO seasons (id, name) VALUES ($1, '2026-2027')`, id); err != nil {
			t.Fatal(err)
		}
		return id
	})
}
