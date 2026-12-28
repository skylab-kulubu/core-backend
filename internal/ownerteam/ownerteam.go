// Package ownerteam is the rule for the Owner team a write gives a record:
// an Event, a certificate template, a template's team binding, a
// certificate font (docs/co-organizers.md "The Owner team"). A record's
// Owner team is a Team's code (authz.TeamOf), stored as its Group is named;
// no Owner team, or a Privileged root's name (YK, DK, ADMIN), is the club's
// own record. A Group under a Privileged root (BASKAN), a Leader group, an
// area or an unknown code is refused, as a Co-organizer team is.
package ownerteam

import (
	"errors"
	"strings"

	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// The reasons of an Error, the Co-organizer team reasons'
// (event.Organizers*).
const (
	InvalidCode    = "invalid_code"
	PrivilegedTeam = "privileged_team"
	UnknownTeam    = "unknown_team"
)

// Error refuses an Owner team: Reason says why.
type Error struct {
	Reason string
}

func (e *Error) Error() string { return "owner team: " + e.Reason }

// ErrUnavailable is a Group tree that cannot be read now: whether the code
// names a Team is not known, and a later try may pass (503).
var ErrUnavailable = errors.New("owner team: the Group tree cannot be read")

// Readable is the Group tree that tells a tree it cannot read from a code
// no Group holds (identity.TeamTree).
type Readable interface {
	Readable() bool
}

// Unreadable reports whether teams is known not to be readable now. A tree
// that cannot say is taken as read.
func Unreadable(teams authz.TeamTree) bool {
	r, ok := teams.(Readable)
	return ok && !r.Readable()
}

// Looker is the Group tree that answers a code from one read: its path, or
// that no one Group holds it, or that the tree could not be read
// (identity.TeamTree).
type Looker interface {
	LookUp(team string) (path string, found, read bool)
}

// LookUp is teams' answer for code from one read when it can give one, else
// TeamPath then Unreadable: the path of the one Group named code, found
// false when there is none, read false when the tree could not be read.
// Every check that tells "no such Team" from "cannot tell now" asks it, so
// a tree that fails between two reads is never taken as read.
func LookUp(teams authz.TeamTree, code string) (path string, found, read bool) {
	if l, ok := teams.(Looker); ok {
		return l.LookUp(code)
	}
	path, found = teams.TeamPath(code)
	return path, found, found || !Unreadable(teams)
}

// Rule checks Owner teams against a Group tree and the policy's Privileged
// roots and leader subgroups.
type Rule struct {
	Teams   authz.TeamTree
	Roots   []string
	Leaders []string
}

// New is the rule over teams and policy. A nil teams checks nothing beyond
// the club's names: the code is kept as given (a core no Keycloak backs).
func New(teams authz.TeamTree, policy authz.Policy) *Rule {
	return &Rule{Teams: teams, Roots: policy.PrivilegedRoots, Leaders: policy.LeaderSubgroups}
}

// Check answers the code to store for code, or why it is refused (*Error),
// or ErrUnavailable. Blanks around code do not count; "" is no Owner team.
func (r *Rule) Check(code string) (string, error) {
	code = strings.TrimSpace(code)
	if code == "" || r == nil {
		return code, nil
	}
	for _, root := range r.Roots {
		if label := authz.RootLabel(root); strings.EqualFold(label, code) {
			return label, nil
		}
	}
	if r.Teams == nil {
		return code, nil
	}
	if strings.Contains(code, "/") {
		return "", &Error{Reason: InvalidCode}
	}
	path, found, read := LookUp(r.Teams, code)
	if !read {
		return "", ErrUnavailable
	}
	if !found {
		return "", &Error{Reason: UnknownTeam}
	}
	if authz.PrivilegedRoot(r.Roots, path) != "" {
		return "", &Error{Reason: PrivilegedTeam}
	}
	team, role, ok := authz.TeamOf(path, r.Roots, r.Leaders)
	if !ok || role != "" || team != path {
		return "", &Error{Reason: UnknownTeam}
	}
	return path[strings.LastIndex(path, "/")+1:], nil
}

// Within reports whether the Team code is above or one of its Sub-teams, at
// any depth; no team is within none. Without a tree only above itself is.
func (r *Rule) Within(code, above string) (bool, error) {
	if code == "" || above == "" {
		return false, nil
	}
	if strings.EqualFold(code, above) {
		return true, nil
	}
	if r == nil || r.Teams == nil {
		return false, nil
	}
	path, found, read := LookUp(r.Teams, above)
	if !read {
		return false, ErrUnavailable
	}
	if !found {
		return false, nil
	}
	for _, sub := range r.Teams.SubTeams(path) {
		if strings.EqualFold(sub, code) {
			return true, nil
		}
	}
	if Unreadable(r.Teams) {
		return false, ErrUnavailable
	}
	return false, nil
}
