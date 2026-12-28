package outbox

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// RefreshInterval is how often the gauges are read from the database.
	RefreshInterval = 30 * time.Second
	// readTimeout bounds one read of every outbox.
	readTimeout = 5 * time.Second
)

// source says how an outbox's pending rows and their due time are read.
type source struct {
	// where picks the rows still to be delivered ("": every row; the
	// worker deletes a row it is done with).
	where string
	// due is when the row first became due. Rows due later (a scheduled
	// mail) are pending but no age.
	due string
}

// sources are the outboxes' queries. $2-$5 are the fixed waits of the
// outboxes whose rows are written due later (Delays), in seconds.
var sources = map[string]source{
	TeamMembershipMails:  {due: "occurred_at"},
	PrivilegeNoticeMails: {due: "occurred_at"},
	ManagementTermMails:  {due: "occurred_at"},
	TeamInvitations:      {where: "mail_queued_at IS NOT NULL", due: "mail_queued_at"},
	// An approver's mail waits until 24 hours after their last one.
	AccessRequestMails: {due: `CASE WHEN recipient_id IS NULL OR notice NOT IN ('new', 'reminder') THEN occurred_at
		ELSE GREATEST(occurred_at, (SELECT quiet_until FROM access_request_approvers a WHERE a.recipient_id = access_request_mails.recipient_id)) END`},
	AccessReviewMails: {due: "due_at"},
	EventStatusMails:  {where: "done_at IS NULL", due: "created_at"},
	// A Ticket's new Notification (a resend, a change of kind) writes
	// created_at again.
	TicketNotifications:      {due: "created_at"},
	EventUpdateNotifications: {due: "created_at + make_interval(secs => $2::float8)"},
	EventMessages:            {where: "status IN ('queued', 'sending')", due: "due_at"},
	// A request mail waits for the person's day to end and may be pushed
	// later; core keeps no first due time. Untried: its planned time. Tried
	// and failed: since it was queued (an upper bound).
	FeedbackMails:      {where: "done_at IS NULL", due: "CASE WHEN attempts = 0 THEN next_attempt_at ELSE created_at END"},
	EventReminderMails: {where: "done_at IS NULL", due: "created_at"},
	// An Award certificate's mail waits for its switch
	// (AWARD_CERTIFICATE_NOTIFICATION) under this code.
	CertificateMails: {where: "status = 'queued' AND error_code <> 'award_mail_off'", due: "created_at"},
	AttendanceMails:  {where: "done_at IS NULL", due: "created_at + make_interval(secs => $3::float8)"},
	// A draft Event's mail waits for it to be published without counting a
	// try; the same rule as feedback_mails.
	DoorStaffNotifications:   {due: "CASE WHEN attempts = 0 THEN next_attempt_at ELSE created_at + make_interval(secs => $4::float8) END"},
	CoOrganizerNotifications: {due: "created_at + make_interval(secs => $5::float8)"},
	// A job may be written for later (a file still being scanned); a failed
	// one counts from its first failure.
	NewsPublications:  {where: "state = 'pending'", due: "COALESCE(first_failed_at, next_attempt_at)"},
	NewsNotices:       {where: "done_at IS NULL", due: "due_at"},
	NewsMailOutbox:    {where: "state = 'pending'", due: "created_at"},
	NewsRevalidations: {due: "created_at"},
	MediaCDNPurges:    {due: "queued_at"},
	// A problem report team notice is written due up to an hour later, a
	// task's notice and one of a person's own record minutes later, one of
	// a Team's work minutes to hours later: each counts from then, or from
	// its first try.
	MailOutbox: {where: "done_at IS NULL", due: "CASE WHEN kind IN ('problem_reported', 'task_assigned', 'task_reviewed', 'guest_items_linked', 'app_role_changed', 'certificate_revoked', " +
		"'competition_entry_added', 'competition_entry_removed', 'competition_result_published', 'team_meeting_reminder', 'team_meeting_changed', 'team_minutes_published', 'team_task_due_soon', 'team_task_changed', " +
		"'team_poll_opened', 'team_poll_closing', 'team_notice_posted', 'team_weekly_digest', 'team_status_reminder') THEN COALESCE(first_tried_at, next_attempt_at) ELSE created_at END"},
	// A Welcome mail whose try may have reached SkyNotify and is not
	// answered for good yet; one owed and never tried is the user sync's
	// to find, not a row's.
	UserWelcomes: {where: "welcome_tried_at IS NOT NULL AND welcome_sent_at IS NULL", due: "welcome_tried_at"},
	// Core's events: due when written; a mark, when first made (a mark
	// before a write waits 2 minutes on purpose, counted in its age).
	CoreEventOutbox:   {due: "created_at"},
	MemberStateChecks: {due: "created_at"},
}

