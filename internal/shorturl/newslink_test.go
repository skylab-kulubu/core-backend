package shorturl

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// One click is one click, or an automated one and nothing else; its channel
// is its own, else the one its link was made for.
func TestNewsClickOf(t *testing.T) {
	t.Parallel()
	const phone = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) Mobile/15E148"
	page := "https://yildizskylab.com/haberler/senlik"
	at := time.Date(2026, 12, 20, 21, 30, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		target    string
		userAgent string
		utm       UTM
		want      newsClick
	}{
		"untagged":             {page, phone, UTM{}, newsClick{Clicks: 1}},
		"with a channel":       {page, phone, UTM{Source: "wa"}, newsClick{Source: "whatsapp", Clicks: 1}},
		"with its own word":    {page, phone, UTM{Source: "bir-kisi@example.test"}, newsClick{Source: "other", Clicks: 1}},
		"on Instagram's link":  {page + "?utm_source=instagram&utm_medium=social", phone, UTM{}, newsClick{Source: "instagram", Clicks: 1}},
		"on it, from WhatsApp": {page + "?utm_source=instagram", phone, UTM{Source: "whatsapp"}, newsClick{Source: "whatsapp", Clicks: 1}},
		"a code":               {page, phone, UTM{Source: "qr"}, newsClick{Source: "qr", Clicks: 1, Scans: 1}},
		"a channel's code":     {page, phone, UTM{Source: "instagram", Medium: "qr"}, newsClick{Source: "instagram", Clicks: 1, Scans: 1}},
		"WhatsApp's preview":   {page, "WhatsApp/2.23.20.0", UTM{Source: "whatsapp"}, newsClick{Source: "whatsapp", Automated: 1}},
		"a crawler on a code":  {page, "Googlebot/2.1", UTM{Source: "qr"}, newsClick{Source: "qr", Automated: 1}},
		"no browser string":    {page, "", UTM{}, newsClick{Clicks: 1}},
	} {
		// After midnight in Istanbul.
		c.want.Day = "2026-12-21"
		if got := newsClickOf(c.target, Hit{CreatedAt: at, UserAgent: c.userAgent, UTM: c.utm}); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

// newsPages are the News by the word their page's address ends in.
type newsPages map[string]uuid.UUID

func (p newsPages) NewsAt(_ context.Context, address string) (*uuid.UUID, error) {
	if address == "https://unreadable.test" {
		return nil, errors.New("no database")
	}
	path, _, _ := strings.Cut(address, "?")
	if id, ok := p[path[strings.LastIndex(path, "/")+1:]]; ok {
		return &id, nil
	}
	return nil, nil
}

// A link belongs to the News whose page it goes to, from the time it is made
// and as its target changes; the caller is not told.
func TestLinkIsBoundToItsNews(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first, second := uuid.New(), uuid.New()
	svc := NewService(NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()), WithNewsPages(newsPages{"bir": first, "iki": second}))
	owner := authz.Principal{ID: uuid.NewString(), Roles: []string{"url:access"}}
	bound := func(u URL, err error, want *uuid.UUID) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if (u.PageNewsID == nil) != (want == nil) || want != nil && *u.PageNewsID != *want {
			t.Fatalf("%s is bound to %v, want %v", u.URL, u.PageNewsID, want)
		}
		if u.NewsID != nil || u.Source() != SourcePersonal {
			t.Fatalf("%s is the News's, not its creator's", u.URL)
		}
	}
	link, err := svc.Create(ctx, owner, "site.example.test/bir?utm_source=instagram", "senlik")
	bound(link, err, &first)
	link, err = svc.Update(ctx, owner, link.ID, "", "senlik-26")
	bound(link, err, &first)
	link, err = svc.Update(ctx, owner, link.ID, "https://site.example.test/iki", "")
	bound(link, err, &second)
	link, err = svc.Update(ctx, owner, link.ID, "https://site.example.test/uc", "")
	bound(link, err, nil)
	if _, err := svc.Create(ctx, owner, "https://unreadable.test", ""); err == nil {
		t.Fatal("made a link without knowing its News")
	}
	plain, err := formLinkService().Create(ctx, owner, "https://site.example.test/bir", "")
	bound(plain, err, nil)
}

