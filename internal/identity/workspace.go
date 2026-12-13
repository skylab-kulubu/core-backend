package identity

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// The team workspace's reads (docs/team-workspace.md, ADR
// 0096): who is in a record's scope and who manages it come from what
// core reads from Keycloak with its own service account, by Group id,
// never from the caller's token. Each answer is kept TTL (a minute) and
// dropped by core's own membership writes (Forget) and renames and moves
// (ForgetAll), as the other delegated reads are.

// WorkspaceGroup is a Team (a top Team or a Sub-team under one) as the
// team workspace reads it: by its Keycloak id, with every Group above it
// by id and whether one of them is protected.
type WorkspaceGroup struct {
	ID          string
	Code        string
	Path        string
	DisplayName LocalizedText
	Attributes  map[string]string
	// TopTeamID is the top Team (/UYELER/<area>/<team>) the Group is or is
	// under: the workspace it belongs to.
	TopTeamID string
	managed   authz.ManagedGroup
}

// TopTeam reports whether g is a top Team itself: a workspace.
func (g WorkspaceGroup) TopTeam() bool { return g.ID != "" && g.ID == g.TopTeamID }

// Contains reports whether path is g's own Group or a Group under it, by
// whole segments.
func (g WorkspaceGroup) Contains(path string) bool {
	return path == g.Path || strings.HasPrefix(path, g.Path+"/")
}

type workspaceGroupEntry struct {
	group   WorkspaceGroup
	expires time.Time
}

type workspaceMembershipEntry struct {
	groups  []Group
	expires time.Time
}

// WorkspaceGroup reads the Team id by its Keycloak id with every Group
// above it, kept TTL. A Group that is no Team (a Leader group, an area,
// the members' tree, a Group under a Privileged root or outside /UYELER),
// or whose ancestors by id and by path disagree, is ErrNotFound: the
// workspace knows no such record.
func (d *TeamDelegation) WorkspaceGroup(ctx context.Context, id string) (WorkspaceGroup, error) {
	if d == nil {
		return WorkspaceGroup{}, errNoDelegation
	}
	if _, err := uuid.Parse(id); err != nil {
		return WorkspaceGroup{}, ErrNotFound
	}
	d.mu.Lock()
	entry, ok := d.workspaceGroups[id]
	d.mu.Unlock()
	if ok && d.options.Now().Before(entry.expires) {
		return entry.group, nil
	}
	generation := d.current()
	target, g, err := d.target(ctx, id, false)
	var refused *DelegationError
	if errors.As(err, &refused) {
		return WorkspaceGroup{}, ErrNotFound
	}
	if err != nil {
		return WorkspaceGroup{}, err
	}
	if !d.isTeam(target.Group) {
		return WorkspaceGroup{}, ErrNotFound
	}
	out := WorkspaceGroup{
		ID: g.ID, Code: g.Name, Path: g.Path, DisplayName: displayName(g), Attributes: g.Attributes, managed: target,
	}
	for _, node := range append([]authz.GroupNode{target.Group}, target.Ancestors...) {
		if strings.Count(node.Path, "/") == minTopTeamSegments && d.isTeam(node) {
			out.TopTeamID = node.ID
			break
		}
	}
	if out.TopTeamID == "" {
		return WorkspaceGroup{}, ErrNotFound
	}
	// id is often a route parameter, whose bytes Fiber reuses for the next
	// request: kept as the key itself, it would turn into another Group's
	// id and answer for that Group.
	key := strings.Clone(id)
	d.keep(generation, func() {
		d.workspaceGroups[key] = workspaceGroupEntry{group: out, expires: d.options.Now().Add(d.options.TTL)}
	})
	return out, nil
}

// WorkspaceGroupGone reports whether the Group id is certainly no Team of a
// workspace any more, read alone and never kept: Keycloak no longer knows
// it (404), or its own path, as Keycloak answers it, is no Team's (moved
// out of the members' tree, under a Privileged root or to an area's level,
// or renamed a Leader group's name). A Group whose own path is still a
// Team's but whose ancestors disagree with it (a tree changing under the
// read) is not gone. WorkspaceGroup's ErrNotFound alone does not tell
// these apart, and the workspace's close freezes nothing on the last
// (docs/team-workspace.md "Attendance").
func (d *TeamDelegation) WorkspaceGroupGone(ctx context.Context, id string) (bool, error) {
	if d == nil {
		return false, errNoDelegation
	}
	g, parent, err := d.reads.GroupNode(ctx, id)
	switch {
	case errors.Is(err, ErrNotFound):
		return true, nil
	case err != nil:
		return false, err
	}
	return !d.isTeam(nodeOf(g, parent)), nil
}

// minTopTeamSegments is the number of "/" in a top Team's path:
// /UYELER/<area>/<team>.
const minTopTeamSegments = 3

// WorkspaceManages reports whether userID manages g as a Leader: team
// delegation on and authz.Policy.Manages (a Leader of g or of a Team above
// it, g not protected). Their Leader groups are kept TTL. Privileged is
// the caller's to decide (authz.TypeWorkspace).
func (d *TeamDelegation) WorkspaceManages(ctx context.Context, userID uuid.UUID, g WorkspaceGroup) (bool, error) {
	via, err := d.WorkspaceManagesVia(ctx, userID, g)
	return via != "", err
}

