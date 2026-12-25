package mail

import (
	"context"
	"net/http"

	"github.com/google/uuid"
)

// The Notification types (and e-mail template keys) of a person's yearly club
// membership (docs/club-membership.md "Mails"). ClubMembershipInviteType goes
// by address alone, to a member without an account; ClubMembershipCancelledType
// goes to them by address too.
const (
	ClubMembershipRecordedType  = "club.membership-recorded"
	ClubMembershipInviteType    = "club.membership-invite"
	ClubMembershipCancelledType = "club.membership-cancelled"
	// ClubMembershipRenewalType asks a member of last year to renew. It is an
	// announcement: whoever turned those off does not get it.
	ClubMembershipRenewalType = "club.membership-renewal"
)

const kindClubMembershipRenewal = "club_membership_renewal"

// ClubMembershipRenewal sends to the renewal mail under key, the same for
// every mail of one person's year: to an account with the link and addresses
// it needs, or to an address alone, whose mail carries SkyNotify's own link.
func (s *SkyNotify) ClubMembershipRenewal(ctx context.Context, key string, to NotificationRecipient, vars map[string]any) error {
	if s.noBaseURL() || s.Tokens == nil {
		return ErrTemplateUnconfigured
	}
	if key == "" || (to.Sub == uuid.Nil) == (to.Email == "") {
		return &SendError{Status: http.StatusBadRequest}
	}
	to.AllowedChannels = &[]string{"email"}
	return s.notify(ctx, kindClubMembershipRenewal, key, Notification{
		Type: ClubMembershipRenewalType, Recipients: []NotificationRecipient{to}, Variables: vars,
	})
}
