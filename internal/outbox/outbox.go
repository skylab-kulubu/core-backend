// Package outbox is what /v1/metrics shows of every core outbox in the same
// three families (docs/outbox-metrics.md): how many rows wait, how long the
// oldest has been due, and every delivery a worker gave up on. Each
// outbox's own counters and backlog gauges stay as they are; these are the
// families the watchdog reads for all of them alike.
//
// Labels are table names and reason words only: never a person, an address,
// an id or a Group path.
package outbox

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Reason is why a worker gave up on a delivery it meant to make.
type Reason string

const (
	// Expired: the worker's age limit (or retry window) ran out before the
	// delivery went.
	Expired Reason = "expired"
	// Refused: the receiver refused it for good (SkyNotify's 400/422,
	// Cloudflare's refusal, inscribed's refusal that stops a news job); the
	// same request would be refused again.
	Refused Reason = "refused"
)

// The outboxes, by table name.
const (
	TeamMembershipMails  = "team_membership_mails"
	PrivilegeNoticeMails = "privilege_notice_mails"
	ManagementTermMails  = "management_term_mails"
	// TeamInvitations is the invitation mail (docs/team-invitations.md): its
	// queue is columns of the invitation's row.
	TeamInvitations          = "team_invitations"
	AccessRequestMails       = "access_request_mails"
	AccessReviewMails        = "access_review_mails"
	EventStatusMails         = "event_status_mails"
	TicketNotifications      = "ticket_notifications"
	EventUpdateNotifications = "event_update_notifications"
	EventMessages            = "event_messages"
	FeedbackMails            = "feedback_mails"
	EventReminderMails       = "event_reminder_mails"
	CertificateMails         = "certificate_mails"
	AttendanceMails          = "attendance_mails"
	DoorStaffNotifications   = "door_staff_notifications"
	CoOrganizerNotifications = "co_organizer_notifications"
	NewsPublications         = "news_publications"
	NewsNotices              = "news_notices"
	NewsMailOutbox           = "news_mail_outbox"
	// NewsRevalidations are the messages to the sites that show a News.
	NewsRevalidations = "news_revalidations"
	MediaCDNPurges    = "media_cdn_purges"
	// MailOutbox is the mails core used to post inline (docs/mail-outbox.md):
	// the contact consent's confirm link and the auto-finalized mail.
	MailOutbox = "mail_outbox"
	// UserWelcomes is the Welcome mail (docs/user-sync.md): its outbox is
	// the users table's unmarked rows, its relay the user sync.
	UserWelcomes = "users"
	// CoreEventOutbox is core's own events (docs/core-events.md).
	CoreEventOutbox = "core_event_outbox"
	// MemberStateChecks are the people to read again for core's member
	// events: the work that writes CoreEventOutbox.
	MemberStateChecks = "member_state_checks"
)

// Outbox is one outbox and the reasons its worker can give up for.
type Outbox struct {
	Name    string
	Reasons []Reason
}

var (
	expiredOrRefused = []Reason{Expired, Refused}
	// Outboxes are every outbox core delivers from, with the reasons their
	// workers give up for; each series is shown at 0 from the start.
	Outboxes = []Outbox{
		{TeamMembershipMails, expiredOrRefused},
		{PrivilegeNoticeMails, expiredOrRefused},
		{ManagementTermMails, expiredOrRefused},
		{TeamInvitations, expiredOrRefused},
		{AccessRequestMails, expiredOrRefused},
		{AccessReviewMails, expiredOrRefused},
		{EventStatusMails, expiredOrRefused},
		{TicketNotifications, expiredOrRefused},
		{EventUpdateNotifications, expiredOrRefused},
		{EventMessages, expiredOrRefused},
		{FeedbackMails, expiredOrRefused},
		{EventReminderMails, expiredOrRefused},
		{CertificateMails, expiredOrRefused},
		{AttendanceMails, expiredOrRefused},
		{DoorStaffNotifications, expiredOrRefused},
		{CoOrganizerNotifications, expiredOrRefused},
		// The publisher retries a failure for ever; it stops only on a
		// refusal a person has to look at.
		{NewsPublications, []Reason{Refused}},
		// A notice Notify does not take is tried for a day.
		{NewsNotices, expiredOrRefused},
		{NewsMailOutbox, expiredOrRefused},
		{NewsRevalidations, []Reason{Expired}},
		{MediaCDNPurges, expiredOrRefused},
		{MailOutbox, expiredOrRefused},
		{UserWelcomes, expiredOrRefused},
		// Never given up: tried again until the broker confirms
		// (docs/core-events.md), and read again until core answers.
		{CoreEventOutbox, nil},
		{MemberStateChecks, nil},
	}
)

type key struct {
	outbox string
	reason Reason
}

// counters are the given-up counts of this process.
type counters struct {
	mu sync.Mutex
	n  map[key]int64
}

func newCounters() *counters { return &counters{n: map[key]int64{}} }

func (c *counters) add(outbox string, reason Reason, n int) {
	if n <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n[key{outbox, reason}] += int64(n)
}

func (c *counters) get(outbox string, reason Reason) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n[key{outbox, reason}]
}

// prometheus is skylab_outbox_given_up_total: the declared series first, in
// Outboxes' order, then any other pair counted, sorted.
func (c *counters) prometheus() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out strings.Builder
	out.WriteString("# TYPE skylab_outbox_given_up_total counter\n")
	declared := map[key]bool{}
	line := func(k key) {
		fmt.Fprintf(&out, "skylab_outbox_given_up_total{outbox=%q,reason=%q} %d\n", k.outbox, k.reason, c.n[k])
	}
	for _, o := range Outboxes {
		for _, r := range o.Reasons {
			k := key{o.Name, r}
			declared[k] = true
			line(k)
		}
	}
	var rest []key
	for k := range c.n {
		if !declared[k] {
			rest = append(rest, k)
		}
	}
	sort.Slice(rest, func(i, j int) bool {
		if rest[i].outbox != rest[j].outbox {
			return rest[i].outbox < rest[j].outbox
		}
		return rest[i].reason < rest[j].reason
	})
	for _, k := range rest {
		line(k)
	}
	return out.String()
}

// given are the process's counts: every worker counts into them.
var given = newCounters()

// GaveUp counts n deliveries of outbox that its worker gave up on for
// reason. A delivery is what one request would have carried: a row, or one
// recipient of a row sent to many, or the rows gathered into one mail.
// Designed endings that are no failure (a preference or a kind off, nobody
// to write to, the thing deleted, superseded by a newer row, cancelled by a
// person) are not counted.
func GaveUp(outbox string, reason Reason, n int) { given.add(outbox, reason, n) }

// GivenUp is the count of outbox and reason so far (tests).
func GivenUp(outbox string, reason Reason) int64 { return given.get(outbox, reason) }
