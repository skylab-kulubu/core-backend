package shorturl

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
)

func TestServiceDisablesAndRestoresURLWithoutLosingHits(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	svc := NewService(store, authz.NewAuthorizer(authz.DefaultPolicy()))
	owner := authz.Principal{
		ID:    "11111111-1111-1111-1111-111111111111",
		Roles: []string{"url:access"},
	}
	created, err := svc.Create(context.Background(), owner, "https://skylab.com", "club")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Redirect(context.Background(), "club", Hit{IP: "203.0.113.9"}); err != nil {
		t.Fatal(err)
	}

	if err := svc.Delete(context.Background(), owner, created.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(context.Background(), owner, created.ID); err != nil {
		t.Fatalf("second disable: %v", err)
	}
	if _, err := svc.Lookup(context.Background(), "club"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled lookup: %v", err)
	}

	disabled, err := svc.ListMineLifecycle(context.Background(), owner, lifecycle.InactiveOnly)
	if err != nil {
		t.Fatal(err)
	}
	if len(disabled) != 1 || disabled[0].DisabledAt == nil || disabled[0].DisabledBy == nil || *disabled[0].DisabledBy != uuid.MustParse(owner.ID) {
		t.Fatalf("disabled URL: %+v", disabled)
	}

	restored, err := svc.Restore(context.Background(), owner, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if restored.DisabledAt != nil || restored.DisabledBy != nil {
		t.Fatalf("restored URL: %+v", restored)
	}
	if _, err := svc.Restore(context.Background(), owner, created.ID); err != nil {
		t.Fatalf("second restore: %v", err)
	}
	if _, err := svc.Lookup(context.Background(), "club"); err != nil {
		t.Fatal(err)
	}
	moderator := authz.Principal{ID: uuid.NewString(), Roles: []string{"url:moderator"}}
	hits, err := svc.ListHits(context.Background(), moderator, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].IP != "203.0.113.9" {
		t.Fatalf("preserved hits: %+v", hits)
	}
}

func TestService_CreateRedirectAndOwnList(t *testing.T) {
	t.Parallel()
	svc := NewService(NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()))
	uid := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	p := authz.Principal{ID: uid.String(), Roles: []string{"url:access"}}
	created, err := svc.Create(context.Background(), p, "example.com/x", "weblab")
	if err != nil {
		t.Fatal(err)
	}
	if created.URL != "https://example.com/x" || created.Alias != "weblab" {
		t.Fatalf("got %+v", created)
	}
	got, err := svc.Redirect(context.Background(), "weblab", Hit{})
	if err != nil {
		t.Fatal(err)
	}
	if got.ClickCount != 1 {
		t.Fatalf("clicks %d", got.ClickCount)
	}
	mine, err := svc.ListMine(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if len(mine) != 1 {
		t.Fatalf("mine %d", len(mine))
	}
}

func TestService_StrangerCannotDelete(t *testing.T) {
	t.Parallel()
	svc := NewService(NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()))
	owner := authz.Principal{ID: "11111111-1111-1111-1111-111111111111", Roles: []string{"url:create", "url:delete"}}
	created, err := svc.Create(context.Background(), owner, "https://skylab.com", "")
	if err != nil {
		t.Fatal(err)
	}
	stranger := authz.Principal{ID: "22222222-2222-2222-2222-222222222222", Roles: []string{"url:delete"}}
	if err := svc.Delete(context.Background(), stranger, created.ID); err != ErrForbidden {
		t.Fatalf("got %v", err)
	}
}

func TestService_ModeratorListsAll(t *testing.T) {
	t.Parallel()
	svc := NewService(NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()))
	owner := authz.Principal{ID: "11111111-1111-1111-1111-111111111111", Roles: []string{"url:create"}}
	if _, err := svc.Create(context.Background(), owner, "https://a.test", "a"); err != nil {
		t.Fatal(err)
	}
	mod := authz.Principal{ID: "33333333-3333-3333-3333-333333333333", Roles: []string{"url:moderator"}}
	all, err := svc.ListAll(context.Background(), mod)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Fatalf("all %d", len(all))
	}
}

