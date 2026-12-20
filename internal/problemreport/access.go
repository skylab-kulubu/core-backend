package problemreport

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// Access is scoped to one app or one stored report. A reporter's own
// read never grants access to the team's list.
type Access struct {
	Read   bool
	Manage bool
}

type PrincipalSource interface {
	PrincipalFor(context.Context, uuid.UUID) (authz.Principal, error)
}

type TeamAccessSource interface {
	ProblemReportTeamAccess(ctx context.Context, userID, ownerID uuid.UUID) (bool, error)
}

// ownerPaths answers from the register alone whether app is configured
// and where its owner Team is. With it, YK, ADMIN, DK and people with no
// membership at or below that path are decided without a directory read.
type ownerPaths interface {
	ProblemReportOwnerPath(app string) (string, bool)
}

var _ ownerPaths = (*identity.ProblemReportApps)(nil)

type Authorizer struct {
	owners Owners
	people PrincipalSource
	teams  TeamAccessSource
	policy authz.Policy
}

func NewAuthorizer(owners Owners, people PrincipalSource, teams TeamAccessSource, policy authz.Policy) *Authorizer {
	return &Authorizer{owners: owners, people: people, teams: teams, policy: policy}
}

// AppAccess answers the panel's capabilities for this app. A specific
// record always needs RecordAccess, including for private attachments.
func (a *Authorizer) AppAccess(ctx context.Context, p authz.Principal, app string) (Access, error) {
	access, _, err := a.access(ctx, p, app, nil, uuid.Nil)
	return access, err
}

// RecordAccess takes app, ownerID and reporterID from the stored record.
// A reassignment of the app never gives the new Team the old reports.
// YK, ADMIN and DK keep their access whichever Team owned the report.
func (a *Authorizer) RecordAccess(ctx context.Context, p authz.Principal, app string, ownerID, reporterID uuid.UUID) (Access, error) {
	access, _, err := a.access(ctx, p, app, &ownerID, reporterID)
	return access, err
}

// access also returns the reports the grant covers: the current owner
// Team's for Team access, every owner's of the app for YK, ADMIN and DK.
func (a *Authorizer) access(ctx context.Context, p authz.Principal, app string, storedOwner *uuid.UUID, reporterID uuid.UUID) (Access, teamScope, error) {
	scope := teamScope{app: app}
	id, err := personID(p)
	if err != nil {
		return Access{}, scope, err
	}
	if a.people == nil {
		return Access{}, scope, ErrUnavailable
	}
	current, err := a.people.PrincipalFor(ctx, id)
	if errors.Is(err, identity.ErrForbidden) {
		return Access{}, scope, ErrForbidden
	}
	if err != nil {
		return Access{}, scope, ErrUnavailable
	}
	if fresh, err := personID(current); err != nil || fresh != id {
		return Access{}, scope, ErrForbidden
	}

	// Only the verified reporter's own read is independent of the
	// Team directory. No lookup failure may grant a Team permission.
	own := Access{Read: id == reporterID}
	fallback := func(err error) (Access, teamScope, error) {
		if own.Read {
			return own, scope, nil
		}
		return Access{}, scope, err
	}
	if a.owners == nil {
		return fallback(ErrUnavailable)
	}
	privileged, isPrivileged := a.privileged(current)
	if register, ok := a.owners.(ownerPaths); ok {
		path, known := register.ProblemReportOwnerPath(app)
		if !known {
			return fallback(ErrAppUnknown)
		}
		if isPrivileged {
			scope.everyOwner = true
			return privileged, scope, nil
		}
		// Team access needs a current membership at or below the owner's
		// path. ProblemReportTeamAccess still verifies it by id.
		if !slices.ContainsFunc(current.Groups, func(g string) bool { return g == path || strings.HasPrefix(g, path+"/") }) {
			return own, scope, nil
		}
	}
	owner, err := a.owners.ProblemReportOwner(ctx, app)
	if err != nil {
		return fallback(ErrUnavailable)
	}
	if owner == uuid.Nil {
		return fallback(ErrAppUnknown)
	}
	if isPrivileged {
		scope.everyOwner = true
		return privileged, scope, nil
	}
	if storedOwner != nil && *storedOwner != owner {
		return own, scope, nil
	}
	if a.teams == nil {
		return fallback(ErrUnavailable)
	}
	allowed, err := a.teams.ProblemReportTeamAccess(ctx, id, owner)
	if err != nil {
		return fallback(ErrUnavailable)
	}
	scope.team = owner
	return Access{Read: allowed || own.Read, Manage: allowed}, scope, nil
}

// privileged decides from the verified memberships alone. A YK/ADMIN
// membership takes precedence over DK, as in authz.readerOnly. DK with
// just a Team role remains read-only. A groups:manage grant alone says
// nothing about private reports.
func (a *Authorizer) privileged(current authz.Principal) (Access, bool) {
	reader := false
	for _, path := range current.Groups {
		root := authz.PrivilegedRoot(a.policy.PrivilegedRoots, path)
		switch authz.RootLabel(root) {
		case "YK", "ADMIN":
			if authz.PrivilegedRoot(a.policy.PrivilegedReaderRoots, path) == "" {
				return Access{Read: true, Manage: true}, true
			}
			reader = true
		case "DK":
			reader = true
		}
	}
	return Access{Read: reader}, reader
}
