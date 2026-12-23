package identity

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// ProblemReportTeamAccess checks only the owner Team's grant. TEAM_DELEGATION
// governs changing the setting, independently of who may open reports.
// The caller resolves ownerID from the app and verifies the stored owner.
func (d *TeamDelegation) ProblemReportTeamAccess(ctx context.Context, userID, ownerID uuid.UUID) (bool, error) {
	if d == nil {
		return false, errNoDelegation
	}
	if userID == uuid.Nil || ownerID == uuid.Nil {
		return false, nil
	}
	owner, chain, err := d.reportGroupChain(ctx, ownerID.String())
	if err != nil {
		return false, err
	}
	if !d.isTeam(chain[0]) || owner.Path != "/UYELER/ARGE/"+owner.Name {
		return false, nil
	}

	// Neither the workspace's cached attributes nor its cached memberships
	// may extend access after the setting narrows or a member leaves.
	groups, err := d.dir.GroupsForUser(ctx, userID)
	if err != nil {
		return false, err
	}
	members := ProblemReportAccessOf(owner.Attributes) == ProblemReportMembers
	for _, g := range groups {
		if g.ID == owner.ID && g.Path == owner.Path && members {
			return true, nil
		}
		if !strings.HasPrefix(g.Path, owner.Path+"/") {
			continue
		}
		team, role, ok := authz.TeamOf(g.Path, d.policy.PrivilegedRoots, d.policy.LeaderSubgroups)
		if !ok || (!members && (team != owner.Path || role == "")) {
			continue
		}

		// A path alone is ambiguous when a Group's name contains a slash.
		// Verify the direct membership's parent chain by id as well.
		actual, ancestry, err := d.reportGroupChain(ctx, g.ID)
		if err != nil {
			return false, err
		}
		if actual.Path != g.Path {
			continue
		}
		for _, parent := range ancestry[1:] {
			if parent.ID == owner.ID && parent.Path == owner.Path {
				return true, nil
			}
		}
	}
	return false, nil
}

// reportGroupChain verifies parent IDs and names using fresh reads. Group
// protection limits who may change the setting. A protected Team applies
// the same content rule as any other Team, even without role mapping reads.
func (d *TeamDelegation) reportGroupChain(ctx context.Context, id string) (Group, []authz.GroupNode, error) {
	var group Group
	var chain []authz.GroupNode
	for id != "" {
		if len(chain) > maxGroupDepth {
			return Group{}, nil, ErrIncompleteGroups
		}
		g, parent, err := d.reads.GroupNode(ctx, id)
		if err != nil {
			return Group{}, nil, err
		}
		if g.ID != id {
			return Group{}, nil, ErrIncompleteGroups
		}
		if len(chain) == 0 {
			group = g
		}
		chain = append(chain, nodeOf(g, parent))
		id = parent
	}
	if len(chain) == 0 || !authz.ChainHolds(chain[0], chain[1:]) {
		return Group{}, nil, ErrIncompleteGroups
	}
	return group, chain, nil
}