// Delays are the fixed waits a row is written with before it is due: the
// owning packages' constants, handed in by main (this package imports none
// of them).
type Delays struct {
	// EventUpdate: event.UpdateNotificationWindow.
	EventUpdate time.Duration
	// Attendance: ticket.AttendanceMailDelay.
	Attendance time.Duration
	// DoorStaff: event.DoorStaffMailDelay.
	DoorStaff time.Duration
	// CoOrganizer: event.CoOrganizerMailDelay.
	CoOrganizer time.Duration
}

// query reads every outbox in one statement: one cheap aggregate per table,
// on the indexes the workers claim by.
func query() string {
	parts := make([]string, 0, len(Outboxes))
	for _, o := range Outboxes {
		s := sources[o.Name]
		where := ""
		if s.where != "" {
			where = " WHERE " + s.where
		}
		parts = append(parts, fmt.Sprintf("SELECT '%s'::text, count(*), min(due) FILTER (WHERE due <= $1::timestamptz) FROM (SELECT %s AS due FROM %s%s) AS %s",
			o.Name, s.due, o.Name, where, o.Name))
	}
	return strings.Join(parts, "\nUNION ALL\n")
}

// Reading is one outbox as read: its pending rows and the earliest due time
// among those already due (nil: none).
type Reading struct {
	Outbox    string
	Pending   int64
	OldestDue *time.Time
}

type reader func(ctx context.Context, now time.Time) ([]Reading, error)

func postgresReader(pool *pgxpool.Pool, delays Delays) reader {
	sql := query()
	return func(ctx context.Context, now time.Time) ([]Reading, error) {
		rows, err := pool.Query(ctx, sql, now, delays.EventUpdate.Seconds(), delays.Attendance.Seconds(),
			delays.DoorStaff.Seconds(), delays.CoOrganizer.Seconds())
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []Reading
		for rows.Next() {
			var r Reading
			if err := rows.Scan(&r.Outbox, &r.Pending, &r.OldestDue); err != nil {
				return nil, err
			}
			out = append(out, r)
		}
		return out, rows.Err()
	}
}

// Gauges are the outboxes' backlog, read every RefreshInterval (Maintain),
// and the given-up counts. A failed read keeps the last values.
type Gauges struct {
	read     reader
	counters *counters
	now      func() time.Time

	mu         sync.Mutex
	readings   map[string]Reading
	readAt     time.Time
	readErrors int64
}

// NewGauges reads the outboxes from pool.
func NewGauges(pool *pgxpool.Pool, delays Delays) *Gauges {
	return newGauges(postgresReader(pool, delays), given)
}

func newGauges(read reader, c *counters) *Gauges {
	return &Gauges{read: read, counters: c, now: time.Now}
}

// Refresh reads every outbox once, within readTimeout.
func (g *Gauges) Refresh(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	now := g.now().UTC()
	readings, err := g.read(ctx, now)
	g.mu.Lock()
	defer g.mu.Unlock()
	if err != nil {
		g.readErrors++
		return fmt.Errorf("outbox gauges: %w", err)
	}
	g.readings = make(map[string]Reading, len(readings))
	for _, r := range readings {
		g.readings[r.Outbox] = r
	}
	g.readAt = now
	return nil
}

// Maintain refreshes g at once and every interval until ctx is cancelled;
// onError hears of a failed read. The channel closes once it has stopped.
func Maintain(ctx context.Context, g *Gauges, interval time.Duration, onError func(error)) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			if err := g.Refresh(ctx); err != nil && ctx.Err() == nil && onError != nil {
				onError(err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}

// Prometheus is every outbox's backlog as last read (nothing before the
// first read) and the given-up counts, in Prometheus' text format.
func (g *Gauges) Prometheus() string {
	if g == nil {
		return ""
	}
	g.mu.Lock()
	readings, readAt, readErrors := g.readings, g.readAt, g.readErrors
	g.mu.Unlock()
	var out strings.Builder
	if readings != nil {
		out.WriteString("# TYPE skylab_outbox_pending gauge\n")
		for _, o := range Outboxes {
			fmt.Fprintf(&out, "skylab_outbox_pending{outbox=%q} %d\n", o.Name, readings[o.Name].Pending)
		}
		out.WriteString("# TYPE skylab_outbox_oldest_pending_seconds gauge\n")
		for _, o := range Outboxes {
			var age int64
			if due := readings[o.Name].OldestDue; due != nil {
				age = int64(max(readAt.Sub(*due), 0) / time.Second)
			}
			fmt.Fprintf(&out, "skylab_outbox_oldest_pending_seconds{outbox=%q} %d\n", o.Name, age)
		}
	}
	out.WriteString(g.counters.prometheus())
	fmt.Fprintf(&out, "# TYPE skylab_outbox_read_errors_total counter\nskylab_outbox_read_errors_total %d\n", readErrors)
	var last int64
	if !readAt.IsZero() {
		last = readAt.Unix()
	}
	fmt.Fprintf(&out, "# TYPE skylab_outbox_last_read_timestamp_seconds gauge\nskylab_outbox_last_read_timestamp_seconds %d\n", last)
	return out.String()
}
