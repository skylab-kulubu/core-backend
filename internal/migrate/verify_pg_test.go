package migrate_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

// removedLater names the verify files a later migration ends: version → the
// migration that drops what the file looks for. A released file can neither
// change nor go, so the drop is written here, with its reason.
var removedLater = map[string]string{}

// needsReleased names the verify files that say 0 only once an earlier
// migration ran: version → that migration. A file that looks for a dropped
// column says 1 before the column is there, one that reads a table fails
// before the table is. Only a migration that is already in production may
// stand here, with its reason: in one release the two would stop it.
var needsReleased = map[string]string{}

// Every <version>.verify.sql says 1 once its migration ran and 0 without it:
// the release reads it before and after. Newest first, each migration is
// taken back down to the oldest one that has the file.
//
// A release asks all its files before its first migration runs, and the test
// does not know where a release starts. So a file still says 0, and does not
// fail, as the migrations before its own are taken back too (those without a
// file are in production).
func TestVerifyFilesTellTheirMigration(t *testing.T) {
	const dir = "../../db/migrations"
	verify, err := filepath.Glob(filepath.Join(dir, "*.verify.sql"))
	if err != nil || len(verify) == 0 {
		t.Fatalf("no verify file: %v", err)
	}
	downs, err := filepath.Glob(filepath.Join(dir, "*.down.sql"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(downs)
	slices.Reverse(downs)
	queries := map[string]string{}
	var versions []string
	for _, file := range verify {
		query, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		version, _, _ := strings.Cut(filepath.Base(file), ".")
		queries[version] = string(query)
		versions = append(versions, version)
	}
	slices.Sort(versions)

	// A list names a verify file and a migration that is there: a needed one
	// before the file's own, a dropping one after it.
	migrated := func(version string) bool {
		return slices.ContainsFunc(downs, func(down string) bool {
			return strings.HasPrefix(filepath.Base(down), version+"_")
		})
	}
	for version, first := range needsReleased {
		if queries[version] == "" || !migrated(first) || first >= version {
			t.Errorf("needsReleased: %q is no migration before the verify file %q", first, version)
		}
	}
	for version, by := range removedLater {
		if queries[version] == "" || !migrated(by) || by <= version {
			t.Errorf("removedLater: %q is no migration after the verify file %q", by, version)
		}
	}

	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	says := func(version, when string, want int) {
		t.Helper()
		var got int
		if err := pool.QueryRow(ctx, queries[version]).Scan(&got); err != nil || got != want {
			t.Errorf("%s.verify.sql says %d %s, want %d: %v", version, got, when, want, err)
		}
	}
	for _, version := range versions {
		if removedLater[version] == "" {
			says(version, "at the end", 1)
		} else {
			says(version, "at the end", 0)
		}
	}
	var undone []string
	for _, down := range downs {
		next, _, _ := strings.Cut(filepath.Base(down), "_")
		if next < versions[0] {
			break
		}
		if queries[next] != "" {
			says(next, "after", 1)
			undone = append(undone, next)
		}
		sql, err := os.ReadFile(down)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("%s: %v", filepath.Base(down), err)
		}
		for _, version := range undone {
			if version == next || next > needsReleased[version] {
				says(version, "before "+next, 0)
			}
		}
	}
	if len(undone) != len(versions) {
		t.Errorf("%d of %d verify files have a migration", len(undone), len(versions))
	}
}
