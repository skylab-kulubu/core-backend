package main

import (
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// The actor must be able to do from the panel what the import writes:
// create YK's Events and upload an Event's images. A member of another
// team, or a DK member (who only reads), may not.
func TestMayImport(t *testing.T) {
	groups := authz.NewAuthorizer(authz.DefaultPolicy())
	rolesPolicy := authz.DefaultPolicy()
	rolesPolicy.RoleMode = authz.RoleModeRoles
	roles := authz.NewAuthorizer(rolesPolicy)
	id := "0e9cb67b-a8d0-4b06-bb40-e1f235fe08b1"
	for _, c := range []struct {
		name string
		az   authz.Authorizer
		p    authz.Principal
		want bool
	}{
		{"a YK member", groups, authz.Principal{ID: id, Groups: []string{"/YK"}}, true},
		{"a team member", groups, authz.Principal{ID: id, Groups: []string{"/UYELER/ARGE/WEBLAB"}}, false},
		{"a DK member", groups, authz.Principal{ID: id, Groups: []string{"/DK"}}, false},
		{"nobody", groups, authz.Principal{ID: id}, false},
		{"event:manage in the roles mode", roles, authz.Principal{ID: id, Roles: []string{authz.RoleEventManage}}, true},
		{"no role in the roles mode", roles, authz.Principal{ID: id, Groups: []string{"/UYELER/ARGE/WEBLAB"}}, false},
	} {
		if got := mayImport(c.az, c.p); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// The policy the import decides its actor with is the server's environment.
func TestInstagramImportPolicy(t *testing.T) {
	env := map[string]string{authz.RoleModeEnv: "roles", authz.TeamDelegationEnv: "on"}
	policy, err := instagramImportPolicy(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if policy.RoleMode != authz.RoleModeRoles || !policy.TeamDelegation || len(policy.PrivilegedRoots) == 0 {
		t.Fatalf("%+v", policy)
	}
	env[authz.RoleModeEnv] = "rolez"
	if _, err := instagramImportPolicy(func(k string) string { return env[k] }); err == nil {
		t.Fatal("a typo in the role mode passed")
	}
}
