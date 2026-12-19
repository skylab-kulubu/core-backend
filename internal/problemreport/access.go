package problemreport

import (
	"context"
	"errors"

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
	return a.access(ctx, p, app, nil, uuid.Nil)
}

// RecordAccess takes app, ownerID and reporterID from the stored record.
// A reassignment of the app never gives the new Team the old reports.
func (a *Authorizer) RecordAccess(ctx context.Context, p authz.Principal, app string, ownerID, reporterID uuid.UUID) (Access, error) {
	return a.access(ctx, p, app, &ownerID, reporterID)
}

func (a *Authorizer) access(ctx context.Context, p authz.Principal, app string, storedOwner *uuid.UUID, reporterID uuid.UUID) (Access, error) {
	id, err := personID(p)
	if err != nil {
		return Access{}, err
	}
	if a.people == nil {
		return Access{}, ErrUnavailable
	}
	current, err := a.people.PrincipalFor(ctx, id)
	if errors.Is(err, identity.ErrForbidden) {
		return Access{}, ErrForbidden
	}
	if err != nil {
		return Access{}, ErrUnavailable
	}
	if fresh, err := personID(current); err != nil || fresh != id {
		return Access{}, ErrForbidden
	}

	// Only the verified reporter's own read is independent of the
	// Team directory. No lookup failure may grant a Team permission.
	own := Access{Read: id == reporterID}
	fallback := func(err error) (Access, error) {
		if own.Read {
			return own, nil
		}
		return Access{}, err
	}
	if a.owners == nil {
		return fallback(ErrUnavailable)
	}
	owner, err := a.owners.ProblemReportOwner(ctx, app)
	if err != nil {
		return fallback(ErrUnavailable)
	}
	if owner == uuid.Nil {
		return fallback(ErrAppUnknown)
	}
	if storedOwner != nil && *storedOwner != owner {
		return own, nil
	}

	// A verified YK/ADMIN membership takes precedence over DK, as in
	// authz.readerOnly. DK with just a Team role remains read-only. A
	// groups:manage grant alone says nothing about private reports.
	reader := false
	for _, path := range current.Groups {
		root := authz.PrivilegedRoot(a.policy.PrivilegedRoots, path)
		switch authz.RootLabel(root) {
		case "YK", "ADMIN":
			if authz.PrivilegedRoot(a.policy.PrivilegedReaderRoots, path) == "" {
				return Access{Read: true, Manage: true}, nil
			}
			reader = true
		case "DK":
			reader = true
		}
	}
	if reader {
		return Access{Read: true}, nil
	}
	if a.teams == nil {
		return fallback(ErrUnavailable)
	}
	allowed, err := a.teams.ProblemReportTeamAccess(ctx, id, owner)
	if err != nil {
		return fallback(ErrUnavailable)
	}
	return Access{Read: allowed || own.Read, Manage: allowed}, nil
}
