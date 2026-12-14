package identity_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// seedOwnerTeams is a realm with Teams listed on the sites and not, a
// Sub-team, Leader groups, an area, the Privileged roots with a Group under
// YK, and a code two Groups hold.
func seedOwnerTeams(dir *identity.Memory) {
	for _, g := range []identity.Group{
		{ID: "g-uyeler", Name: "UYELER", Path: "/UYELER"},
		{ID: "g-arge", Name: "ARGE", Path: "/UYELER/ARGE"},
		{ID: "g-weblab", Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB", Attributes: map[string]string{"public_listing": "true", "display_name_tr": "Web Laboratuvarı"}},
		{ID: "g-weblab-l", Name: "LIDERLER", Path: "/UYELER/ARGE/WEBLAB/LIDERLER"},
		{ID: "g-org", Name: "ORGANIZASYON", Path: "/UYELER/ORGANIZASYON"},
		{ID: "g-bizbize", Name: "BIZBIZE", Path: "/UYELER/ORGANIZASYON/BIZBIZE", Attributes: map[string]string{"display_name_tr": "Bizbize"}},
		{ID: "g-bizbize-l", Name: "LIDERLER", Path: "/UYELER/ORGANIZASYON/BIZBIZE/LIDERLER", Attributes: map[string]string{"public_listing": "true"}},
		{ID: "g-gezi", Name: "TEKNIK-GEZI", Path: "/UYELER/ORGANIZASYON/BIZBIZE/TEKNIK-GEZI"},
		{ID: "g-gezi-k", Name: "KOORDINATORLER", Path: "/UYELER/ORGANIZASYON/BIZBIZE/TEKNIK-GEZI/KOORDINATORLER"},
		{ID: "g-yk", Name: "YK", Path: "/UYELER/YK", Attributes: map[string]string{"public_listing": "true"}},
		{ID: "g-baskan", Name: "BASKAN", Path: "/UYELER/YK/BASKAN", Attributes: map[string]string{"public_listing": "true"}},
		{ID: "g-admin", Name: "ADMIN", Path: "/ADMIN"},
		{ID: "g-twin-a", Name: "TWIN", Path: "/UYELER/ARGE/TWIN"},
		{ID: "g-twin-b", Name: "twin", Path: "/UYELER/ORGANIZASYON/twin"},
	} {
		dir.PutGroup(g)
	}
}

func ownerTeamCodes(teams []identity.OwnerTeam) []string {
	codes := make([]string, len(teams))
	for i, t := range teams {
		codes[i] = t.Team
	}
	return codes
}

func TestService_OwnerTeamsAreTheTeamsListedOrNot(t *testing.T) {
	t.Parallel()
	dir, _, svc := setup(t)
	seedOwnerTeams(dir)

	yk := authz.Principal{ID: "00000000-0000-0000-0000-0000000000a1", Groups: []string{"/UYELER/YK/BASKAN"}}
	teams, err := svc.OwnerTeams(context.Background(), yk)
	if err != nil {
		t.Fatal(err)
	}
	// Path order: a Sub-team right after its Team. No Leader group, area,
	// Privileged root, Group under YK, nor a code two Groups hold.
	want := []string{"WEBLAB", "BIZBIZE", "TEKNIK-GEZI"}
	if got := ownerTeamCodes(teams); !slices.Equal(got, want) {
		t.Fatalf("teams %v, want %v", got, want)
	}
	if teams[1].ID != "g-bizbize" || teams[1].Path != "/UYELER/ORGANIZASYON/BIZBIZE" || teams[1].DisplayName.TR != "Bizbize" {
		t.Fatalf("BIZBIZE %+v", teams[1])
	}
}

func TestService_OwnerTeamsReadersAreEventCreatorsAndPrivilegedReaders(t *testing.T) {
	t.Parallel()
	dir, _, svc := setup(t)
	seedOwnerTeams(dir)
	ctx := context.Background()

	for name, p := range map[string]authz.Principal{
		// A Team's Leader creates its Events.
		"leader": {ID: "00000000-0000-0000-0000-0000000000b1", Groups: []string{"/UYELER/ORGANIZASYON/BIZBIZE/LIDERLER"}},
		// DK creates none, but reads as Privileged.
		"dk": {ID: "00000000-0000-0000-0000-0000000000b2", Groups: []string{"/UYELER/DK"}},
	} {
		if teams, err := svc.OwnerTeams(ctx, p); err != nil || len(teams) != 3 {
			t.Fatalf("%s: %v %v", name, ownerTeamCodes(teams), err)
		}
	}
	for name, p := range map[string]authz.Principal{
		"member":    {ID: "00000000-0000-0000-0000-0000000000c1", Groups: []string{"/UYELER/ARGE/WEBLAB"}},
		"anonymous": {},
	} {
		if _, err := svc.OwnerTeams(ctx, p); !errors.Is(err, identity.ErrForbidden) {
			t.Fatalf("%s: %v, want ErrForbidden", name, err)
		}
	}
}
