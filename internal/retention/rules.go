package retention

import (
	"slices"
	"strings"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/shorturl"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

const day = 24 * time.Hour

// Retention periods of core's rules (ADR-0062). They are code, not
// configuration: the policy text names them, and a change is a new rule
// version.
const (
	// GuestPhonePeriod: a guest's phone, the Event's end + 90 days, consent
	// or not.
	GuestPhonePeriod = 90 * day
	// GuestIdentityPeriod: a guest's name and address (with their
	// certificate's address), the person's latest Event's end + 2 years
	// (an Event without a date: the Ticket's registration), unless they hold
	// an active invitation consent.
	GuestIdentityPeriod = 2 * 365 * day
	// DoorStaffPeriod: an Event's door staff, its end + 90 days.
	DoorStaffPeriod = 90 * day
	// HitPersonalFieldsPeriod: a short-link click's address, user agent,
	// account and full referer, one year; the row stays.
	HitPersonalFieldsPeriod = 365 * day
	// ReadLinkIPPeriod: the address of an open of a private Media's read
	// link, one year; the record stays three (ReadLinkRecordRetention).
	ReadLinkIPPeriod = 365 * day
	// TeamAuditPeriod: a row of the Team audit record, three years
	// (docs/team-audit.md); the row goes.
	TeamAuditPeriod = teamaudit.Retention
	// FeedbackInvitePeriod: a feedback invite, 90 days after it was sent
	// (docs/event-feedback.md); the row goes, its target's counts stay.
	FeedbackInvitePeriod = 90 * day
	// FeedbackMailPeriod: a feedback mail of the queue (which Ticket was
	// mailed which feedback form), 90 days after it was done with
	// (or queued, when it never was), as the invites; the row goes with its
	// items.
	FeedbackMailPeriod = 90 * day
	// TrackingChangesPeriod: a row of the tracking preference's audit trail
	// (communication_tracking_changes, docs/communication-preferences.md),
	// three years after the change; the row goes, the preference stays.
	TrackingChangesPeriod = 3 * 365 * day
	// SubjectRequestPeriod: a KVKK md. 11 data subject request
	// (docs/subject-requests.md), three years after it was answered or
	// rejected; the row goes with its trail. An open request stays.
	SubjectRequestPeriod = 3 * 365 * day
	// AccessReviewItemPeriod: an access review's items (who was reviewed,
	// the answer and the reviewer), 30 days after it closed: long enough to
	// see a wrong answer and put it right. The review's row and its counts,
	// which name nobody, stay.
	AccessReviewItemPeriod = 30 * day
	// ManagementTermPeriod: a management membership term (YK, DK, a Team's
	// Leaders; docs/management-membership-terms.md), three years after the
	// membership ended (ended_at). An open term, expired
	// or not, stays: its holder is still in the Group.
	ManagementTermPeriod = 3 * 365 * day
	// EventChangeNoticePeriod: a record of an editor's answer to "tell the
	// Ticket holders?" (event_change_notice_choices,
	// docs/event-updated-notification.md#the-editors-choice), three years
	// after it was given, as the Team audit record.
	EventChangeNoticePeriod = 3 * 365 * day
	// CoOrganizerPeoplePeriod: an Event's Co-organizer people
	// (event_co_organizers' person rows, docs/co-organizers.md), its end +
	// 90 days, as its door staff. Their rights end 30 days after the Event
	// (event.CoOrganizerPersonGrace), before the row goes; a team row lives
	// with the Event.
	CoOrganizerPeoplePeriod = 90 * day
	// CompetitionStaffPeriod: a Competition's staff, taken back or not
	// (competition_staff, docs/competitions.md "Staff"), its Event's end +
	// 90 days, as the Event's Co-organizer people, whose rights end with
	// theirs.
	CompetitionStaffPeriod = CoOrganizerPeoplePeriod
	// CompetitionSubmissionPeriod: what an Entrant handed in for a Stage
	// (competition_submission_versions, competition_submission_files,
	// docs/competition-submissions.md "Retention"), the Event's end + a year
	// (ADR-0062). An award winner's last version is the Club archive's.
	CompetitionSubmissionPeriod = 365 * day
	// CompetitionPredictionPeriod: a file of predictions an Entrant sent for a
	// Stage and who sent it (competition_predictions,
	// docs/competition-predictions.md "Retention"), the Event's end + 90 days.
	CompetitionPredictionPeriod = 90 * day
	// CompetitionFlagAttemptPeriod: when an Entrant tried a flag on a task and
	// whether it was right (competition_flag_attempts,
	// docs/competition-flags.md "Retention"), the Event's end + 90 days.
	CompetitionFlagAttemptPeriod = 90 * day
	// FormRespondentPeriod: an Unticketed respondent (event_form_respondents,
	// docs/form-respondents.md), the Event's end + 2 years, as a guest's
	// identity (an Event without a date: the row's created_at).
	FormRespondentPeriod = GuestIdentityPeriod
	// DoorUndoPeriod: a door mark taken back (door_undos,
	// docs/venue-entry.md "Taking back"), three years after it was taken
	// back, as the Team audit record: it records an operator's action at the
	// door.
	DoorUndoPeriod = 3 * 365 * day
	// TeamAbsenceNoticePeriod: a member's absence notice before a team
	// meeting (team_absence_notices, docs/team-workspace.md), 30 days after
	// the meeting (ADR 0096, ADR-0062);
	// the row goes, the attendance it made stays.
	TeamAbsenceNoticePeriod = 30 * day
	// TeamAttendanceChangePeriod: a manager's change of a team meeting's
	// attendance row (team_meeting_attendance_changes), a year after it.
	TeamAttendanceChangePeriod = 365 * day
	// TeamAttendancePeopleSlack: a person's team meeting attendance loses
	// the person once two Seasons after the meeting's have ended (ADR 0096);
	// the rule's cutoff is a day past that Season's last day.
	TeamAttendancePeopleSlack = day
	// TeamCheckinFailurePeriod: a wrong team meeting code a person entered
	// (team_checkin_failures), a day after it. The check-in counts the last
	// ten minutes; the workspace job deletes the rows an hour old while the
	// workspace is open, this rule whatever TEAM_WORKSPACE says.
	TeamCheckinFailurePeriod = day
	// TeamActionItemRequestPeriod: the record of a request that made an
	// action item (team_action_item_requests: digests of its Idempotency-Key
	// and body), 30 days after it; a key sent again later makes a new item.
	TeamActionItemRequestPeriod = 30 * day
	// TeamTaskFilePeriod: a team task submission's files, links and text
	// (team_task_submission_files, team_task_submissions), a year after
	// the task's Season ended (ADR 0096; a task without a Season,
	// a year after its due). The version, its time and its lateness stay.
	TeamTaskFilePeriod = 365 * day
	// TeamTaskPeopleSlack: a person's task assignment loses the person, and
	// the conversation under it and the task's named people go, once two
	// Seasons after the task's have ended (ADR 0096); the cutoff
	// is a day past that Season's last day, as for the attendance.
	TeamTaskPeopleSlack = day
	// TeamPollVotePeriod: a vote in a Team's poll (team_poll_votes), 30 days
	// after the poll closed; the counts were written at the close
	// and stay.
	TeamPollVotePeriod = 30 * day
	// TeamResourceFilePeriod: a file in a Team's resource library
	// (team_resources), a year after the Season it was added in ended (one
	// added outside a Season, a year after it was added); the resource stays.
	TeamResourceFilePeriod = 365 * day
	// TeamModuleProgressSlack: a completed course module
	// (team_module_progress) loses the person once two Seasons that began
	// after it have ended; the cutoff is a day past the second's last day,
	// as for the attendance.
	TeamModuleProgressSlack = day
	// TeamStatusUpdatePeriod: how a Team stood, as its Leader wrote it
	// (team_status_updates), three years after it.
	TeamStatusUpdatePeriod = 3 * 365 * day
	// TeamNoticePeriod: a Team's archived notice (team_notices), a year
	// after it was archived.
	TeamNoticePeriod = 365 * day
	// NewsMailPeriod: a News e-mail's record, who asked for it and who approved
	// it included, as the News's audit events (docs/news-workflow.md "E-mail").
	NewsMailPeriod = 3 * 365 * day
	// NewsTrashPeriod: a News in the trash, never published.
	NewsTrashPeriod = 30 * day
	// NewsUnpublishedPeriod: a version sent for a decision and never
	// published, from its last change.
	NewsUnpublishedPeriod = 365 * day
	// NewsAuditPeriod: a News's audit events, the publisher's included.
	NewsAuditPeriod = 3 * 365 * day
	// NewsPinPeriod: a pin on a Team's site, from its end.
	NewsPinPeriod = 30 * day
	// ProblemReportPeriod runs from submission, even for open reports.
	ProblemReportPeriod = 365 * day
	// EventMessagePeriod runs from submission, including withdrawn messages.
	EventMessagePeriod = 365 * day
	// TeamInvitationPeriod: a team invitation (team_invitations,
	// docs/team-invitations.md), 90 days after it was accepted, declined,
	// revoked, voided or its last day passed. Its address went with that
	// ending; a waiting one stays until its last day.
	TeamInvitationPeriod = 90 * day
	// TeamInvitationCountPeriod: how many invitations an address got on a
	// day (team_invitation_address_counts, its SHA-256), 30 days after it:
	// the limit looks no further back.
	TeamInvitationCountPeriod = 30 * day
	// AccessRequestPeriod: a request to join a Team (access_requests,
	// docs/access-requests.md), a year after it was approved, denied,
	// cancelled, voided or its last day passed. Its justification went with
	// that ending.
	AccessRequestPeriod = 365 * day
	// CompetitionResultNamePeriod: a guest's name in a published competition
	// result (competition_result_rows, competition_result_members), once their Ticket has lost its
	// identity (GuestIdentityPeriod): the same run, for a result published
	// at least a day before.
	CompetitionResultNamePeriod = day
	// ClubMembershipCancelledPersonPeriod: the name and address of a cancelled
	// club membership that was never linked to an account (club_memberships,
	// docs/club-membership.md), 90 days after it was cancelled; the payment
	// stays.
	ClubMembershipCancelledPersonPeriod = 90 * day
)

// Schema is what a run reads from the database before it builds the rules.
type Schema struct {
	// ContactConsents is true when contact_consents exists (migration
	// 20261005100000): the consent rules run, and guest_identity keeps the
	// guests who hold an active invitation consent. A database from before
	// it has no consents, and runs the other rules.
	ContactConsents bool
}

// everySchema builds every rule there can be: for the names a run may be
// limited to, and the metrics' lookups, whatever the database holds.
var everySchema = Schema{ContactConsents: true}

// Rules are every rule of the sweep, in the order a run takes them. A rule
// is added here and nowhere else; its record, metrics and alarm follow.
func Rules(c Config, s Schema) []Rule {
	rules := append(sweepRules(s), consentRules(s)...)
	rules = append(rules, teamAuditRules()...)
	rules = append(rules, feedbackRules()...)
	rules = append(rules, trackingRules()...)
	rules = append(rules, subjectRequestRules()...)
	rules = append(rules, managementTermRules()...)
	rules = append(rules, eventChangeNoticeRules()...)
	rules = append(rules, coOrganizerPeopleRules()...)
	rules = append(rules, formRespondentRules()...)
	rules = append(rules, linkedGuestRules()...)
	rules = append(rules, doorUndoRules()...)
	rules = append(rules, teamWorkspaceRules()...)
	rules = append(rules, teamTaskRules()...)
	rules = append(rules, teamPollRules()...)
	rules = append(rules, teamLearningRules()...)
	rules = append(rules, teamStatusRules()...)
	rules = append(rules, problemReportRules()...)
	rules = append(rules, eventMessageRules()...)
	rules = append(rules, teamInvitationRules()...)
	rules = append(rules, accessReviewRules()...)
	rules = append(rules, accessRequestRules()...)
	rules = append(rules, newsMailRules()...)
	rules = append(rules, competitionResultRules()...)
	rules = append(rules, teamNoticeRules()...)
	rules = append(rules, competitionStaffRules()...)
	rules = append(rules, newsRules(c)...)
	rules = append(rules, clubMembershipRule(c))
	rules = append(rules, competitionSubmissionRules()...)
	rules = append(rules, competitionJudgingRules()...)
	rules = append(rules, competitionPredictionRules()...)
	rules = append(rules, competitionFlagRules()...)
	return append(rules, auditRules(c)...)
}

// eventEndSQL is when the Event e ended, the anchor of "Event + N"
// (ADR-0062): its end date, else its last day's end, else its start. NULL
// when it has none of them: a row anchored on it is counted, never changed.
func eventEndSQL(e string) string {
	return `COALESCE(` + e + `.end_date, (SELECT max(rd.end_date) FROM event_days rd WHERE rd.event_id = ` + e + `.id), ` + e + `.start_date)`
}

// eventEndsSQL is every Event with when it ended, as (id, ended).
var eventEndsSQL = `(SELECT ee.id, ` + eventEndSQL("ee") + ` AS ended FROM events ee)`

// ticketEventEndSQL is when the Event of Ticket t ended.
var ticketEventEndSQL = `(SELECT ` + eventEndSQL("te") + ` FROM events te WHERE te.id = t.event_id)`

// guestTicketSQL: a guest's Ticket. Guest data is what a Ticket without an
// owner holds, the rule account erasure follows too.
const guestTicketSQL = `t.owner_id IS NULL`

// guestPhoneTicketSQL: a Ticket that holds a guest's phone: a GUEST Ticket,
// with an owner or not. A guest Ticket linked to the account its address is
// (docs/guest-account-links.md) keeps its name and e-mail as the account's
// data, but its phone was asked for the Event alone and goes on the same
// day as an unlinked guest's (guest_phone v2).
const guestPhoneTicketSQL = `t.ticket_type = 'GUEST'`

// guestIdentityHeldSQL: the Ticket still holds the guest's identity, or one
// of its certificates without an owner still holds their address.
const guestIdentityHeldSQL = `(t.guest_first_name <> '' OR t.guest_last_name <> '' OR t.guest_email <> '' OR t.guest_phone_number <> ''
	OR t.guest_university <> '' OR t.guest_department <> '' OR t.guest_grade <> ''
	OR EXISTS (SELECT 1 FROM certificates gc WHERE gc.ticket_id = t.id AND gc.owner_id IS NULL AND gc.recipient_email <> ''))`

// guestPersonSQL is a guest Ticket's person: its normalized address. Guest
// apply stores addresses trimmed and lowercased; older rows may not be.
const guestPersonSQL = `lower(btrim(t.guest_email))`

// personTicketsSQL is every Ticket of a person known by an address, as
// (person, event_id, registered): the guest Tickets of the address, and the
// Tickets of the account whose e-mail or school e-mail it is, trimmed and
// lower-cased alike (a guest who later became a member is one person,
// ADR-0062), with when each was taken.
const personTicketsSQL = `SELECT lower(btrim(pt.guest_email)) AS person, pt.event_id, pt.created_at AS registered FROM tickets pt
		WHERE pt.ticket_type = 'GUEST' AND btrim(pt.guest_email) <> ''
	UNION ALL SELECT lower(btrim(pu.email)), mt.event_id, mt.created_at FROM tickets mt JOIN users pu ON pu.id = mt.owner_id
		WHERE btrim(pu.email) <> ''
	UNION ALL SELECT lower(btrim(pu.school_email)), mt.event_id, mt.created_at FROM tickets mt JOIN users pu ON pu.id = mt.owner_id
		WHERE btrim(pu.school_email) <> ''`

// guestPeopleDueSQL is the people whose latest Event ended before the cutoff
// $1. An Event without a date counts from when the person's Ticket on it
// was taken (guest_identity v3): it has no end, and the registration is the
// last thing known of the person there. Before v3 such a person was never
// due, only counted, which kept a member's old guest Tickets for good once
// they had registered for one undated Event. Computed once per statement (a
// hashed set), not per Ticket.
var guestPeopleDueSQL = `SELECT pp.person FROM (` + personTicketsSQL + `) pp JOIN ` + eventEndsSQL + ` pe ON pe.id = pp.event_id
		GROUP BY pp.person HAVING max(COALESCE(pe.ended, pp.registered)) < $1`

// guestPendingCertificateSQL: a certificate is still being issued for the
// Ticket, from the guest's name; the Ticket waits for it.
const guestPendingCertificateSQL = `EXISTS (SELECT 1 FROM certificate_jobs gj WHERE gj.ticket_id = t.id AND gj.status IN ('queued', 'running'))`

// guestInvitationConsentSQL: the guest's address holds an active (confirmed,
// open) invitation consent given for the address (contact_consents,
// ADR-0062). An account's own consent is the account's: its guest Tickets do
// not need their copy of the name for it.
const guestInvitationConsentSQL = `EXISTS (SELECT 1 FROM contact_consents gcc
	WHERE gcc.purpose = 'event_invitations' AND gcc.user_id IS NULL AND gcc.ended_at IS NULL
	  AND gcc.confirmed_at IS NOT NULL AND gcc.email = ` + guestPersonSQL + `)`

// refererOriginSQL reduces a referer to its origin, scheme://host,
// lowercased, without user information, port, path, query or fragment; ""
// for anything that is not an absolute URL. It is its own fixed point, so a
// reduced referer is never reduced again.
func refererOriginSQL(col string) string {
	return `CASE WHEN ` + col + ` ~ '^[A-Za-z][A-Za-z0-9+.-]*://' THEN lower(substring(` + col + ` FROM '^([A-Za-z][A-Za-z0-9+.-]*://)')) || lower(COALESCE(substring(` + col + ` FROM '^[A-Za-z][A-Za-z0-9+.-]*://(?:[^/?#]*@)?(\[[^]/?#]*\]|[^/?#:@]*)'), '')) ELSE '' END`
}

// channelSQL is what a year-old click keeps of its source or medium col:
// the channel of a spelling known (shorturl.KnownSources, KnownMediums),
// "" for none, shorturl.OtherChannel for anything else (shorturl.KeptSource
// and KeptMedium; a test holds them to the same answers). Every channel is
// its own known spelling, so the result is its own fixed point.
func channelSQL(col string, known map[string]string) string {
	spellings := make([]string, 0, len(known))
	for spelling := range known {
		spellings = append(spellings, spelling)
	}
	slices.Sort(spellings)
	var b strings.Builder
	b.WriteString(`CASE lower(btrim(` + col + `)) WHEN '' THEN ''`)
	for _, spelling := range spellings {
		b.WriteString(` WHEN '` + spelling + `' THEN '` + known[spelling] + `'`)
	}
	b.WriteString(` ELSE '` + shorturl.OtherChannel + `' END`)
	return b.String()
}

// hitPersonalSQL is a click row that still holds something personal: the
// address, user agent or account, a free UTM field (campaign, term,
// content: whatever the link's author or the visitor typed, an e-mail or a
// student number as easily as a campaign name), a source or medium that is
// no known channel (v3: the same free text, in the fields the statistics
// count), or a referer longer than its origin. p is the table alias with its
// dot, or "" in an index predicate. url_hits_personal_at_v3_idx is built on
// exactly this predicate (urlHitsIndexMigration): a change here is a new
// index.
func hitPersonalSQL(p string) string {
	return `(` + p + `ip <> '' OR ` + p + `user_agent <> '' OR ` + p + `user_id IS NOT NULL OR ` + p + `utm_campaign <> '' OR ` +
		p + `utm_term <> '' OR ` + p + `utm_content <> '' OR ` +
		p + `utm_source <> ` + channelSQL(p+"utm_source", shorturl.KnownSources) + ` OR ` +
		p + `utm_medium <> ` + channelSQL(p+"utm_medium", shorturl.KnownMediums) + ` OR ` +
		p + `referer <> ` + refererOriginSQL(p+"referer") + `)`
}

// urlHitsIndexMigration builds url_hits_personal_at_v3_idx: the click rows
// hitPersonalSQL selects, by time. It replaced url_hits_personal_at_idx
// (v2's predicate), which the next migration drops.
const urlHitsIndexMigration = "20261007120000_url_hits_personal_at_v3_idx.up.sql"

func sweepRules(s Schema) []Rule {
	guestIdentityDue := guestTicketSQL + ` AND ` + guestIdentityHeldSQL + `
	AND NOT ` + guestPendingCertificateSQL + `
	AND CASE WHEN btrim(t.guest_email) = '' THEN COALESCE(` + ticketEventEndSQL + `, t.created_at) < $1
		ELSE ` + guestPersonSQL + ` IN (` + guestPeopleDueSQL + `) END`
	if s.ContactConsents {
		guestIdentityDue += `
	AND NOT ` + guestInvitationConsentSQL
	}
	return []Rule{
		{
			// v2: a guest Ticket linked to an account too (guestPhoneTicketSQL).
			Name: "guest_phone", Version: 2, Kind: KindSweep, Action: ActionScrub,
			Table: "tickets", alias: "t", key: "id", Period: GuestPhonePeriod,
			where:      guestPhoneTicketSQL + ` AND t.guest_phone_number <> '' AND ` + ticketEventEndSQL + ` < $1`,
			set:        `guest_phone_number = '', updated_at = now()`,
			anchorless: guestPhoneTicketSQL + ` AND t.guest_phone_number <> '' AND ` + ticketEventEndSQL + ` IS NULL`,
		},
		{
			// v2: a member's own Events date their earlier guest Tickets.
			// v3: an Event without a date counts from the Ticket's
			// registration, so the rule dates every row (no anchorless).
			// v4: a Walk-in's university, department and grade go with the
			// identity (docs/walk-in.md).
			// v5: a guest Ticket linked to an account
			// (docs/guest-account-links.md) dates the address's person as
			// any guest Ticket of it does (personTicketsSQL); the linked
			// Ticket itself is the account's (guestTicketSQL).
			// guest_phone and door_staff still count such rows and leave
			// them: a phone 90 days after registration could go before an
			// undated Event even took place, and door staff have no date.
			Name: "guest_identity", Version: 5, Kind: KindSweep, Action: ActionScrub,
			Table: "tickets", RelatedTable: "certificates", alias: "t", key: "id", Period: GuestIdentityPeriod,
			where: guestIdentityDue,
			set: `guest_first_name = '', guest_last_name = '', guest_email = '', guest_phone_number = '',
				guest_university = '', guest_department = '', guest_grade = '', updated_at = now()`,
			// The certificate keeps its recipient name, serial and PDF: the
			// verification record (ADR-0062). Only its address goes.
			related: `UPDATE certificates gc SET recipient_email = '' FROM batch
				WHERE gc.ticket_id = batch.k AND gc.owner_id IS NULL AND gc.recipient_email <> ''`,
		},
		{
			Name: "door_staff", Version: 1, Kind: KindSweep, Action: ActionDelete,
			Table: "event_door_staff", alias: "s", key: "ctid", Period: DoorStaffPeriod,
			where:      `(SELECT ` + eventEndSQL("se") + ` FROM events se WHERE se.id = s.event_id) < $1`,
			anchorless: `(SELECT ` + eventEndSQL("se") + ` FROM events se WHERE se.id = s.event_id) IS NULL`,
		},
		{
			// v2: also the free UTM fields. v3: source and medium, the
			// channel the statistics count, keep a known channel and become
			// "other" otherwise.
			Name: "url_hits_scrub", Version: 3, Kind: KindSweep, Action: ActionScrub,
			Table: "url_hits", alias: "h", key: "id", Period: HitPersonalFieldsPeriod,
			where: `h.at < $1 AND ` + hitPersonalSQL("h."),
			set: `ip = '', user_agent = '', user_id = NULL, utm_campaign = '', utm_term = '', utm_content = '', ` +
				`utm_source = ` + channelSQL("h.utm_source", shorturl.KnownSources) + `, ` +
				`utm_medium = ` + channelSQL("h.utm_medium", shorturl.KnownMediums) + `, ` +
				`referer = ` + refererOriginSQL("h.referer"),
		},
		{
			Name: "read_link_ip", Version: 1, Kind: KindSweep, Action: ActionScrub,
			Table: "media_read_link_opens", alias: "o", key: "ctid", Period: ReadLinkIPPeriod,
			where: `o.opened_at < $1 AND o.client_ip <> ''`,
			set:   `client_ip = ''`,
		},
	}
}

// teamAuditRules delete the Team audit record's rows three years old
// (docs/team-audit.md), whatever their outcome. A pending row is as old as
// its write: core stopped before it learnt the outcome.
func teamAuditRules() []Rule {
	return []Rule{{
		Name: "team_audit_age", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "team_audit_records", alias: "ta", key: "id", Period: TeamAuditPeriod,
		where: `ta.occurred_at < $1`,
	}}
}

// feedbackRules delete the feedback invites 90 days after they were sent,
// and the feedback mails 90 days after they were done with: the reminder went at three days;
// what stays is the targets' counts.
func trackingRules() []Rule {
	return []Rule{{
		Name: "tracking_changes_age", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "communication_tracking_changes", alias: "ct", key: "id", Period: TrackingChangesPeriod,
		where: `ct.changed_at < $1`,
	}}
}

// subjectRequestRules delete a data subject request three years after its
// answer (ADR-0062, "KVKK md. 11 başvuruları"); subject_request_events go
// with it (ON DELETE CASCADE). An open request has no answer date and is
// never due. The answer date is a day: it is due once it lies before the
// cutoff's day (UTC), at most a day after three years to the hour.
func subjectRequestRules() []Rule {
	return []Rule{{
		Name: "subject_requests_age", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "subject_requests", alias: "sr", key: "id", Period: SubjectRequestPeriod,
		where: `sr.answered_on < $1::date`,
	}}
}

// accessReviewRules: a review that waits in closing counts from its last
// moment, so waiting never keeps the items longer.
func accessReviewRules() []Rule {
	return []Rule{{
		Name: "access_review_items_age", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "access_review_items", alias: "ri", key: "id", Period: AccessReviewItemPeriod,
		where: `(SELECT LEAST(ar.closed_at, ar.closes_at) FROM access_reviews ar WHERE ar.id = ri.review_id) < $1`,
	}}
}

// managementTermRules delete a management membership term three years after
// its membership ended. The anchor is
// ended_at, when the person left the Group (removed through core, or found
// gone from Keycloak), not the term's planned end or its expiry mark: an
// expired term whose holder is still in the Group is open and is never
// selected (deleting it would only have the daily job give them a new one).
// The rule does not read MANAGEMENT_TERMS_MODE: with the terms off no term
// ends, so it finds only what an earlier apply left.
func managementTermRules() []Rule {
	return []Rule{{
		Name: "management_terms_age", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "management_membership_terms", alias: "mt", key: "id", Period: ManagementTermPeriod,
		where: `mt.ended_at < $1`,
	}}
}

// eventChangeNoticeRules delete a record of an editor's answer about telling
// an Event's Ticket holders three years after it was given (decided_at).
func eventChangeNoticeRules() []Rule {
	return []Rule{{
		Name: "event_change_notices_age", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "event_change_notice_choices", alias: "cn", key: "id", Period: EventChangeNoticePeriod,
		where: `cn.decided_at < $1`,
	}}
}

// coOrganizerPeopleRules delete an Event's Co-organizer people 90 days after
// its end, as door_staff does its door staff: a relationship row, counted
// and left while the Event has no date. A team row is never touched.
func coOrganizerPeopleRules() []Rule {
	return []Rule{{
		Name: "co_organizer_people", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "event_co_organizers", alias: "co", key: "ctid", Period: CoOrganizerPeoplePeriod,
		where:      `co.user_id IS NOT NULL AND (SELECT ` + eventEndSQL("ce") + ` FROM events ce WHERE ce.id = co.event_id) < $1`,
		anchorless: `co.user_id IS NOT NULL AND (SELECT ` + eventEndSQL("ce") + ` FROM events ce WHERE ce.id = co.event_id) IS NULL`,
	}}
}

// competitionSubmissionRules are what Entrants handed in for a Stage
// (docs/competition-submissions.md "Retention", ADR-0062), a year after the
// Event:
//   - competition_submission_files: a version's files go; each Media is
//     detached and purged as any detached Media.
//   - competition_submission_content: its links and reason go, with who
//     handed it in and who judged it; its number, time and status stay
//     (content_removed_at says so).
//
// The last version of an Entrant with an award in the last published result
// is the Club archive's and stays; their earlier ones go. An Event with no
// date is counted and left.
func competitionSubmissionRules() []Rule {
	const archived = `(sv.version = (SELECT max(sl.version) FROM competition_submission_versions sl
				WHERE sl.stage_id = sv.stage_id AND sl.entrant_id = sv.entrant_id)
			AND EXISTS (SELECT 1 FROM competition_result_rows sw WHERE sw.entrant_id = sv.entrant_id AND sw.awards <> '[]'::jsonb
				AND sw.result_id = (SELECT sr.id FROM competition_results sr WHERE sr.competition_id = sv.competition_id ORDER BY sr.version DESC LIMIT 1)))`
	ended := `(SELECT ` + eventEndSQL("se") + ` FROM events se JOIN competitions sc ON sc.event_id = se.id WHERE sc.id = sv.competition_id)`
	ofFile := func(due string) string {
		return `EXISTS (SELECT 1 FROM competition_submission_versions sv WHERE sv.id = sf.version_id AND ` + due + ` AND NOT ` + archived + `)`
	}
	return []Rule{{
		Name: "competition_submission_files", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "competition_submission_files", alias: "sf", key: "ctid", Period: CompetitionSubmissionPeriod,
		where:      ofFile(ended + ` < $1`),
		anchorless: ofFile(ended + ` IS NULL`),
	}, {
		Name: "competition_submission_content", Version: 1, Kind: KindSweep, Action: ActionScrub,
		Table: "competition_submission_versions", alias: "sv", key: "id", Period: CompetitionSubmissionPeriod,
		where:      `sv.content_removed_at IS NULL AND ` + ended + ` < $1 AND NOT ` + archived,
		anchorless: `sv.content_removed_at IS NULL AND ` + ended + ` IS NULL AND NOT ` + archived,
		set:        `links = '{}', status_reason = '', submitted_by = NULL, status_by = NULL, content_removed_at = now()`,
	}}
}

// competitionJudgingRules are who judged a Competition and what they wrote
// (docs/competition-judging.md "Retention"):
//   - competition_judge_comments: a judge's comments go a year after the
//     Event, with what they are about (competition_submission_content).
//   - competition_judge_people: the judges' names go with the staff's
//     (CompetitionStaffPeriod), and with them the scores they gave an Entrant
//     they are in: those never counted, and nothing would say so any more.
//   - competition_judge_record: their names go at the same time from what they
//     did themselves in the lifecycle record, which names their assignment.
//
// The scores stay as long as the results they made. An Event with no date is
// counted and left.
func competitionJudgingRules() []Rule {
	ended := func(competition string) string {
		return `(SELECT ` + eventEndSQL("se") + ` FROM events se JOIN competitions sc ON sc.event_id = se.id WHERE sc.id = ` + competition + `)`
	}
	comment := ended(`(SELECT cj.competition_id FROM competition_judges cj WHERE cj.id = js.judge_id)`)
	const named = `COALESCE(jd.user_id, jd.assigned_by, jd.revoked_by, jd.scores_excluded_by) IS NOT NULL AND `
	const recorded = `ca.actor_basis = 'judge' AND ca.actor_id IS NOT NULL AND `
	return []Rule{{
		Name: "competition_judge_comments", Version: 1, Kind: KindSweep, Action: ActionScrub,
		Table: "competition_judge_scores", alias: "js", key: "id", Period: CompetitionSubmissionPeriod,
		where:      `js.comment <> '' AND ` + comment + ` < $1`,
		anchorless: `js.comment <> '' AND ` + comment + ` IS NULL`,
		set:        `comment = ''`,
	}, {
		Name: "competition_judge_people", Version: 1, Kind: KindSweep, Action: ActionScrub,
		Table: "competition_judges", RelatedTable: "competition_judge_scores", alias: "jd", key: "id", Period: CompetitionStaffPeriod,
		where:      named + ended("jd.competition_id") + ` < $1`,
		anchorless: named + ended("jd.competition_id") + ` IS NULL`,
		set:        `user_id = NULL, assigned_by = NULL, revoked_by = NULL, scores_excluded_by = NULL, revoked_at = COALESCE(revoked_at, now())`,
		related: `UPDATE competition_judge_scores jo SET revoked_at = now(), comment = '' FROM batch
			JOIN competition_judges jp ON jp.id = batch.k
			JOIN tickets jt ON jt.owner_id = jp.user_id
			JOIN competition_entrant_members jm ON jm.ticket_id = jt.id AND jm.competition_id = jp.competition_id
			JOIN competition_submission_versions jv ON jv.entrant_id = jm.entrant_id
			WHERE jo.judge_id = jp.id AND jo.version_id = jv.id AND jo.revoked_at IS NULL`,
	}, {
		Name: "competition_judge_record", Version: 1, Kind: KindSweep, Action: ActionScrub,
		Table: "competition_audit_events", alias: "ca", key: "id", Period: CompetitionStaffPeriod,
		where:      recorded + ended("ca.competition_id") + ` < $1`,
		anchorless: recorded + ended("ca.competition_id") + ` IS NULL`,
		set:        `actor_id = NULL`,
	}}
}

// competitionPredictionRules take the files of predictions of a Competition
// (docs/competition-predictions.md "Retention") 90 days after its Event, and who
// sent each: its Media is detached and purged as any detached Media. The scores
// stay; one nobody scored is not scored any more. An Event with no date is
// counted and left.
func competitionPredictionRules() []Rule {
	const kept = `(cp.media_id IS NOT NULL OR cp.submitted_by IS NOT NULL) AND `
	ended := `(SELECT ` + eventEndSQL("se") + ` FROM events se JOIN competitions sc ON sc.event_id = se.id WHERE sc.id = cp.competition_id)`
	return []Rule{{
		Name: "competition_prediction_files", Version: 1, Kind: KindSweep, Action: ActionScrub,
		Table: "competition_predictions", alias: "cp", key: "id", Period: CompetitionPredictionPeriod,
		where:      kept + ended + ` < $1`,
		anchorless: kept + ended + ` IS NULL`,
		set: `media_id = NULL, submitted_by = NULL, claimed_until = NULL,
			failure = CASE state WHEN 'queued' THEN 'removed' ELSE failure END,
			final_at = CASE state WHEN 'queued' THEN NULL ELSE final_at END,
			state = CASE state WHEN 'queued' THEN 'failed' ELSE state END`,
	}}
}

// competitionFlagRules delete what the Entrants of a Competition tried on its
// tasks (docs/competition-flags.md "Retention") 90 days after its Event. How
// many wrong ones there were stays (competition_flag_counts), and so do the
// solves. An Event with no date is counted and left.
func competitionFlagRules() []Rule {
	ended := `(SELECT ` + eventEndSQL("se") + ` FROM events se JOIN competitions sc ON sc.event_id = se.id WHERE sc.id = fa.competition_id)`
	return []Rule{{
		Name: "competition_flag_attempts", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "competition_flag_attempts", alias: "fa", key: "id", Period: CompetitionFlagAttemptPeriod,
		where:      ended + ` < $1`,
		anchorless: ended + ` IS NULL`,
	}}
}

// competitionStaffRules delete a Competition's staff 90 days after its
// Event, as co_organizer_people the Event's people: counted and left while
// the Event has no date. What the staff wrote stays in the ledger with its
// basis, and the lifecycle record keeps when each was assigned, unnamed.
func competitionStaffRules() []Rule {
	ended := `(SELECT ` + eventEndSQL("se") + ` FROM events se JOIN competitions sc ON sc.event_id = se.id WHERE sc.id = st.competition_id)`
	return []Rule{{
		Name: "competition_staff", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "competition_staff", alias: "st", key: "id", Period: CompetitionStaffPeriod,
		where:      ended + ` < $1`,
		anchorless: ended + ` IS NULL`,
	}}
}

// linkedGuestRules: a guest Ticket linked to an account
// (docs/guest-account-links.md) keeps its name and e-mail as the account's,
// but the university, department and grade a Walk-in or a form's mapping
// gave were asked for the Event: they go two years after it, as an
// unlinked guest's go with its identity (GuestIdentityPeriod). An Event
// without a date counts from the Ticket's registration, as guest_identity
// v3.
func linkedGuestRules() []Rule {
	return []Rule{{
		Name: "linked_guest_details", Version: 1, Kind: KindSweep, Action: ActionScrub,
		Table: "tickets", alias: "t", key: "id", Period: GuestIdentityPeriod,
		where: `t.ticket_type = 'GUEST' AND t.owner_id IS NOT NULL
			AND (t.guest_university <> '' OR t.guest_department <> '' OR t.guest_grade <> '')
			AND COALESCE(` + ticketEventEndSQL + `, t.created_at) < $1`,
		set: `guest_university = '', guest_department = '', guest_grade = '', updated_at = now()`,
	}}
}

// competitionResultRules take the name of a person nobody is left behind off
// the published competition results (docs/competitions.md "Result
// publication"): a guest whose identity guest_identity emptied, earlier in
// the same run, or a member's Ticket without its owner. The place and score
// stay, and so does a team's name; its members' names go as a person's
// (competition_result_member_names). Account erasure clears a person's own rows
// itself; this rule also finds what a publication wrote while a sweep's
// statement was emptying the Ticket.
func competitionResultRules() []Rule {
	return []Rule{{
		Name: "competition_result_names", Version: 1, Kind: KindSweep, Action: ActionScrub,
		Table: "competition_result_rows", alias: "rr", key: "ctid", Period: CompetitionResultNamePeriod,
		where: `rr.name_state = 'shown'
			AND (SELECT cr.published_at FROM competition_results cr WHERE cr.id = rr.result_id) < $1
			AND EXISTS (SELECT 1 FROM competition_entrants ce
				JOIN competition_entrant_members cm ON cm.entrant_id = ce.id
				JOIN tickets ct ON ct.id = cm.ticket_id
				WHERE ce.id = rr.entrant_id AND ce.kind = 'individual' AND CASE ct.ticket_type
					WHEN 'GUEST' THEN btrim(ct.guest_first_name || ct.guest_last_name) = ''
					ELSE ct.owner_id IS NULL END)`,
		set: `display_name = NULL, name_state = 'erased'`,
	}, {
		Name: "competition_result_member_names", Version: 1, Kind: KindSweep, Action: ActionScrub,
		Table: "competition_result_members", alias: "rm", key: "ctid", Period: CompetitionResultNamePeriod,
		where: `rm.name_state = 'shown'
			AND (SELECT cr.published_at FROM competition_results cr WHERE cr.id = rm.result_id) < $1
			AND EXISTS (SELECT 1 FROM tickets ct WHERE ct.id = rm.ticket_id AND CASE ct.ticket_type
				WHEN 'GUEST' THEN btrim(ct.guest_first_name || ct.guest_last_name) = ''
				ELSE ct.owner_id IS NULL END)`,
		set: `display_name = NULL, name_state = 'erased'`,
	}}
}

// doorUndoRules delete a door mark taken back three years after it was
// taken back (undone_at). The Check-ins and Venue entries that stand live
// with their Ticket, as before.
func doorUndoRules() []Rule {
	return []Rule{{
		Name: "door_undos_age", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "door_undos", alias: "du", key: "id", Period: DoorUndoPeriod,
		where: `du.undone_at < $1`,
	}}
}

// teamWorkspaceRules are the team workspace's (docs/team-workspace.md, ADR
// 0096 and ADR-0062):
//   - team_absence_notes: a member's absence notice goes 30 days after its
//     meeting's start; the status it made (Excused) stays.
//   - team_attendance_changes_age: a manager's change of an attendance row
//     goes a year after it.
//   - team_attendance_people: a person's attendance row loses the person
//     (and who marked it) once two Seasons that began after the meeting's
//     Season (its end; a meeting without one, its start) have both ended;
//     the row stays, as a count. The Seasons are the clock: its period is
//     a day of slack past the second Season's last day (the cutoff), and
//     a Season without an end or a start, or archived, counts for nothing.
//   - team_checkin_failures_age: a wrong code a person entered goes a day
//     after it, whether the workspace is open or not.
//   - team_action_item_requests_age: what tells a repeated action item
//     request goes 30 days after it; the task it made stays.
func teamWorkspaceRules() []Rule {
	return []Rule{{
		Name: "team_absence_notes", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "team_absence_notices", alias: "an", key: "ctid", Period: TeamAbsenceNoticePeriod,
		where: `(SELECT tm.starts_at FROM team_meetings tm WHERE tm.id = an.meeting_id) < $1`,
	}, {
		Name: "team_attendance_changes_age", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "team_meeting_attendance_changes", alias: "tc", key: "id", Period: TeamAttendanceChangePeriod,
		where: `tc.changed_at < $1`,
	}, {
		Name: "team_attendance_people", Version: 2, Kind: KindSweep, Action: ActionScrub,
		Table: "team_meeting_attendance", alias: "ta", key: "id", Period: TeamAttendancePeopleSlack,
		where: `ta.user_id IS NOT NULL AND (
			SELECT count(*) FROM seasons ls
			WHERE ls.archived_at IS NULL AND ls.end_date IS NOT NULL AND ls.end_date + interval '1 day' <= $1
			  AND ls.start_date > (SELECT COALESCE(ms.end_date, tm.starts_at) FROM team_meetings tm
				LEFT JOIN seasons ms ON ms.id = tm.season_id WHERE tm.id = ta.meeting_id)
		) >= 2`,
		set: `user_id = NULL, marked_by = NULL, person_removed_at = now()`,
	}, {
		Name: "team_checkin_failures_age", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "team_checkin_failures", alias: "tf", key: "ctid", Period: TeamCheckinFailurePeriod,
		where: `tf.failed_at < $1`,
	}, {
		Name: "team_action_item_requests_age", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "team_action_item_requests", alias: "tr", key: "ctid", Period: TeamActionItemRequestPeriod,
		where: `tr.created_at < $1`,
	}}
}

// teamTaskSeasonsEnded is the team workspace's clock for a task's
// people (team_attendance_people's): true once two Seasons that began
// after the task's Season (its end; a task without one, its due) have both
// ended by the cutoff $1. task names the task's id.
func teamTaskSeasonsEnded(task string) string {
	return `(
			SELECT count(*) FROM seasons ls
			WHERE ls.archived_at IS NULL AND ls.end_date IS NOT NULL AND ls.end_date + interval '1 day' <= $1
			  AND ls.start_date > (SELECT COALESCE(ms.end_date, tt.due_at) FROM team_tasks tt
				LEFT JOIN seasons ms ON ms.id = tt.season_id WHERE tt.id = ` + task + `)
		) >= 2`
}

// teamSeasonOver is when the content of a Team's record of the Season se
// (left joined on season) starts to age: the day after the Season's last
// day; for a Season without one, once it is archived, but not before without
// (the task's due may come later), and never (NULL) while it runs. A record
// without a Season ages from without.
func teamSeasonOver(season, without string) string {
	return `CASE WHEN ` + season + ` IS NULL THEN ` + without + ` ELSE COALESCE(se.end_date + interval '1 day',
			CASE WHEN se.archived_at IS NOT NULL THEN GREATEST(se.archived_at, ` + without + `) END) END`
}

// teamTaskContentEnd is when a task's Season was over (teamSeasonOver; a
// task without a Season, its due), for the assignment the column names: its
// submissions' content goes a year on.
func teamTaskContentEnd(assignment string) string {
	return `(SELECT ` + teamSeasonOver("tt.season_id", "tt.due_at") + ` FROM team_task_assignments ta
			JOIN team_tasks tt ON tt.id = ta.task_id LEFT JOIN seasons se ON se.id = tt.season_id
			WHERE ta.id = ` + assignment + `)`
}

// teamTaskRules are the team tasks' (docs/team-workspace.md "Tasks", ADR
// 0096 and ADR-0062):
//   - team_task_files: a submission's file links go a year after the
//     task's Season ended (a task without a Season: its due); the Media
//     each one held is detached and purged as any detached Media.
//   - team_task_submission_content: the submission's links and text go at
//     the same time; the version, its time and lateness stay
//     (content_removed_at says so).
//   - team_task_people: a person's assignment loses the person (and who
//     reviewed and changed it) once two Seasons after the task's have
//     ended; the row, its status and score stay as counts.
//   - team_task_comments: the conversation under each assignment goes at
//     the same time: words of named people, no count.
//   - team_task_named_people: the people a task named go then too.
func teamTaskRules() []Rule {
	return []Rule{{
		Name: "team_task_files", Version: 2, Kind: KindSweep, Action: ActionDelete,
		Table: "team_task_submission_files", alias: "tf", key: "ctid", Period: TeamTaskFilePeriod,
		where: teamTaskContentEnd(`(SELECT ts.assignment_id FROM team_task_submissions ts WHERE ts.id = tf.submission_id)`) + ` < $1`,
	}, {
		Name: "team_task_submission_content", Version: 2, Kind: KindSweep, Action: ActionScrub,
		Table: "team_task_submissions", alias: "ts", key: "id", Period: TeamTaskFilePeriod,
		where: `ts.content_removed_at IS NULL AND ` + teamTaskContentEnd("ts.assignment_id") + ` < $1`,
		set:   `links = '{}', body = '', content_removed_at = now()`,
	}, {
		Name: "team_task_people", Version: 2, Kind: KindSweep, Action: ActionScrub,
		Table: "team_task_assignments", alias: "ta", key: "id", Period: TeamTaskPeopleSlack,
		where: `ta.user_id IS NOT NULL AND ` + teamTaskSeasonsEnded("ta.task_id"),
		set:   `user_id = NULL, reviewed_by = NULL, updated_by = NULL, person_removed_at = now()`,
	}, {
		Name: "team_task_comments", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "team_task_comments", alias: "tc", key: "id", Period: TeamTaskPeopleSlack,
		where: teamTaskSeasonsEnded(`(SELECT ca.task_id FROM team_task_assignments ca WHERE ca.id = tc.assignment_id)`),
	}, {
		Name: "team_task_named_people", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "team_task_people", alias: "tp", key: "ctid", Period: TeamTaskPeopleSlack,
		where: teamTaskSeasonsEnded("tp.task_id"),
	}}
}

// teamPollRules are the team polls' (docs/team-workspace.md "Polls"):
// who gave which vote goes 30 days after the poll closed. closed_at is
// written in the transaction that writes the options' totals, so no count is
// lost; a poll the workspace job has not closed yet keeps its votes.
func teamPollRules() []Rule {
	return []Rule{{
		Name: "team_poll_votes", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "team_poll_votes", alias: "pv", key: "ctid", Period: TeamPollVotePeriod,
		where: `(SELECT tp.closed_at FROM team_poll_options po JOIN team_polls tp ON tp.id = po.poll_id WHERE po.id = pv.option_id) < $1`,
	}}
}

// teamLearningRules are the learning path's and the resource library's
// (docs/team-workspace.md "Learning", "Resources"):
//   - team_resource_files: a resource's file goes a year after the Season it
//     was added in ended; the resource, its title and tags stay
//     (file_removed_at says so) and the Media is detached and purged as any
//     detached Media.
//   - team_module_progress_people: a completed module loses the person once
//     two Seasons that began after it have both ended; the row stays, as a
//     count.
func teamLearningRules() []Rule {
	return []Rule{{
		Name: "team_resource_files", Version: 1, Kind: KindSweep, Action: ActionScrub,
		Table: "team_resources", alias: "tr", key: "id", Period: TeamResourceFilePeriod,
		where: `tr.media_id IS NOT NULL AND (SELECT ` + teamSeasonOver("tr.season_id", "tr.created_at") + `
			FROM (SELECT 1) one LEFT JOIN seasons se ON se.id = tr.season_id) < $1`,
		set: `media_id = NULL, file_removed_at = now()`,
	}, {
		Name: "team_module_progress_people", Version: 1, Kind: KindSweep, Action: ActionScrub,
		Table: "team_module_progress", alias: "mp", key: "id", Period: TeamModuleProgressSlack,
		where: `mp.user_id IS NOT NULL AND (
			SELECT count(*) FROM seasons ls
			WHERE ls.archived_at IS NULL AND ls.end_date IS NOT NULL AND ls.end_date + interval '1 day' <= $1
			  AND ls.start_date > mp.completed_at
		) >= 2`,
		set: `user_id = NULL`,
	}}
}

// teamStatusRules are the team status updates'
// (docs/team-workspace.md "Team status"): an update goes three years after
// it was written, note and writer with it.
func teamStatusRules() []Rule {
	return []Rule{{
		Name: "team_status_updates_age", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "team_status_updates", alias: "su", key: "id", Period: TeamStatusUpdatePeriod,
		where: `su.written_at < $1`,
	}}
}

// teamNoticeRules are the Teams' notices'
// (docs/team-workspace.md "Notices"): an archived one goes a year after its
// archive, text, writer and scope with it. One nobody archives stays.
func teamNoticeRules() []Rule {
	return []Rule{{
		Name: "team_notices_archived", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "team_notices", alias: "nt", key: "id", Period: TeamNoticePeriod,
		where: `nt.archived_at < $1`,
	}}
}

// formRespondentRules delete an Unticketed respondent two years after its
// Event's end, as guest_identity scrubs a guest Ticket; an Event without a
// date counts from the row's created_at, so every row is dated. The row
// goes whole: it is nothing but who answered.
func formRespondentRules() []Rule {
	return []Rule{{
		Name: "form_respondents", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "event_form_respondents", alias: "fr", key: "id", Period: FormRespondentPeriod,
		where: `COALESCE((SELECT ` + eventEndSQL("fe") + ` FROM events fe WHERE fe.id = fr.event_id), fr.created_at) < $1`,
	}}
}

func feedbackRules() []Rule {
	return []Rule{{
		Name: "feedback_invites_age", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "feedback_invites", alias: "fi", key: "id", Period: FeedbackInvitePeriod,
		where: `fi.sent_at < $1`,
	}, {
		// The mail queue's rows name a Ticket and its targets: they go as
		// the invites do (feedback_mail_items with them, ON DELETE CASCADE).
		// A reminder is planned at three days, so nothing waits on them.
		Name: "feedback_mails_age", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "feedback_mails", alias: "fm", key: "id", Period: FeedbackMailPeriod,
		where: `COALESCE(fm.done_at, fm.created_at) < $1`,
	}}
}

// A reply or status change never extends the lifetime of private reports.
// The foreign key takes a report's image links with it, and their triggers
// detach and expire the screenshots in the same transaction (version 2).
func problemReportRules() []Rule {
	return []Rule{{
		Name: "problem_reports_age", Version: 2, Kind: KindSweep, Action: ActionDelete,
		Table: "problem_reports", alias: "pr", key: "id", Period: ProblemReportPeriod,
		where: `pr.created_at < $1`,
	}}
}

// Event message history expires in every status. The foreign key deletes
// its delivery ledger in the same transaction, even with delivery disabled.
func eventMessageRules() []Rule {
	return []Rule{{
		Name: "event_messages_age", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "event_messages", alias: "em", key: "id", Period: EventMessagePeriod,
		where: `em.created_at < $1`,
	}}
}

// Finished team invitations and the counts of the addresses they went to,
// whatever TEAM_INVITATIONS says.
func teamInvitationRules() []Rule {
	return []Rule{{
		Name: "team_invitations_age", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "team_invitations", alias: "ti", key: "id", Period: TeamInvitationPeriod,
		where: `ti.finished_at < $1`,
	}, {
		Name: "team_invitation_address_counts_age", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "team_invitation_address_counts", alias: "tc", key: "ctid", Period: TeamInvitationCountPeriod,
		where: `tc.day < ($1::timestamptz AT TIME ZONE 'Europe/Istanbul')::date`,
	}}
}

// Finished access requests, whatever ACCESS_REQUESTS says.
func accessRequestRules() []Rule {
	return []Rule{{
		Name: "access_requests_age", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "access_requests", alias: "ar", key: "id", Period: AccessRequestPeriod,
		where: `ar.finished_at < $1`,
	}}
}

// newsMailRules delete the News e-mails that ended, whatever NEWS_MAIL says;
// one still waiting is never selected.
func newsMailRules() []Rule {
	return []Rule{{
		Name: "news_mail_outbox_age", Version: 1, Kind: KindSweep, Action: ActionDelete,
		Table: "news_mail_outbox", alias: "nm", key: "id", Period: NewsMailPeriod,
		where: `nm.done_at < $1`,
	}}
}

// newsNeverPublishedSQL: the News n never reached a reader and nothing of it
// is on its way: inscribed never had it, and no version of it was approved.
const newsNeverPublishedSQL = `n.live_version_id IS NULL AND n.pending_version_id IS NULL
	AND n.published_slug IS NULL AND n.inscribed_state = 'none'
	AND NOT EXISTS (SELECT 1 FROM news_versions p WHERE p.news_id = n.id
		AND (p.published_at IS NOT NULL OR p.state IN ('approved', 'live', 'superseded')))`

// newsRules delete what News keeps past its period (docs/news-workflow.md
// "Retention"). A version that was ever published, its Media and inscribed's
// record are never selected; a version that goes unlinks its Media, and one
// no other version links is purged 7 days later. Until NEWS_RETENTION=apply
// the rules only count.
//
// The versions go before the News they leave empty.
func newsRules(c Config) []Rule {
	rules := []Rule{
		{
			// Its versions, notices and links go with it; its audit events stay.
			Name: "news_trash", Table: "news", alias: "n", key: "id", Period: NewsTrashPeriod,
			where: `n.trashed_at < $1 AND ` + newsNeverPublishedSQL,
		},
		{
			// A draft has no end and stays; a version a restrictive one
			// narrowed was published.
			Name: "news_unpublished_versions", Table: "news_versions", alias: "v", key: "id", Period: NewsUnpublishedPeriod,
			where: `v.state IN ('returned', 'rejected', 'withdrawn', 'dropped') AND v.updated_at < $1 AND v.published_at IS NULL
				AND NOT EXISTS (SELECT 1 FROM news_versions r WHERE r.news_id = v.news_id AND r.restricted_from_version_id = v.id)`,
		},
		{
			// Left without a version by the rule above or by account erasure.
			Name: "news_without_versions", Table: "news", alias: "n", key: "id", Period: NewsTrashPeriod,
			where: `n.updated_at < $1 AND NOT EXISTS (SELECT 1 FROM news_versions e WHERE e.news_id = n.id) AND ` + newsNeverPublishedSQL,
		},
		{
			Name: "news_events_age", Table: "news_events", alias: "ne", key: "id", Period: NewsAuditPeriod,
			where: `ne.occurred_at < $1`,
		},
		{
			// Who pinned it is in the audit events.
			Name: "news_surface_pins_ended", Table: "news_surface_pins", alias: "np", key: "ctid", Period: NewsPinPeriod,
			where: `np.pinned_until < $1`,
		},
	}
	for i := range rules {
		rules[i].Version, rules[i].Kind, rules[i].Action = 1, KindSweep, ActionDelete
		if !c.NewsApply {
			rules[i].CountOnly = NewsEnv + " is not " + string(ModeApply)
		}
	}
	return rules
}

// clubMembershipRule empties the name and address of a cancelled club
// membership that was never linked to an account (docs/club-membership.md
// "Retention"). One that stands is never emptied by age. Until
// CLUB_MEMBERSHIP_RETENTION=apply the rule only counts.
func clubMembershipRule(c Config) Rule {
	rule := Rule{
		Name: "club_membership_cancelled_people", Version: 1, Kind: KindSweep, Action: ActionScrub,
		Table: "club_memberships", alias: "m", key: "id", Period: ClubMembershipCancelledPersonPeriod,
		where: `m.person_email IS NOT NULL AND m.cancelled_at < $1`,
		set:   `person_name = NULL, person_email = NULL, duplicate_of = NULL, person_expired_at = now()`,
	}
	if !c.ClubMembershipApply {
		rule.CountOnly = ClubMembershipEnv + " is not " + string(ModeApply)
	}
	return rule
}

// auditRules count what core's hourly cleanups should already have removed,
// a day past their window. They change nothing in any mode.
func auditRules(c Config) []Rule {
	hitsAge := Rule{
		Name: "url_hits_age", Version: 1, Kind: KindAudit, Action: ActionCount,
		Table: "url_hits", alias: "h", Period: hitDeletionWindow + overdueGrace, Alarm: true,
		where: `h.at < $1`,
	}
	if !HourlyHitDeletion(c.Mode) {
		hitsAge.NotApplicable = "click rows are kept in apply mode; url_hits_scrub empties their personal fields"
	}
	readLinks := ReadLinkWindow(c.Mode) + overdueGrace
	return []Rule{
		hitsAge,
		{
			Name: "read_links_age", Version: 1, Kind: KindAudit, Action: ActionCount,
			Table: "media_read_links", alias: "l", Period: readLinks, Alarm: true,
			where: `l.issued_at < $1`,
		},
		{
			Name: "read_link_opens_age", Version: 1, Kind: KindAudit, Action: ActionCount,
			Table: "media_read_link_opens", alias: "o", Period: readLinks, Alarm: true,
			where: `o.opened_at < $1`,
		},
		{
			// The snapshot cleanup deletes SkyNotify's list, then the row.
			Name: "mail_snapshots_age", Version: 1, Kind: KindAudit, Action: ActionCount,
			Table: "event_mail_snapshots", alias: "m", Period: overdueGrace, Alarm: true,
			where: `m.expires_at < $1`,
		},
		{
			// An archived Media still used by a record keeps its object
			// (media-lifecycle.md), so these rows alone are no alarm.
			Name: "media_archived_objects", Version: 1, Kind: KindAudit, Action: ActionCount,
			Table: "media", alias: "md", Period: c.MediaRecoveryWindow + overdueGrace,
			where: `md.deleted_at IS NOT NULL AND md.deleted_at < $1 AND md.blob_purged_at IS NULL`,
		},
		{
			Name: "media_expired_objects", Version: 1, Kind: KindAudit, Action: ActionCount,
			Table: "media", alias: "md", Period: overdueGrace,
			where: `md.expires_at < $1 AND md.blob_purged_at IS NULL AND (md.deleted_at IS NULL OR md.blob_purge_started_at IS NOT NULL)`,
		},
	}
}
