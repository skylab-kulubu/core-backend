package user_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Two profile writes at the same time, each of another field, both stay:
// neither writes back what it read before the other's write.
func TestPostgresConcurrentProfileWritesKeepEachOther(t *testing.T) {
	pool := testpostgres.StartMigrated(t)
	ctx := context.Background()
	store := user.NewPostgresStore(pool)
	users := user.NewService(store)
	id := uuid.New()
	if _, _, err := users.Ensure(ctx, id, user.Profile{Email: "ada@example.com", FirstName: "Ada", LastName: "Lovelace"}); err != nil {
		t.Fatal(err)
	}

	// The row is held until both writes wait for it, so both began before
	// either was made.
	hold, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(ctx) }()
	if _, err := hold.Exec(ctx, `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`, id); err != nil {
		t.Fatal(err)
	}
	linkedin, phone := "https://www.linkedin.com/in/ada", "+905551112233"
	done := make(chan error, 2)
	go func() {
		_, err := users.Patch(ctx, id, user.ProfilePatch{Linkedin: &linkedin})
		done <- err
	}()
	go func() {
		_, err := users.Patch(ctx, id, user.ProfilePatch{Phone: &phone})
		done <- err
	}()
	deadline := time.Now().Add(10 * time.Second)
	for waiting := 0; waiting < 2; time.Sleep(10 * time.Millisecond) {
		if err := pool.QueryRow(ctx, `
			SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%users%'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of 2 writes wait for the row", waiting)
		}
	}
	if err := hold.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	got, err := store.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Linkedin != linkedin || got.Phone != phone {
		t.Fatalf("linkedin %q, phone %q: one write lost the other", got.Linkedin, got.Phone)
	}
}
