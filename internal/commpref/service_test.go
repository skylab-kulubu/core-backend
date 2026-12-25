package commpref

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

type fixture struct {
	t      *testing.T
	dir    *identity.Memory
	store  *MemoryStore
	svc    *Service
	person uuid.UUID
}

// newFixture is a FRONT member (so a WEBLAB member) on the test tree.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, dir: identity.NewMemory(), store: NewMemoryStore(), person: uuid.New()}
	for _, g := range testGroups() {
		f.dir.PutGroup(g)
	}
	f.dir.PutUser(identity.Person{ID: f.person, Email: "uye@example.test"})
	if err := f.dir.AddMember(context.Background(), "g-front", f.person); err != nil {
		t.Fatal(err)
	}
	f.svc = NewService(TestConfig(testKey(), "https://api.example.test"), f.store, f.dir, authz.DefaultPrivilegedRoots())
	f.svc.SetClock(func() time.Time { return time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC) })
	return f
}

func (f *fixture) mine() Screen {
	f.t.Helper()
	s, err := f.svc.Mine(context.Background(), f.person)
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (f *fixture) update(changes ...Change) (Screen, error) {
	return f.svc.Update(context.Background(), f.person, changes)
}

func set(c Category, v bool) Change { return Change{Channel: ChannelEmail, Category: c, Enabled: &v} }
func forget(c Category) Change      { return Change{Channel: ChannelEmail, Category: c} }

func ids(rows []TeamRow) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r.GroupID)
		out = append(out, ids(r.Children)...)
	}
	return out
}

func find(rows []TeamRow, id string) (TeamRow, bool) {
	for _, r := range rows {
		if r.GroupID == id {
			return r, true
		}
		if found, ok := find(r.Children, id); ok {
			return found, true
		}
	}
	return TeamRow{}, false
}

// A Member's screen by default: master and club on, their team tree with
// every sub-team, all on (a sub-team they are not in from the team above),
// the public teams outside it to follow, and no hidden or Privileged
// team anywhere. Every switch is given per channel.
func TestScreenDefaults(t *testing.T) {
	f := newFixture(t)
	s := f.mine()
	if !s.Master[ChannelEmail].Effective || s.Master[ChannelEmail].Explicit != nil || !s.Club.Duyuru[ChannelEmail].Effective || !s.Club.Haber[ChannelEmail].Effective {
		t.Fatalf("master/club = %+v %+v", s.Master, s.Club)
	}
	if got := ids(s.Teams); !slices.Equal(got, []string{"g-weblab", "g-back", "g-front"}) {
		t.Fatalf("teams = %v", got)
	}
	weblab, _ := find(s.Teams, "g-weblab")
	front, _ := find(s.Teams, "g-front")
	back, _ := find(s.Teams, "g-back")
	if !weblab.Member || !weblab.Kinds.Duyuru[ChannelEmail].Effective || weblab.DisplayName != "Web Geliştirme" ||
		!front.Member || !front.Kinds.Haber[ChannelEmail].Effective ||
		back.Member || !back.Kinds.Duyuru[ChannelEmail].Effective || back.Kinds.Duyuru[ChannelEmail].Origin != OriginDefault ||
		back.Kinds.Duyuru[ChannelEmail].From != "g-weblab" || len(back.Kinds.Duyuru) != 1 ||
		len(s.Channels) != 1 || s.Channels[0] != ChannelEmail {
		t.Fatalf("weblab=%+v front=%+v back=%+v", weblab, front, back)
	}
	if len(s.Following) != 0 {
		t.Fatalf("following = %+v", s.Following)
	}
	var followable []string
	for _, r := range s.Followable {
		followable = append(followable, r.GroupID)
	}
	if !slices.Equal(followable, []string{"g-airlab"}) {
		t.Fatalf("followable = %v", followable)
	}
}

