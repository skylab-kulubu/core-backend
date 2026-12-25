package migrate_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const newsNoticeBatchesVersion = "20261224600000"

// undoNewsNoticeBatches rolls back the batches' column while its table is
// there, so that an older News down can run and up bring both back.
func undoNewsNoticeBatches(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	var present bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.news_notices') IS NOT NULL`).Scan(&present); err != nil {
		t.Fatal(err)
	}
	if !present {
		return
	}
	if _, err := pool.Exec(ctx, readDown(t, newsNoticeBatchesVersion+"_news_notice_batches.down.sql")); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+newsNoticeBatchesVersion); err != nil {
		t.Fatal(err)
	}
}

func TestNewsNoticeBatchesMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	undoNewsNoticeBatches(t, pool)
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, newsNoticeBatchesVersion) {
		t.Fatalf("up again: %v", err)
	}
	if _, err := pool.Exec(ctx, `SELECT batch_id FROM news_notices`); err != nil {
		t.Fatal(err)
	}
}
