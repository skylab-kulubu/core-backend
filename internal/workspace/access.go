package workspace

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// Directory is what the workspace reads from Keycloak with core's own
// service account (identity.TeamDelegation), each answer kept a minute.
type Directory interface {
	WorkspaceGroup(ctx context.Context, id string) (identity.WorkspaceGroup, error)
	WorkspaceGroupGone(ctx context.Context, id string) (bool, error)
	WorkspaceManages(ctx context.Context, userID uuid.UUID, g identity.WorkspaceGroup) (bool, error)
	WorkspaceMemberships(ctx context.Context, userID uuid.UUID) ([]identity.Group, error)
	WorkspaceSubTeams(ctx context.Context, team identity.WorkspaceGroup) ([]identity.WorkspaceGroup, error)
	PersonTeams(ctx context.Context, userID uuid.UUID) ([]identity.PersonTeam, error)
	WorkspaceScopeMembers(ctx context.Context, g identity.WorkspaceGroup, leaders, fresh bool) ([]identity.Person, error)
	// ForgetAll drops every answer kept, so the next read asks Keycloak.
	ForgetAll()
	WorkspaceTeamsPeople(ctx context.Context, teams []identity.WorkspaceGroup) (map[string]identity.WorkspacePeople, error)
	WorkspaceClub(ctx context.Context) (identity.WorkspaceClub, error)
}

// The caller's role in a workspace (GET /v1/workspaces/{groupId}, the
// capabilities' workspace).
const (
	// RoleLeader leads the Team (or a Team above it): manages every record.
	RoleLeader = "leader"
	// RoleSubTeamLeader leads one of its Sub-teams: manages the records
	// of that Sub-team.
	RoleSubTeamLeader = "subteam_leader"
	// RoleMember is in the Team.
	RoleMember = "member"
	// RolePrivileged is ADMIN or YK (workspace:manage): manages every
	// Team's records.
	RolePrivileged = "privileged"
	// RoleReader is DK or global:read: reads every Team's records.
	RoleReader = "reader"
)

// Access is what the caller may do on a record of scope groups.
type Access struct {
	// Read: a member of the scope, a Leader who manages it, or
	// Privileged (a reader too).
	Read bool
	// Manage: a Leader who manages every Group of the scope (a Team
	// manager, authz.Policy.Manages), or Privileged (workspace:manage).
	Manage bool
	// InScope: the caller is in the scope now, directly or in a Group
	// under it, so may do their own work (a check-in, an absence notice).
	InScope bool
	// Leader: Manage comes from leading the scope (the basis an attendance
	// change records); false for Privileged's alone.
	Leader bool
}

// caller is a person deciding in one request: what was read once is
// reused for every record.
type caller struct {
	p        authz.Principal
	id       uuid.UUID
	person   bool
	privRead bool
	privMgr  bool
	groups   []identity.Group
	read     bool
	manages  map[string]bool
	// led are the Sub-teams the caller leads, by top Team (ledTeams).
	led map[string][]identity.WorkspaceGroup
	dir Directory
}

func (s *Service) callerOf(p authz.Principal) *caller {
	c := &caller{p: p, dir: s.dir, manages: map[string]bool{}, led: map[string][]identity.WorkspaceGroup{}}
	id, err := uuid.Parse(p.ID)
	c.person = err == nil && !p.ServiceAccount && p.Product == ""
	if !c.person {
		return c
	}
	c.id = id
	c.privRead = s.az.Allow(p, authz.Resource{Type: authz.TypeWorkspace}, authz.Read)
	c.privMgr = s.az.Allow(p, authz.Resource{Type: authz.TypeWorkspace}, authz.Update)
	return c
}

// memberships are the caller's direct Groups, read once.
func (c *caller) memberships(ctx context.Context) ([]identity.Group, error) {
	if c.read {
		return c.groups, nil
	}
	groups, err := c.dir.WorkspaceMemberships(ctx, c.id)
	if err != nil {
		return nil, unavailable(err)
	}
	c.groups, c.read = groups, true
	return groups, nil
}

// in reports whether the caller is in g's own Group or one under it.
func (c *caller) in(ctx context.Context, g identity.WorkspaceGroup) (bool, error) {
	groups, err := c.memberships(ctx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(groups, func(m identity.Group) bool { return g.Contains(m.Path) }), nil
}

// leads reports whether the caller manages g as a Leader.
func (c *caller) leads(ctx context.Context, g identity.WorkspaceGroup) (bool, error) {
	if got, ok := c.manages[g.ID]; ok {
		return got, nil
	}
	got, err := c.dir.WorkspaceManages(ctx, c.id, g)
	if err != nil {
		return false, unavailable(err)
	}
	c.manages[g.ID] = got
	return got, nil
}

// access decides on a record of scope (none: the whole team).
func (c *caller) access(ctx context.Context, team identity.WorkspaceGroup, scope []identity.WorkspaceGroup) (Access, error) {
	if !c.person {
		return Access{}, nil
	}
	if len(scope) == 0 {
		scope = []identity.WorkspaceGroup{team}
	}
	var a Access
	leads := true
	for _, g := range scope {
		in, err := c.in(ctx, g)
		if err != nil {
			return Access{}, err
		}
		a.InScope = a.InScope || in
		if leads {
			if leads, err = c.leads(ctx, g); err != nil {
				return Access{}, err
			}
		}
	}
	a.Leader = leads
	a.Manage = c.privMgr || leads
	a.Read = c.privRead || a.Manage || a.InScope
	return a, nil
}

// role is the caller's role in team, for the summary.
func (c *caller) role(ctx context.Context, team identity.WorkspaceGroup, subTeams []identity.WorkspaceGroup) (string, error) {
	if !c.person {
		return "", nil
	}
	leads, err := c.leads(ctx, team)
	if err != nil {
		return "", err
	}
	switch {
	case leads:
		return RoleLeader, nil
	case c.privMgr:
		return RolePrivileged, nil
	}
	for _, sub := range subTeams {
		if ok, err := c.leads(ctx, sub); err != nil {
			return "", err
		} else if ok {
			return RoleSubTeamLeader, nil
		}
	}
	if in, err := c.in(ctx, team); err != nil {
		return "", err
	} else if in {
		return RoleMember, nil
	}
	if c.privRead {
		return RoleReader, nil
	}
	return "", nil
}

// unavailable marks a read that failed: the request is 503, never a
// decision.
func unavailable(err error) error {
	if errors.Is(err, ErrUnavailable) {
		return err
	}
	return errors.Join(ErrUnavailable, err)
}

// teamRoleOf is the role a person's Teams give them in the workspace of
// team (capabilities' workspace): leader when they lead it, subteam_leader
// when they lead a Team under it, member otherwise.
func teamRoleOf(team identity.PersonTeam, teams []identity.PersonTeam) string {
	if team.Role == identity.TeamRoleLeader {
		return RoleLeader
	}
	for _, other := range teams {
		if other.Role == identity.TeamRoleLeader && strings.HasPrefix(other.Path, team.Path+"/") {
			return RoleSubTeamLeader
		}
	}
	return RoleMember
}

// topTeamPath reports whether path is a top Team's: /UYELER/<area>/<team>.
func topTeamPath(path string) bool {
	return strings.HasPrefix(path, authz.MembersRoot+"/") && strings.Count(path, "/") == 3
}
