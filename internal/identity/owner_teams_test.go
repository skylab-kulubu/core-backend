package identity_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/ownerteam"
	"github.com/skylab-kulubu/core-backend/internal/teamcode"
	"github.com/skylab-kulubu/core-backend/internal/user"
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

// downGroups is a directory whose Group list cannot be read; reads
// counts the tries.
type downGroups struct {
	*identity.Memory
	reads *int
}

func (f downGroups) ListGroups(context.Context) ([]identity.Group, error) {
	*f.reads++
	return nil, errors.New("keycloak down")
}

// A GECEKODU member creates GECEKODU's Events (the Event permission table
// opens it to members), so reads the list; so does who holds event:manage
// alone (the roles mode), with no Group at all.
func TestService_OwnerTeamsReadersByTableAndRole(t *testing.T) {
	t.Parallel()
	dir, _, svc := setup(t)
	seedOwnerTeams(dir)
	dir.PutGroup(identity.Group{ID: "g-gecekodu", Name: "GECEKODU", Path: "/UYELER/ORGANIZASYON/GECEKODU"})
	ctx := context.Background()
	member := authz.Principal{ID: "00000000-0000-0000-0000-0000000000d1", Groups: []string{"/UYELER/ORGANIZASYON/GECEKODU"}}
	if teams, err := svc.OwnerTeams(ctx, member); err != nil || len(teams) != 4 {
		t.Fatalf("GECEKODU member: %v %v", ownerTeamCodes(teams), err)
	}

	policy := authz.DefaultPolicy()
	policy.RoleMode = authz.RoleModeRoles
	roles := identity.NewServiceWithOptions(dir, user.NewMemoryStore(), authz.NewAuthorizer(policy), identity.Options{})
	manager := authz.Principal{ID: "00000000-0000-0000-0000-0000000000d2", Roles: []string{authz.RoleEventManage}}
	if teams, err := roles.OwnerTeams(ctx, manager); err != nil || len(teams) != 4 {
		t.Fatalf("event:manage: %v %v", ownerTeamCodes(teams), err)
	}
}

// Groups that cannot be read are ownerteam.ErrUnavailable (503), read from
// Keycloak or from the Owner team tree; who may not read the list is
// refused before any Group is read.
func TestService_OwnerTeamsUnreadable(t *testing.T) {
	t.Parallel()
	reads := 0
	down := downGroups{Memory: identity.NewMemory(), reads: &reads}
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	yk := authz.Principal{ID: "00000000-0000-0000-0000-0000000000e1", Groups: []string{"/UYELER/YK"}}
	member := authz.Principal{ID: "00000000-0000-0000-0000-0000000000e2", Groups: []string{"/UYELER/ARGE/WEBLAB"}}
	ctx := context.Background()

	direct := identity.NewServiceWithOptions(down, user.NewMemoryStore(), az, identity.Options{})
	if _, err := direct.OwnerTeams(ctx, member); !errors.Is(err, identity.ErrForbidden) || reads != 0 {
		t.Fatalf("member: %v after %d reads, want ErrForbidden before any", err, reads)
	}
	if _, err := direct.OwnerTeams(ctx, yk); !errors.Is(err, ownerteam.ErrUnavailable) {
		t.Fatalf("Keycloak down: %v", err)
	}

	tree := identity.NewTeamTree(down, identity.TeamTreeOptions{})
	cached := identity.NewServiceWithOptions(down, user.NewMemoryStore(), az, identity.Options{TeamTree: tree})
	if _, err := cached.OwnerTeams(ctx, yk); !errors.Is(err, ownerteam.ErrUnavailable) {
		t.Fatalf("tree unread: %v", err)
	}
}

// With the Owner team tree, the list is the tree's kept Groups: a second
// read within the minute asks Keycloak nothing.
func TestService_OwnerTeamsReadTheKeptTree(t *testing.T) {
	t.Parallel()
	dir := identity.NewMemory()
	seedOwnerTeams(dir)
	counted := &countingGroups{Memory: dir}
	tree := identity.NewTeamTree(counted, identity.TeamTreeOptions{})
	svc := identity.NewServiceWithOptions(counted, user.NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()), identity.Options{TeamTree: tree})
	yk := authz.Principal{ID: "00000000-0000-0000-0000-0000000000f1", Groups: []string{"/UYELER/YK"}}
	for range 2 {
		if teams, err := svc.OwnerTeams(context.Background(), yk); err != nil || len(teams) != 3 {
			t.Fatalf("%v %v", ownerTeamCodes(teams), err)
		}
	}
	if counted.reads != 1 {
		t.Fatalf("Keycloak read %d times, want once", counted.reads)
	}
}

type countingGroups struct {
	*identity.Memory
	reads int
}

func (c *countingGroups) ListGroups(ctx context.Context) ([]identity.Group, error) {
	c.reads++
	return c.Memory.ListGroups(ctx)
}

// ownerTeamReplica is one core process with the Owner team tree, joined to
// the others through bus.
func ownerTeamReplica(dir *identity.Memory, bus *notifyBus, ledger *teamcode.MemoryLedger, origin string) (identity.Service, *identity.SharedGroupCache) {
	groups := identity.NewOverageGroups(dir, identity.OverageOptions{})
	shared := identity.NewSharedGroupCache(groups, bus, noConnect, identity.SharedGroupCacheOptions{Origin: origin})
	tree := identity.NewTeamTree(dir, identity.TeamTreeOptions{})
	az := authz.NewAuthorizer(authz.DefaultPolicy(), authz.WithTeamTree(tree))
	svc := identity.NewServiceWithOptions(dir, user.NewMemoryStore(), az, identity.Options{GroupCache: shared, TeamTree: tree, TeamCodes: ledger})
	return svc, shared
}

// A Team opened with "Grup ekle" (POST /v1/groups) is in the Owner team
// list at once, on the core that wrote it and on every other: their kept
// trees are forgotten, not left for their minute.
func TestService_OwnerTeamsSeeAGroupCreatedOnAnyReplica(t *testing.T) {
	t.Parallel()
	dir := identity.NewMemory()
	seedOwnerTeams(dir)
	bus := &notifyBus{}
	ledger := teamcode.NewMemoryLedger()
	writer, writerShared := ownerTeamReplica(dir, bus, ledger, "writer")
	other, otherShared := ownerTeamReplica(dir, bus, ledger, "other")
	bus.caches = []*identity.SharedGroupCache{writerShared, otherShared}
	yk := authz.Principal{ID: "00000000-0000-0000-0000-0000000000a9", Groups: []string{"/UYELER/YK"}}
	ctx := context.Background()
	for _, svc := range []identity.Service{writer, other} {
		if teams, err := svc.OwnerTeams(ctx, yk); err != nil || len(teams) != 3 {
			t.Fatalf("before: %v %v", ownerTeamCodes(teams), err)
		}
	}
	if _, err := writer.CreateGroup(ctx, yk, "g-arge", "ROBOTLAB"); err != nil {
		t.Fatal(err)
	}
	for name, svc := range map[string]identity.Service{"writer": writer, "other": other} {
		teams, err := svc.OwnerTeams(ctx, yk)
		if err != nil || !slices.Contains(ownerTeamCodes(teams), "ROBOTLAB") {
			t.Fatalf("%s after: %v %v", name, ownerTeamCodes(teams), err)
		}
	}
}