func TestService_PrivilegedCreatesWithoutRole(t *testing.T) {
	t.Parallel()
	svc := NewService(NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()))
	p := authz.Principal{ID: "11111111-1111-1111-1111-111111111111", Groups: []string{"/UYELER/YK"}}
	if _, err := svc.Create(context.Background(), p, "https://yk.test", "yk"); err != nil {
		t.Fatal(err)
	}
}

func TestService_DuplicateAlias(t *testing.T) {
	t.Parallel()
	svc := NewService(NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()))
	p := authz.Principal{ID: "11111111-1111-1111-1111-111111111111", Roles: []string{"url:create"}}
	if _, err := svc.Create(context.Background(), p, "https://a.test", "same"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(context.Background(), p, "https://b.test", "same"); err != ErrConflict {
		t.Fatalf("got %v", err)
	}
}

func TestService_RenameKeepsTheOldAliasRedirecting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc := NewService(NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()))
	owner := authz.Principal{ID: "11111111-1111-1111-1111-111111111111", Roles: []string{"url:access"}}
	created, err := svc.Create(ctx, owner, "https://skylab.com", "club")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(ctx, owner, created.ID, "", "kulup"); err != nil {
		t.Fatal(err)
	}
	if old, err := svc.Redirect(ctx, "club", Hit{}); err != nil || old.ID != created.ID || old.Alias != "kulup" {
		t.Fatalf("old alias: %+v %v", old, err)
	}
	for _, alias := range []string{"club", "CLUB", "Kulup"} {
		if _, err := svc.Create(ctx, owner, "https://example.com", alias); !errors.Is(err, ErrConflict) {
			t.Fatalf("%s: %v", alias, err)
		}
	}
	if _, err := svc.Create(ctx, owner, "https://example.com", "c"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("reserved c: %v", err)
	}
	if back, err := svc.Update(ctx, owner, created.ID, "", "club"); err != nil || back.Alias != "club" {
		t.Fatalf("take the old alias back: %+v %v", back, err)
	}
}

func TestService_CaseOnlyRenameKeepsTheOldSpelling(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc := NewService(NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()))
	owner := authz.Principal{ID: "11111111-1111-1111-1111-111111111111", Roles: []string{"url:access"}}
	created, err := svc.Create(ctx, owner, "https://skylab.com", "GeceKodu")
	if err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"gecekodu", "kodgecesi", "GECEKODU"} {
		if _, err := svc.Update(ctx, owner, created.ID, "", alias); err != nil {
			t.Fatalf("rename to %s: %v", alias, err)
		}
	}
	for _, alias := range []string{"GeceKodu", "gecekodu", "kodgecesi", "GECEKODU"} {
		if got, err := svc.Lookup(ctx, alias); err != nil || got.ID != created.ID {
			t.Fatalf("%s: %+v %v", alias, got, err)
		}
	}
}

