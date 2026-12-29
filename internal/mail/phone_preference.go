package mail

import (
	"slices"

	"github.com/google/uuid"
)

// The preferences a notification's push follows beyond the Events'
// (docs/communication-preferences.md "Phone notifications"), as the
// communication preferences name them.
const (
	preferenceUpdates    = "updates"
	preferenceMembership = "membership"
	preferenceSecurity   = "security"
	// preferenceTeam is the Team's own switch. The caller, who knows the Team,
	// brings the channels it allows.
	preferenceTeam = "team"
	// noPush never goes to a phone.
	noPush = ""
)

// phonePreferences says of every other type and template key which preference
// its push follows, or that it has none. eventNotificationKinds has the
// Events'. It counts only while PhonePreferences is on; a new type is added to
// one of the two (TestEveryNotificationHasAPhonePreference).
var phonePreferences = map[string]string{
	// The person's memberships and permissions.
	DefaultTeamMembershipTemplateKey:  preferenceMembership,
	DefaultRoleMembershipTemplateKey:  preferenceMembership,
	DefaultGroupMembershipTemplateKey: preferenceMembership,
	AppRoleType:                       preferenceMembership,
	// Only the warning about the person's own term: ownTerm.
	DefaultManagementTermTemplateKey: preferenceMembership,

	SecurityAlertType: preferenceSecurity,
	// To the address the account no longer has.
	PrimaryEmailChangedType: noPush,

	// Beside the Event's own news.
	DefaultCertificateTemplateKey:      preferenceUpdates,
	DefaultAwardCertificateTemplateKey: preferenceUpdates,
	CertificateRevokedType:             preferenceUpdates,
	CompetitionEntryAddedType:          preferenceUpdates,
	CompetitionEntryRemovedType:        preferenceUpdates,

	TeamTaskAssignedType: preferenceTeam,
	TeamTaskReturnedType: preferenceTeam,
	TeamTaskReviewedType: preferenceTeam,
	TeamTaskDueSoonType:  preferenceTeam,
	TeamTaskChangedType:  preferenceTeam,
	// Of a Team's work only its tasks go to the phone.
	TeamMeetingReminderType:  noPush,
	TeamMeetingChangedType:   noPush,
	TeamMinutesPublishedType: noPush,
	TeamPollOpenedType:       noPush,
	TeamPollClosingType:      noPush,
	TeamNoticePostedType:     noPush,
	TeamWeeklyDigestType:     noPush,
	TeamStatusReminderType:   noPush,

	// Somebody else's change, told to those who watch over it.
	DefaultPrivilegeNoticeTemplateKey: noPush,
	// The inbox alone.
	GuestItemsLinkedType: noPush,
	// News waiting for approval, and the rest of its workflow.
	"news.review-requested":   noPush,
	"news.approval-requested": noPush,
	"news.reminder":           noPush,
	"news.decided":            noPush,
	"news.dropped":            noPush,
	"news.published":          noPush,
	"news.restricted-digest":  noPush,
	"news.sync-failing":       noPush,
	"news.sync-drift":         noPush,
	"news.mail-failed":        noPush,
	// Work that waits for whoever manages it.
	AccessReviewType:    noPush,
	ProblemReportedType: noPush,
	// E-mail and inbox, and no more.
	"app.problem-answered": noPush,
	// The yearly club membership.
	ClubMembershipRecordedType:  noPush,
	ClubMembershipCancelledType: noPush,
	ClubMembershipInviteType:    noPush,
	ClubMembershipRenewalType:   noPush,

	// Mails by address alone, no Notification.
	DefaultWelcomeTemplateKey:                  noPush,
	DefaultAccessRequestTemplateKey:            noPush,
	DefaultTeamInvitationTemplateKey:           noPush,
	DefaultTeamPageNoticeTemplateKey:           noPush,
	DefaultCertificateAutoFinalizedTemplateKey: noPush,
	DefaultAccountDeletionReceivedTemplateKey:  noPush,
	DefaultAccountDeletionCompletedTemplateKey: noPush,
	newsTemplate: noPush,
}

// phonePreference is the preference n's push follows; empty for none, for a
// Team's, whose channels n already carries, and for somebody without an
// account. The mail's kind says it where the
// template key, and with it the type, can be set.
func phonePreference(kind string, n Notification) string {
	if slices.ContainsFunc(n.Recipients, func(r NotificationRecipient) bool { return r.Sub == uuid.Nil }) {
		return noPush
	}
	typ := n.Type
	switch kind {
	case membershipLogKind(MembershipTeam):
		typ = DefaultTeamMembershipTemplateKey
	case membershipLogKind(MembershipRole):
		typ = DefaultRoleMembershipTemplateKey
	case membershipLogKind(MembershipGroup):
		typ = DefaultGroupMembershipTemplateKey
	case kindManagementTerm:
		if !ownTerm(n.Variables) {
			return noPush
		}
		typ = DefaultManagementTermTemplateKey
	case kindPrivilegeNotice:
		typ = DefaultPrivilegeNoticeTemplateKey
	case kindCertificate:
		typ = DefaultCertificateTemplateKey
	case kindAwardCertificate:
		typ = DefaultAwardCertificateTemplateKey
	}
	if preference := phonePreferences[typ]; preference != preferenceTeam {
		return preference
	}
	return noPush
}

// ownTerm reports whether a management term mail warns the person about their
// own term: the others name somebody else, or are lists.
func ownTerm(variables map[string]any) bool {
	return variables["Notice"] == "warning" && variables["Self"] == "yes"
}

// teamChannels are the channels a Team's notice of typ goes on, of those the
// person allows: push is the tasks' alone.
func teamChannels(typ string, allowed []string) []string {
	channels := append([]string{}, allowed...)
	if phonePreferences[typ] != preferenceTeam {
		channels = slices.DeleteFunc(channels, func(ch string) bool { return ch == "push" })
	}
	return channels
}

// withPush is the channels a caller set, with push when the preference allows
// it.
func withPush(set, allowed []string) []string {
	if !slices.Contains(allowed, "push") {
		return set
	}
	return append(slices.Clone(set), "push")
}
