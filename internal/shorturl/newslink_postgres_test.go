package shorturl_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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

// The shared link outlives its opener's account and its News, and nobody but a
// moderator changes it: a printed code goes on.
func TestNewsLinkOutlivesItsPeopleOnPostgres(t *testing.T) {
	t.Parallel()
	pool, owner, first, second := newsLinks(t)
	ctx := context.Background()
	svc := shorturl.NewService(shorturl.NewPostgresStore(pool).WithHitBudget(time.Minute), authz.NewAuthorizer(authz.DefaultPolicy()))
	const target = "https://site.example.test/bir"
	if _, err := svc.Create(ctx, owner, target, "kendi"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.NewsLink(ctx, first); err != shorturl.ErrNotFound {
		t.Fatalf("somebody's own link is the shared one: %v", err)
	}
	moderator := authz.Principal{ID: uuid.NewString(), Roles: []string{"url:moderator"}}
	open := func(news uuid.UUID) shorturl.URL {
		t.Helper()
		link, opened, err := svc.OpenNewsLink(ctx, owner, shorturl.NewsLinkInput{NewsID: news, Target: target, Alias: "bir"})
		if err != nil || !opened {
			t.Fatalf("%+v %t %v", link, opened, err)
		}
		return link
	}
	link, gone := open(first), open(second)

	// Another opened while it was disabled: only one is the News's.
	if err := svc.Delete(ctx, authz.Principal{Roles: moderator.Roles}, link.ID); err != nil {
		t.Fatal(err)
	}
	again := open(first)
	if _, err := svc.Restore(ctx, moderator, link.ID); err != shorturl.ErrConflict {
		t.Errorf("a second shared link: %v", err)
	}

	users := user.NewPostgresStore(pool)
	ownerID := uuid.MustParse(owner.ID)
	if _, err := users.RequestDeletion(ctx, ownerID, nil); err != nil {
		t.Fatal(err)
	}
	if err := users.AnonymizeAccount(ctx, ownerID, time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM news WHERE id = $1`, second); err != nil {
		t.Fatal(err)
	}
	other := authz.Principal{ID: uuid.NewString(), Roles: []string{"url:access"}}
	for name, u := range map[string]shorturl.URL{"its opener erased": again, "its News deleted": gone} {
		to, err := svc.Redirect(ctx, u.Alias, shorturl.Hit{})
		if err != nil || to.ID != u.ID || to.URL != target || to.CreatedBy != nil || to.NewsID == nil || *to.NewsID != *u.NewsID || to.ClickCount != 1 {
			t.Errorf("%s: %+v %v", name, to, err)
		}
		if _, err := svc.Update(ctx, moderator, u.ID, "https://example.test/", ""); err != shorturl.ErrManaged {
			t.Errorf("%s, retargeted: %v", name, err)
		}
		if err := svc.Delete(ctx, other, u.ID); err != shorturl.ErrForbidden {
			t.Errorf("%s, disabled by anybody: %v", name, err)
		}
	}
	if found, err := svc.NewsLink(ctx, first); err != nil || found.ID != again.ID {
		t.Errorf("the News's link: %+v %v", found, err)
	}
}

// A click counts for its News with its row, stays when the row is deleted,
// and is lost rather than the hop when it cannot be written.
func TestNewsClicksOnPostgres(t *testing.T) {
	t.Parallel()
	pool, owner, news, _ := newsLinks(t)
	ctx := context.Background()
	store := shorturl.NewPostgresStore(pool).WithHitBudget(time.Minute)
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
}

// The hop waits for its click once, HitBudget at most, whatever holds it up:
// the clicker's account, the link, the News, or one after the other. The
// click is not counted then.
func TestHopDoesNotWaitForItsClick(t *testing.T) {
	t.Parallel()
	pool, owner, news, _ := newsLinks(t)
	ctx := context.Background()
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	link, _, err := shorturl.NewService(shorturl.NewPostgresStore(pool), az).OpenNewsLink(ctx, owner,
		shorturl.NewsLinkInput{NewsID: news, Target: "https://site.example.test/bir", Alias: "bir"})
	if err != nil {
		t.Fatal(err)
	}
	ownerID := uuid.MustParse(owner.ID)
	const (
		account = `SELECT pg_advisory_xact_lock(hashtextextended($1::text, 6001410475649093715))`
		theLink = `SELECT 1 FROM urls WHERE id = $1 FOR UPDATE`
		theNews = `SELECT 1 FROM news WHERE id = $1 FOR UPDATE`
	)
	hold := func(sql string, id uuid.UUID) pgx.Tx {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, sql, id); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	let := func(tx pgx.Tx) {
		if err := tx.Rollback(ctx); err != nil {
			t.Error(err)
		}
	}
	hop := func(budget time.Duration, by *uuid.UUID) time.Duration {
		t.Helper()
		svc := shorturl.NewService(shorturl.NewPostgresStore(pool).WithHitBudget(budget), az)
		began := time.Now()
		to, err := svc.Redirect(ctx, "bir", shorturl.Hit{UserID: by})
		if err != nil || to.ID != link.ID || to.URL != link.URL {
			t.Fatalf("the hop: %+v %v", to, err)
		}
		lost := 0
		if budget < time.Minute {
			lost = 1
		}
		if text := svc.Prometheus(); !strings.Contains(text, fmt.Sprintf("{reason=\"timed_out\"} %d\n", lost)) || !strings.Contains(text, "{reason=\"not_written\"} 0\n") {
			t.Errorf("want %d lost to the budget of %s: %s", lost, budget, text)
		}
		return time.Since(began)
	}
	counted := func(name string, want int) {
		t.Helper()
		var rows, clicks int
		if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM url_hits), COALESCE((SELECT sum(clicks) FROM news_click_days), 0)`).Scan(&rows, &clicks); err != nil {
			t.Fatal(err)
		}
		if rows != want || clicks != want {
			t.Errorf("%s: %d rows, %d clicks, want %d", name, rows, clicks, want)
		}
	}
	for name, held := range map[string]struct {
		sql string
		id  uuid.UUID
	}{"the account held": {account, ownerID}, "the link held": {theLink, link.ID}, "the News held": {theNews, news}} {
		tx := hold(held.sql, held.id)
		if waited := hop(shorturl.HitBudget, &ownerID); waited > 5*time.Second {
			t.Errorf("%s: the hop waited %s", name, waited)
		}
		let(tx)
		counted(name, 0)
	}

	// The account let go after most of the budget, the link still held.
	const budget = 3 * time.Second
	first, second := hold(account, ownerID), hold(theLink, link.ID)
	timer := time.AfterFunc(budget*2/3, func() { let(first) })
	defer timer.Stop()
	if waited := hop(budget, &ownerID); waited < budget*2/3 || waited > budget*4/3 {
		t.Errorf("two waits took %s, the budget is %s", waited, budget)
	}
	let(second)
	counted("one after the other", 0)

	hop(time.Minute, &ownerID)
	counted("let go", 1)
}