func TestService_RedirectRecordsHitAndListIsNewestFirst(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	svc := NewService(store, authz.NewAuthorizer(authz.DefaultPolicy()))
	owner := authz.Principal{ID: "11111111-1111-1111-1111-111111111111", Roles: []string{"url:create", "url:access"}}
	created, err := svc.Create(context.Background(), owner, "https://skylab.com", "club")
	if err != nil {
		t.Fatal(err)
	}
	uid := uuid.MustParse("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa")
	if _, err := svc.Redirect(context.Background(), "club", Hit{
		IP: "203.0.113.9", UserAgent: "WhatsApp/2.0", Referer: "https://wa.me/",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Redirect(context.Background(), "club", Hit{
		IP: "198.51.100.4", UserAgent: "curl/8.0", UserID: &uid,
	}); err != nil {
		t.Fatal(err)
	}
	member := authz.Principal{ID: owner.ID, Roles: []string{"url:access"}}
	if _, err := svc.ListHits(context.Background(), member, created.ID); err != ErrForbidden {
		t.Fatalf("member hits %v", err)
	}
	mod := authz.Principal{ID: "33333333-3333-3333-3333-333333333333", Roles: []string{"url:moderator"}}
	hits, err := svc.ListHits(context.Background(), mod, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("hits %d", len(hits))
	}
	if hits[0].IP != "198.51.100.4" || hits[0].UserID == nil || *hits[0].UserID != uid {
		t.Fatalf("newest %+v", hits[0])
	}
	if hits[1].IP != "203.0.113.9" || hits[1].UserAgent != "WhatsApp/2.0" || hits[1].Referer != "https://wa.me/" || hits[1].UserID != nil {
		t.Fatalf("anon %+v", hits[1])
	}
	if hits[0].Alias != "club" || hits[1].Alias != "club" {
		t.Fatalf("alias %+v", hits)
	}
	listed, err := svc.ListMine(context.Background(), owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].ClickCount != 2 {
		t.Fatalf("clicks %+v", listed)
	}
}

func TestService_LookupDoesNotRecordHit(t *testing.T) {
	t.Parallel()
	svc := NewService(NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()))
	owner := authz.Principal{ID: "11111111-1111-1111-1111-111111111111", Roles: []string{"url:create", "url:access"}}
	created, err := svc.Create(context.Background(), owner, "https://skylab.com", "club")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Lookup(context.Background(), "club"); err != nil {
		t.Fatal(err)
	}
	mod := authz.Principal{ID: "33333333-3333-3333-3333-333333333333", Roles: []string{"url:moderator"}}
	hits, err := svc.ListHits(context.Background(), mod, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("hits %+v", hits)
	}
	mine, err := svc.ListMine(context.Background(), owner)
	if err != nil {
		t.Fatal(err)
	}
	if mine[0].ClickCount != 0 {
		t.Fatalf("clicks %d", mine[0].ClickCount)
	}
}

func TestService_ListHitsDropsOlderThan90Days(t *testing.T) {
	t.Parallel()
	svc := NewService(NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()))
	owner := authz.Principal{ID: "11111111-1111-1111-1111-111111111111", Roles: []string{"url:create"}}
	created, err := svc.Create(context.Background(), owner, "https://skylab.com", "club")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Redirect(context.Background(), "club", Hit{
		IP: "203.0.113.10", CreatedAt: time.Now().UTC().Add(-91 * 24 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Redirect(context.Background(), "club", Hit{IP: "203.0.113.11"}); err != nil {
		t.Fatal(err)
	}
	mod := authz.Principal{ID: "33333333-3333-3333-3333-333333333333", Roles: []string{"url:moderator"}}
	hits, err := svc.ListHits(context.Background(), mod, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].IP != "203.0.113.11" {
		t.Fatalf("hits %+v", hits)
	}
}

func TestMemoryStore_ListHitsDoesNotDeleteOrRewriteClicks(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	created, err := store.Create(context.Background(), URL{Alias: "club", URL: "https://skylab.com"})
	if err != nil {
		t.Fatal(err)
	}
	old := Hit{
		ID: uuid.New(), URLID: created.ID, Alias: "club",
		CreatedAt: time.Now().UTC().Add(-91 * 24 * time.Hour), IP: "203.0.113.10",
	}
	store.mu.Lock()
	store.hits = append(store.hits, old)
	u := store.byID[created.ID]
	u.ClickCount = 7
	store.byID[created.ID] = u
	store.mu.Unlock()

	hits, err := store.ListHits(context.Background(), created.ID, time.Now().UTC().Add(-HitRetention))
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("expired should be filtered %+v", hits)
	}

	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.hits) != 1 {
		t.Fatalf("deleted rows %d", len(store.hits))
	}
	if store.byID[created.ID].ClickCount != 7 {
		t.Fatalf("click_count %d", store.byID[created.ID].ClickCount)
	}
}

func TestService_PrivilegedListsHits(t *testing.T) {
	t.Parallel()
	svc := NewService(NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()))
	owner := authz.Principal{ID: "11111111-1111-1111-1111-111111111111", Roles: []string{"url:create"}}
	created, err := svc.Create(context.Background(), owner, "https://skylab.com", "club")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Redirect(context.Background(), "club", Hit{IP: "203.0.113.12"}); err != nil {
		t.Fatal(err)
	}
	yk := authz.Principal{ID: "22222222-2222-2222-2222-222222222222", Groups: []string{"/UYELER/YK"}}
	hits, err := svc.ListHits(context.Background(), yk, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].IP != "203.0.113.12" {
		t.Fatalf("hits %+v", hits)
	}
}