// WorkspaceManagesVia is WorkspaceManages with the Team whose Leader group
// grants it (authz.ManageDecision.ViaTeamID: g itself or the nearest Team
// above it): "" when userID does not manage g. The News audit record names
// it (docs/news-workflow.md).
func (d *TeamDelegation) WorkspaceManagesVia(ctx context.Context, userID uuid.UUID, g WorkspaceGroup) (string, error) {
	if !d.On() || g.ID == "" {
		return "", nil
	}
	m, err := d.manager(ctx, userID, false)
	if err != nil {
		return "", err
	}
	if len(m.LeaderGroups) == 0 {
		return "", nil
	}
	decision := d.policy.Manages(m, g.managed)
	if !decision.Allowed {
		return "", nil
	}
	return decision.ViaTeamID, nil
}

// WorkspaceMemberships are the Groups userID is directly in, with their
// paths, as Keycloak answers now (a Group overage included), kept TTL. A
// person Keycloak does not know is in none.
func (d *TeamDelegation) WorkspaceMemberships(ctx context.Context, userID uuid.UUID) ([]Group, error) {
	if d == nil {
		return nil, errNoDelegation
	}
	d.mu.Lock()
	entry, ok := d.workspaceMemberships[userID]
	d.mu.Unlock()
	if ok && d.options.Now().Before(entry.expires) {
		return entry.groups, nil
	}
	generation := d.current()
	groups, err := d.dir.GroupsForUser(ctx, userID)
	if errors.Is(err, ErrNotFound) {
		groups, err = []Group{}, nil
	}
	if err != nil {
		return nil, err
	}
	d.keep(generation, func() {
		d.workspaceMemberships[userID] = workspaceMembershipEntry{groups: groups, expires: d.options.Now().Add(d.options.TTL)}
	})
	return groups, nil
}

// WorkspaceSubTeams are the Teams under team, walked down by id (Leader
// groups and Groups whose path does not continue their parent's left
// out), in path order. Read each time: the workspace's summary and its
// scope picker. A decision on one reads it again by id (WorkspaceGroup):
// these carry no chain.
func (d *TeamDelegation) WorkspaceSubTeams(ctx context.Context, team WorkspaceGroup) ([]WorkspaceGroup, error) {
	if d == nil {
		return nil, errNoDelegation
	}
	var out []WorkspaceGroup
	var walk func(parent authz.GroupNode, depth int) error
	walk = func(parent authz.GroupNode, depth int) error {
		if depth >= maxGroupDepth {
			return nil
		}
		groups, err := d.dir.Subgroups(ctx, parent.ID)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, g := range groups {
			node := authz.GroupNode{ID: g.ID, Name: g.Name, Path: g.Path, ParentID: parent.ID}
			if g.ID == "" || g.Name == "" || strings.Contains(g.Name, "/") || g.Path != parent.Path+"/"+g.Name ||
				slices.Contains(d.policy.LeaderSubgroups, g.Name) || !d.isTeam(node) {
				continue
			}
			out = append(out, WorkspaceGroup{ID: g.ID, Code: g.Name, Path: g.Path, DisplayName: displayName(g), TopTeamID: team.TopTeamID})
			if err := walk(node, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(authz.GroupNode{ID: team.ID, Name: team.Code, Path: team.Path}, 0); err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b WorkspaceGroup) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

// WorkspaceScopeMembers are the people in g's own Group and in every Group
// under it (its Sub-teams and Leader groups), each once, in id order, as
// Keycloak answers: who a meeting of g expects. leaders false leaves out
// the people who are only in a Leader group of the scope (a meeting that
// does not count its Leaders). A read for the live list keeps its answer
// TTL; fresh (the close) reads Keycloak again.
func (d *TeamDelegation) WorkspaceScopeMembers(ctx context.Context, g WorkspaceGroup, leaders, fresh bool) ([]Person, error) {
	if d == nil {
		return nil, errNoDelegation
	}
	key := g.ID + "/" + strconv.FormatBool(leaders)
	if !fresh {
		d.mu.Lock()
		entry, ok := d.workspaceScopes[key]
		d.mu.Unlock()
		if ok && d.options.Now().Before(entry.expires) {
			return entry.people, nil
		}
	}
	generation := d.current()
	seen := map[uuid.UUID]Person{}
	leaderOnly := map[uuid.UUID]bool{}
	var walk func(id, path string, leaderGroup bool, depth int) error
	walk = func(id, path string, leaderGroup bool, depth int) error {
		if depth >= maxGroupDepth {
			return nil
		}
		people, err := d.dir.Members(ctx, id)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, p := range people {
			_, known := seen[p.ID]
			if leaderGroup {
				if !known {
					leaderOnly[p.ID] = true
				}
			} else {
				delete(leaderOnly, p.ID)
			}
			seen[p.ID] = Person{ID: p.ID, FirstName: p.FirstName, LastName: p.LastName}
		}
		groups, err := d.dir.Subgroups(ctx, id)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, child := range groups {
			if child.ID == "" || child.Name == "" || strings.Contains(child.Name, "/") || child.Path != path+"/"+child.Name {
				continue
			}
			if err := walk(child.ID, child.Path, slices.Contains(d.policy.LeaderSubgroups, child.Name), depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(g.ID, g.Path, false, 0); err != nil {
		return nil, err
	}
	out := make([]Person, 0, len(seen))
	for id, p := range seen {
		if !leaders && leaderOnly[id] {
			continue
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b Person) int { return strings.Compare(a.ID.String(), b.ID.String()) })
	d.keep(generation, func() {
		d.workspaceScopes[key] = workspaceScopeEntry{people: out, expires: d.options.Now().Add(d.options.TTL)}
	})
	return out, nil
}

type workspaceScopeEntry struct {
	people  []Person
	expires time.Time
}
