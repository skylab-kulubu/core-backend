package migrate_test

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const certificateMailNotificationVersion = "20261222100000"

// Up, down and up again: the column comes and goes, and rows there are read
// as mails by address.
func TestCertificateMailNotificationMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	column := func() (def string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT COALESCE((SELECT column_default || ' ' || is_nullable FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'certificate_mails' AND column_name = 'via_notification'), '')`).Scan(&def); err != nil {
			t.Fatal(err)
		}
		return def
	}
	if _, err := pool.Exec(ctx, readDown(t, certificateMailNotificationVersion+"_certificate_mail_notification.down.sql")); err != nil {
		t.Fatal(err)
	}
	if got := column(); got != "" {
		t.Fatalf("after down: %q", got)
	}
	for range 2 {
		if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+certificateMailNotificationVersion); err != nil {
			t.Fatal(err)
		}
		if err := migrate.Apply(ctx, pool); err != nil {
			t.Fatal(err)
		}
		if got := column(); got != "false NO" || !recorded(t, pool, certificateMailNotificationVersion) {
			t.Fatalf("up: %q", got)
		}
	}
}
