package main

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// Without NEWS_WORKFLOW the watch passes the Group writes through and asks
// nothing more; what a published News shows of a Team is its code and its
// display names, not its other attributes.
func TestNewsTeamWatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := identity.NewMemory()
	dir.PutGroup(identity.Group{ID: "g-airlab", Name: "AIRLAB", Path: "/UYELER/AIRLAB"})
	w := newsTeamWatch{Directory: dir}
	updated, err := w.UpdateGroup(ctx, identity.Group{ID: "g-airlab", Name: "AIRLAB2"})
	if err != nil || updated.Name != "AIRLAB2" {
		t.Fatalf("%+v %v", updated, err)
	}
	base := identity.Group{Name: "AIRLAB", Attributes: map[string]string{"display_name_tr": "Yapay Zekâ", "team_news_member_authoring": "members"}}
	setting := identity.Group{Name: "AIRLAB", Attributes: map[string]string{"display_name_tr": "Yapay Zekâ"}}
	renamed := identity.Group{Name: "AIRLAB", Attributes: map[string]string{"display_name_tr": "Yapay Zeka"}}
	if teamNamed(base) != teamNamed(setting) || teamNamed(base) == teamNamed(renamed) {
		t.Error("teamNamed")
	}
}

// The publisher is off with the switch, and without NEWS_INSCRIBED_URL;
// with it, the token comes from core's realm.
func TestNewsPublisherFromEnv(t *testing.T) {
	t.Parallel()
	env := func(values map[string]string) func(string) string { return func(k string) string { return values[k] } }
	if got, err := newsPublisher(env(map[string]string{news.InscribedURLEnv: "http://inscribed/cms"}), news.ModeOff); got != nil || err != nil {
		t.Errorf("off %v %v", got, err)
	}
	if got, err := newsPublisher(env(nil), news.ModeOn); got != nil || err != nil {
		t.Errorf("no URL %v %v", got, err)
	}
	full := map[string]string{news.InscribedURLEnv: "http://inscribed/cms", news.PublisherClientSecretEnv: "s"}
	if _, err := newsPublisher(env(full), news.ModeOn); err == nil {
		t.Error("no realm, yet a publisher")
	}
	full["KEYCLOAK_URL"], full["KEYCLOAK_REALM"] = "http://keycloak:8080", "e-skylab"
	got, err := newsPublisher(env(full), news.ModeOn)
	if err != nil {
		t.Fatal(err)
	}
	if h, ok := got.(*news.HTTPInscribed); !ok || h.BaseURL != "http://inscribed/cms" {
		t.Errorf("%#v", got)
	}
}
