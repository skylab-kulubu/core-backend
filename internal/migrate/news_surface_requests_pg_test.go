package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	newsSurfaceRequestsVersion = "20261224780000"
	newsSurfaceRequestsDown    = newsSurfaceRequestsVersion + "_news_surface_requests.down.sql"
)

// undoNewsSurfaceRequests rolls back the requests, which refer to the News
// versions, so that an older News down can run.
func undoNewsSurfaceRequests(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	var present bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.news_surface_requests') IS NOT NULL`).Scan(&present); err != nil {
		t.Fatal(err)
	}
	if !present {
		return
	}
	if _, err := pool.Exec(ctx, readDown(t, newsSurfaceRequestsDown)); err != nil {
		t.Fatalf("%s: %v", newsSurfaceRequestsDown, err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+newsSurfaceRequestsVersion); err != nil {
		t.Fatal(err)
	}
}

// The requests go with their version; down refuses while one is kept.
func TestNewsSurfaceRequestsMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := exec(`DELETE FROM schema_migrations WHERE version = ` + newsSurfaceRequestsVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, newsSurfaceRequestsVersion) {
		t.Fatalf("up over itself: %v", err)
	}
	news, version := uuid.New(), uuid.New()
	if err := exec(`INSERT INTO news (id, kind, created_at, updated_at) VALUES ($1, 'haber', now(), now())`, news); err != nil {
		t.Fatal(err)
	}
	if err := exec(`INSERT INTO news_versions (id, news_id, number, title, created_at, updated_at) VALUES ($1, $2, 1, 'Başlık', now(), now())`,
		version, news); err != nil {
		t.Fatal(err)
	}
	insert := `INSERT INTO news_surface_requests (news_id, version_id, surface, state, asked_at) VALUES ($1, $2, 'artlab', $3, now())`
	if err := exec(insert, news, version, "accepted"); err == nil {
		t.Error("an answer without its time")
	}
	if err := exec(insert, uuid.New(), version, "waiting"); err == nil {
		t.Error("another News's version")
	}
	if err := exec(insert, news, version, "waiting"); err != nil {
		t.Fatal(err)
	}
	if err := exec(readDown(t, newsSurfaceRequestsDown)); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("down with a request: %v", err)
	}
	if err := exec(`DELETE FROM news WHERE id = $1`, news); err != nil {
		t.Fatal(err)
	}
	undoNewsSurfaceRequests(t, pool)
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, newsSurfaceRequestsVersion) {
		t.Fatalf("up again: %v", err)
	}
}
