package identity_test

import (
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func requestPolicy(delegated bool) authz.Policy {
	policy := authz.DefaultPolicy()
	policy.TeamDelegation = delegated
	return policy
}

// Every Team and Sub-team, listed as the nearest Team that says so (one that
// is hidden hides what is under it), protected with any Group above it; an area's or a Privileged root's listing lists nothing.
func TestRequestTeams(t *testing.T) {
	t.Parallel()
	m, ids := teamsRealm(t)
	list := func(path, listing string) {
		g, err := m.GetGroup(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		g.Attributes = map[string]string{"public_listing": listing}
		m.PutGroup(g)
	}
	list("/UYELER/ARGE", "true")
	list("/UYELER/YK", "true")
	list("/UYELER/ARGE/WEBLAB/FRONTEND", " True ")
	list("/UYELER/ARGE/MOBILAB", "true")
	for _, path := range []string{"/UYELER/ARGE/MOBILAB/GIZLI", "/UYELER/ARGE/MOBILAB/GIZLI/ALT", "/UYELER/ARGE/MOBILAB/GIZLI/ALT/ACIK"} {
		ids[path] = uuid.NewString()
		m.PutGroup(identity.Group{ID: ids[path], Name: path[strings.LastIndex(path, "/")+1:], Path: path})
	}
	list("/UYELER/ARGE/MOBILAB/GIZLI", "false")
	list("/UYELER/ARGE/MOBILAB/GIZLI/ALT/ACIK", "true")
	admin := []identity.ClientRole{{ClientID: "core", Role: authz.RoleGroupsManage}}
	d := identity.NewTeamDelegation(requestPolicy(false), m, m, identity.TeamDelegationOptions{})
	if _, err := d.RequestTeams(t.Context()); !refusedAs(err, http.StatusServiceUnavailable, identity.CodeProtectionUnverified) {
		t.Fatalf("protection cannot be seen: %v", err)
	}
	for _, path := range []string{"/UYELER/YK", "/UYELER/ARGE/WEBLAB/BACKEND"} {
		if err := m.SetGroupClientRoles(t.Context(), ids[path], admin); err != nil {
			t.Fatal(err)
		}
	}
	d.ForgetAll()
	teams, err := d.RequestTeams(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for id, team := range teams {
		if ids[team.Group.Path] != id {
			t.Errorf("%s under another id", team.Group.Path)
		}
		line := strings.TrimPrefix(team.Group.Path, "/UYELER/ARGE/")
		if team.Listed {
			line += " listed"
		}
		if team.Protected {
			line += " protected"
		}
		got = append(got, line)
	}
	slices.Sort(got)
	if want := "MOBILAB listed,MOBILAB/GIZLI,MOBILAB/GIZLI/ALT,MOBILAB/GIZLI/ALT/ACIK listed,WEBLAB,WEBLAB/BACKEND protected,WEBLAB/FRONTEND listed,WEBLAB/FRONTEND/REACT listed,WEBLAB/YK"; strings.Join(got, ",") != want {
		t.Fatalf("teams %s\nwant  %s", strings.Join(got, ","), want)
	}
}

func refusedAs(err error, status int, code string) bool {
	var refused *identity.DelegationError
	return errors.As(err, &refused) && refused.Status == status && refused.Code == code
}

// A list's answer is the decision a write would make.
func TestMembershipAccessTo(t *testing.T) {
	t.Parallel()
	m, ids := teamsRealm(t)
	if err := m.SetGroupClientRoles(t.Context(), ids["/UYELER/ARGE/WEBLAB/BACKEND"], []identity.ClientRole{{ClientID: "core", Role: authz.RoleGroupsManage}}); err != nil {
		t.Fatal(err)
	}
	leader := teamsPerson(t, m, ids["/UYELER/ARGE/WEBLAB/LIDERLER"])
	both := teamsPerson(t, m, ids["/UYELER/ARGE/MOBILAB/LIDERLER"])
	asked := []string{ids["/UYELER/ARGE/WEBLAB"], ids["/UYELER/ARGE/WEBLAB/FRONTEND"], ids["/UYELER/ARGE/WEBLAB/BACKEND"], ids["/UYELER/ARGE/MOBILAB"], uuid.NewString()}
	person := func(id uuid.UUID, groups ...string) authz.Principal {
		return authz.Principal{ID: id.String(), Groups: groups}
	}
	for name, tc := range map[string]struct {
		p           authz.Principal
		off         bool
		read, write []int
	}{
		"a Leader":                 {p: person(leader), write: []int{0, 1}, read: []int{0, 1}},
		"a Leader, delegation off": {p: person(leader), off: true},
		"nobody":                   {p: person(uuid.New())},
		"YK":                       {p: person(uuid.New(), "/UYELER/YK"), read: []int{0, 1, 2, 3, 4}, write: []int{0, 1, 2, 3, 4}},
		"DK":                       {p: person(uuid.New(), "/UYELER/DK"), read: []int{0, 1, 2, 3, 4}},
		"DK who also leads a Team": {p: person(both, "/UYELER/DK"), read: []int{0, 1, 2, 3, 4}, write: []int{3}},
	} {
		policy := requestPolicy(!tc.off)
		svc := identity.NewServiceWithOptions(m, user.NewMemoryStore(), authz.NewAuthorizer(policy), identity.Options{
			Delegation: identity.NewTeamDelegation(policy, m, m, identity.TeamDelegationOptions{}),
		})
		got, err := svc.MembershipAccessTo(t.Context(), tc.p, asked)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		// What it read is kept: the panel's badge asks on every page.
		m.Ops = nil
		if again, err := svc.MembershipAccessTo(t.Context(), tc.p, asked); err != nil || !maps.Equal(again, got) || len(m.Ops) != 0 {
			t.Errorf("%s: again %v, %v, reads %v", name, again, err, m.Ops)
		}
		want := map[string]identity.MembershipAccess{}
		for _, i := range tc.read {
			want[asked[i]] = identity.MembershipAccess{Read: true, Write: slices.Contains(tc.write, i)}
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}
