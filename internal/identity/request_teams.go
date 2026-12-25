package identity

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"golang.org/x/sync/errgroup"
)

// RequestTeam is a Team or Sub-team as an access request sees it
// (docs/access-requests.md).
type RequestTeam struct {
	Group       Group
	DisplayName LocalizedText
	// Listed: the Team is publicly listed: its own public_listing, or, when
	// it has none, the nearest Team above's that has one.
	Listed bool
	// Protected: the Team or a Group above it holds protected roles.
	Protected bool
}

// PublicListing is the Group's own public_listing: "true", "false", or ""
// when it has none and takes the nearest Team above's.
func PublicListing(g Group) string {
	switch listing := strings.ToLower(strings.TrimSpace(g.Attributes["public_listing"])); listing {
	case "", "true":
		return listing
	}
	return "false"
}

func groupsByPath(groups []Group) map[string]Group {
	out := make(map[string]Group, len(groups))
	for _, g := range groups {
		out[g.Path] = g
	}
	return out
}

// groupChain is the Group at path and every one above it, nearest first; nil
// when one is missing: the list was read while the tree changed.
func groupChain(byPath map[string]Group, path string) []Group {
	var out []Group
	for ; path != ""; path = path[:strings.LastIndexByte(path, '/')] {
		g, ok := byPath[path]
		if !ok {
			return nil
		}
		out = append(out, g)
	}
	return out
}

// listed reports whether the Team chain[0] is publicly listed (chain: it and
// the Groups above it, nearest first): its own public_listing, or, when it
// has none, the nearest Team above's that has one.
func (d *TeamDelegation) listed(chain []Group) bool {
	for _, g := range chain {
		if !d.isTeam(nodeOf(g, "")) {
			continue
		}
		if listing := PublicListing(g); listing != "" {
			return listing == "true"
		}
	}
	return false
}

// IsTeam reports whether g, by its own path, is a Team or a Sub-team.
func (d *TeamDelegation) IsTeam(g Group) bool { return d.isTeam(nodeOf(g, "")) }

// keptTargets answers the Groups of ids as target does, from the realm's
// Groups and their protection as core keeps them (TTL). One that is not there,
// or whose path the list does not hold, is left out.
func (d *TeamDelegation) keptTargets(ctx context.Context, ids []string) ([]authz.ManagedGroup, error) {
	groups, err := d.allGroups(ctx)
	if err != nil {
		return nil, err
	}
	byPath := groupsByPath(groups)
	var out []authz.ManagedGroup
	for _, g := range groups {
		if !slices.Contains(ids, g.ID) {
			continue
		}
		var nodes []authz.GroupNode
		var chain []string
		for _, above := range groupChain(byPath, g.Path) {
			if len(nodes) > 0 {
				nodes[len(nodes)-1].ParentID = above.ID
			}
			nodes, chain = append(nodes, nodeOf(above, "")), append(chain, above.ID)
		}
		if len(nodes) == 0 || !authz.ChainHolds(nodes[0], nodes[1:]) {
			continue
		}
		target := authz.ManagedGroup{Group: nodes[0], Ancestors: nodes[1:]}
		if target.Protected, err = d.protected(ctx, chain, false); err != nil {
			return nil, err
		}
		out = append(out, target)
	}
	return out, nil
}

// protectionReads is how many Groups' protection RequestTeams reads at once.
const protectionReads = 8

// RequestTeams is every Team and Sub-team by its Group id, from the realm's
// Groups and their protection as core keeps them (TTL). It fails closed as a
// write does: CodeProtectionUnverified while core cannot see protection. The
// result is shared; do not change it.
func (d *TeamDelegation) RequestTeams(ctx context.Context) (map[string]RequestTeam, error) {
	if d == nil {
		return nil, errNoDelegation
	}
	type answer struct {
		teams map[string]RequestTeam
		err   error
	}
	key := "request-teams@" + strconv.FormatUint(d.current(), 10)
	v, _, _ := d.flights.Do(key, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.options.Timeout)
		defer cancel()
		teams, err := d.readRequestTeams(ctx)
		return answer{teams, err}, nil
	})
	got := v.(answer)
	return got.teams, got.err
}

func (d *TeamDelegation) readRequestTeams(ctx context.Context) (map[string]RequestTeam, error) {
	if _, err := d.Canary(ctx); err != nil {
		return nil, err
	}
	groups, err := d.allGroups(ctx)
	if err != nil {
		return nil, err
	}
	byPath := groupsByPath(groups)
	out := map[string]RequestTeam{}
	var mu sync.Mutex
	reads, ctx := errgroup.WithContext(ctx)
	reads.SetLimit(protectionReads)
	for _, g := range groups {
		if g.ID == "" || strings.Contains(g.Name, "/") || !strings.HasSuffix(g.Path, "/"+g.Name) || !d.isTeam(nodeOf(g, "")) {
			continue
		}
		team := RequestTeam{Group: g, DisplayName: displayName(g)}
		var chain []string
		groups := groupChain(byPath, g.Path)
		for _, above := range groups {
			chain = append(chain, above.ID)
		}
		if chain == nil {
			continue
		}
		team.Listed = d.listed(groups)
		reads.Go(func() (err error) {
			if team.Protected, err = d.protected(ctx, chain, false); err != nil {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			out[g.ID] = team
			return nil
		})
	}
	if err := reads.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}
