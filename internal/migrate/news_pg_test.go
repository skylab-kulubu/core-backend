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
	newsVersion = "20261203120000"
	newsDown    = newsVersion + "_news.down.sql"
)

// News (docs/news-workflow.md, ADR 0099): up runs again over itself; a
// record points only at its own versions, holds one draft, keeps a slug
// once; a published record does not go to the trash; the audit record is
// append-only but for the person's erasure; down refuses while a News or
// an audit row is kept, drops it all once empty; up again.
func TestNewsMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	present := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT
			(to_regclass('public.news') IS NOT NULL)::int + (to_regclass('public.news_versions') IS NOT NULL)::int
			+ (to_regclass('public.news_version_media') IS NOT NULL)::int + (to_regclass('public.news_events') IS NOT NULL)::int`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := present(); n != 4 {
		t.Fatalf("%d of 4", n)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+newsVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatalf("up over itself: %v", err)
	}
	if !recorded(t, pool, newsVersion) {
		t.Fatal("not recorded")
	}

	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	wantViolation := func(name, constraint string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), constraint) {
			t.Errorf("%s: %v, want %s", name, err, constraint)
		}
	}
	record := func() (uuid.UUID, uuid.UUID) {
		t.Helper()
		news, draft := uuid.New(), uuid.New()
		if err := exec(`INSERT INTO news (id, kind, created_at, updated_at) VALUES ($1, 'haber', now(), now())`, news); err != nil {
			t.Fatal(err)
		}
		if err := exec(`INSERT INTO news_versions (id, news_id, number, title, created_at, updated_at) VALUES ($1, $2, 1, 'Başlık', now(), now())`,
			draft, news); err != nil {
			t.Fatal(err)
		}
		if err := exec(`UPDATE news SET draft_version_id = $2 WHERE id = $1`, news, draft); err != nil {
			t.Fatal(err)
		}
		return news, draft
	}
	a, aDraft := record()
	b, bDraft := record()

	wantViolation("a kind", "news_kind_check",
		exec(`INSERT INTO news (id, kind, created_at, updated_at) VALUES ($1, 'blog', now(), now())`, uuid.New()))
	wantViolation("another record's version", "news_pending_version_fk", exec(`UPDATE news SET pending_version_id = $2 WHERE id = $1`, a, bDraft))
	wantViolation("a second draft", "news_versions_one_draft_idx",
		exec(`INSERT INTO news_versions (id, news_id, number, created_at, updated_at) VALUES ($1, $2, 2, now(), now())`, uuid.New(), a))
	wantViolation("a number twice", "news_versions_number_idx",
		exec(`INSERT INTO news_versions (id, news_id, number, state, created_at, updated_at) VALUES ($1, $2, 1, 'in_review', now(), now())`, uuid.New(), a))
	wantViolation("a state", "news_versions_state_check",
		exec(`INSERT INTO news_versions (id, news_id, number, state, created_at, updated_at) VALUES ($1, $2, 3, 'published', now(), now())`, uuid.New(), a))
	wantViolation("a long title", "news_versions_title_check",
		exec(`UPDATE news_versions SET title = repeat('x', 121) WHERE id = $1`, aDraft))
	wantViolation("nine tags", "news_versions_lists_check",
		exec(`UPDATE news_versions SET tags = '{a,b,c,d,e,f,g,h,i}' WHERE id = $1`, aDraft))
	wantViolation("an end before the start", "news_versions_expires_check",
		exec(`UPDATE news_versions SET publish_at = now(), expires_at = now() - interval '1 day' WHERE id = $1`, aDraft))
	wantViolation("a slug's shape", "news_slug_check", exec(`UPDATE news SET slug = 'Büyük Harf' WHERE id = $1`, a))
	if err := exec(`UPDATE news SET slug = 'ilk-haber' WHERE id = $1`, a); err != nil {
		t.Fatal(err)
	}
	wantViolation("a slug twice", "news_slug_idx", exec(`UPDATE news SET slug = 'ilk-haber' WHERE id = $1`, b))
	wantViolation("inscribed without a slug", "news_inscribed_slug_check", exec(`UPDATE news SET inscribed_state = 'live' WHERE id = $1`, b))
	wantViolation("a published record in the trash", "news_trash_check",
		exec(`UPDATE news SET published_slug = 'ikinci', trashed_at = now() WHERE id = $1`, b))
	wantViolation("an event that is none", "news_versions_event_id_fkey",
		exec(`UPDATE news_versions SET event_id = $2 WHERE id = $1`, aDraft, uuid.New()))

	// Deleting a version clears the pointer, not the record.
	if err := exec(`DELETE FROM news_versions WHERE id = $1`, bDraft); err != nil {
		t.Fatal(err)
	}
	var cleared bool
	if err := pool.QueryRow(ctx, `SELECT draft_version_id IS NULL FROM news WHERE id = $1`, b).Scan(&cleared); err != nil || !cleared {
		t.Fatalf("pointer after the version's delete: %v %v", cleared, err)
	}

	row, actor := uuid.New(), uuid.New()
	if err := exec(`INSERT INTO news_events (id, news_id, version_id, version_number, kind, occurred_at, actor_id, actor_basis, note)
		VALUES ($1, $2, $3, 1, 'created', now(), $4, 'leader', 'not')`, row, a, aDraft, actor); err != nil {
		t.Fatal(err)
	}
	wantViolation("a basis", "news_events_basis_check", exec(`INSERT INTO news_events (id, news_id, kind, occurred_at, actor_basis)
		VALUES ($1, $2, 'created', now(), 'owner')`, uuid.New(), a))
	wantViolation("a kind's shape", "news_events_kind_check", exec(`INSERT INTO news_events (id, news_id, kind, occurred_at)
		VALUES ($1, $2, 'Created!', now())`, uuid.New(), a))
	for name, sql := range map[string]string{
		"its kind":          `UPDATE news_events SET kind = 'trashed' WHERE id = $1`,
		"its time":          `UPDATE news_events SET occurred_at = now() - interval '1 day' WHERE id = $1`,
		"another actor":     `UPDATE news_events SET actor_id = gen_random_uuid() WHERE id = $1`,
		"another note":      `UPDATE news_events SET note = 'başka' WHERE id = $1`,
		"its self-approval": `UPDATE news_events SET self_approved = true WHERE id = $1`,
	} {
		wantViolation(name, "a row is never changed", exec(sql, row))
	}
	if err := exec(`UPDATE news_events SET actor_id = NULL, note = NULL WHERE id = $1`, row); err != nil {
		t.Fatalf("erasure drops the person: %v", err)
	}

	// Down refuses while a News or an audit row is kept.
	if err := exec(readDown(t, newsDown)); err == nil || !strings.Contains(err.Error(), "refusing to drop the News tables") {
		t.Fatalf("down with rows: %v", err)
	}
	if n := present(); n != 4 {
		t.Fatalf("a refused down dropped %d tables", 4-n)
	}
	if err := exec(`DELETE FROM news`); err != nil {
		t.Fatal(err)
	}
	if err := exec(readDown(t, newsDown)); err == nil {
		t.Fatal("down with audit rows left")
	}
	if err := exec(`DELETE FROM news_events`); err != nil {
		t.Fatal(err)
	}
	undoNews(t, pool)
	if n := present(); n != 0 {
		t.Fatalf("%d tables left", n)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if n := present(); n != 4 {
		t.Fatalf("up again: %d of 4", n)
	}
}

// undoNews rolls back the News migration, whose tables refer to the Events
// and Seasons, so that an older down migration can run; applying again
// brings it back.
func undoNews(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	undoNewsOthersWrote(t, pool)
	undoNewsWorkflow(t, pool)
	undoNewsMedia(t, pool)
	if _, err := pool.Exec(context.Background(), readDown(t, newsDown)); err != nil {
		t.Fatalf("news down: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `DELETE FROM schema_migrations WHERE version = `+newsVersion); err != nil {
		t.Fatal(err)
	}
}
