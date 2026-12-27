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

// Every <version>.verify.sql says 1 once its migration ran and 0 without it:
// the release reads it before and after. Newest first, each migration is
// taken back down to the oldest one that has the file.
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
	slices.Sort(verify)
	slices.Sort(downs)
	slices.Reverse(downs)
	oldest, _, _ := strings.Cut(filepath.Base(verify[0]), ".")

	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, down := range downs {
		version, _, _ := strings.Cut(filepath.Base(down), "_")
		if version < oldest {
			break
		}
		says := func(want int) {
			t.Helper()
			query, err := os.ReadFile(filepath.Join(dir, version+".verify.sql"))
			if os.IsNotExist(err) {
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got int
			if err := pool.QueryRow(ctx, string(query)).Scan(&got); err != nil || got != want {
				t.Errorf("%s.verify.sql says %d, want %d: %v", version, got, want, err)
			}
			checked++
		}
		says(1)
		sql, err := os.ReadFile(down)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("%s: %v", filepath.Base(down), err)
		}
		says(0)
	}
	if checked != 2*len(verify) {
		t.Errorf("%d checks of %d verify files", checked, len(verify))
	}
}
