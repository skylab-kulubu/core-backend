package shorturl_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/shorturl"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// newsLinks is a database with two News, and somebody who opens short links.
func newsLinks(t *testing.T) (pool *pgxpool.Pool, owner authz.Principal, first, second uuid.UUID) {
	t.Helper()
	pool = testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	ownerID := uuid.New()
	if _, _, err := user.NewService(user.NewPostgresStore(pool)).Ensure(ctx, ownerID, user.Profile{Email: "owner@example.test"}); err != nil {
		t.Fatal(err)
	}
	first, second = uuid.New(), uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO news (id, kind, created_at, updated_at) VALUES ($1, 'haber', now(), now()), ($2, 'haber', now(), now())`, first, second); err != nil {
		t.Fatal(err)
	}
	return pool, authz.Principal{ID: ownerID.String(), Roles: []string{"url:access"}}, first, second
}

// Asked for at once, by two cores, a News's link is opened once; another
// News's that wants the same name gets the next.
func TestOpenNewsLinkOnceOnPostgres(t *testing.T) {
	t.Parallel()
	pool, owner, first, second := newsLinks(t)
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	type answer struct {
		link   shorturl.URL
		opened bool
		err    error
	}
	const callers = 12
	answers := make([]answer, callers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range answers {
		svc := shorturl.NewService(shorturl.NewPostgresStore(pool), az)
		in := shorturl.NewsLinkInput{NewsID: first, Target: "https://site.example.test/bir", Alias: "senlik"}
		if i%3 == 0 {
			in.NewsID, in.Target = second, "https://site.example.test/iki"
		}
		wg.Go(func() {
			<-start
			answers[i].link, answers[i].opened, answers[i].err = svc.OpenNewsLink(context.Background(), owner, in)
		})
	}
	close(start)
	wg.Wait()
	opened := map[uuid.UUID]int{}
	links := map[uuid.UUID]string{}
	for _, a := range answers {
		if a.err != nil || a.link.NewsID == nil {
			t.Fatalf("%+v", a)
		}
		if was, ok := links[*a.link.NewsID]; ok && was != a.link.Alias {
			t.Errorf("a News has %s and %s", was, a.link.Alias)
		}
		links[*a.link.NewsID] = a.link.Alias
		if a.opened {
			opened[*a.link.NewsID]++
		}
	}
	if opened[first] != 1 || opened[second] != 1 || links[first] == links[second] {
		t.Errorf("opened %v, named %v", opened, links)
	}
	if _, _, err := shorturl.NewService(shorturl.NewPostgresStore(pool), az).OpenNewsLink(context.Background(), owner,
		shorturl.NewsLinkInput{NewsID: uuid.New(), Target: "https://site.example.test/uc", Alias: "yok"}); err != shorturl.ErrNotFound {
		t.Errorf("of no News: %v", err)
	}
}

// A click counts for its News with its row, stays when the row is deleted,
// and never holds the person up: not when it cannot be written, nor while a
// transition holds the News.
func TestNewsClicksOnPostgres(t *testing.T) {
	t.Parallel()
	pool, owner, news, _ := newsLinks(t)
	ctx := context.Background()
	store := shorturl.NewPostgresStore(pool)
	svc := shorturl.NewService(store, authz.NewAuthorizer(authz.DefaultPolicy()))
	link, _, err := svc.OpenNewsLink(ctx, owner, shorturl.NewsLinkInput{NewsID: news, Target: "https://site.example.test/bir", Alias: "bir"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.Create(ctx, owner, "https://site.example.test/baska", "baska")
	if err != nil {
		t.Fatal(err)
	}
	const phone = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) Mobile/15E148"
	click := func(u shorturl.URL, userAgent, source string) {
		t.Helper()
		got, err := svc.Redirect(ctx, u.Alias, shorturl.Hit{UserAgent: userAgent, UTM: shorturl.UTM{Source: source}})
		if err != nil || got.ID != u.ID || got.URL != u.URL {
			t.Fatalf("the hop: %+v %v", got, err)
		}
	}
	want := func(name string, rows, clicks, scans, automated int) {
		t.Helper()
		var got [4]int
		if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM url_hits), COALESCE(sum(clicks), 0), COALESCE(sum(scans), 0), COALESCE(sum(automated), 0)
			FROM news_click_days WHERE news_id = $1`, news).Scan(&got[0], &got[1], &got[2], &got[3]); err != nil {
			t.Fatal(err)
		}
		if got != [4]int{rows, clicks, scans, automated} {
			t.Errorf("%s: rows, clicks, scans, automated are %v, want %v", name, got, [4]int{rows, clicks, scans, automated})
		}
	}
	click(link, phone, "instagram")
	click(link, phone, "instagram")
	click(link, phone, "qr")
	click(link, "WhatsApp/2.23.20.0", "whatsapp")
	click(other, phone, "instagram")
	want("clicked", 5, 3, 1, 1)
	if err := store.PruneHits(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	want("their rows deleted", 0, 3, 1, 1)

	if _, err := pool.Exec(ctx, `ALTER TABLE news_click_days ADD CONSTRAINT no_youtube CHECK (source <> 'youtube')`); err != nil {
		t.Fatal(err)
	}
	click(link, phone, "youtube")
	want("not written", 0, 3, 1, 1)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT 1 FROM news WHERE id = $1 FOR UPDATE`, news); err != nil {
		t.Fatal(err)
	}
	click(link, phone, "instagram")
	want("the News held, a channel already counted", 1, 4, 1, 1)
	began := time.Now()
	click(link, phone, "linkedin")
	if waited := time.Since(began); waited > 20*time.Second {
		t.Errorf("the hop waited %s", waited)
	}
	want("the News held, a new channel", 1, 4, 1, 1)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	click(link, phone, "linkedin")
	want("let go", 2, 5, 1, 1)
}