// A link goes to a web address and to nothing else: a printed code for
// anything else could not be put right.
func TestService_TargetIsAWebAddress(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc := NewService(NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()))
	owner := authz.Principal{ID: uuid.NewString(), Roles: []string{"url:access"}}
	for given, want := range map[string]string{
		"https://forms.yildizskylab.com/a?b=c#d": "https://forms.yildizskylab.com/a?b=c#d",
		"  http://example.com  ":                 "http://example.com",
		"HTTP://Example.com/Yol":                 "http://Example.com/Yol",
		"example.com":                            "https://example.com",
		"example.com:8080/yol":                   "https://example.com:8080/yol",
		"example.com/?next=http://a.com":         "https://example.com/?next=http://a.com",
		"https://yıldız.example/şenlik":          "https://yıldız.example/şenlik",
		"https://ad:sifre@example.com/":          "https://ad:sifre@example.com/",
		"http://localhost:3000/form":             "http://localhost:3000/form",
		"http://[2001:db8::1]/":                  "http://[2001:db8::1]/",
		"https://site.com/100%":                  "https://site.com/100%",
		"site.com/%zz/a%20b?q=100%#%":            "https://site.com/%zz/a%20b?q=100%#%",
	} {
		link, err := svc.Create(ctx, owner, given, "")
		if err != nil || link.URL != want {
			t.Errorf("%q goes to %q, %v; want %q", given, link.URL, err, want)
		}
	}
	for _, given := range []string{
		"etkinlik formu", "etkinlik", "mailto:a@b.com", "a@b.com", "tel:+902120000000",
		"javascript:alert(1)", "ftp://example.com/x", "https://", "https:///yol", "https:/example.com",
		"https://etkinlik formu", "https://.", "https://example.com\n/x",
		"100%", "https://site%.com/",
	} {
		_, err := svc.Create(ctx, owner, given, "")
		var invalid *InvalidError
		if !errors.As(err, &invalid) || invalid.Reason != ReasonURLInvalid {
			t.Errorf("%q: %v, want %s", given, err, ReasonURLInvalid)
		}
	}
}

// A link made before its target was checked keeps working and can still be
// renamed, with the target sent back as it is; a new target is checked.
func TestService_OldTargetSurvivesARename(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := NewMemoryStore()
	svc := NewService(store, authz.NewAuthorizer(authz.DefaultPolicy()))
	id := uuid.New()
	owner := authz.Principal{ID: id.String(), Roles: []string{"url:access"}}
	old, err := store.Create(ctx, URL{Alias: "eski", URL: "https://intranet/form", CreatedBy: &id})
	if err != nil {
		t.Fatal(err)
	}
	renamed, err := svc.Update(ctx, owner, old.ID, old.URL, "yeni")
	if err != nil || renamed.Alias != "yeni" || renamed.URL != old.URL {
		t.Fatalf("renamed to %+v, %v", renamed, err)
	}
	if hop, err := svc.Redirect(ctx, "eski", Hit{}); err != nil || hop.URL != old.URL {
		t.Fatalf("the old name goes to %q, %v", hop.URL, err)
	}
	if _, err := svc.Update(ctx, owner, old.ID, "https://baska", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a new target is not checked: %v", err)
	}
}
