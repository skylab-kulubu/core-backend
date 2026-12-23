package identity

import (
	"context"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"
)

// RequestTeam is a Team or Sub-team as an access request sees it
// (docs/access-requests.md).
type RequestTeam struct {
	Group       Group
	DisplayName LocalizedText
	// Listed: the Team, or one above it, is publicly listed.
	Listed bool
	// Protected: the Team or a Group above it holds protected roles.
	Protected bool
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
	byPath := make(map[string]Group, len(groups))
	for _, g := range groups {
		byPath[g.Path] = g
	}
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
		for path := g.Path; path != ""; path = path[:strings.LastIndexByte(path, '/')] {
			above, ok := byPath[path]
			if !ok {
				// The list was read while the tree changed.
				chain = nil
				break
			}
			chain = append(chain, above.ID)
			team.Listed = team.Listed || attrTrue(above.Attributes, "public_listing") && d.isTeam(nodeOf(above, ""))
		}
		if chain == nil {
			continue
		}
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
