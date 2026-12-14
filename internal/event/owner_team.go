package event

import (
	"fmt"
	"strings"

	"github.com/skylab-kulubu/core-backend/internal/authz"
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

// ownerTeam checks the Owner team a create, an Owner team change or a copy
// into another team gives an Event, as the Co-organizer teams are checked,
// and answers the code to store:
//   - none is no Owner team (the club's own Event);
//   - a Privileged root's name (YK, DK, ADMIN) is the club's own Event, as
//     the organizer names it, in the root's spelling;
//   - a Group under a Privileged root (BASKAN) is refused
//     (OrganizersPrivilegedTeam);
//   - else it is a Team's code (authz.TeamOf), in its Group's spelling: a
//     Leader group, an area, a Group outside the members' tree, a code no
//     Group or two Groups hold, or a tree that cannot be read is refused
//     (OrganizersUnknownTeam), a path (OrganizersInvalidCode).
//
// Without a tree (s.teams nil: a service no Keycloak backs) the code is
// stored as given, as before the check. An Event's stored Owner team is
// never checked again: an Event of a Group the rule refuses now stays
// readable and editable while its Owner team does not change.
func (s *service) ownerTeam(code string) (string, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return "", nil
	}
	for _, root := range s.policy.PrivilegedRoots {
		if label := authz.RootLabel(root); strings.EqualFold(label, code) {
			return label, nil
		}
	}
	if s.teams == nil {
		return code, nil
	}
	if strings.Contains(code, "/") {
		return "", &OwnerTeamError{Reason: OrganizersInvalidCode}
	}
	path, ok := s.teams.TeamPath(code)
	if !ok {
		return "", &OwnerTeamError{Reason: OrganizersUnknownTeam}
	}
	if authz.PrivilegedRoot(s.policy.PrivilegedRoots, path) != "" {
		return "", &OwnerTeamError{Reason: OrganizersPrivilegedTeam}
	}
	team, role, ok := authz.TeamOf(path, s.policy.PrivilegedRoots, s.policy.LeaderSubgroups)
	if !ok || role != "" || team != path {
		return "", &OwnerTeamError{Reason: OrganizersUnknownTeam}
	}
	return path[strings.LastIndex(path, "/")+1:], nil
}
