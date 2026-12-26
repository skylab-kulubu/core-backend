package main

import (
	"context"
	"slices"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/handlers"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/membership"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// clubMembershipRenewalsOn reads CLUB_MEMBERSHIP_RENEWAL_MAIL
// (docs/club-membership.md "The renewal mail"): on, whoever manages the
// memberships may send the mail that asks last year's members to renew; unset
// or off, or while the memberships themselves are off (CLUB_MEMBERSHIP),
// nobody can. Nothing is sent by turning it on.
func clubMembershipRenewalsOn(getenv func(string) string) (bool, error) {
	memberships, err := membership.EnabledFromEnv(getenv)
	if err != nil {
		return false, err
	}
	renewals, err := onOff(getenv, "CLUB_MEMBERSHIP_RENEWAL_MAIL")
	return memberships && renewals, err
}

// prepareClubMembershipRenewals registers the sender of the renewal mail and
// answers what its routes serve: nil while it is off, and then what still
// waits is settled unsent.
func prepareClubMembershipRenewals(on bool, store *membership.PostgresStore, az authz.Authorizer, audit teamaudit.Writer, recipients *commpref.Recipients,
	sky *mail.SkyNotify, deliverers map[mailoutbox.Kind]mailoutbox.Deliverer, logf func(string, ...any)) handlers.ClubMembershipRenewals {
	if on && (sky == nil || !recipients.Enabled()) {
		logf("club membership renewal mail: OFF, it needs SkyNotify, Keycloak and the communication preferences")
		on = false
	}
	if !on {
		deliverers[mailoutbox.KindClubMembershipRenewal] = noNotices{}
		return nil
	}
	renewals := &membership.Renewals{Store: store, Authz: az, Audit: audit, Readers: announcementReaders{recipients},
		Addresses: verifiedAddresses{recipients}, Mail: sky, Logf: logf}
	deliverers[mailoutbox.KindClubMembershipRenewal] = renewals
	logf("club membership renewal mail: on (CLUB_MEMBERSHIP_RENEWAL_MAIL)")
	return renewals
}

// announcementReaders is the recipient question asked for the club's
// announcements: whose an address is, and who turned them off.
type announcementReaders struct{ recipients *commpref.Recipients }

func (a announcementReaders) Accounts(ctx context.Context, accounts []uuid.UUID) (map[uuid.UUID]membership.Reader, error) {
	return readersOf(ctx, a.recipients, accounts, func(id uuid.UUID) commpref.RecipientQuery { return commpref.RecipientQuery{Sub: id} })
}

func (a announcementReaders) Addresses(ctx context.Context, addresses []string) (map[string]membership.Reader, error) {
	return readersOf(ctx, a.recipients, addresses, func(address string) commpref.RecipientQuery { return commpref.RecipientQuery{Email: address} })
}

func readersOf[K comparable](ctx context.Context, recipients *commpref.Recipients, keys []K, query func(K) commpref.RecipientQuery) (map[K]membership.Reader, error) {
	out := make(map[K]membership.Reader, len(keys))
	for chunk := range slices.Chunk(keys, commpref.MaxRecipients) {
		queries := make([]commpref.RecipientQuery, len(chunk))
		for i, key := range chunk {
			queries[i] = query(key)
		}
		decisions, err := recipients.Resolve(ctx, commpref.ChannelEmail, commpref.Club(commpref.KindAnnouncement), queries)
		if err != nil {
			return nil, err
		}
		for i, d := range decisions {
			out[chunk[i]] = membership.Reader{
				Account: d.Sub, Taken: d.Unproven || d.Reason == commpref.RecipientAmbiguous,
				Allowed: d.Allowed, OptedOut: d.Reason == commpref.RecipientOptedOut,
				UnsubscribeURL: d.UnsubscribeURL, TurnedOnAt: d.TurnedOnAt,
			}
		}
	}
	return out, nil
}
