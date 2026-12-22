package commpref

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
)

func (f *fixture) teamWork(groupID string) []string {
	f.t.Helper()
	got, err := f.svc.TeamWorkChannels(context.Background(), groupID, []uuid.UUID{f.person})
	if err != nil || got[f.person] == nil {
		f.t.Fatalf("channels %v %v", got, err)
	}
	return got[f.person]
}

// The Team's work is on by default, on the person's own top team alone, and
// is no News: the master switch leaves it and turning it off leaves the News.
func TestTeamWorkSwitch(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.mine()
	weblab, _ := find(s.Teams, "g-weblab")
	front, _ := find(s.Teams, "g-front")
	if c := weblab.Kinds.Calisma[ChannelEmail]; len(weblab.Kinds.Calisma) != 1 || !c.Effective || c.Origin != OriginDefault || c.Explicit != nil {
		t.Fatalf("default %+v", weblab.Kinds.Calisma)
	}
	if front.Kinds.Calisma != nil || s.Club.Calisma != nil {
		t.Fatalf("a sub-team's %+v, the club's %+v", front.Kinds.Calisma, s.Club.Calisma)
	}
	s, err := f.update(set(Master(), false))
	if err != nil {
		t.Fatal(err)
	}
	if weblab, _ = find(s.Teams, "g-weblab"); !weblab.Kinds.Calisma[ChannelEmail].Effective || !slices.Equal(f.teamWork("g-weblab"), []string{"email"}) {
		t.Fatalf("the News master switch turned it off: %+v", weblab.Kinds.Calisma)
	}
	work := Team("g-weblab", KindTeamWork)
	if s, err = f.update(set(Master(), true), set(work, false)); err != nil {
		t.Fatal(err)
	}
	weblab, _ = find(s.Teams, "g-weblab")
	if c := weblab.Kinds.Calisma[ChannelEmail]; c.Effective || c.Origin != OriginExplicit || c.Explicit == nil || *c.Explicit ||
		!weblab.Kinds.Duyuru[ChannelEmail].Effective || !weblab.Kinds.Haber[ChannelEmail].Effective {
		t.Fatalf("off %+v", weblab.Kinds)
	}
	if got := f.teamWork("g-weblab"); len(got) != 0 {
		t.Fatalf("channels while off %v", got)
	}
	if got := f.teamWork("g-airlab"); len(got) != 1 {
		t.Fatalf("another team's %v", got)
	}
	if _, err = f.update(forget(work)); err != nil || len(f.teamWork("g-weblab")) != 1 {
		t.Fatalf("forgotten: %v", err)
	}
}

// Nobody follows a Team's work: only its own people have the switch, and a
// choice left behind lists no team as followed.
func TestTeamWorkIsTheTeamsOwn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, id := range []string{"g-airlab", "g-front", "g-gizli", "missing"} {
		for _, on := range []bool{true, false} {
			if _, err := f.update(set(Team(id, KindTeamWork), on)); !errors.Is(err, ErrUnknownTeam) {
				t.Errorf("%s %v: %v", id, on, err)
			}
		}
	}
	if err := f.store.Apply(context.Background(), f.person, []Change{set(Team("g-airlab", KindTeamWork), false)}, SourceAccountCenter, f.svc.now()); err != nil {
		t.Fatal(err)
	}
	if s := f.mine(); len(s.Following) != 0 || len(s.Followable) != 1 {
		t.Fatalf("following %+v", s.Following)
	}
	if _, err := f.update(forget(Team("g-airlab", KindTeamWork))); err != nil {
		t.Fatalf("a choice left behind is not forgotten: %v", err)
	}
}

func TestParseTeamWork(t *testing.T) {
	t.Parallel()
	c, ch, err := ParseSwitch("team:g-weblab:calisma", "email")
	if err != nil || c != Team("g-weblab", KindTeamWork) || ch != ChannelEmail || c.String() != "team:g-weblab:calisma" {
		t.Fatalf("%+v %s %v", c, ch, err)
	}
	for _, bad := range [][2]string{
		{"team:g-weblab:calisma", "push"}, {"team:g-weblab:calisma", "inbox"}, {"team::calisma", "email"},
		{"team:calisma", "email"}, {"club:calisma", "email"}, {"team:a:b:calisma", "email"},
	} {
		if _, _, err := ParseSwitch(bad[0], bad[1]); !errors.Is(err, ErrInvalid) {
			t.Errorf("%v: %v", bad, err)
		}
	}
	// No News category: no link, audience or recipient question takes it.
	if _, err := ParseCategory("team:g-weblab:calisma"); !errors.Is(err, ErrInvalid) || c.Valid() {
		t.Fatalf("a News category: %v", err)
	}
	if _, err := newFixture(t).svc.UnsubscribeURL(uuid.New(), ChannelEmail, []Category{c}); err == nil {
		t.Fatal("an unsubscribe link names it")
	}
}
