package problemreport

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type reportDirectory struct {
	current            authz.Principal
	member             bool
	personErr, teamErr error
}

func (d *reportDirectory) PrincipalFor(context.Context, uuid.UUID) (authz.Principal, error) {
	return d.current, d.personErr
}
func (d *reportDirectory) ProblemReportTeamAccess(context.Context, uuid.UUID, uuid.UUID) (bool, error) {
	return d.member, d.teamErr
}

func TestProblemReportAccess(t *testing.T) {
	t.Run("revocation", testProblemReportAccessRevocation)
	ctx := t.Context()
	user, team, other := uuid.New(), uuid.New(), uuid.New()
	token := authz.Principal{ID: user.String(), Groups: []string{"/ADMIN"}, Roles: []string{authz.RoleGroupsManage}}
	dir := &reportDirectory{current: authz.Principal{ID: user.String(), Roles: token.Roles}}
	apps := owners{"skyapp": team, "another": other}
	az := NewAuthorizer(apps, dir, dir, authz.DefaultPolicy())
	read, manage := Access{Read: true}, Access{Read: true, Manage: true}
	for _, tc := range []struct {
		name   string
		groups []string
		member bool
		want   Access
	}{
		{"YK", []string{"/UYELER/YK/BASKAN"}, false, manage},
		{"removed YK with stale token and groups:manage", nil, false, Access{}},
		{"ADMIN", []string{"/ADMIN"}, false, manage},
		{"named like a privileged group", []string{"/UYELER/ARGE/ADMIN", "/YK2", "/AD"}, false, Access{}},
		{"leader", nil, true, manage},
		{"team access withdrawn", nil, false, Access{}},
		{"DK", []string{"/DK"}, false, read},
		{"DK and leader", []string{"/UYELER/DK"}, true, read},
		{"DK and YK", []string{"/DK", "/YK"}, false, manage},
		{"ADMIN and DK", []string{"/UYELER/ADMIN", "/UYELER/DK"}, true, manage},
	} {
		dir.current.Groups, dir.member = tc.groups, tc.member
		got, err := az.AppAccess(ctx, token, "skyapp")
		if err != nil || got != tc.want {
			t.Fatalf("%s app: got %+v, %v, want %+v", tc.name, got, err, tc.want)
		}
		got, err = az.RecordAccess(ctx, token, "skyapp", team, other)
		if err != nil || got != tc.want {
			t.Fatalf("%s report: got %+v, %v, want %+v", tc.name, got, err, tc.want)
		}
	}
	dir.current.Groups = nil
	dir.member = false
	got, err := az.RecordAccess(ctx, token, "skyapp", team, user)
	if err != nil || got != read {
		t.Fatalf("own record: %+v %v", got, err)
	}
	if got, err := az.AppAccess(ctx, token, "skyapp"); err != nil || got != (Access{}) {
		t.Fatal("own record opened team list")
	}
	dir.member = true
	for _, owner := range []uuid.UUID{other, uuid.Nil} {
		if got, _ := az.RecordAccess(ctx, token, "skyapp", owner, other); got != (Access{}) {
			t.Fatal("record for another owner")
		}
	}
	// YK and ADMIN still manage, DK still reads, a report of an earlier owner.
	for groups, want := range map[string]Access{"/YK": manage, "/ADMIN": manage, "/DK": read} {
		dir.current.Groups = []string{groups}
		if got, err := az.RecordAccess(ctx, token, "skyapp", other, uuid.New()); err != nil || got != want {
			t.Fatalf("%s on an earlier owner's report: %+v, %v", groups, got, err)
		}
	}
	dir.current.Groups = nil
	for _, bad := range []authz.Principal{{}, {ID: "invalid"}, {ID: uuid.Nil.String()}, {ID: token.ID, Product: "service"}, {ID: token.ID, ServiceAccount: true}} {
		if got, err := az.RecordAccess(ctx, bad, "skyapp", team, user); got != (Access{}) || !errors.Is(err, ErrForbidden) {
			t.Fatalf("invalid caller: %+v, %v", got, err)
		}
	}
	for _, tc := range []struct {
		name, app                string
		personErr, teamErr, want error
	}{
		{"unknown app", "unknown", nil, nil, ErrAppUnknown},
		{"owner lookup", "down", nil, nil, ErrUnavailable},
		{"inactive", "skyapp", identity.ErrForbidden, nil, ErrForbidden},
		{"person lookup", "skyapp", identity.ErrPrincipalUnavailable, nil, ErrUnavailable},
		{"team lookup", "skyapp", nil, errors.New("private detail"), ErrUnavailable},
	} {
		dir.personErr, dir.teamErr = tc.personErr, tc.teamErr
		if got, err := az.RecordAccess(ctx, token, tc.app, team, other); got != (Access{}) || err != tc.want {
			t.Fatalf("%s: %+v, %v", tc.name, got, err)
		}
	}
	// An unavailable Team cannot grant management, but the verified
	// reporter still sees their own record and attachments.
	for _, app := range []string{"skyapp", "down"} {
		if got, err := az.RecordAccess(ctx, token, app, team, user); err != nil || got != read {
			t.Fatalf("own record during %s failure: %+v, %v", app, got, err)
		}
	}
	dir.personErr = identity.ErrPrincipalUnavailable
	if got, err := az.RecordAccess(ctx, token, "skyapp", team, user); got != (Access{}) || err != ErrUnavailable {
		t.Fatal("unverified reporter")
	}
	dir.personErr, dir.teamErr = nil, nil
	dir.current.ID = other.String()
	if got, err := az.RecordAccess(ctx, token, "skyapp", team, user); got != (Access{}) || err == nil {
		t.Fatal("mismatched principal")
	}
}