// Following a public team: it moves from followable to following with its
// sub-teams, which inherit; a sub-team turned off stays off; the
// choice is forgotten with null and the team is followable again.
func TestFollowAndInheritance(t *testing.T) {
	f := newFixture(t)
	s, err := f.update(set(Team("g-airlab", KindAnnouncement), true), set(Team("g-weblab", KindNews), true), set(Team("g-front", KindNews), false))
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(s.Following); !slices.Equal(got, []string{"g-airlab", "g-drone"}) || len(s.Followable) != 0 {
		t.Fatalf("following=%v followable=%v", got, s.Followable)
	}
	drone, _ := find(s.Following, "g-drone")
	if !drone.Kinds.Duyuru[ChannelEmail].Effective || drone.Kinds.Duyuru[ChannelEmail].Origin != OriginInherited || drone.Kinds.Duyuru[ChannelEmail].From != "g-airlab" || drone.Kinds.Haber[ChannelEmail].Effective {
		t.Fatalf("drone = %+v", drone.Kinds)
	}
	back, _ := find(s.Teams, "g-back")
	front, _ := find(s.Teams, "g-front")
	if !back.Kinds.Haber[ChannelEmail].Effective || back.Kinds.Haber[ChannelEmail].From != "g-weblab" || front.Kinds.Haber[ChannelEmail].Effective || front.Kinds.Haber[ChannelEmail].Explicit == nil || *front.Kinds.Haber[ChannelEmail].Explicit {
		t.Fatalf("back=%+v front=%+v", back.Kinds, front.Kinds)
	}
	s, err = f.update(forget(Team("g-airlab", KindAnnouncement)))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Following) != 0 || len(s.Followable) != 1 {
		t.Fatalf("after unfollow following=%v followable=%v", ids(s.Following), s.Followable)
	}
	rows, _ := f.store.List(context.Background(), f.person)
	for _, row := range rows {
		if row.Source != SourceAccountCenter {
			t.Fatalf("row %+v", row)
		}
	}
}

