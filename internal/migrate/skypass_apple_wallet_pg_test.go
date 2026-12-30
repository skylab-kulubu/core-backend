package migrate_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

const skypassAppleWalletVersion = "20261228120000"

// Up, down with a pass there, and up again: the passes are core's alone, so
// rolling back needs nothing withdrawn first.
func TestSkyPassAppleWalletMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	holder := uuid.New()
	if _, _, err := user.NewService(user.NewPostgresStore(pool)).Ensure(ctx, holder, user.Profile{Email: "apple-holder@example.test"}); err != nil {
		t.Fatal(err)
	}
	insert := func(passID string) error {
		_, err := pool.Exec(ctx, `INSERT INTO skypass_apple_wallet_passes (pass_id, user_id) VALUES ($1, $2)`, passID, holder)
		return err
	}
	if err := insert("AAAAAAAAAAAAAAAAAAAAAAAAAA"); err != nil {
		t.Fatal(err)
	}
	if insert("BBBBBBBBBBBBBBBBBBBBBBBBBB") == nil {
		t.Fatal("two passes of one person")
	}
	if _, err := pool.Exec(ctx, readDown(t, skypassAppleWalletVersion+"_skypass_apple_wallet_passes.down.sql")); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+skypassAppleWalletVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, skypassAppleWalletVersion) {
		t.Fatalf("up again: %v", err)
	}
	if err := insert("CCCCCCCCCCCCCCCCCCCCCCCCCC"); err != nil {
		t.Fatalf("a pass after up again: %v", err)
	}
}
