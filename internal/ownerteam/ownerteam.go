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
	path, ok := r.Teams.TeamPath(code)
	if !ok {
		if Unreadable(r.Teams) {
			return "", ErrUnavailable
		}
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