// Exercise the actual principal, owner and Team readers with one stale token.
func testProblemReportAccessRevocation(t *testing.T) {
	ctx := t.Context()
	policy := authz.DefaultPolicy()
	dir := identity.NewMemory()
	ids := map[string]uuid.UUID{}
	const team = "/UYELER/ARGE/MOBILAB"
	for _, path := range []string{"/YK", "/UYELER", "/UYELER/ARGE", team, team + "/LIDERLER"} {
		ids[path] = uuid.New()
		dir.PutGroup(identity.Group{ID: ids[path].String(), Name: path[strings.LastIndex(path, "/")+1:], Path: path})
	}
	if err := dir.SetGroupClientRoles(ctx, ids["/YK"].String(), []identity.ClientRole{{ClientID: "core", Role: authz.RoleGroupsManage}}); err != nil {
		t.Fatal(err)
	}
	users := user.NewMemoryStore()
	person, reporter := uuid.New(), uuid.New()
	dir.PutUser(identity.Person{ID: person})
	if _, _, err := users.Upsert(ctx, user.User{ID: person, Email: "test@example.test"}); err != nil {
		t.Fatal(err)
	}
	apps, err := identity.LoadProblemReportApps(dir)
	if err != nil {
		t.Fatal(err)
	}

	teams := identity.NewTeamDelegation(policy, dir, dir, identity.TeamDelegationOptions{})
	source := identity.NewServiceWithOptions(dir, users, authz.NewAuthorizer(policy), identity.Options{Delegation: teams, ProblemReportApps: apps})
	az := NewAuthorizer(apps, source, teams, policy)
	token := authz.Principal{ID: person.String(), Groups: []string{"/YK", team + "/LIDERLER"}}
	check := func(want Access, wantErr error) {
		t.Helper()
		got, err := az.RecordAccess(ctx, token, "skyapp", ids[team], reporter)
		if got != want || err != wantErr {
			t.Fatalf("got %+v, %v, want %+v, %v", got, err, want, wantErr)
		}
	}
	for _, path := range []string{"/YK", team + "/LIDERLER"} {
		if err := dir.AddMember(ctx, ids[path].String(), person); err != nil {
			t.Fatal(err)
		}
		check(Access{Read: true, Manage: true}, nil)
		if err := dir.RemoveMember(ctx, ids[path].String(), person); err != nil {
			t.Fatal(err)
		}
		check(Access{}, nil)
	}
	// A protected Team still applies the setting its YK manager writes.
	if err := dir.SetGroupClientRoles(ctx, ids[team].String(), []identity.ClientRole{{ClientID: "core", Role: authz.RoleEventManage}}); err != nil {
		t.Fatal(err)
	}
	if err := dir.AddMember(ctx, ids[team].String(), person); err != nil {
		t.Fatal(err)
	}
	yk := authz.Principal{ID: uuid.NewString(), Groups: []string{"/YK"}}
	check(Access{}, nil)
	for _, value := range []string{identity.ProblemReportMembers, identity.ProblemReportLeaders} {
		if _, err := source.SetTeamSettings(ctx, yk, ids[team].String(), identity.TeamSettingsChange{ProblemReportAccess: &value}); err != nil {
			t.Fatal(err)
		}
		open := value == identity.ProblemReportMembers
		check(Access{Read: open, Manage: open}, nil)
	}
	if err := dir.DisableUser(ctx, person); err != nil {
		t.Fatal(err)
	}
	check(Access{}, ErrForbidden)
}