// Only a team the person may see can be turned on or off: a hidden
// team they are not in (also a hidden sub-team of their own team), a
// Privileged Group, an area and an unknown id all answer the same, so the
// answer tells nothing of a hidden team. Forgetting a choice is always
// allowed.
func TestUpdateRefusesHiddenAndUnknownTeams(t *testing.T) {
	f := newFixture(t)
	for _, id := range []string{"g-gizli", "g-projex", "g-yk", "g-yk-alt", "g-arge", "g-uyeler", "g-weblab-l", "nope"} {
		for _, v := range []bool{true, false} {
			if _, err := f.update(set(Team(id, KindAnnouncement), v)); !errors.Is(err, ErrUnknownTeam) {
				t.Fatalf("%s %v: %v", id, v, err)
			}
		}
	}
	if _, err := f.update(set(Team("g-back", KindNews), false)); err != nil {
		t.Fatalf("off for a listed sub-team of their own team: %v", err)
	}
	if _, err := f.update(forget(Team("deleted-team", KindNews)), forget(Team("g-gizli", KindNews))); err != nil {
		t.Fatalf("forget a deleted or hidden team: %v", err)
	}
	for name, changes := range map[string][]Change{
		"none":      nil,
		"twice":     {set(Club(KindNews), false), set(Club(KindNews), true)},
		"malformed": {set(Category{Scope: ScopeClub}, false)},
	} {
		if _, err := f.update(changes...); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	rows, _ := f.store.List(context.Background(), f.person)
	if len(rows) != 1 || rows[0].Category != Team("g-back", KindNews) {
		t.Fatalf("rows = %+v", rows)
	}
}

// Hidden teams on the screen: a hidden sub-team of the person's own team is
// not shown to a non-member; a choice left on a hidden team (an old link,
// a former membership) shows masked in following, names nothing, and can
// be forgotten. A member of the hidden team sees it, on by default.
func TestScreenHidesHiddenTeams(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if err := f.store.Apply(ctx, f.person, []Change{set(Team("g-gizli", KindNews), false), set(Team("g-projex", KindNews), false)}, SourceUnsubscribeLink, time.Now()); err != nil {
		t.Fatal(err)
	}
	s := f.mine()
	if _, ok := find(s.Teams, "g-projex"); ok {
		t.Fatalf("hidden sub-team shown: %v", ids(s.Teams))
	}
	if len(s.Following) != 2 {
		t.Fatalf("following = %+v", s.Following)
	}
	for _, r := range s.Following {
		if !r.Hidden || r.Code != "" || r.Path != "" || r.DisplayName != HiddenTeamName || len(r.Children) != 0 || r.Kinds.Haber[ChannelEmail].Effective {
			t.Fatalf("not masked: %+v", r)
		}
	}
	for _, r := range s.Followable {
		if r.GroupID == "g-gizli" || r.GroupID == "g-projex" {
			t.Fatalf("hidden team followable: %+v", s.Followable)
		}
	}
	s, err := f.update(forget(Team("g-gizli", KindNews)), forget(Team("g-projex", KindNews)))
	if err != nil || len(s.Following) != 0 {
		t.Fatalf("after forgetting: %+v %v", s.Following, err)
	}

	if err := f.dir.AddMember(ctx, "g-projex", f.person); err != nil {
		t.Fatal(err)
	}
	projex, ok := find(f.mine().Teams, "g-projex")
	if !ok || !projex.Member || projex.Hidden || projex.Code != "PROJEX" || !projex.Kinds.Duyuru[ChannelEmail].Effective {
		t.Fatalf("member's own hidden team: %+v %v", projex, ok)
	}
}

// countingDirectory counts the tree reads.
type countingDirectory struct {
	*identity.Memory
	lists int
}

func (d *countingDirectory) ListGroups(ctx context.Context) ([]identity.Group, error) {
	d.lists++
	return d.Memory.ListGroups(ctx)
}

// The screen, its changes and the public page share one tree read a
// minute.
func TestTreeIsReadOnceAMinute(t *testing.T) {
	f := newFixture(t)
	dir := &countingDirectory{Memory: f.dir}
	now := time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC)
	svc := NewService(f.svc.Config(), f.store, dir, authz.DefaultPrivilegedRoots())
	svc.SetClock(func() time.Time { return now })
	ctx := context.Background()
	for range 3 {
		if _, err := svc.Mine(ctx, f.person); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.Update(ctx, f.person, []Change{set(Club(KindNews), false)}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReadLink(ctx, token(t, svc, f.person, Club(KindNews))); err != nil {
		t.Fatal(err)
	}
	if dir.lists != 1 {
		t.Fatalf("tree read %d times", dir.lists)
	}
	now = now.Add(TreeTTL)
	if _, err := svc.Mine(ctx, f.person); err != nil || dir.lists != 2 {
		t.Fatalf("after a minute: %d reads, %v", dir.lists, err)
	}
}

// otherRecords is another record of people, as App preferences are.
type otherRecords struct {
	people map[uuid.UUID]int
	failed error
}

func (o *otherRecords) Subjects(context.Context) ([]uuid.UUID, error) {
	if o.failed != nil {
		return nil, o.failed
	}
	var out []uuid.UUID
	for person := range o.people {
		out = append(out, person)
	}
	return out, nil
}

func (o *otherRecords) EraseSubject(_ context.Context, person uuid.UUID) (int64, error) {
	n := o.people[person]
	delete(o.people, person)
	return int64(n), nil
}

// The cleanup looks at the people of another record too: a person Keycloak
// no longer has loses their rows there, whether or not they hold a
// preference here; a known person keeps theirs; the record failing to
// answer removes nothing.
func TestRemoveDeletedPeopleCoversAnotherRecord(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	goneHere, goneThere := uuid.New(), uuid.New()
	if err := f.store.Apply(ctx, goneHere, []Change{set(Club(KindNews), false)}, SourceAccountCenter, time.Now()); err != nil {
		t.Fatal(err)
	}
	others := &otherRecords{people: map[uuid.UUID]int{f.person: 2, goneHere: 1, goneThere: 3}}
	f.svc.AlsoRemoveDeletedPeopleFrom(others)

	broken := NewService(f.svc.Config(), f.store, f.dir, nil)
	broken.AlsoRemoveDeletedPeopleFrom(&otherRecords{failed: errors.New("database down")})
	if n, err := broken.RemoveDeletedPeople(ctx); err == nil || n != 0 {
		t.Fatalf("record down: %d %v", n, err)
	}
	if n, err := f.svc.RemoveDeletedPeople(ctx); err != nil || n != 5 {
		t.Fatalf("removed %d %v", n, err)
	}
	if _, ok := others.people[f.person]; !ok || len(others.people) != 1 {
		t.Fatalf("other record left %v", others.people)
	}
	if subjects := must(f.store.Subjects(ctx)); len(subjects) != 0 {
		t.Fatalf("preference rows left: %v", subjects)
	}
}

// The rows of a person Keycloak no longer has go; a Keycloak error, or
// too many people gone at once, removes nothing.
func TestRemoveDeletedPeople(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	gone := uuid.New()
	for _, person := range []uuid.UUID{f.person, gone} {
		if err := f.store.Apply(ctx, person, []Change{set(Club(KindNews), false)}, SourceAccountCenter, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	broken := NewService(f.svc.Config(), f.store, failingDirectory{}, nil)
	if n, err := broken.RemoveDeletedPeople(ctx); err == nil || n != 0 {
		t.Fatalf("keycloak down: %d %v", n, err)
	}
	if n, err := f.svc.RemoveDeletedPeople(ctx); err != nil || n != 1 {
		t.Fatalf("removed %d %v", n, err)
	}
	if rows := must(f.store.List(ctx, f.person)); len(rows) != 1 {
		t.Fatalf("a known person lost rows: %v", rows)
	}
	for range 6 {
		if err := f.store.Apply(ctx, uuid.New(), []Change{set(Club(KindNews), false)}, SourceAccountCenter, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := f.svc.RemoveDeletedPeople(ctx); !errors.Is(err, errTooManyGone) || n != 0 {
		t.Fatalf("too many gone: %d %v", n, err)
	}
	if subjects := must(f.store.Subjects(ctx)); len(subjects) != 7 {
		t.Fatalf("subjects = %d", len(subjects))
	}
}

// The master switch off: everything is off and every row stays; on again,
// the earlier settings are back.
func TestMasterSwitchKeepsTheSettings(t *testing.T) {
	f := newFixture(t)
	if _, err := f.update(set(Club(KindAnnouncement), false), set(Team("g-airlab", KindNews), true)); err != nil {
		t.Fatal(err)
	}
	s, err := f.update(set(Master(), false))
	if err != nil {
		t.Fatal(err)
	}
	airlab, _ := find(s.Following, "g-airlab")
	weblab, _ := find(s.Teams, "g-weblab")
	if s.Master[ChannelEmail].Effective || s.Club.Haber[ChannelEmail].Effective || !s.Club.Haber[ChannelEmail].Enabled || s.Club.Duyuru[ChannelEmail].Enabled ||
		airlab.Kinds.Haber[ChannelEmail].Effective || !airlab.Kinds.Haber[ChannelEmail].Enabled || weblab.Kinds.Duyuru[ChannelEmail].Effective || !weblab.Kinds.Duyuru[ChannelEmail].Enabled {
		t.Fatalf("master off: %+v %+v %+v %+v", s.Master, s.Club, airlab.Kinds, weblab.Kinds)
	}
	s, err = f.update(set(Master(), true))
	if err != nil {
		t.Fatal(err)
	}
	airlab, _ = find(s.Following, "g-airlab")
	if !s.Club.Haber[ChannelEmail].Effective || s.Club.Duyuru[ChannelEmail].Effective || !airlab.Kinds.Haber[ChannelEmail].Effective {
		t.Fatalf("master on: %+v %+v", s.Club, airlab.Kinds)
	}
}

func token(t *testing.T, svc *Service, person uuid.UUID, cats ...Category) string {
	t.Helper()
	link, err := svc.UnsubscribeURL(person, ChannelEmail, cats)
	if err != nil {
		t.Fatal(err)
	}
	parsed, _ := url.Parse(link)
	return parsed.Query().Get("t")
}

// The link: reading it changes nothing; the POST turns off exactly its
// categories, and a second one leaves the same rows; the page's wider
// choices turn off the sources, or everything.
func TestUnsubscribeLink(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	tok := token(t, f.svc, f.person, Team("g-weblab", KindAnnouncement), Team("g-airlab", KindAnnouncement))
	link, err := f.svc.ReadLink(ctx, tok)
	if err != nil || link.Person != f.person || len(link.Categories) != 2 ||
		link.Categories[0].Label != "AIRLAB · Duyurular" || link.Categories[1].Label != "WEBLAB · Duyurular" {
		t.Fatalf("link = %+v %v", link, err)
	}
	if rows, _ := f.store.List(ctx, f.person); len(rows) != 0 {
		t.Fatalf("reading the link wrote %+v", rows)
	}
	for range 2 {
		if _, err := f.svc.Unsubscribe(ctx, tok, ReachCategories); err != nil {
			t.Fatal(err)
		}
		e := ExplicitOf(must(f.store.List(ctx, f.person)), ChannelEmail)
		if len(e) != 2 || e[Team("g-weblab", KindAnnouncement)] || e[Team("g-airlab", KindAnnouncement)] {
			t.Fatalf("explicit = %v", e)
		}
	}
	s := f.mine()
	weblab, _ := find(s.Teams, "g-weblab")
	back, _ := find(s.Teams, "g-back")
	if weblab.Kinds.Duyuru[ChannelEmail].Effective || !weblab.Kinds.Haber[ChannelEmail].Effective || back.Kinds.Duyuru[ChannelEmail].Effective || !s.Club.Duyuru[ChannelEmail].Effective {
		t.Fatalf("after one click: %+v %+v %+v", weblab.Kinds, back.Kinds, s.Club)
	}
	rows := must(f.store.List(ctx, f.person))
	if rows[0].Source != SourceUnsubscribeLink {
		t.Fatalf("source = %s", rows[0].Source)
	}

	if _, err := f.svc.Unsubscribe(ctx, tok, ReachSources); err != nil {
		t.Fatal(err)
	}
	e := ExplicitOf(must(f.store.List(ctx, f.person)), ChannelEmail)
	if len(e) != 4 || e[Team("g-weblab", KindNews)] || e[Team("g-airlab", KindNews)] {
		t.Fatalf("sources = %v", e)
	}
	if _, err := f.svc.Unsubscribe(ctx, tok, ReachAll); err != nil {
		t.Fatal(err)
	}
	if s := f.mine(); s.Master[ChannelEmail].Effective || s.Club.Duyuru[ChannelEmail].Effective {
		t.Fatalf("all: %+v", s.Master)
	}

	forged := []byte(tok)
	forged[len(forged)-1] ^= 1
	if _, err := f.svc.Unsubscribe(ctx, string(forged), ReachCategories); !errors.Is(err, ErrLink) {
		t.Fatalf("forged: %v", err)
	}
	if _, err := f.svc.ReadLink(ctx, string(forged)); !errors.Is(err, ErrLink) {
		t.Fatalf("forged read: %v", err)
	}
}

// Keycloak not answering, or a deleted team, still shows the page with a
// general name.
func TestReadLinkWithoutTeamNames(t *testing.T) {
	f := newFixture(t)
	svc := NewService(f.svc.Config(), f.store, failingDirectory{}, nil)
	link, err := svc.ReadLink(context.Background(), token(t, f.svc, f.person, Team("g-weblab", KindNews), Club(KindAnnouncement)))
	if err != nil || link.Categories[0].Label != "Kulüp geneli · Duyurular" || link.Categories[1].Label != "Bir ekip · Haberler" {
		t.Fatalf("link = %+v %v", link, err)
	}
}

type failingDirectory struct{}

func (failingDirectory) ListGroups(context.Context) ([]identity.Group, error) {
	return nil, errors.New("keycloak down")
}
func (failingDirectory) GroupsForUser(context.Context, uuid.UUID) ([]identity.Group, error) {
	return nil, errors.New("keycloak down")
}
func (failingDirectory) GetGroup(context.Context, string) (identity.Group, error) {
	return identity.Group{}, errors.New("keycloak down")
}
func (failingDirectory) GetUser(context.Context, uuid.UUID) (identity.Person, error) {
	return identity.Person{}, errors.New("keycloak down")
}

func TestKeycloakDownIsTeamsUnavailable(t *testing.T) {
	f := newFixture(t)
	svc := NewService(f.svc.Config(), f.store, failingDirectory{}, nil)
	if _, err := svc.Mine(context.Background(), f.person); !errors.Is(err, ErrTeamsUnavailable) {
		t.Fatalf("mine: %v", err)
	}
	if _, err := svc.Update(context.Background(), f.person, []Change{set(Club(KindNews), false)}); !errors.Is(err, ErrTeamsUnavailable) {
		t.Fatalf("update: %v", err)
	}
}

// Without the key every route is off; erasure still deletes.
func TestDisabledServiceRefusesButErases(t *testing.T) {
	f := newFixture(t)
	tok := token(t, f.svc, f.person, Club(KindNews))
	if _, err := f.update(set(Club(KindNews), false)); err != nil {
		t.Fatal(err)
	}
	off := NewService(Config{}, f.store, f.dir, nil)
	ctx := context.Background()
	if _, err := off.Mine(ctx, f.person); !errors.Is(err, ErrDisabled) {
		t.Fatal(err)
	}
	if _, err := off.Update(ctx, f.person, []Change{set(Club(KindNews), true)}); !errors.Is(err, ErrDisabled) {
		t.Fatal(err)
	}
	if _, err := off.ReadLink(ctx, tok); !errors.Is(err, ErrDisabled) {
		t.Fatal(err)
	}
	if _, err := off.Unsubscribe(ctx, tok, ReachCategories); !errors.Is(err, ErrDisabled) {
		t.Fatal(err)
	}
	if _, err := off.UnsubscribeURL(f.person, ChannelEmail, []Category{Club(KindNews)}); !errors.Is(err, ErrDisabled) {
		t.Fatal(err)
	}
	if n, err := off.EraseSubject(ctx, f.person); err != nil || n != 1 {
		t.Fatalf("erase: %d %v", n, err)
	}
	if n, err := off.EraseSubject(ctx, f.person); err != nil || n != 0 {
		t.Fatalf("erase again: %d %v", n, err)
	}
}

func TestUnsubscribeForAnInactivePersonWritesNothing(t *testing.T) {
	f := newFixture(t)
	f.store.MarkInactive(f.person)
	if _, err := f.svc.Unsubscribe(context.Background(), token(t, f.svc, f.person, Club(KindNews)), ReachCategories); !errors.Is(err, ErrSubjectInactive) {
		t.Fatalf("err = %v", err)
	}
}

// A deleted team's rows go; a Group list without /UYELER deletes nothing.
func TestRemoveDeletedTeams(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	other := uuid.New()
	if err := f.store.Apply(ctx, other, []Change{set(Team("g-airlab", KindNews), true), set(Team("g-gone", KindNews), false), set(Club(KindNews), false)}, SourceAccountCenter, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Apply(ctx, f.person, []Change{set(Team("g-gone", KindAnnouncement), true)}, SourceAccountCenter, time.Now()); err != nil {
		t.Fatal(err)
	}
	broken := NewService(f.svc.Config(), f.store, rootless{}, nil)
	if n, err := broken.RemoveDeletedTeams(ctx); err == nil || n != 0 {
		t.Fatalf("rootless: %d %v", n, err)
	}
	if n, err := f.svc.RemoveDeletedTeams(ctx); err != nil || n != 2 {
		t.Fatalf("removed %d %v", n, err)
	}
	if e := ExplicitOf(must(f.store.List(ctx, other)), ChannelEmail); len(e) != 2 || !e[Team("g-airlab", KindNews)] {
		t.Fatalf("other = %v", e)
	}
	if rows := must(f.store.List(ctx, f.person)); len(rows) != 0 {
		t.Fatalf("person = %v", rows)
	}
}

type rootless struct{}

func (rootless) ListGroups(context.Context) ([]identity.Group, error) {
	return []identity.Group{{ID: "g-x", Name: "X", Path: "/X"}}, nil
}
func (rootless) GroupsForUser(context.Context, uuid.UUID) ([]identity.Group, error) { return nil, nil }
func (rootless) GetGroup(context.Context, string) (identity.Group, error) {
	return identity.Group{}, identity.ErrNotFound
}
func (rootless) GetUser(context.Context, uuid.UUID) (identity.Person, error) {
	return identity.Person{}, nil
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// countedGroups counts the Group list reads (one per run of the deleted
// teams part) and when each came.
type countedGroups struct {
	Directory
	mu    sync.Mutex
	reads []time.Time
}

func (c *countedGroups) ListGroups(ctx context.Context) ([]identity.Group, error) {
	c.mu.Lock()
	c.reads = append(c.reads, time.Now())
	c.mu.Unlock()
	return c.Directory.ListGroups(ctx)
}

func (c *countedGroups) runs() []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.reads)
}

func waitRuns(t *testing.T, c *countedGroups, n int) []time.Time {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if runs := c.runs(); len(runs) >= n {
			return runs
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%d runs, want %d", len(c.runs()), n)
	return nil
}

// A wake runs the deleted teams part soon, outside the interval: wakes that
// come before it runs make one run, and a run comes no sooner than the gap
// after the last.
//
// The gap counts from a run's start, the reads seen here come a little later
// in it: on a real clock two of them can be nearer than the gap.
func TestWakeTeamCleanup(t *testing.T) {
	synctest.Test(t, testWakeTeamCleanup)
}

func testWakeTeamCleanup(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	other := uuid.New()
	gone := func() {
		t.Helper()
		if err := f.store.Apply(ctx, other, []Change{set(Team("g-gone", KindNews), true)}, SourceAccountCenter, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	gone()
	groups := &countedGroups{Directory: f.dir}
	svc := NewService(f.svc.Config(), f.store, groups, authz.DefaultPrivilegedRoots())
	const gap = 150 * time.Millisecond
	svc.SetTeamCleanupGap(gap)
	var mu sync.Mutex
	var reports []string
	done := MaintainCleanup(ctx, svc, time.Hour, func(what string, removed int64, err error) {
		mu.Lock()
		defer mu.Unlock()
		reports = append(reports, fmt.Sprintf("%s %d %v", what, removed, err))
	})
	defer func() {
		cancel()
		<-done
	}()
	first := waitRuns(t, groups, 1)[0]
	synctest.Wait()

	// A Group is deleted in Keycloak: two events, one run, the gap after
	// the first.
	gone()
	svc.WakeTeamCleanup()
	svc.WakeTeamCleanup()
	second := waitRuns(t, groups, 2)[1]
	if second.Sub(first) != gap {
		t.Fatalf("second run %v after the first, want %v", second.Sub(first), gap)
	}
	time.Sleep(3 * gap)
	if runs := groups.runs(); len(runs) != 2 {
		t.Fatalf("%d runs, want 2 (the wakes make one)", len(runs))
	}
	if rows := must(f.store.List(ctx, other)); len(rows) != 0 {
		t.Fatalf("the deleted team's rows stay: %v", rows)
	}
	mu.Lock()
	if !slices.Equal(reports, []string{"deleted teams 1 <nil>", "deleted teams 1 <nil>"}) {
		t.Fatalf("reports = %v", reports)
	}
	mu.Unlock()
}

// A wake never blocks: without a running cleanup, or on a nil service.
func TestWakeTeamCleanupNeverBlocks(t *testing.T) {
	f := newFixture(t)
	for range 3 {
		f.svc.WakeTeamCleanup()
	}
	var none *Service
	none.WakeTeamCleanup()
}

// teamRows gives a person a News row on each of teams.
func (f *fixture) teamRows(person uuid.UUID, teams ...string) {
	f.t.Helper()
	var changes []Change
	for _, team := range teams {
		changes = append(changes, set(Team(team, KindNews), true))
	}
	if err := f.store.Apply(context.Background(), person, changes, SourceAccountCenter, time.Now()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) teamRowCount() int {
	f.t.Helper()
	ids, err := f.store.TeamGroupIDs(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	return len(ids)
}

// Many teams gone at once (more than five and more than a quarter of the
// teams with rows) is a list Keycloak got wrong, not deletions: none goes,
// the run says so and counts it.
func TestRemoveDeletedTeamsRefusesTooManyGone(t *testing.T) {
	f := newFixture(t)
	f.teamRows(uuid.New(), "g-weblab", "g-airlab", "x-1", "x-2", "x-3", "x-4", "x-5", "x-6")
	if n, err := f.svc.RemoveDeletedTeams(context.Background()); !errors.Is(err, errTooManyTeamsGone) || n != 0 {
		t.Fatalf("removed %d %v", n, err)
	}
	if f.teamRowCount() != 8 {
		t.Fatalf("teams with rows = %d", f.teamRowCount())
	}
	if m := f.svc.CleanupPrometheus(); !strings.Contains(m, `skylab_communication_preference_team_cleanup_refused_total{reason="too_many_gone"} 1`) {
		t.Fatalf("metrics = %s", m)
	}
	// Five gone is not too many.
	f2 := newFixture(t)
	f2.teamRows(uuid.New(), "g-weblab", "x-1", "x-2", "x-3", "x-4", "x-5")
	if n, err := f2.svc.RemoveDeletedTeams(context.Background()); err != nil || n != 5 {
		t.Fatalf("removed %d %v", n, err)
	}
}

// listedAs is a Directory whose Group list is lists's, and whose Group reads
// and complete list answer as told.
type listedAs struct {
	*identity.Memory
	list     []identity.Group
	readErr  error
	complete error
}

func (l listedAs) ListGroups(context.Context) ([]identity.Group, error) { return l.list, nil }
func (l listedAs) GetGroup(ctx context.Context, id string) (identity.Group, error) {
	if l.readErr != nil {
		return identity.Group{}, l.readErr
	}
	return l.Memory.GetGroup(ctx, id)
}

// completeListedAs adds ListGroupsComplete, which Keycloak has.
type completeListedAs struct{ listedAs }

func (l completeListedAs) ListGroupsComplete(context.Context) ([]identity.Group, error) {
	if l.complete != nil {
		return nil, l.complete
	}
	return l.list, nil
}

// A team missing from the list goes only when Keycloak answers 404 for its
// Group: a Group the list missed but Keycloak still has means the list is
// incomplete (nothing goes this run); any other error is transient (nothing
// goes). A list Keycloak says is incomplete (a branch's children answered
// 404) deletes nothing.
func TestRemoveDeletedTeamsConfirmsEachGroup(t *testing.T) {
	withoutAirlab := slices.DeleteFunc(testGroups(), func(g identity.Group) bool { return g.ID == "g-airlab" })
	for name, tc := range map[string]struct {
		dir    func(*identity.Memory) Directory
		want   error
		reason string
	}{
		"the list missed a Group Keycloak has": {
			dir:  func(m *identity.Memory) Directory { return listedAs{Memory: m, list: withoutAirlab} },
			want: errIncompleteGroupList, reason: "incomplete_list",
		},
		"reading the Group fails": {
			dir: func(m *identity.Memory) Directory {
				return listedAs{Memory: m, list: withoutAirlab, readErr: errors.New("keycloak: 503")}
			},
			want: ErrTeamsUnavailable,
		},
		"Keycloak says the list is incomplete": {
			dir: func(m *identity.Memory) Directory {
				return completeListedAs{listedAs{Memory: m, list: testGroups(), complete: identity.ErrIncompleteGroups}}
			},
			want: errIncompleteGroupList, reason: "incomplete_list",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.teamRows(uuid.New(), "g-weblab", "g-airlab", "g-gone")
			svc := NewService(f.svc.Config(), f.store, tc.dir(f.dir), nil)
			if n, err := svc.RemoveDeletedTeams(context.Background()); !errors.Is(err, tc.want) || n != 0 {
				t.Fatalf("removed %d %v, want %v", n, err, tc.want)
			}
			if f.teamRowCount() != 3 {
				t.Fatalf("teams with rows = %d", f.teamRowCount())
			}
			if m := svc.CleanupPrometheus(); tc.reason != "" && !strings.Contains(m, `{reason="`+tc.reason+`"} 1`) {
				t.Fatalf("metrics = %s", m)
			}
		})
	}
	// A complete list and a 404: only the gone team's rows go.
	f := newFixture(t)
	f.teamRows(uuid.New(), "g-weblab", "g-airlab", "g-gone")
	svc := NewService(f.svc.Config(), f.store, completeListedAs{listedAs{Memory: f.dir, list: testGroups()}}, nil)
	if n, err := svc.RemoveDeletedTeams(context.Background()); err != nil || n != 1 || f.teamRowCount() != 2 {
		t.Fatalf("removed %d %v, %d teams left", n, err, f.teamRowCount())
	}
}
