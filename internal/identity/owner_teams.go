package identity

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/ownerteam"
)

// OwnerTeam is one Team of GET /v1/owner-teams: a Team a record may name as
// its Owner team or as a Co-organizer. ID is the Team's Keycloak Group id;
// Team is its code (the Group's name), the value a record stores.
type OwnerTeam struct {
	ID          string        `json:"id"`
	Team        string        `json:"team"`
	Path        string        `json:"path"`
	DisplayName LocalizedText `json:"displayName"`
}

// OwnerTeams answers GET /v1/owner-teams: every Team of the realm as core's
// Team rule reads one (authz.TeamOf: at least three deep under /UYELER, not
// under a Privileged root), whether the sites list it or not. A Leader
// group, an area, a Privileged root and a Group under one are left out, and
// so is a code more than one Group holds: the Event service would refuse
// it, as it finds a Team by its code alone. In path order, a Sub-team after
// the Team above it.
//
// Who may create an Event in some Team reads it (event:manage, ADMIN or YK,
// a Team's Leader, a member where the Event permission table lets members
// create), and so does a Privileged reader (DK, global:read); anyone else
// gets ErrForbidden. That is decided from the token before any Group is
// read. The Groups are the Owner team tree's (identity.TeamTree: kept a
// minute and forgotten on every core's Group writes); without one,
// Keycloak's. Groups that cannot be read are ownerteam.ErrUnavailable. The
// list grants nothing: the record's own route still decides each write.
func (s *service) OwnerTeams(ctx context.Context, p authz.Principal) ([]OwnerTeam, error) {
	if !ReadsOwnerTeams(s.authz, p, s.privilegedRoots) {
		return nil, ErrForbidden
	}
	roots := s.privilegedRoots
	if len(roots) == 0 {
		roots = authz.DefaultPrivilegedRoots()
	}
	leaders := authz.DefaultPolicy().LeaderSubgroups
	groups, err := s.ownerTeamGroups(ctx)
	if err != nil {
		return nil, err
	}
	held := make(map[string]int, len(groups))
	for _, g := range groups {
		held[strings.ToUpper(strings.TrimSpace(g.Name))]++
	}
	out := make([]OwnerTeam, 0)
	for _, g := range groups {
		team, role, ok := authz.TeamOf(g.Path, roots, leaders)
		if !ok || role != "" || team != g.Path || held[strings.ToUpper(strings.TrimSpace(g.Name))] != 1 {
			continue
		}
		out = append(out, OwnerTeam{ID: g.ID, Team: g.Name, Path: g.Path, DisplayName: displayName(g)})
	}
	slices.SortFunc(out, func(a, b OwnerTeam) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

// ownerTeamGroups are the realm's Groups: the Owner team tree's kept ones
// when the service has that tree, else read from Keycloak.
func (s *service) ownerTeamGroups(ctx context.Context) ([]Group, error) {
	if tree, ok := s.teamTree.(interface{ Groups() ([]Group, bool) }); ok {
		groups, read := tree.Groups()
		if !read {
			return nil, ownerteam.ErrUnavailable
		}
		return groups, nil
	}
	groups, err := s.dir.ListGroups(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ownerteam.ErrUnavailable, err)
	}
	return groups, nil
}

// ReadsOwnerTeams reports whether p may read the Owner team list, from the
// token alone: a Privileged reader, who may create an Event without an
// Owner team, or who may create one in a Team on the path of one of p's
// Groups (a Team p is a member of, leads, or sits in a Sub-team of). roots
// are the Privileged roots (none: the default ones).
func ReadsOwnerTeams(az authz.Authorizer, p authz.Principal, roots []string) bool {
	if len(roots) == 0 {
		roots = authz.DefaultPrivilegedRoots()
	}
	leaders := authz.DefaultPolicy().LeaderSubgroups
	if az.Allow(p, authz.Resource{Type: authz.TypeGroup}, authz.Read) {
		return true
	}
	if az.Allow(p, authz.Resource{Type: authz.TypeEvent}, authz.Create) {
		return true
	}
	for _, path := range p.Groups {
		for i := len(path); i > 0; i = strings.LastIndex(path[:i], "/") {
			prefix := path[:i]
			team, role, ok := authz.TeamOf(prefix, roots, leaders)
			if !ok || role != "" || team != prefix {
				continue
			}
			code := prefix[strings.LastIndex(prefix, "/")+1:]
			if az.Allow(p, authz.Resource{Type: authz.TypeEvent, OwnerTeam: code}, authz.Create) {
				return true
			}
		}
	}
	return false
}
