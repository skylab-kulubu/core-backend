package mail

// The Notification types (and e-mail template keys) of a person's yearly club
// membership (docs/club-membership.md "Mails"). ClubMembershipInviteType goes
// by address alone, to a member without an account; ClubMembershipCancelledType
// goes to them by address too.
const (
	ClubMembershipRecordedType  = "club.membership-recorded"
	ClubMembershipInviteType    = "club.membership-invite"
	ClubMembershipCancelledType = "club.membership-cancelled"
)