// The News's shared link is opened once, by someone who may, under a name
// that is free; a disabled one, or somebody's own link to the very same
// address, is not it.
func TestOpenNewsLink(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	news := uuid.New()
	target := "https://site.example.test/bir?utm_campaign=bir"
	svc := NewService(NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()), WithNewsPages(newsPages{"bir": news}))
	owner := authz.Principal{ID: uuid.NewString(), Roles: []string{"url:access"}}
	in := NewsLinkInput{NewsID: news, Target: target, Alias: "bir", Label: "Bir haber"}

	own, err := svc.Create(ctx, owner, target, "bir")
	if err != nil || own.PageNewsID == nil || *own.PageNewsID != news {
		t.Fatalf("somebody's own: %+v %v", own, err)
	}
	if _, err := svc.NewsLink(ctx, news); !errors.Is(err, ErrNotFound) {
		t.Fatalf("somebody's own link is the shared one: %v", err)
	}
	if _, _, err := svc.OpenNewsLink(ctx, authz.Principal{ID: uuid.NewString()}, in); !errors.Is(err, ErrForbidden) {
		t.Fatalf("anybody opened it: %v", err)
	}
	link, opened, err := svc.OpenNewsLink(ctx, owner, in)
	if err != nil || !opened || link.Alias != "bir-2" || link.URL != target || link.Label != "Bir haber" ||
		link.CreatedBy == nil || link.CreatedBy.String() != owner.ID || link.NewsID == nil || *link.NewsID != news ||
		link.PageNewsID == nil || *link.PageNewsID != news {
		t.Fatalf("%+v %t %v", link, opened, err)
	}
	again, opened, err := svc.OpenNewsLink(ctx, authz.Principal{ID: uuid.NewString(), Roles: []string{"url:create"}}, in)
	if err != nil || opened || again.ID != link.ID {
		t.Fatalf("asked again: %+v %t %v", again, opened, err)
	}
	moderator := authz.Principal{ID: uuid.NewString(), Roles: []string{"url:moderator"}}
	if err := svc.Delete(ctx, moderator, link.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.NewsLink(ctx, news); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the disabled link: %v", err)
	}
	if next, opened, err := svc.OpenNewsLink(ctx, owner, in); err != nil || !opened || next.Alias != "bir-3" {
		t.Fatalf("after it: %+v %t %v", next, opened, err)
	}
	if _, err := svc.Restore(ctx, moderator, link.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("a second shared link: %v", err)
	}
}

// The News manages its shared link as a form does its own: nobody renames or
// retargets it, and only whoever may change other people's links disables or
// restores it; it is among its opener's links and says whose it is.
func TestNewsLinkIsManaged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	news := uuid.New()
	target := "https://site.example.test/bir?utm_campaign=bir"
	for _, mode := range []authz.RoleMode{authz.RoleModeGroups, authz.RoleModeBoth, authz.RoleModeRoles} {
		policy := authz.DefaultPolicy()
		policy.RoleMode = mode
		svc := NewService(NewMemoryStore(), authz.NewAuthorizer(policy), WithNewsPages(newsPages{"bir": news}))
		owner := authz.Principal{ID: uuid.NewString(), Roles: []string{"url:access"}}
		moderator := authz.Principal{ID: uuid.NewString(), Roles: []string{"url:moderator"}}
		own, err := svc.Create(ctx, owner, target, "kendi")
		if err != nil {
			t.Fatal(err)
		}
		link, _, err := svc.OpenNewsLink(ctx, owner, NewsLinkInput{NewsID: news, Target: target, Alias: "bir"})
		if err != nil || link.Source() != SourceNews {
			t.Fatalf("%s: %+v %v", mode, link, err)
		}
		for name, p := range map[string]authz.Principal{"its opener": owner, "a moderator": moderator, "DK": dkMember(mode)} {
			for _, change := range [][2]string{{"", "baska"}, {"https://example.test/", ""}, {target, ""}} {
				want := ErrManaged
				if name == "DK" {
					// Somebody else's link: refused before.
					want = ErrForbidden
				}
				if _, err := svc.Update(ctx, p, link.ID, change[0], change[1]); !errors.Is(err, want) {
					t.Errorf("%s: %s changes it to %v: %v", mode, name, change, err)
				}
			}
		}
		if err := svc.Delete(ctx, owner, link.ID); !errors.Is(err, ErrManaged) {
			t.Errorf("%s: its opener disables it: %v", mode, err)
		}
		if to, err := svc.Redirect(ctx, "bir", Hit{}); err != nil || to.URL != target {
			t.Errorf("%s: the hop: %+v %v", mode, to, err)
		}
		if err := svc.Delete(ctx, moderator, link.ID); err != nil {
			t.Errorf("%s: a moderator disables it: %v", mode, err)
		}
		if _, err := svc.Restore(ctx, owner, link.ID); !errors.Is(err, ErrManaged) {
			t.Errorf("%s: its opener restores it: %v", mode, err)
		}
		if _, err := svc.Restore(ctx, moderator, link.ID); err != nil {
			t.Errorf("%s: a moderator restores it: %v", mode, err)
		}

		mine, err := svc.ListMine(ctx, owner)
		if err != nil || len(mine) != 2 {
			t.Fatalf("%s: the opener's links: %+v %v", mode, mine, err)
		}
		for _, u := range mine {
			raw, err := json.Marshal(u)
			if err != nil {
				t.Fatal(err)
			}
			if want := u.ID == link.ID; strings.Contains(string(raw), `"newsId":"`+news.String()+`"`) != want || !want && strings.Contains(string(raw), "ewsId") {
				t.Errorf("%s: %s", mode, raw)
			}
		}
		if _, err := svc.Update(ctx, owner, own.ID, "", "kendi-2"); err != nil {
			t.Errorf("%s: their own link: %v", mode, err)
		}
		if err := svc.Delete(ctx, owner, own.ID); err != nil {
			t.Errorf("%s: their own link: %v", mode, err)
		}
	}
}
