package skypass

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The store against PostgreSQL: one pass a person, gone once it ends, and
// the account reference guard.
func TestPostgresAppleWalletStore(t *testing.T) {
	pool := testpostgres.StartMigrated(t)
	ctx := context.Background()
	users := user.NewPostgresStore(pool)
	person := func(email string) uuid.UUID {
		id := uuid.New()
		if _, _, err := user.NewService(users).Ensure(ctx, id, user.Profile{Email: email}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	ada, grace := person("apple-ada@example.test"), person("apple-grace@example.test")
	store := NewPostgresAppleWalletStore(pool)
	at := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	if _, ok, err := store.PassOf(ctx, ada); ok || err != nil {
		t.Fatalf("before %v %v", ok, err)
	}
	first, err := store.CreatePass(ctx, ada, "AAAAAAAAAAAAAAAAAAAAAAAAAA", at)
	if err != nil || first.PassID != "AAAAAAAAAAAAAAAAAAAAAAAAAA" || first.UserID != ada || !first.CreatedAt.Equal(at) {
		t.Fatalf("create %+v %v", first, err)
	}
	// A second request finds the first one's pass.
	if again, err := store.CreatePass(ctx, ada, "BBBBBBBBBBBBBBBBBBBBBBBBBB", at); err != nil || again.PassID != first.PassID {
		t.Fatalf("second create %+v %v", again, err)
	}
	if got, ok, err := store.PassByID(ctx, first.PassID); !ok || err != nil || got.UserID != ada {
		t.Fatalf("by id %+v %v %v", got, ok, err)
	}
	// The pass id format is the database's too.
	_, err = store.CreatePass(ctx, grace, "lower-case", at)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.ConstraintName != "skypass_apple_wallet_passes_pass_id_check" {
		t.Fatalf("a malformed pass id: %v", err)
	}

	if n, err := store.DeleteOf(ctx, ada); n != 1 || err != nil {
		t.Fatalf("end %d %v", n, err)
	}
	if _, ok, err := store.PassByID(ctx, first.PassID); ok || err != nil {
		t.Fatalf("an ended pass %v %v", ok, err)
	}
	if n, err := store.DeleteOf(ctx, ada); n != 0 || err != nil {
		t.Fatalf("end again %d %v", n, err)
	}
	if next, err := store.CreatePass(ctx, ada, "CCCCCCCCCCCCCCCCCCCCCCCCCC", at); err != nil || next.PassID != "CCCCCCCCCCCCCCCCCCCCCCCCCC" {
		t.Fatalf("new pass %+v %v", next, err)
	}

	// A person being erased gets no new pass.
	if _, err := users.RequestDeletion(ctx, ada, nil); err != nil {
		t.Fatal(err)
	}
	if n, err := store.DeleteOf(ctx, ada); n != 1 || err != nil {
		t.Fatalf("erase %d %v", n, err)
	}
	if _, err := store.CreatePass(ctx, ada, "DDDDDDDDDDDDDDDDDDDDDDDDDD", at); !errors.Is(err, ErrNotFound) {
		t.Fatalf("pass for a person being erased: %v", err)
	}
}
