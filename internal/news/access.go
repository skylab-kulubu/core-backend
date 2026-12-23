package news

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// Directory is what the News decisions read from Keycloak with core's own
// service account (identity.TeamDelegation, the team workspace's reads),
// each answer kept a minute and forgotten by core's own Group writes.
type Directory interface {
	WorkspaceGroup(ctx context.Context, id string) (identity.WorkspaceGroup, error)
	WorkspaceManagesVia(ctx context.Context, userID uuid.UUID, g identity.WorkspaceGroup) (string, error)
	WorkspaceMemberships(ctx context.Context, userID uuid.UUID) ([]identity.Group, error)
	PersonTeams(ctx context.Context, userID uuid.UUID) ([]identity.PersonTeam, error)
	TeamWithCode(ctx context.Context, code string) (string, error)
}

// Access is what the caller may do with one News (spec §6.1). It is the
// one decision every route asks (the team workspace's pattern): the
// workflow reads LeaderReview and Approve from it too.
type Access struct {
	// Read: the News's Leaders (of its owner Team or a Team above it), its
	// author while a member of the owner Team, news:manage, news:approve,
	// and the Privileged readers (DK, global:read).
	Read bool `json:"read"`
	// Write: editing the draft and trashing a News never published. The
	// owner Team's Leaders and those above them, news:manage, and the
	// author while the Team lets its members write. DK writes as nothing
	// more than that: a DK member who leads a Team writes its News as its
	// Leader (ADR-0077), never as DK.
	Write bool `json:"write"`
	// Basis is what Write rests on: BasisManager, BasisLeader or
	// BasisMember; "" without Write.
	Basis string `json:"-"`
	// Via is the Group the right comes from, for the audit record: the
	// Team whose Leader group grants a Leader (the owner Team or one above
	// it), the owner Team for a member; nil for news:manage.
	Via *uuid.UUID `json:"-"`
	// MemberAuthoringOff: the caller is the author, a member of the owner
	// Team, and would write if the Team let its members write.
	MemberAuthoringOff bool `json:"-"`
	// LeaderReview: deciding a member's version as the Team's Leader:
	// the owner Team's Leaders and those above them,
	// news:manage and news:approve.
	LeaderReview bool `json:"leaderReview"`
	// Approve: YK's decision (news:approve).
	Approve bool `json:"approve"`
	// Manage: news:manage.
	Manage bool `json:"manage"`
}

// TeamAccess is what the caller may do for a Team's new News.
type TeamAccess struct {
	Team identity.WorkspaceGroup
	// Leader: a Leader or coordinator of the Team or of a Team above it,
	// read from Keycloak now (authz.Policy.Manages: a protected Group's
	// Leaders are not, as in the team workspace). LeaderVia is the Team
	// whose Leader group grants it.
	Leader    bool
	LeaderVia *uuid.UUID
	// Member: in the Team's Group or a Group under it.
	Member bool
	// MembersWrite: the Team's own setting lets its members write
	// (identity.TeamAttrNewsMemberAuthoring).
	MembersWrite bool
}

// caller is a person deciding in one request: what was read once is
// reused for every News.
type caller struct {
	p      authz.Principal
	id     uuid.UUID
	person bool
	// manage, approve: news:manage and news:approve, as the role mode reads
	// them (never DK's). readAll: every News's reader (those two, DK,
	// global:read). A DK member's own Team roles are decided as anyone's.
	manage, approve, readAll bool
	dir                      Directory
	groups                   []identity.Group
	groupsRead               bool
	teams                    map[uuid.UUID]teamEntry
	// sites are the Teams of the surfaces read (siteTeam), by key.
	sites map[string]teamEntry
	// outcomesSpent is how long outcomes read for the request, outcomesDown
	// that a read failed: it does not try again.
	outcomesSpent time.Duration
	outcomesDown  bool
	access        map[uuid.UUID]TeamAccess
}

type teamEntry struct {
	g     identity.WorkspaceGroup
	found bool
}

func (s *Service) callerOf(p authz.Principal) *caller {
	c := &caller{p: p, dir: s.dir, teams: map[uuid.UUID]teamEntry{}, sites: map[string]teamEntry{}, access: map[uuid.UUID]TeamAccess{}}
	id, err := uuid.Parse(p.ID)
	c.person = err == nil && !p.ServiceAccount && p.Product == ""
	if !c.person {
		return c
	}
	c.id = id
	c.manage = s.az.Allow(p, authz.Resource{Type: authz.TypeNews}, authz.Update)
	c.approve = s.az.Allow(p, authz.Resource{Type: authz.TypeNews}, authz.Approve)
	c.readAll = s.az.Allow(p, authz.Resource{Type: authz.TypeNews}, authz.Read)
	return c
}

