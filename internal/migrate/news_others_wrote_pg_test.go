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
	newsOthersWroteVersion = "20261224900000"
	newsOthersWroteDown    = newsOthersWroteVersion + "_news_others_wrote.down.sql"
)

// undoNewsOthersWrote rolls back who wrote the versions while it is there, so
// that the News tables can go and up brings it back with them.
func undoNewsOthersWrote(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	var present bool
	if err := pool.QueryRow(ctx, `SELECT to_regprocedure('public.news_versions_note_other_writer()') IS NOT NULL`).Scan(&present); err != nil {
		t.Fatal(err)
	}
	if !present {
		return
	}
	if _, err := pool.Exec(ctx, readDown(t, newsOthersWroteDown)); err != nil {
		t.Fatalf("%s: %v", newsOthersWroteDown, err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+newsOthersWroteVersion); err != nil {
		t.Fatal(err)
	}
}

// A version from before says nothing of who wrote it, and still does after its
// maker saves it; another's save makes it true, the release before's too, and
// true stays. Down refuses while any version says it.
func TestNewsOthersWroteMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	undoNewsOthersWrote(t, pool)
	news, version, maker, other := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO news (id, kind, created_at, updated_at) VALUES ($1, 'haber', now(), now())`, news)
	exec(`INSERT INTO news_versions (id, news_id, number, title, created_by, updated_by, created_at, updated_at) VALUES ($1, $2, 1, 'Bir', $3, $3, now(), now())`,
		version, news, maker)
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, newsOthersWroteVersion) {
		t.Fatalf("up: %v", err)
	}
	save := func(by uuid.UUID) {
		exec(`UPDATE news_versions SET title = 'İki', updated_by = $2 WHERE id = $1`, version, by)
	}
	says := func(when, want string) {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, `SELECT COALESCE(others_wrote::text, 'null') FROM news_versions WHERE id = $1`, version).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: %s (%v), want %s", when, got, err, want)
		}
	}
	says("from before", "null")
	save(maker)
	says("its maker saves", "null")
	exec(`UPDATE news_versions SET others_wrote = false WHERE id = $1`, version)
	save(maker)
	says("known to be its maker's", "false")
	save(other)
	says("another saves", "true")
	save(maker)
	exec(`UPDATE news_versions SET others_wrote = false WHERE id = $1`, version)
	says("its maker saves again", "true")

	if _, err := pool.Exec(ctx, readDown(t, newsOthersWroteDown)); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("down while a version says it: %v", err)
	}
	exec(`DELETE FROM news WHERE id = $1`, news)
	undoNewsOthersWrote(t, pool)
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, newsOthersWroteVersion) {
		t.Fatalf("up again: %v", err)
	}
}
