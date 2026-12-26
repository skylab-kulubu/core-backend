package problemreport

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Everyone's list, detail, answer and capabilities under both settings, from
// the real Groups. Each person keeps one session throughout, whose token says
// the strongest Groups there are: only the directory decides.
func TestProblemReportScopeFollowsTheTeamSetting(t *testing.T) {
	ctx := t.Context()
	policy := authz.DefaultPolicy()
	dir := identity.NewMemory()
	users := user.NewMemoryStore()
	const team = "/UYELER/ARGE/MOBILAB"
	const unrelated = "/UYELER/ARGE/WEBLAB/LIDERLER"
	groups := map[string]identity.Group{}
	for _, path := range []string{"/YK", "/ADMIN", "/DK", "/UYELER", "/UYELER/ARGE", team, team + "/LIDERLER", team + "/KOORDINATORLER", "/UYELER/ARGE/WEBLAB", unrelated} {
		groups[path] = identity.Group{ID: uuid.NewString(), Name: path[strings.LastIndex(path, "/")+1:], Path: path}
		dir.PutGroup(groups[path])
	}
	apps, err := identity.LoadProblemReportApps(dir)
	if err != nil {
		t.Fatal(err)
	}
	teams := identity.NewTeamDelegation(policy, dir, dir, identity.TeamDelegationOptions{})
	source := identity.NewServiceWithOptions(dir, users, authz.NewAuthorizer(policy), identity.Options{Delegation: teams, ProblemReportApps: apps})
	_, store, _ := newUpdateFixture()
	store.ref.team = uuid.MustParse(groups[team].ID)
	s := NewTeamService(store, NewAuthorizer(apps, source, teams, policy))

	nobody, read, manage := Capabilities{}, Capabilities{Read: true}, Capabilities{Read: true, Manage: true}
	people := []struct {
		path             string
		leaders, members Capabilities
		token            authz.Principal
	}{
		{path: team + "/LIDERLER", leaders: manage, members: manage},
		{path: team + "/KOORDINATORLER", leaders: manage, members: manage},
		{path: team, leaders: nobody, members: manage},
		{path: "/YK", leaders: manage, members: manage},
		{path: "/ADMIN", leaders: manage, members: manage},
		{path: "/DK", leaders: read, members: read},
		{path: unrelated, leaders: nobody, members: nobody},
	}
	for i := range people {
		id := uuid.New()
		dir.PutUser(identity.Person{ID: id})
		if _, _, err := users.Upsert(ctx, user.User{ID: id, Email: id.String() + "@example.test"}); err != nil {
			t.Fatal(err)
		}
		if err := dir.AddMember(ctx, groups[people[i].path].ID, id); err != nil {
			t.Fatal(err)
		}
		people[i].token = authz.Principal{ID: id.String(), Groups: []string{"/YK", "/ADMIN", team + "/LIDERLER"}}
	}
	// No setting is the default; the last one narrows what "members" opened.
	for _, setting := range []string{"", identity.ProblemReportMembers, identity.ProblemReportLeaders} {
		g := groups[team]
		if setting != "" {
			g.Attributes = map[string]string{identity.TeamAttrProblemReportAccess: setting}
		}
		dir.PutGroup(g)
		for _, p := range people {
			want := p.leaders
			if setting == identity.ProblemReportMembers {
				want = p.members
			}
			answered := func(allowed bool, err error) bool {
				return (allowed && err == nil) || (!allowed && err == ErrForbidden)
			}
			if got, err := s.CapabilitiesFor(ctx, p.token); err != nil || got != want {
				t.Fatalf("%s, setting %q: capabilities %+v, %v, want %+v", p.path, setting, got, err, want)
			}
			if _, err := s.List(ctx, p.token, TeamQuery{}); !answered(want.Read, err) {
				t.Fatalf("%s, setting %q: list %v", p.path, setting, err)
			}
			if _, err := s.Detail(ctx, p.token, store.current.ID); !answered(want.Read, err) {
				t.Fatalf("%s, setting %q: detail %v", p.path, setting, err)
			}
			writes, status := store.writes, "closed"
			if store.current.Status == status {
				status = "open"
			}
			_, err := s.Patch(ctx, p.token, store.current.ID, Patch{UpdatedAt: store.current.UpdatedAt, Status: &status})
			if !answered(want.Manage, err) || (store.writes > writes) != want.Manage {
				t.Fatalf("%s, setting %q: change %v", p.path, setting, err)
			}
		}
	}
}