// team reads the Team id: found false for a Group that is no Team (or no
// longer one); an error when Keycloak cannot be read.
func (c *caller) team(ctx context.Context, id uuid.UUID) (identity.WorkspaceGroup, bool, error) {
	if e, ok := c.teams[id]; ok {
		return e.g, e.found, nil
	}
	g, err := c.dir.WorkspaceGroup(ctx, id.String())
	if errors.Is(err, identity.ErrNotFound) {
		c.teams[id] = teamEntry{}
		return identity.WorkspaceGroup{}, false, nil
	}
	if err != nil {
		return identity.WorkspaceGroup{}, false, unavailable(err)
	}
	c.teams[id] = teamEntry{g: g, found: true}
	return g, true, nil
}

// memberships are the caller's direct Groups, read once.
func (c *caller) memberships(ctx context.Context) ([]identity.Group, error) {
	if c.groupsRead {
		return c.groups, nil
	}
	groups, err := c.dir.WorkspaceMemberships(ctx, c.id)
	if err != nil {
		return nil, unavailable(err)
	}
	c.groups, c.groupsRead = groups, true
	return groups, nil
}

// teamAccess decides the caller in the Team g, read once per request.
func (c *caller) teamAccess(ctx context.Context, g identity.WorkspaceGroup) (TeamAccess, error) {
	id, err := uuid.Parse(g.ID)
	if err != nil {
		return TeamAccess{}, ErrNotFound
	}
	if a, ok := c.access[id]; ok {
		return a, nil
	}
	a := TeamAccess{Team: g, MembersWrite: identity.NewsMemberAuthoringOf(g.Attributes) == identity.NewsAuthoringMembers}
	if !c.person {
		return a, nil
	}
	via, err := c.dir.WorkspaceManagesVia(ctx, c.id, g)
	if err != nil {
		return TeamAccess{}, unavailable(err)
	}
	if v, err := uuid.Parse(via); err == nil {
		a.Leader, a.LeaderVia = true, &v
	}
	groups, err := c.memberships(ctx)
	if err != nil {
		return TeamAccess{}, err
	}
	a.Member = slices.ContainsFunc(groups, func(m identity.Group) bool { return g.Contains(m.Path) })
	c.access[id] = a
	return a, nil
}

// createAccess decides a new News of owner (nil: the club's): the basis
// the caller writes it on and the Group it comes from, or the refusal. A
// Team that is not one (or not any more) is 422 news_team_invalid, for
// news:manage too.
func (c *caller) createAccess(ctx context.Context, owner *uuid.UUID) (Access, *identity.WorkspaceGroup, error) {
	if !c.person {
		return Access{}, nil, problem(403, CodeNotWritable, "you may not write News")
	}
	if owner == nil {
		if c.manage {
			return Access{Write: true, Basis: BasisManager}, nil, nil
		}
		return Access{}, nil, problem(403, CodeNotWritable, "only news:manage writes the club's News")
	}
	g, found, err := c.team(ctx, *owner)
	if err != nil {
		return Access{}, nil, err
	}
	if !found {
		return Access{}, nil, fieldProblem(422, CodeTeamInvalid, "ownerTeamId", "the owner Team is no Team")
	}
	if c.manage {
		return Access{Write: true, Basis: BasisManager}, &g, nil
	}
	a, err := c.teamAccess(ctx, g)
	if err != nil {
		return Access{}, nil, err
	}
	switch {
	case a.Leader:
		return Access{Write: true, Basis: BasisLeader, Via: a.LeaderVia}, &g, nil
	case a.Member && a.MembersWrite:
		return Access{Write: true, Basis: BasisMember, Via: owner}, &g, nil
	case a.Member:
		return Access{}, nil, problem(403, CodeMemberAuthoringOff, "the Team's Leaders write its News; its members do not")
	}
	return Access{}, nil, problem(403, CodeNotWritable, "you may not write this Team's News")
}

// newsAccess decides the caller on n.
func (c *caller) newsAccess(ctx context.Context, n News) (Access, error) {
	if !c.person {
		return Access{}, nil
	}
	a := Access{Manage: c.manage, Approve: c.approve, Read: c.readAll}
	if c.manage {
		a.Write, a.Basis = true, BasisManager
	}
	// YK decides a member's version before the Leader has too (spec §6.1).
	a.LeaderReview = c.manage || c.approve
	if n.OwnerTeamID == nil {
		return a, nil
	}
	g, found, err := c.team(ctx, *n.OwnerTeamID)
	if err != nil || !found {
		return a, err
	}
	t, err := c.teamAccess(ctx, g)
	if err != nil {
		return Access{}, err
	}
	mine := n.CreatedBy != nil && *n.CreatedBy == c.id
	switch {
	case t.Leader:
		a.Read, a.LeaderReview = true, true
		if !a.Write {
			a.Write, a.Basis, a.Via = true, BasisLeader, t.LeaderVia
		}
	case t.Member && mine:
		a.Read = true
		if t.MembersWrite {
			if !a.Write {
				a.Write, a.Basis, a.Via = true, BasisMember, n.OwnerTeamID
			}
		} else if !a.Write {
			a.MemberAuthoringOff = true
		}
	}
	return a, nil
}

// unavailable marks a read that failed: the request is 503, never a
// decision.
func unavailable(err error) error {
	if errors.Is(err, ErrUnavailable) {
		return err
	}
	return errors.Join(ErrUnavailable, err)
}
