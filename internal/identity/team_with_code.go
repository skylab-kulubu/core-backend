package identity

import (
	"context"
	"strings"
)

// TeamWithCode is the Group id of the Team or Sub-team whose code (its
// Group's name) is code, case aside, from the realm's Groups as core keeps
// them (TTL); of several, the one nearest the root. ErrNotFound when no Team
// has it: it was closed, or the code names an area.
func (d *TeamDelegation) TeamWithCode(ctx context.Context, code string) (string, error) {
	if d == nil {
		return "", errNoDelegation
	}
	groups, err := d.allGroups(ctx)
	if err != nil {
		return "", err
	}
	var found Group
	for _, g := range groups {
		if g.ID == "" || !strings.EqualFold(g.Name, code) || !strings.HasSuffix(g.Path, "/"+g.Name) || !d.isTeam(nodeOf(g, "")) {
			continue
		}
		if found.ID == "" || strings.Count(g.Path, "/") < strings.Count(found.Path, "/") ||
			strings.Count(g.Path, "/") == strings.Count(found.Path, "/") && g.Path < found.Path {
			found = g
		}
	}
	if found.ID == "" {
		return "", ErrNotFound
	}
	return found.ID, nil
}
