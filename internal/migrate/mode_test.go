package migrate_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

func TestModeFromEnv(t *testing.T) {
	for raw, want := range map[string]migrate.Mode{"": migrate.ModeApply, " apply ": migrate.ModeApply, "off": migrate.ModeOff} {
		got, err := migrate.ModeFromEnv(func(key string) string {
			if key != migrate.ModeEnv {
				t.Fatalf("read %s", key)
			}
			return raw
		})
		if err != nil || got != want {
			t.Errorf("%q: %q %v, want %q", raw, got, err, want)
		}
	}
	if _, err := migrate.ModeFromEnv(func(string) string { return "yes" }); err == nil {
		t.Error("an unknown mode was accepted")
	}
}

func TestDatabaseURLFromEnvPrefersTheMigrationsAddress(t *testing.T) {
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"DATABASE_URL": "app", "DATABASE_MIGRATIONS_URL": " owner "}, "owner"},
		{map[string]string{"DATABASE_URL": " app ", "DATABASE_MIGRATIONS_URL": "  "}, "app"},
		{map[string]string{}, ""},
	} {
		if got := migrate.DatabaseURLFromEnv(func(key string) string { return c.env[key] }); got != c.want {
			t.Errorf("%v: %q, want %q", c.env, got, c.want)
		}
	}
}

// With DATABASE_MIGRATIONS_MODE=off core takes no connection for the
// migrations: a database that answers nobody is no error.
func TestOnStartupOffTakesNoConnection(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://nobody@127.0.0.1:1/none?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if ran, err := migrate.OnStartup(context.Background(), migrate.ModeOff, pool); ran || err != nil {
		t.Fatalf("OnStartup(off) = %v %v", ran, err)
	}
	if stat := pool.Stat(); stat.TotalConns() != 0 {
		t.Fatalf("%d connections opened", stat.TotalConns())
	}
}
