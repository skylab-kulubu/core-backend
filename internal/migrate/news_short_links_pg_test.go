package migrate_test

import (
	"context"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/shorturl"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
)

const (
	newsShortLinksVersion         = "20261225310000"
	newsShortLinksBackfillVersion = "20261225310100"
)

// The links made before are bound to the News whose page they open, whatever
// their utm_* say, and their clicks so far are counted as the ones to come:
// by day in Istanbul, by channel, the automated ones apart.
func TestNewsShortLinksMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	undoNewsMeasures(t, pool)
	haber, duyuru, moved := uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO news (id, kind, slug, published_slug, created_at, updated_at) VALUES
		($1, 'haber', 'bahar-senligi', 'bahar-senligi', now(), now()), ($2, 'duyuru', 'kayitlar', NULL, now(), now()),
		($3, 'haber', 'yeni-ad', 'eski-ad', now(), now())`, haber, duyuru, moved)

	links := map[uuid.UUID]*uuid.UUID{}
	link := func(target string, news *uuid.UUID) uuid.UUID {
		t.Helper()
		id := uuid.New()
		exec(`INSERT INTO urls (id, alias, url) VALUES ($1, $2, $3)`, id, id.String(), target)
		links[id] = news
		return id
	}
	site := "https://yildizskylab.com"
	plain := link(site+"/haberler/bahar-senligi", &haber)
	old := link(site+"/haberler/bahar-senligi?utm_source=instagram&utm_medium=social&utm_campaign=bahar-senligi", &haber)
	for target, news := range map[string]*uuid.UUID{
		"http://www.yildizskylab.com/haberler/bahar-senligi/#ust": &haber,
		"https://sandbox.yildizskylab.com/duyurular/kayitlar?a=1": &duyuru,
		site + "/haberler/eski-ad":                                &moved,
		site + "/haberler/yeni-ad":                                &moved,
		// The other kind's page, no News, another page and other sites.
		site + "/haberler/kayitlar":                                    nil,
		site + "/haberler/baska":                                       nil,
		site + "/haberler/bahar-senligi/galeri":                        nil,
		site + "/etkinlikler/bahar-senligi":                            nil,
		"https://example.test/?u=" + site + "/haberler/bahar-senligi":  nil,
		"https://yildizskylab.com.example.test/haberler/bahar-senligi": nil,
		"https://baskayildizskylab.com/haberler/bahar-senligi":         nil,
	} {
		link(target, news)
	}

	type day struct {
		news        uuid.UUID
		day, source string
	}
	want := map[day][3]int{}
	click := func(url, news uuid.UUID, own, source, medium, userAgent string) {
		t.Helper()
		// Half past midnight in Istanbul, the day before in UTC.
		at := time.Date(2026, 12, 20, 21, 30, 0, 0, time.UTC)
		exec(`INSERT INTO url_hits (id, url_id, alias, at, user_agent, utm_source, utm_medium) VALUES ($1, $2, 'a', $3, $4, $5, $6)`,
			uuid.New(), url, at, userAgent, source, medium)
		if source == "" {
			source = own
		}
		key := day{news, "2026-12-21", shorturl.KeptSource(source)}
		n := want[key]
		switch {
		case shorturl.DeviceOf(userAgent) == shorturl.DeviceBot:
			n[2]++
		case source == "qr" || medium == "qr":
			n[0]++
			n[1]++
		default:
			n[0]++
		}
		want[key] = n
	}
	const phone = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) Mobile/15E148"
	for spelling := range shorturl.KnownSources {
		click(plain, haber, "", spelling, "", phone)
	}
	for _, source := range []string{"", " WhatsApp ", "bir-kisi@example.test"} {
		click(plain, haber, "", source, "", phone)
	}
	click(plain, haber, "", "instagram", "qr", phone)
	click(old, haber, "instagram", "", "", phone)
	click(old, haber, "instagram", "whatsapp", "", phone)
	for _, userAgent := range []string{"", "WhatsApp/2.23.20.0", "TelegramBot (like TwitterBot)", "facebookexternalhit/1.1", "Mozilla/5.0 HeadlessChrome/120",
		"curl/8.4", "python-requests/2.31", "Go-http-client/2.0", "SkypeUriPreview", "Baiduspider/2.0", "AhrefsCrawler", "Mozilla/5.0 (Windows NT 10.0)"} {
		click(old, haber, "instagram", "", "", userAgent)
	}

	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for id, news := range links {
		var target string
		var got *uuid.UUID
		if err := pool.QueryRow(ctx, `SELECT url, page_news_id FROM urls WHERE id = $1`, id).Scan(&target, &got); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(got) != fmt.Sprint(news) {
			t.Errorf("%s is bound to %v, want %v", target, got, news)
		}
	}
	rows, err := pool.Query(ctx, `SELECT news_id, day::text, source, clicks, scans, automated FROM news_click_days`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[day][3]int{}
	for rows.Next() {
		var key day
		var n [3]int
		if err := rows.Scan(&key.news, &key.day, &key.source, &n[0], &n[1], &n[2]); err != nil {
			t.Fatal(err)
		}
		got[key] = n
	}
	if rows.Err() != nil || !maps.Equal(got, want) {
		t.Errorf("counted %v\nwant %v (%v)", got, want, rows.Err())
	}
	var shared int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM urls WHERE news_id IS NOT NULL`).Scan(&shared); err != nil || shared != 0 {
		t.Errorf("%d links people made became their News's shared one: %v", shared, err)
	}

	// Their fingerprints record a schema that already has them.
	exec(`DELETE FROM schema_migrations WHERE version IN (` + newsShortLinksVersion + `, ` + newsShortLinksBackfillVersion + `)`)
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, newsShortLinksVersion) || !recorded(t, pool, newsShortLinksBackfillVersion) {
		t.Fatalf("not recorded by their fingerprints: %v", err)
	}
	// The links outlive their News, its counts do not.
	exec(`DELETE FROM news`)
	var left, bound int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM news_click_days), (SELECT count(*) FROM urls WHERE page_news_id IS NOT NULL)`).
		Scan(&left, &bound); err != nil || left != 0 || bound != 0 {
		t.Fatalf("after their News: %d counts, %d links bound: %v", left, bound, err)
	}
}

// A hop reads urls while the migration waits for somebody writing a News.
func TestNewsShortLinksMigrationLeavesTheHopsAlone(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		readDown(t, newsShortLinksVersion+"_news_short_links.down.sql"),
		`DELETE FROM schema_migrations WHERE version IN (` + newsShortLinksVersion + `, ` + newsShortLinksBackfillVersion + `)`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	writer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	if _, err := writer.Exec(ctx, `INSERT INTO news (id, kind, created_at, updated_at) VALUES ($1, 'haber', now(), now())`, uuid.New()); err != nil {
		t.Fatal(err)
	}
	applied := make(chan error, 1)
	go func() { applied <- migrate.Apply(ctx, pool) }()
	testpostgres.WaitForBlockedQuery(t, pool, "LOCK TABLE news")
	var held bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE relation = 'public.urls'::regclass AND pid <> pg_backend_pid())`).Scan(&held); err != nil || held {
		t.Errorf("urls is locked meanwhile: %t %v", held, err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-applied; err != nil || !recorded(t, pool, newsShortLinksBackfillVersion) {
		t.Fatalf("after it: %v", err)
	}
}
