package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/handlers"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/membership"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// membershipGroupsTimeout bounds the Keycloak read behind a person's own
// membership: the Account center waits for the answer, and without the read
// only the reminder is missing.
const membershipGroupsTimeout = 2 * time.Second

// clubMemberships serves the club memberships while policy has them on
// (docs/club-membership.md), nil otherwise. Without the accounts' verified
// addresses (Keycloak) a payment could be recorded beside the account of the
// person who paid, so on needs them. store is the one that queues the mails
// (prepareClubMembershipMails).
func clubMemberships(policy authz.Policy, store *membership.PostgresStore, az authz.Authorizer, recipients *commpref.Recipients, dir identity.GroupReader, audit teamaudit.Writer) (handlers.Memberships, error) {
	if !policy.ClubMembership {
		return nil, nil
	}
	if recipients == nil {
		return nil, fmt.Errorf("%s=on needs Keycloak", membership.ModeEnv)
	}
	return &membership.Service{
		Store: store, Authz: az, Audit: audit, Logf: log.Printf,
		Addresses: verifiedAddresses{recipients},
		Groups:    identity.NewOverageGroups(dir, identity.OverageOptions{Timeout: membershipGroupsTimeout}),

		PrivilegedRoots: policy.PrivilegedRoots, LeaderSubgroups: policy.LeaderSubgroups,
	}, nil
}

// verifiedAddresses is the recipient question's directory asked whose an
// address is, as the guest links ask it.
type verifiedAddresses struct{ recipients *commpref.Recipients }

func (a verifiedAddresses) Owner(ctx context.Context, address string) (uuid.UUID, bool, error) {
	v, held, err := a.recipients.VerifiedAddressOf(ctx, address)
	if err != nil || !held {
		return uuid.Nil, false, err
	}
	id, ok := v.Owner()
	return id, ok, nil
}

func (a verifiedAddresses) Of(ctx context.Context, accounts ...uuid.UUID) (map[uuid.UUID][]string, error) {
	return a.recipients.VerifiedAddressesOf(ctx, accounts...)
}
