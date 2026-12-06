package migrate_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	newsNarrowsVersion   = "20261205120000"
	newsNarrowsDown      = newsNarrowsVersion + "_news_narrows.down.sql"
	newsPublisherVersion = "20261205130000"
	newsPublisherDown    = newsPublisherVersion + "_news_publisher.down.sql"
)

// undoNewsPublisher rolls back the Media removals' migration (its table
// refers to news), the publisher's and the narrowing check's, so that the
// workflow's down can run; applying again brings them back.
func undoNewsPublisher(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, step := range []struct{ down, version string }{{newsMediaRemovalsDown, newsMediaRemovalsVersion},
		{newsPublisherDown, newsPublisherVersion}, {newsNarrowsDown, newsNarrowsVersion}} {
		if _, err := pool.Exec(context.Background(), readDown(t, step.down)); err != nil {
			t.Fatalf("%s: %v", step.down, err)
		}
		if _, err := pool.Exec(context.Background(), `DELETE FROM schema_migrations WHERE version = `+step.version); err != nil {
			t.Fatal(err)
		}
	}
}

var errKeepNothing = errors.New("rolled back on purpose")

// A restrictive change only narrows (ticket 10, from 09's review): the
// version it narrows went out; its gallery, files and body images are a
// part of that version's, its cover and share image the same or none, its
// surfaces a part, its end the same or earlier, its featuring the same or
// shorter, its e-mail the same or none, its time the same. A mutation of
// any is refused by the database; up runs again over itself.
func TestNewsNarrowsMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+newsNarrowsVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatalf("up over itself: %v", err)
	}
	if !recorded(t, pool, newsNarrowsVersion) {
		t.Fatal("not recorded")
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	newMedia := func(purpose string) string {
		t.Helper()
		id := uuid.New()
		exec(`INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status)
			VALUES ($1, 'a.jpg', 'image/jpeg', $2, 8, 'IMAGE', $3, 'pending')`, id, "images/"+id.String()+".jpg", purpose)
		return id.String()
	}
	a, b, c := newMedia("news_image"), newMedia("news_image"), newMedia("news_image")
	f1, f2 := newMedia("news_file"), newMedia("news_file")
	news, r := uuid.New(), uuid.New()
	exec(`INSERT INTO news (id, kind, created_at, updated_at) VALUES ($1, 'haber', now(), now())`, news)
	exec(`INSERT INTO news_versions (id, news_id, number, title, cover, gallery, attachments, body_images, seo, surfaces, expires_at,
		created_at, updated_at) VALUES ($1, $2, 1, 'Başlık', $3, $4, $5, $6, $7, '{ana-site,uygulama,arge}', now() + interval '10 days',
		now(), now())`, r, news,
		`{"mediaId":"`+a+`","alt":"Kapak"}`, `[{"mediaId":"`+a+`","alt":"x"},{"mediaId":"`+b+`"}]`,
		`[{"mediaId":"`+f1+`","label":"Bir"},{"mediaId":"`+f2+`","label":"İki"}]`, []string{a, b},
		`{"metaTitle":"m","ogImageMediaId":"`+b+`"}`)
	exec(`UPDATE news SET draft_version_id = $2 WHERE id = $1`, news, r)
	in := func(fn func(tx pgx.Tx) error) error { return pgx.BeginFunc(ctx, pool, fn) }
	if err := in(func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE news_versions SET state = 'in_review' WHERE id = $1`, r); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE news SET draft_version_id = NULL, pending_version_id = $2 WHERE id = $1`, news, r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE news_versions SET state = 'approved', approval = 'approved', decided_at = now(), approved_surfaces = '{ana-site,uygulama}',
		approved_featured_until = now() + interval '5 days', approved_email = '{"requested":true,"format":"summary"}' WHERE id = $1`, r)
	if err := in(func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE news_versions SET state = 'live', published_at = now() - interval '1 hour' WHERE id = $1`, r); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE news SET live_version_id = $2, pending_version_id = NULL WHERE id = $1`, news, r)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// narrowing writes the live version's narrowing with the columns set
	// (over a valid narrowing) and rolls it back: nil when the database
	// took it.
	narrowing := func(set map[string]string) error {
		cols := map[string]string{
			"title": "'Başlık'", "cover": "NULL", "gallery": `'[{"mediaId":"` + a + `","alt":"x"}]'`,
			"attachments": `'[{"mediaId":"` + f2 + `","label":"İki"}]'`, "body_images": "ARRAY['" + b + "']::uuid[]",
			"seo": `'{"metaTitle":"m"}'`, "surfaces": "'{ana-site}'", "approved_surfaces": "'{ana-site}'",
			"expires_at":              "(SELECT expires_at - interval '1 day' FROM news_versions WHERE id = '" + r.String() + "')",
			"approved_featured_until": "NULL", "approved_email": "NULL",
			"approved_publish_at":        "(SELECT published_at FROM news_versions WHERE id = '" + r.String() + "')",
			"restricted_from_version_id": "'" + r.String() + "'",
		}
		for k, v := range set {
			cols[k] = v
		}
		names, values := []string{}, []string{}
		for k, v := range cols {
			names, values = append(names, k), append(values, v)
		}
		err := in(func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE news_versions SET state = 'superseded' WHERE id = $1`, r); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO news_versions (id, news_id, number, state, approval, published_at, created_at, updated_at, `+
				strings.Join(names, ", ")+`) VALUES ($1, $2, 2, 'live', 'restricted', now(), now(), now(), `+strings.Join(values, ", ")+`)`,
				uuid.New(), news); err != nil {
				return err
			}
			return errKeepNothing
		})
		if errors.Is(err, errKeepNothing) {
			return nil
		}
		return err
	}
	for name, set := range map[string]map[string]string{
		"a valid narrowing":       {},
		"the cover kept":          {"cover": `'{"mediaId":"` + a + `","alt":"Kapak"}'`},
		"the share image kept":    {"seo": `'{"metaTitle":"m","ogImageMediaId":"` + b + `"}'`},
		"the e-mail kept":         {"approved_email": `'{"requested":true,"format":"summary"}'`},
		"the featuring shortened": {"approved_featured_until": "now() + interval '1 day'"},
		"the end kept":            {"expires_at": "(SELECT expires_at FROM news_versions WHERE id = '" + r.String() + "')"},
		"every photo and file":    {"gallery": "'[]'", "attachments": "'[]'", "body_images": "'{}'"},
		"the photos kept in order": {"gallery": `'[{"mediaId":"` + a + `","alt":"x"},{"mediaId":"` + b + `"}]'`,
			"body_images": "ARRAY['" + a + "', '" + b + "']::uuid[]"},
	} {
		if err := narrowing(set); err != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
	for name, set := range map[string]map[string]string{
		"a photo added":             {"gallery": `'[{"mediaId":"` + a + `","alt":"x"},{"mediaId":"` + c + `"}]'`},
		"a photo's text":            {"gallery": `'[{"mediaId":"` + a + `","alt":"başka"}]'`},
		"a photo's text dropped":    {"gallery": `'[{"mediaId":"` + a + `"}]'`},
		"the photos reordered":      {"gallery": `'[{"mediaId":"` + b + `"},{"mediaId":"` + a + `","alt":"x"}]'`},
		"a file's label dropped":    {"attachments": `'[{"mediaId":"` + f2 + `"}]'`},
		"the body images reordered": {"body_images": "ARRAY['" + b + "', '" + a + "']::uuid[]"},
		"a file added":              {"attachments": `'[{"mediaId":"` + f1 + `","label":"Bir"},{"mediaId":"` + f2 + `","label":"Üç"}]'`},
		"a body image added":        {"body_images": "ARRAY['" + c + "']::uuid[]"},
		"another cover":             {"cover": `'{"mediaId":"` + b + `","alt":"Kapak"}'`},
		"another share image":       {"seo": `'{"metaTitle":"m","ogImageMediaId":"` + a + `"}'`},
		"a surface added":           {"surfaces": "'{ana-site,artlab}'", "approved_surfaces": "'{ana-site,artlab}'"},
		"YK's surfaces widened":     {"surfaces": "'{ana-site}'", "approved_surfaces": "'{ana-site,arge}'"},
		"the end later":             {"expires_at": "now() + interval '30 days'"},
		"the end cleared":           {"expires_at": "NULL"},
		"the featuring longer":      {"approved_featured_until": "now() + interval '20 days'"},
		"another e-mail":            {"approved_email": `'{"requested":true,"format":"full"}'`},
		"another time":              {"approved_publish_at": "now() + interval '1 day'"},
		"a text changed":            {"title": "'Başka'"},
	} {
		if err := narrowing(set); err == nil || !strings.Contains(err.Error(), "news_versions_restricted") {
			t.Errorf("%s: %v, want news_versions_restricted", name, err)
		}
	}
	// A narrowing of a version that never went out.
	other, waiting := uuid.New(), uuid.New()
	exec(`INSERT INTO news (id, kind, created_at, updated_at) VALUES ($1, 'haber', now(), now())`, other)
	exec(`INSERT INTO news_versions (id, news_id, number, title, created_at, updated_at) VALUES ($1, $2, 1, 'T', now(), now())`, waiting, other)
	if err := in(func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE news_versions SET state = 'in_review' WHERE id = $1`, waiting); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE news SET pending_version_id = $2 WHERE id = $1`, other, waiting)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	err := in(func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO news_versions (id, news_id, number, state, approval, restricted_from_version_id, published_at,
			title, created_at, updated_at) VALUES ($1, $2, 2, 'live', 'restricted', $3, now(), 'T', now(), now())`, uuid.New(), other, waiting)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "news_versions_restricted") {
		t.Errorf("a narrowing of a version in review: %v", err)
	}
}

