package identity_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

const reportTeam = "/UYELER/ARGE/MOBILAB"

func TestProblemReportTeamAccess(t *testing.T) {
	ctx := t.Context()
	dir := &flakyDirectory{Memory: identity.NewMemory()}
	id := uuid.New()
	dir.PutUser(identity.Person{ID: id})
	groups := map[string]identity.Group{}
	for _, path := range []string{"/YK", "/UYELER", "/UYELER/ARGE", reportTeam, reportTeam + "/LIDERLER", reportTeam + "/KOORDINATORLER",
		reportTeam + "/IOS", reportTeam + "/IOS/LIDERLER", reportTeam + "2", reportTeam + "2/LIDERLER", reportTeam + "/LIDERLER-ESKI", "/UYELER/ARGE/WEBLAB/LIDERLER"} {
		g := identity.Group{ID: uuid.NewString(), Name: path[strings.LastIndex(path, "/")+1:], Path: path}
		groups[path] = g
		dir.PutGroup(g)
	}
	ownerID := uuid.MustParse(groups[reportTeam].ID)
	protect := func(path string, on bool) {
		t.Helper()
		var roles []identity.ClientRole
		if on {
			roles = []identity.ClientRole{{ClientID: "core", Role: authz.RoleGroupsManage}}
		}
		if err := dir.SetGroupClientRoles(ctx, groups[path].ID, roles); err != nil {
			t.Fatal(err)
		}
	}
	protect("/YK", true)
	scope := func(value string) {
		g := groups[reportTeam]
		g.Attributes = map[string]string{identity.TeamAttrProblemReportAccess: value}
		dir.PutGroup(g)
	}
	join := func(path string) {
		t.Helper()
		if err := dir.AddMember(ctx, groups[path].ID, id); err != nil {
			t.Fatal(err)
		}
	}
	leave := func(path string) {
		t.Helper()
		if err := dir.RemoveMember(ctx, groups[path].ID, id); err != nil {
			t.Fatal(err)
		}
	}
	// The setting's write switch does not switch off the report inbox.
	policy := authz.DefaultPolicy()
	d := identity.NewTeamDelegation(policy, dir, dir, identity.TeamDelegationOptions{})
	check := func(label string, want bool) {
		t.Helper()
		got, err := d.ProblemReportTeamAccess(ctx, id, ownerID)
		if err != nil || got != want {
			t.Fatalf("%s: got %v, %v, want %v", label, got, err, want)
		}
	}
	for _, path := range []string{reportTeam + "/LIDERLER", reportTeam + "/KOORDINATORLER"} {
		join(path)
		check(path, true)
		leave(path)
		check("former leader", false)
	}
	for _, path := range []string{"/UYELER/ARGE", reportTeam + "2/LIDERLER", "/UYELER/ARGE/WEBLAB/LIDERLER"} {
		join(path)
		scope("members")
		check(path, false)
		leave(path)
	}
	for _, path := range []string{reportTeam, reportTeam + "/IOS", reportTeam + "/IOS/LIDERLER", reportTeam + "/LIDERLER-ESKI"} {
		join(path)
		for _, setting := range []string{"", "members ", "invalid", "leaders", "members", "leaders"} {
			scope(setting)
			check(path+" "+setting, setting == "members")
		}
		leave(path)
	}
	join(reportTeam)
	scope("members")
	if _, err := d.WorkspaceGroup(ctx, ownerID.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.WorkspaceMemberships(ctx, id); err != nil {
		t.Fatal(err)
	}
	scope("leaders")
	check("narrowed despite cached members setting", false)
	scope("members")
	leave(reportTeam)
	check("removed despite cached membership", false)
	join(reportTeam + "/LIDERLER")
	check("leader before parent protection", true)
	protect("/UYELER/ARGE", true)
	check("leader under protected parent", true)
	leave(reportTeam + "/LIDERLER")
	join(reportTeam)
	check("member under protected parent", true)
	scope("leaders")
	check("member under protected parent after narrowing", false)
	leave(reportTeam)
	join(reportTeam + "/LIDERLER")
	check("protected parent's leader scope", true)
	protect("/UYELER/ARGE", false)
	dir.set("groups")
	if got, err := d.ProblemReportTeamAccess(ctx, id, ownerID); err == nil || got {
		t.Fatal("directory failure granted access")
	}
	dir.set("")
	dir.SetGroupParent(groups[reportTeam+"/LIDERLER"].ID, groups[reportTeam+"2"].ID)
	if got, _ := d.ProblemReportTeamAccess(ctx, id, ownerID); got {
		t.Fatal("mismatched group ancestry granted access")
	}
	dir.SetGroupParent(groups[reportTeam+"/LIDERLER"].ID, ownerID.String())
	protect("/YK", false)
	protect(reportTeam, true)
	cold := identity.NewTeamDelegation(policy, dir, dir, identity.TeamDelegationOptions{})
	if got, err := cold.ProblemReportTeamAccess(ctx, id, ownerID); !got || err != nil {
		t.Fatalf("protected team's leader: %v, %v", got, err)
	}
}
