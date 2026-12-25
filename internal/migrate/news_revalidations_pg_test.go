package migrate_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

// One message per News and surface waits; down refuses while one does, and
// Apply brings the table back.
func TestNewsRevalidationsMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	newsID := uuid.New()
	owe := func(event string) error {
		_, err := pool.Exec(ctx, `INSERT INTO news_revalidations (id, news_id, surface, slug, kind, event, created_at, next_attempt_at)
			VALUES ($1, $2, 'ana-site', 'a', 'haber', $3, now(), now())`, uuid.New(), newsID, event)
		return err
	}
	if _, constraint := pgCode(owe("baska")); constraint != "news_revalidations_event_check" {
		t.Errorf("another event: %q", constraint)
	}
	if err := owe("published"); err != nil {
		t.Fatal(err)
	}
	if _, constraint := pgCode(owe("removed")); constraint != "news_revalidations_pkey" {
		t.Errorf("two messages: %q", constraint)
	}
	down := readDown(t, "20261223142000_news_revalidations.down.sql")
	if _, err := pool.Exec(ctx, down); err == nil {
		t.Fatal("rolled back over a waiting message")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM news_revalidations`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = 20261223142000`); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, "20261223142000") {
		t.Fatalf("up again: %v", err)
	}
}
