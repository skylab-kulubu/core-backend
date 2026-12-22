package identity

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// ProblemReportLeaderSource selects recipients of app.problem-reported.
// The Team's report-reading setting and delegated administration are
// independent of membership in the owner's own LIDERLER group.
type ProblemReportLeaderSource struct {
	Apps   *ProblemReportApps
	Teams  *TeamDelegation
	People interface {
		PrincipalFor(context.Context, uuid.UUID) (authz.Principal, error)
	}
}

// ProblemReportLeaderIDs returns current active leaders for the stored
// owner. At delivery intersect this result with the initial selection.
// A missing leader group means no recipients. A directory failure gives
// no partial answer and can be retried without logging personal details.
func (s ProblemReportLeaderSource) ProblemReportLeaderIDs(ctx context.Context, app string, ownerID uuid.UUID) ([]uuid.UUID, error) {
	if s.Apps == nil || s.Teams == nil || s.Teams.reads == nil || s.People == nil {
		return nil, ErrIncompleteGroups
	}
	owner, err := s.Apps.ProblemReportOwner(ctx, app)
	if err != nil {
		return nil, ErrIncompleteGroups
	}
	if owner == uuid.Nil || owner != ownerID {
		return nil, nil
	}

	group, err := s.Teams.reportLeaderGroup(ctx, ownerID, s.Apps.teams[app])
	if err != nil || group.ID == "" {
		return nil, err
	}
	dir, ok := s.Teams.dir.(interface {
		AudienceMembers(context.Context, string) ([]AudiencePerson, error)
	})
	if !ok {
		return nil, ErrIncompleteGroups
	}
	// Full, paginated direct memberships carry the service-account flag.
	members, err := dir.AudienceMembers(ctx, group.ID)
	if err != nil {
		return nil, ErrIncompleteGroups
	}
	seen := make(map[uuid.UUID]bool)
	var out []uuid.UUID
	for _, m := range members {
		if seen[m.ID] || m.ID == uuid.Nil || m.ID == user.DeletedSubject || !m.Enabled ||
			m.ServiceAccount || m.Person.ServiceAccount || strings.HasPrefix(strings.ToLower(m.Username), serviceAccountPrefix) {
			continue
		}
		seen[m.ID] = true
		p, err := s.People.PrincipalFor(ctx, m.ID)
		if errors.Is(err, ErrForbidden) {
			continue
		}
		if err != nil || p.ID != m.ID.String() {
			return nil, ErrPrincipalUnavailable
		}
		if p.ServiceAccount || p.Product != "" || !slices.Contains(p.Groups, group.Path) {
			continue
		}
		// Principal paths alone cannot distinguish a recreated group or a
		// group with a slash in its name. Require the current direct ID.
		groups, err := s.Teams.dir.GroupsForUser(ctx, m.ID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, ErrPrincipalUnavailable
		}
		for _, g := range groups {
			if g.ID == group.ID && g.Path == group.Path && g.Name == group.Name {
				out = append(out, m.ID)
				break
			}
		}
	}
	slices.SortFunc(out, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	return out, nil
}

func (d *TeamDelegation) reportLeaderGroup(ctx context.Context, owner uuid.UUID, code string) (Group, error) {
	const role = "LIDERLER"
	path := "/UYELER/ARGE/" + code
	team, kind, ok := authz.TeamOf(path+"/"+role, d.policy.PrivilegedRoots, d.policy.LeaderSubgroups)
	if !ok || team != path || kind != role || d.dir == nil {
		return Group{}, ErrIncompleteGroups
	}
	children, err := d.dir.Subgroups(ctx, owner.String())
	if err != nil {
		return Group{}, ErrIncompleteGroups
	}
	var found Group
	for _, child := range children {
		if child.Name != role && child.Path != path+"/"+role {
			continue
		}
		id, err := uuid.Parse(child.ID)
		if found.ID != "" || child.Name != role || child.Path != path+"/"+role || err != nil || id == uuid.Nil || id.String() != child.ID {
			return Group{}, ErrIncompleteGroups
		}
		found = child
	}
	if found.ID == "" {
		return Group{}, nil
	}
	actual, chain, err := d.reportGroupChain(ctx, found.ID)
	if err != nil || len(chain) < 2 || actual.Name != role || actual.Path != found.Path ||
		chain[1].ID != owner.String() || chain[1].Path != path || !d.isTeam(chain[1]) {
		return Group{}, ErrIncompleteGroups
	}
	return actual, nil
}
