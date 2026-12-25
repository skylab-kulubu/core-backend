package migrate_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	newsMediaRemovalsVersion = "20261207120000"
	newsMediaRemovalsDown    = newsMediaRemovalsVersion + "_news_media_removals.down.sql"
)

// undoNewsMediaRemovals rolls back the Media removals' migration when its
// table is there (its link function replaces the News Media one), so that
// an older News down can run; applying again brings it back.
func undoNewsMediaRemovals(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	undoNewsMail(t, pool)
	undoNewsNoticeBatches(t, pool)
	var present bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.news_media_removals') IS NOT NULL`).Scan(&present); err != nil {
		t.Fatal(err)
	}
	if !present {
		return
	}
	if _, err := pool.Exec(ctx, readDown(t, newsMediaRemovalsDown)); err != nil {
		t.Fatalf("%s: %v", newsMediaRemovalsDown, err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+newsMediaRemovalsVersion); err != nil {
		t.Fatal(err)
	}
}

// "Görseli kaldır" (docs/news-workflow.md "Media"): up runs again over
// itself; a removal unlinks the Media from every version of its News, a
// submitted (frozen) one too (its attachments go, it detaches for 7 days),
// and leaves another News's link alone; a version written again never links it back to the News; down
// refuses while a removal is recorded, drops it once empty; up again.
func TestNewsMediaRemovalsMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+newsMediaRemovalsVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatalf("up over itself: %v", err)
	}
	if !recorded(t, pool, newsMediaRemovalsVersion) {
		t.Fatal("not recorded")
	}
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	newMedia := func() uuid.UUID {
		t.Helper()
		id := uuid.New()
		if err := exec(`INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status)
			VALUES ($1, 'a.jpg', 'image/jpeg', $2, 8, 'IMAGE', 'news_image', 'pending')`, id, "images/"+id.String()+".jpg"); err != nil {
			t.Fatal(err)
		}
		return id
	}
	photo, kept := newMedia(), newMedia()
	news, other := uuid.New(), uuid.New()
	v1, v2, elsewhere := uuid.New(), uuid.New(), uuid.New()
	for _, n := range []uuid.UUID{news, other} {
		if err := exec(`INSERT INTO news (id, kind, created_at, updated_at) VALUES ($1, 'haber', now(), now())`, n); err != nil {
			t.Fatal(err)
		}
	}
	gallery := `[{"mediaId":"` + photo.String() + `"},{"mediaId":"` + kept.String() + `"}]`
	for _, v := range []struct {
		id, news uuid.UUID
		number   int
	}{{v1, news, 1}, {v2, news, 2}, {elsewhere, other, 1}} {
		if err := exec(`INSERT INTO news_versions (id, news_id, number, title, gallery, created_at, updated_at)
			VALUES ($1, $2, $3, 'Başlık', $4, now(), now())`, v.id, v.news, v.number, gallery); err != nil {
			t.Fatal(err)
		}
		// The first version is submitted (frozen) before the News's next
		// draft: one draft a News.
		if v.id == v1 {
			if err := exec(`UPDATE news_versions SET state = 'in_review' WHERE id = $1`, v1); err != nil {
				t.Fatal(err)
			}
		}
	}
	count := func(sql string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	links := func(version, media uuid.UUID) int {
		t.Helper()
		return count(`SELECT count(*) FROM news_version_media WHERE version_id = $1 AND media_id = $2`, version, media) +
			count(`SELECT count(*) FROM media_attachments WHERE owner_type = 'news_version' AND owner_id = $1 AND media_id = $2`,
				version.String(), media)
	}
	if links(v1, photo) != 2 || links(v2, photo) != 2 || links(elsewhere, photo) != 2 {
		t.Fatal("the versions do not link the photo")
	}

	if err := exec(`INSERT INTO news_media_removals (news_id, media_id, addresses, removed_by, reason, removed_at)
		VALUES ($1, $2, '{https://cdn.example.test/a.webp}', $3, 'izin yok', now())`, news, photo, uuid.New()); err != nil {
		t.Fatal(err)
	}
	if links(v1, photo) != 0 || links(v2, photo) != 0 || links(v1, kept) != 2 {
		t.Fatalf("after the removal: %d %d %d", links(v1, photo), links(v2, photo), links(v1, kept))
	}
	if links(elsewhere, photo) != 2 {
		t.Fatal("another News lost its link")
	}
	// The other News links it still: attached. Once that link goes too it
	// detaches for 7 days.
	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM media WHERE id = $1`, photo).Scan(&status); err != nil || status != "attached" {
		t.Fatalf("linked elsewhere: %s %v", status, err)
	}
	if err := exec(`UPDATE news_versions SET gallery = '[]' WHERE id = $1`, elsewhere); err != nil {
		t.Fatal(err)
	}
	var expires time.Time
	if err := pool.QueryRow(ctx, `SELECT status, expires_at FROM media WHERE id = $1`, photo).Scan(&status, &expires); err != nil ||
		status != "detached" || time.Until(expires) > 7*24*time.Hour || time.Until(expires) < 7*24*time.Hour-time.Hour {
		t.Fatalf("unlinked: %s %v %v", status, expires, err)
	}
	// A version of the News written again with the photo never links it.
	if err := exec(`UPDATE news_versions SET gallery = $2 WHERE id = $1`, v2, `[{"mediaId":"`+photo.String()+`"}]`); err != nil {
		t.Fatal(err)
	}
	if links(v2, photo) != 0 || links(v2, kept) != 0 {
		t.Fatalf("written again: %d %d", links(v2, photo), links(v2, kept))
	}
	if err := exec(`UPDATE news_versions SET gallery = $2 WHERE id = $1`, v2, gallery); err != nil {
		t.Fatal(err)
	}
	if links(v2, photo) != 0 || links(v2, kept) != 2 {
		t.Fatalf("written again with both: %d %d", links(v2, photo), links(v2, kept))
	}

	// Down refuses while a removal is recorded.
	if err := exec(readDown(t, newsMediaRemovalsDown)); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("down with a removal: %v", err)
	}
	if err := exec(`DELETE FROM news_media_removals`); err != nil {
		t.Fatal(err)
	}
	if err := exec(readDown(t, newsMediaRemovalsDown)); err != nil {
		t.Fatalf("down: %v", err)
	}
	if count(`SELECT count(*) FROM pg_class WHERE relname = 'news_media_removals'`) != 0 {
		t.Fatal("after down: the table")
	}
	// The link function is the one before: the photo links again.
	if err := exec(`UPDATE news_versions SET gallery = $2 WHERE id = $1`, v2, `[{"mediaId":"`+kept.String()+`"},{"mediaId":"`+photo.String()+`"}]`); err != nil {
		t.Fatal(err)
	}
	if links(v2, photo) != 2 {
		t.Fatal("after down: the photo is not linked")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+newsMediaRemovalsVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
