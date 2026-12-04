package main

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/teamcode"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// countingNews counts the Team changes the watch tells.
type countingNews struct{ told atomic.Int32 }

func (n *countingNews) Enabled() bool                { return true }
func (n *countingNews) TeamsChanged(context.Context) { n.told.Add(1) }

// identityFixture is the identity service on main's directory wiring
// (identityDirectory) over a memory realm: AIRLAB, ADMIN, and a person.
type identityFixture struct {
	svc    identity.Service
	audit  *teamaudit.Memory
	ids    map[string]string
	person uuid.UUID
	admin  authz.Principal
}

func newIdentityFixture(t *testing.T, mode news.Mode, watch *newsTeamWatch) identityFixture {
	t.Helper()
	ctx := context.Background()
	mem := identity.NewMemory()
	f := identityFixture{audit: teamaudit.NewMemory(), ids: map[string]string{}, person: uuid.New()}
	for _, g := range []identity.Group{{Name: "UYELER", Path: "/UYELER"}, {Name: "ARGE", Path: "/UYELER/ARGE"},
		{Name: "AIRLAB", Path: "/UYELER/ARGE/AIRLAB", Attributes: map[string]string{"display_name_tr": "Yapay Zekâ"}},
		{Name: "ADMIN", Path: "/ADMIN"}} {
		g.ID = uuid.NewString()
		f.ids[g.Path] = g.ID
		mem.PutGroup(g)
	}
	users := user.NewMemoryStore()
	adminID := uuid.New()
	for _, id := range []uuid.UUID{f.person, adminID} {
		mem.PutUser(identity.Person{ID: id, Email: id.String() + "@example.test", FirstName: "K", LastName: "K", Username: "u-" + id.String()})
		if _, _, err := users.Upsert(ctx, user.User{ID: id, Email: id.String() + "@example.test", FirstName: "K", LastName: "K",
			Username: "u-" + id.String()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := mem.AddMember(ctx, f.ids["/ADMIN"], adminID); err != nil {
		t.Fatal(err)
	}
	f.admin = authz.Principal{ID: adminID.String(), Groups: []string{"/ADMIN"}}
	dir := identityDirectory(mem, f.audit, mode, watch, nil, t.Logf)
	f.svc = identity.NewServiceWithOptions(dir, users, authz.NewAuthorizer(authz.DefaultPolicy()),
		identity.Options{TeamCodes: teamcode.NewMemoryLedger(), TeamAudit: f.audit})
	return f
}

func (f identityFixture) ctx() context.Context {
	id, _ := uuid.Parse(f.admin.ID)
	return teamaudit.WithActor(context.Background(), teamaudit.Actor{ID: id, Basis: teamaudit.BasisPrivileged})
}

// main's wiring keeps the Team audit record's own rows (ticket 10's
// review): naming a Leader is one leader.add row on the Team, with the
// News on or off; the watch sits beneath the audit record, and off it is
// not there at all.
func TestIdentityDirectoryKeepsTheLeaderRows(t *testing.T) {
	t.Parallel()
	for _, mode := range []news.Mode{news.ModeOn, news.ModeOff} {
		watch := &newsTeamWatch{}
		f := newIdentityFixture(t, mode, watch)
		if err := f.svc.AddTeamLeader(f.ctx(), f.admin, f.ids["/UYELER/ARGE/AIRLAB"], f.person, ""); err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		var actions []teamaudit.Action
		for _, r := range f.audit.Rows() {
			actions = append(actions, r.Action)
		}
		leaderAdds := 0
		for _, a := range actions {
			switch a {
			case teamaudit.ActionLeaderAdd:
				leaderAdds++
			case teamaudit.ActionMemberAdd:
				t.Errorf("%s: a member.add row: %v", mode, actions)
			}
		}
		if leaderAdds != 1 {
			t.Errorf("%s: rows %v, want one leader.add", mode, actions)
		}
		if (watch.Directory != nil) != (mode == news.ModeOn) {
			t.Errorf("%s: the watch in the chain: %v", mode, watch.Directory != nil)
		}
	}
}

// A Team renamed (its code or display name) is told to the publisher once
// the write went through; a setting written is not.
func TestNewsTeamWatch(t *testing.T) {
	t.Parallel()
	told := &countingNews{}
	watch := &newsTeamWatch{news: told}
	f := newIdentityFixture(t, news.ModeOn, watch)
	airlab := f.ids["/UYELER/ARGE/AIRLAB"]
	if _, err := f.svc.UpdateGroup(f.ctx(), f.admin, airlab, "", map[string]string{"display_name_tr": "Yapay Zekâ",
		"team_news_member_authoring": "members"}); err != nil {
		t.Fatal(err)
	}
	if n := told.told.Load(); n != 0 {
		t.Errorf("a setting told %d", n)
	}
	if _, err := f.svc.UpdateGroup(f.ctx(), f.admin, airlab, "", map[string]string{"display_name_tr": "Yapay Zeka Lab"}); err != nil {
		t.Fatal(err)
	}
	if n := told.told.Load(); n != 1 {
		t.Errorf("a display name told %d", n)
	}
	for _, r := range f.audit.Rows() {
		if r.Action != teamaudit.ActionGroupAttributes {
			t.Errorf("row %s", r.Action)
		}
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

// What a published News shows of a Team: its code and display names, not
// its other attributes.
func TestTeamNamed(t *testing.T) {
	t.Parallel()
	base := identity.Group{Name: "AIRLAB", Attributes: map[string]string{"display_name_tr": "Yapay Zekâ", "team_news_member_authoring": "members"}}
	setting := identity.Group{Name: "AIRLAB", Attributes: map[string]string{"display_name_tr": "Yapay Zekâ"}}
	renamed := identity.Group{Name: "AIRLAB", Attributes: map[string]string{"display_name_tr": "Yapay Zeka"}}
	if teamNamed(base) != teamNamed(setting) || teamNamed(base) == teamNamed(renamed) {
		t.Error("teamNamed")
	}
}
