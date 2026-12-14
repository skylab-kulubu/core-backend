package identity

import (
	"context"
	"slices"
	"strings"

	"github.com/skylab-kulubu/core-backend/internal/authz"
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
// gets ErrForbidden. The list grants nothing: the record's own route still
// decides each write.
func (s *service) OwnerTeams(ctx context.Context, p authz.Principal) ([]OwnerTeam, error) {
	groups, err := s.dir.ListGroups(ctx)
	if err != nil {
		return nil, err
	}
	roots := s.privilegedRoots
	if len(roots) == 0 {
		roots = authz.DefaultPrivilegedRoots()
	}
	leaders := authz.DefaultPolicy().LeaderSubgroups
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
	if !s.readsOwnerTeams(p, out) {
		return nil, ErrForbidden
	}
	slices.SortFunc(out, func(a, b OwnerTeam) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

// readsOwnerTeams reports whether p may read the Owner team list: a
// Privileged reader, or who may create an Event without an Owner team or in
// one of teams.
func (s *service) readsOwnerTeams(p authz.Principal, teams []OwnerTeam) bool {
	if s.allow(p, authz.TypeGroup, authz.Read) == nil {
		return true
	}
	if s.authz.Allow(p, authz.Resource{Type: authz.TypeEvent}, authz.Create) {
		return true
	}
	return slices.ContainsFunc(teams, func(t OwnerTeam) bool {
		return s.authz.Allow(p, authz.Resource{Type: authz.TypeEvent, OwnerTeam: t.Team}, authz.Create)
	})
}
