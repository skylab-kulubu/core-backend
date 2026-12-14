package event

import (
	"errors"
	"fmt"

	"github.com/skylab-kulubu/core-backend/internal/ownerteam"
)

// OwnerTeamError refuses the Owner team a write gives an Event: Reason is
// one of the Co-organizer team reasons (OrganizersInvalidCode,
// OrganizersPrivilegedTeam, OrganizersUnknownTeam). It is an ErrInvalid.
type OwnerTeamError struct {
	Reason string
}

func (e *OwnerTeamError) Error() string {
	return fmt.Sprintf("event: owner team: %s", e.Reason)
}

func (e *OwnerTeamError) Unwrap() error { return ErrInvalid }

// ErrTeamsUnavailable is a Group tree that cannot be read now: an Owner or
// Co-organizer team cannot be checked, and a later try may pass (503
// directory_unavailable). It is ownerteam.ErrUnavailable.
var ErrTeamsUnavailable = fmt.Errorf("event: %w", ownerteam.ErrUnavailable)

// ownerTeam checks the Owner team a create, an Owner team change or a copy
// gives an Event, by the Owner team rule (ownerteam: the one the
// certificate templates, bindings and fonts follow too), and answers the
// code to store:
//   - none is no Owner team (the club's own Event);
//   - a Privileged root's name (YK, DK, ADMIN) is the club's own Event, as
//     the organizer names it, in the root's spelling;
//   - a Group under a Privileged root (BASKAN) is refused
//     (OrganizersPrivilegedTeam);
//   - else it is a Team's code (authz.TeamOf), in its Group's spelling: a
//     Leader group, an area, a Group outside the members' tree, or a code
//     no Group or two Groups hold is refused (OrganizersUnknownTeam), a path
//     (OrganizersInvalidCode); a tree that cannot be read is
//     ErrTeamsUnavailable.
//
// Without a tree (s.teams nil: a service no Keycloak backs) the code is
// stored as given, as before the check. An Event's stored Owner team is
// never checked again: an Event of a Group the rule refuses now stays
// readable and editable while its Owner team does not change.
func (s *service) ownerTeam(code string) (string, error) {
	stored, err := ownerteam.New(s.teams, s.policy).Check(code)
	var refused *ownerteam.Error
	switch {
	case errors.As(err, &refused):
		return "", &OwnerTeamError{Reason: refused.Reason}
	case errors.Is(err, ownerteam.ErrUnavailable):
		return "", ErrTeamsUnavailable
	}
	return stored, err
}