// The publisher's outbox (ticket 10): a job names only a version that may
// go out (the database refuses a draft's, a version in review's), names a
// version of its own News, an upsert names one; a job is written once
// (its progress alone changes); one nightly check a night. Up runs again
// over itself; down refuses while a job waits, drops it all once none
// does; up again.
func TestNewsPublisherMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+newsPublisherVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatalf("up over itself: %v", err)
	}
	if !recorded(t, pool, newsPublisherVersion) {
		t.Fatal("not recorded")
	}
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	want := func(name, constraint string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), constraint) {
			t.Errorf("%s: %v, want %s", name, err, constraint)
		}
	}
	ok := func(name string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	job := func(id, news uuid.UUID, op string, version any) error {
		return exec(`INSERT INTO news_publications (id, news_id, op, reason, version_id, version_number, created_at, next_attempt_at)
			VALUES ($1, $2, $3, 'published', $4, 1, now(), now())`, id, news, op, version)
	}
	news, v1 := uuid.New(), uuid.New()
	ok("a News", exec(`INSERT INTO news (id, kind, created_at, updated_at) VALUES ($1, 'haber', now(), now())`, news))
	ok("its draft", exec(`INSERT INTO news_versions (id, news_id, number, title, created_at, updated_at) VALUES ($1, $2, 1, 'T', now(), now())`, v1, news))
	ok("the pointer", exec(`UPDATE news SET draft_version_id = $2 WHERE id = $1`, news, v1))
	want("a draft's job", "news_publications_publishable", job(uuid.New(), news, "upsert", v1))
	want("an upsert of nothing", "news_publications_version_check", job(uuid.New(), news, "upsert", nil))
	want("another op", "news_publications_op_check", job(uuid.New(), news, "delete", nil))
	ok("an archive of nothing", job(uuid.New(), news, "archive", nil))
	ok("in review", pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE news_versions SET state = 'in_review' WHERE id = $1`, v1); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE news SET draft_version_id = NULL, pending_version_id = $2 WHERE id = $1`, news, v1)
		return err
	}))
	want("a version in review's job", "news_publications_publishable", job(uuid.New(), news, "upsert", v1))
	ok("YK's approval", exec(`UPDATE news_versions SET state = 'approved', approval = 'approved', decided_at = now() WHERE id = $1`, v1))
	approved := uuid.New()
	ok("an approved version's job", job(approved, news, "upsert", v1))
	other := uuid.New()
	ok("another News", exec(`INSERT INTO news (id, kind, created_at, updated_at) VALUES ($1, 'haber', now(), now())`, other))
	want("another News's version", "news_publications_version_fk", job(uuid.New(), other, "upsert", v1))
	want("a job rewritten", "news_publications_job", exec(`UPDATE news_publications SET op = 'archive' WHERE id = $1`, approved))
	want("done without a time", "news_publications_done_check", exec(`UPDATE news_publications SET state = 'done' WHERE id = $1`, approved))
	ok("a notice of the publisher", exec(`INSERT INTO news_notices (id, kind, news_id, audience, created_at, due_at)
		VALUES ($1, 'sync_failing', $2, 'approvers', now(), now())`, uuid.New(), news))
	ok("a night's check", exec(`INSERT INTO news_consistency_checks (id, trigger, night, started_at) VALUES ($1, 'nightly', '2026-12-03', now())`, uuid.New()))
	want("the night's second", "news_consistency_checks_night_idx",
		exec(`INSERT INTO news_consistency_checks (id, trigger, night, started_at) VALUES ($1, 'nightly', '2026-12-03', now())`, uuid.New()))
	ok("a manual check", exec(`INSERT INTO news_consistency_checks (id, trigger, started_at) VALUES ($1, 'manual', now())`, uuid.New()))

	if err := exec(readDown(t, newsPublisherDown)); err == nil || !strings.Contains(err.Error(), "refusing to drop the News publisher") {
		t.Fatalf("down with a job waiting: %v", err)
	}
	ok("done", exec(`UPDATE news_publications SET state = 'done', done_at = now()`))
	ok("down", exec(readDown(t, newsPublisherDown)))
	ok("forgotten", exec(`DELETE FROM schema_migrations WHERE version = `+newsPublisherVersion))
	var gone bool
	ok("gone?", pool.QueryRow(ctx, `SELECT to_regclass('public.news_publications') IS NULL AND to_regclass('public.news_consistency_checks') IS NULL
		AND NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'news' AND column_name IN ('inscribed_digest', 'sync_failing_since'))
		AND NOT EXISTS (SELECT 1 FROM news_notices WHERE kind = 'sync_failing')`).Scan(&gone))
	if !gone {
		t.Error("down left the publisher")
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