// The register decides YK, ADMIN, DK and people outside the owner Team
// without reading a Group. Only someone at or below the owner's path pays
// for the owner read by path and the Team checks, never the whole tree.
func TestProblemReportAccessGroupReads(t *testing.T) {
	ctx := t.Context()
	policy := authz.DefaultPolicy()
	dir := identity.NewMemory()
	ids := map[string]uuid.UUID{}
	const team = "/UYELER/ARGE/MOBILAB"
	for _, path := range []string{"/YK", "/ADMIN", "/DK", "/UYELER", "/UYELER/ARGE", "/UYELER/ARGE/WEBLAB", team, team + "/LIDERLER"} {
		ids[path] = uuid.New()
		dir.PutGroup(identity.Group{ID: ids[path].String(), Name: path[strings.LastIndex(path, "/")+1:], Path: path})
	}
	users := user.NewMemoryStore()
	person := uuid.New()
	dir.PutUser(identity.Person{ID: person})
	if _, _, err := users.Upsert(ctx, user.User{ID: person, Email: "test@example.test"}); err != nil {
		t.Fatal(err)
	}
	apps, err := identity.LoadProblemReportApps(dir)
	if err != nil {
		t.Fatal(err)
	}
	teams := identity.NewTeamDelegation(policy, dir, dir, identity.TeamDelegationOptions{})
	source := identity.NewServiceWithOptions(dir, users, authz.NewAuthorizer(policy), identity.Options{Delegation: teams, ProblemReportApps: apps})
	s := NewTeamService(&teamReadStore{}, NewAuthorizer(apps, source, teams, policy))
	token := authz.Principal{ID: person.String()}
	count := func(op string) int {
		n := 0
		for _, done := range dir.Ops {
			if done == op {
				n++
			}
		}
		return n
	}
	for _, tc := range []struct {
		path     string
		want     Capabilities
		getGroup int
	}{
		{"/YK", Capabilities{Read: true, Manage: true}, 0},
		{"/ADMIN", Capabilities{Read: true, Manage: true}, 0},
		{"/DK", Capabilities{Read: true}, 0},
		{"/UYELER/ARGE/WEBLAB", Capabilities{}, 0},
		{"", Capabilities{}, 0},
		{team + "/LIDERLER", Capabilities{Read: true, Manage: true}, 1},
	} {
		if tc.path != "" {
			if err := dir.AddMember(ctx, ids[tc.path].String(), person); err != nil {
				t.Fatal(err)
			}
		}
		dir.Ops = nil
		got, err := s.CapabilitiesFor(ctx, token)
		if err != nil || got != tc.want {
			t.Fatalf("%q: %+v, %v", tc.path, got, err)
		}
		if count("ListGroups") != 0 || count("GetGroup") != tc.getGroup || (tc.getGroup == 0 && count("GroupNode") != 0) {
			t.Fatalf("%q read %v", tc.path, dir.Ops)
		}
		if tc.path != "" {
			if err := dir.RemoveMember(ctx, ids[tc.path].String(), person); err != nil {
				t.Fatal(err)
			}
		}
	}
}
