package migrate_test

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
)

// Off, core leaves the schema as it found it: not even schema_migrations.
func TestOnStartupOffLeavesTheSchemaAlone(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if ran, err := migrate.OnStartup(ctx, migrate.ModeOff, pool); ran || err != nil {
		t.Fatalf("OnStartup(off) = %v %v", ran, err)
	}
	var tables int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("tables after OnStartup(off): %d %v", tables, err)
	}
	if ran, err := migrate.OnStartup(ctx, migrate.ModeApply, pool); !ran || err != nil {
		t.Fatalf("OnStartup(apply) = %v %v", ran, err)
	}
}

// The migrate command's report: every version on an empty database, none
// the second time; a newer version in the database is Ahead.
func TestApplyReportSaysWhatItDid(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	versions, err := migrate.Versions()
	if err != nil {
		t.Fatal(err)
	}
	latest := versions[len(versions)-1]
	first, err := migrate.ApplyReport(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if first.From != 0 || first.To != latest || first.Latest != latest || first.Ahead ||
		len(first.Applied)+len(first.Recorded) != len(versions) || len(first.Applied) == 0 {
		t.Fatalf("first run: from %d to %d latest %d ahead %v, %d applied + %d recorded of %d",
			first.From, first.To, first.Latest, first.Ahead, len(first.Applied), len(first.Recorded), len(versions))
	}
	again, err := migrate.ApplyReport(ctx, pool)
	if err != nil || again.From != latest || again.To != latest || len(again.Applied) != 0 || len(again.Recorded) != 0 ||
		again.Applied == nil || again.Recorded == nil {
		t.Fatalf("second run: %+v %v", again, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, latest+1); err != nil {
		t.Fatal(err)
	}
	ahead, err := migrate.ApplyReport(ctx, pool)
	if err != nil || !ahead.Ahead || ahead.From != latest+1 || ahead.To != latest+1 || len(ahead.Applied) != 0 {
		t.Fatalf("newer schema: %+v %v", ahead, err)
	}
}
