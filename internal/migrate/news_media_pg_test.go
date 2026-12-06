package migrate_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	newsMediaVersion = "20261203183000"
	newsMediaDown    = newsMediaVersion + "_news_media.down.sql"
)

// undoNewsMedia rolls back the News Media migration, whose triggers write
// Media attachments, whose role tables and status function an older down
// replaces, and whose column sits on news_versions, so that an older down
// migration can run; applying again brings it back.
func undoNewsMedia(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	undoNewsMediaRemovals(t, pool)
	if _, err := pool.Exec(context.Background(), readDown(t, newsMediaDown)); err != nil {
		t.Fatalf("news media down: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `DELETE FROM schema_migrations WHERE version = `+newsMediaVersion); err != nil {
		t.Fatal(err)
	}
}

// A News version's Media (docs/news-workflow.md "Media"): up runs again
// over itself; writing a version writes exactly the links its fields name
// and their Media attachments; a Media of another purpose, or not a Media,
// is refused; a Media no version links any more is detached and purged 7
// days later (other purposes keep 30); down refuses while a version links
// a Media, drops it all once empty (the role tables lose only its rows);
// up again.
func TestNewsMediaMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	fits := func(role, purpose string) bool {
		t.Helper()
		var ok bool
		if err := pool.QueryRow(ctx, `SELECT media_purpose_fits_role('core', $1, $2)`, pgx.QueryExecModeSimpleProtocol, role, purpose).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	for role, purpose := range map[string]string{"news_cover": "news_image", "news_gallery": "news_image", "news_body": "news_image",
		"news_og": "news_image", "news_attachment": "news_file"} {
		if !fits(role, purpose) || fits(role, "legacy") || fits(role, "event_cover") {
			t.Fatalf("%s: the role tables", role)
		}
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+newsMediaVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatalf("up over itself: %v", err)
	}
	if !recorded(t, pool, newsMediaVersion) {
		t.Fatal("not recorded")
	}

	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	newMedia := func(purpose string) uuid.UUID {
		t.Helper()
		id := uuid.New()
		if err := exec(`INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status)
			VALUES ($1, 'a.jpg', 'image/jpeg', $2, 8, 'IMAGE', $3, 'pending')`, id, "images/"+id.String()+".jpg", purpose); err != nil {
			t.Fatal(err)
		}
		return id
	}
	cover, photo, body, file, eventCover := newMedia("news_image"), newMedia("news_image"), newMedia("news_image"), newMedia("news_file"),
		newMedia("event_cover")
	news, version := uuid.New(), uuid.New()
	if err := exec(`INSERT INTO news (id, kind, created_at, updated_at) VALUES ($1, 'haber', now(), now())`, news); err != nil {
		t.Fatal(err)
	}
	if err := exec(`INSERT INTO news_versions (id, news_id, number, title, cover, gallery, attachments, seo, body_images, created_at, updated_at)
		VALUES ($1, $2, 1, 'Başlık', $3, $4, $5, $6, $7, now(), now())`, version, news,
		`{"mediaId":"`+cover.String()+`","alt":"a"}`,
		`[{"mediaId":"`+photo.String()+`"},{"mediaId":"`+cover.String()+`"},{"mediaId":"`+photo.String()+`"},{"mediaId":"not-a-uuid"}]`,
		`[{"mediaId":"`+file.String()+`","label":"Rapor"}]`,
		`{"ogImageMediaId":"`+cover.String()+`"}`, []string{body.String()}); err != nil {
		t.Fatal(err)
	}
	links := func() map[string]int {
		t.Helper()
		rows, err := pool.Query(ctx, `SELECT m.role || ':' || m.media_id || ':' || m.position || ':' ||
			EXISTS (SELECT 1 FROM media_attachments a WHERE a.owner_service = 'core' AND a.owner_type = 'news_version'
				AND a.owner_id = m.version_id::TEXT AND a.media_id = m.media_id AND a.role = 'news_' || m.role)
			FROM news_version_media m WHERE m.version_id = $1`, version)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]int{}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out[s]++
		}
		var attachments int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM media_attachments WHERE owner_type = 'news_version' AND owner_id = $1`,
			version.String()).Scan(&attachments); err != nil {
			t.Fatal(err)
		}
		out["attachments"] = attachments
		return out
	}
	key := func(role string, id uuid.UUID, position int) string {
		return role + ":" + id.String() + ":" + string(rune('0'+position)) + ":true"
	}
	want := map[string]int{key("cover", cover, 0): 1, key("gallery", photo, 0): 1, key("gallery", cover, 1): 1, key("attachment", file, 0): 1,
		key("body", body, 0): 1, key("og", cover, 0): 1, "attachments": 6}
	if got := links(); !equalCounts(got, want) {
		t.Fatalf("links %v, want %v", got, want)
	}
	status := func(id uuid.UUID) (string, *time.Duration) {
		t.Helper()
		var s string
		var left *time.Duration
		var expires *time.Time
		if err := pool.QueryRow(ctx, `SELECT status, expires_at FROM media WHERE id = $1`, id).Scan(&s, &expires); err != nil {
			t.Fatal(err)
		}
		if expires != nil {
			d := time.Until(*expires)
			left = &d
		}
		return s, left
	}
	for _, id := range []uuid.UUID{cover, photo, body, file} {
		if s, left := status(id); s != "attached" || left != nil {
			t.Fatalf("%s: %s %v", id, s, left)
		}
	}

	// The gallery loses the photo and the body its image: their links and
	// attachments go, the cover moves up; the photo and the body image are
	// detached for 7 days.
	if err := exec(`UPDATE news_versions SET gallery = $2, body_images = '{}' WHERE id = $1`, version,
		`[{"mediaId":"`+cover.String()+`"}]`); err != nil {
		t.Fatal(err)
	}
	want = map[string]int{key("cover", cover, 0): 1, key("gallery", cover, 0): 1, key("attachment", file, 0): 1, key("og", cover, 0): 1,
		"attachments": 4}
	if got := links(); !equalCounts(got, want) {
		t.Fatalf("after the edit %v, want %v", got, want)
	}
	for _, id := range []uuid.UUID{photo, body} {
		if s, left := status(id); s != "detached" || left == nil || *left > 7*24*time.Hour || *left < 7*24*time.Hour-time.Hour {
			t.Fatalf("a dropped image: %s %v, want detached for 7 days", s, left)
		}
	}
	// Another purpose's Media keeps its 30 days.
	event := uuid.New()
	if err := exec(`INSERT INTO events (id, name, location, owner_team, status, cover_image_id) VALUES ($1, 'Hack', 'YTÜ', 'AIRLAB', 'published', $2)`,
		event, eventCover); err != nil {
		t.Fatal(err)
	}
	if err := exec(`UPDATE events SET cover_image_id = NULL WHERE id = $1`, event); err != nil {
		t.Fatal(err)
	}
	if s, left := status(eventCover); s != "detached" || left == nil || *left < 29*24*time.Hour {
		t.Fatalf("an Event cover: %s %v, want 30 days", s, left)
	}

	// A Media of another purpose, or no Media at all, is refused, and the
	// version is not written.
	for name, c := range map[string]struct {
		sql        string
		constraint string
	}{
		"an Event cover":   {`UPDATE news_versions SET cover = '{"mediaId":"` + eventCover.String() + `","alt":"a"}' WHERE id = $1`, "media_attachment_purpose_fits"},
		"a file as cover":  {`UPDATE news_versions SET cover = '{"mediaId":"` + file.String() + `","alt":"a"}' WHERE id = $1`, "media_attachment_purpose_fits"},
		"an image as file": {`UPDATE news_versions SET attachments = '[{"mediaId":"` + photo.String() + `","label":"x"}]' WHERE id = $1`, "media_attachment_purpose_fits"},
		"no Media":         {`UPDATE news_versions SET body_images = ARRAY['` + uuid.NewString() + `']::uuid[] WHERE id = $1`, "news_version_media_media_fk"},
	} {
		var pgErr *pgconn.PgError
		if err := exec(c.sql, version); !errors.As(err, &pgErr) || pgErr.ConstraintName != c.constraint {
			t.Errorf("%s: %v, want %s", name, err, c.constraint)
		}
	}
	// An archived Media is no new link.
	if err := exec(`UPDATE media SET deleted_at = now() WHERE id = $1`, photo); err != nil {
		t.Fatal(err)
	}
	if err := exec(`UPDATE news_versions SET body_images = ARRAY[$2::uuid] WHERE id = $1`, version, photo); err == nil ||
		!strings.Contains(err.Error(), "is not current") {
		t.Errorf("an archived Media linked: %v", err)
	}
	if err := exec(`UPDATE news_versions SET body_images = ARRAY[$2::uuid, $2::uuid] WHERE id = $1`, version, body); err != nil {
		t.Fatalf("an image twice: %v", err)
	}

	// Down refuses while a version links a Media.
	if err := exec(readDown(t, newsMediaDown)); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("down with links: %v", err)
	}
	// A version that goes takes its links and attachments with it.
	if err := exec(`DELETE FROM news_versions WHERE id = $1`, version); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM news_version_media) + (SELECT count(*) FROM media_attachments WHERE owner_type = 'news_version')`).
		Scan(&left); err != nil || left != 0 {
		t.Fatalf("after the version went: %d left, %v", left, err)
	}
	if s, days := status(file); s != "detached" || days == nil || *days > 7*24*time.Hour {
		t.Fatalf("the version's file: %s %v", s, days)
	}

	undoNewsMedia(t, pool)
	var column bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'news_versions' AND column_name = 'body_images')`).
		Scan(&column); err != nil || column {
		t.Fatalf("after down: body_images %v %v", column, err)
	}
	if fits("news_cover", "news_image") || !fits("team_submission", "team_submission") {
		t.Fatal("after down: the role tables")
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if !fits("news_attachment", "news_file") {
		t.Fatal("up again: the role tables")
	}
}

func equalCounts(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
