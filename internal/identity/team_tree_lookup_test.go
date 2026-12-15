package identity_test

import (
	"errors"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/ownerteam"
)

// The Owner team rule asks the tree once and tells the three answers
// apart: a Team, no such Team, and Groups that cannot be read.
func TestTeamTreeLookUpForTheOwnerTeamRule(t *testing.T) {
	t.Parallel()
	dir := identity.NewMemory()
	seedOwnerTeams(dir)
	tree := identity.NewTeamTree(dir, identity.TeamTreeOptions{})
	rule := ownerteam.New(tree, authz.DefaultPolicy())
	if path, found, read := tree.LookUp("bizbize"); !read || !found || path != "/UYELER/ORGANIZASYON/BIZBIZE" {
		t.Fatalf("BIZBIZE: %q %v %v", path, found, read)
	}
	if _, found, read := tree.LookUp("TWIN"); !read || found {
		t.Fatalf("a code two Groups hold: found %v read %v", found, read)
	}
	var refused *ownerteam.Error
	if _, err := rule.Check("NOPE"); !errors.As(err, &refused) || refused.Reason != ownerteam.UnknownTeam {
		t.Fatalf("NOPE: %v", err)
	}

	reads := 0
	down := identity.NewTeamTree(downGroups{Memory: identity.NewMemory(), reads: &reads}, identity.TeamTreeOptions{})
	if _, err := ownerteam.New(down, authz.DefaultPolicy()).Check("WEBLAB"); !errors.Is(err, ownerteam.ErrUnavailable) || reads != 1 {
		t.Fatalf("Keycloak down: %v after %d reads, want ErrUnavailable after one", err, reads)
	}
}
