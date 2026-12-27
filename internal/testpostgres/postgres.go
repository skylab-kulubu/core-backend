// Package testpostgres provides a disposable PostgreSQL fixture for integration tests.
package testpostgres

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DefaultImage is the PostgreSQL the fixture starts: the major version
// deploy/compose.yaml runs locally.
const DefaultImage = "postgres:17-alpine"

// ImageEnv names the variable that replaces DefaultImage. CI sets it to the
// major version production runs (18), so the tests run against that.
const ImageEnv = "CORE_TEST_POSTGRES_IMAGE"

// ServerEnv names a running PostgreSQL server, as a URL whose user may
// create databases (postgres://postgres:postgres@127.0.0.1:5432/postgres).
// When it is set, the tests' databases are created on that server instead of
// one the package starts: CI runs one server per job.
const ServerEnv = "CORE_TEST_POSTGRES_URL"

func image() string {
	if image := os.Getenv(ImageEnv); image != "" {
		return image
	}
	return DefaultImage
}

// Start returns an empty database of t's own, dropped after t. Its server is
// the one ServerEnv names, else a container the tests of the package share.
// Tests are skipped when Docker is unavailable.
func Start(t testing.TB) *pgxpool.Pool {
	t.Helper()
	return sharedServer(t).create(t, "template1")
}

// StartMigrated is Start with every migration applied: the database is a copy
// of a template the package's first caller migrates (migrate.Apply), so the
// migrations run once a package and not once a test. Tests of the migrations
// themselves use Start and apply them.
func StartMigrated(t testing.TB) *pgxpool.Pool {
	t.Helper()
	s := sharedServer(t)
	template, err := s.migrated()
	if err != nil {
		t.Fatalf("migrate the template database: %v", err)
	}
	return s.create(t, template)
}

// TablesHolding names the public tables with a row that has text in any of
// its columns, in order.
func TablesHolding(t testing.TB, pool *pgxpool.Pool, text string) []string {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `
		SELECT oid::regclass::text FROM pg_class
		WHERE relkind IN ('r', 'p') AND relnamespace = 'public'::regnamespace ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	var holding []string
	for _, table := range tables {
		var found bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+table+` x WHERE position($1 IN x::text) > 0)`, text).Scan(&found); err != nil {
			t.Fatal(err)
		}
		if found {
			holding = append(holding, table)
		}
	}
	return holding
}

// WaitForBlockedQuery waits until another connection is blocked on a lock
// while executing SQL containing fragment. It makes database race tests
// deterministic without sleeps tied to machine speed.
func WaitForBlockedQuery(t testing.TB, pool *pgxpool.Pool, fragment string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var blocked bool
		err := pool.QueryRow(context.Background(), `
			SELECT EXISTS (
				SELECT 1
				FROM pg_stat_activity
				WHERE datname = current_database()
				  AND pid <> pg_backend_pid()
				  AND wait_event_type = 'Lock'
				  AND query LIKE '%' || $1 || '%'
			)
		`, fragment).Scan(&blocked)
		if err != nil {
			t.Fatal(err)
		}
		if blocked {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("query containing %q did not block before timeout", fragment)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitForPublishedPort(ctx context.Context, retryInterval time.Duration, lookup func() ([]byte, error)) (string, error) {
	var lastErr error
	for {
		out, err := lookup()
		if err == nil {
			if hostport := parsePublishedPort(out); hostport != "" {
				return hostport, nil
			}
			lastErr = fmt.Errorf("docker port returned empty output")
		} else {
			detail := strings.TrimSpace(string(out))
			if detail == "" {
				lastErr = fmt.Errorf("docker port: %w", err)
			} else {
				lastErr = fmt.Errorf("docker port: %w: %s", err, detail)
			}
		}

		timer := time.NewTimer(retryInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", fmt.Errorf("docker port was not published before timeout: %v: %w", lastErr, ctx.Err())
		case <-timer.C:
		}
	}
}

func parsePublishedPort(out []byte) string {
	for _, line := range strings.Split(string(out), "\n") {
		hostport := strings.TrimSpace(line)
		if hostport == "" {
			continue
		}
		if i := strings.LastIndex(hostport, "://"); i >= 0 {
			hostport = hostport[i+3:]
		}
		if hostport != "" {
			return hostport
		}
	}
	return ""
}
