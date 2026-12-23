package attendancemail

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/organizer"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// The day's summary (docs/attendance-mail.md, "The day's summary"): once the
// last live Session of an EventDay is over, each Ticket with a Check-in that
// day hears which Sessions it attended and what is left for the certificate.
// No scan queues it: a pass plans the day, once, and everything the mail says
// is read again when it goes.

const (
	// DefaultSummaryDelay is how long after the day's last Session the
	// summary is planned when ATTENDANCE_SUMMARY_DELAY is unset.
	DefaultSummaryDelay = 30 * time.Minute
	// SummaryWindow bounds the planning, as the feedback mail's AutoWindow: a
	// day that ended longer ago is not told (an Event published again, or
	// its switch turned on, long after).
	SummaryWindow = 7 * 24 * time.Hour
	// planInterval is how often a replica looks for days that are over.
	planInterval = time.Minute
	// rearmAfter is how long the row saying since when the summary is on may
	// be missing before a worker that has it on writes it again. A replica
	// started with the setting off removes the row; the one it replaces
	// stops well within this.
	rearmAfter = 10 * time.Minute
)

// SummaryQueue is what the day's summary needs of the queue.
type SummaryQueue interface {
	// SummaryOn records that the summary is on since now, unless it says so
	// already.
	SummaryOn(ctx context.Context, now time.Time) error
	// SummaryOff forgets since when it was on: turned on again, it starts
	// from then.
	SummaryOff(ctx context.Context) error
	// PlanSummaries queues the summary of each day that was over delay ago:
	// a row for each active Ticket with a Check-in that day. One replica plans
	// at a time.
	PlanSummaries(ctx context.Context, now time.Time, delay time.Duration) (Plan, error)
	// SummaryState reports whether the address of the claimed summary was
	// told of the day already, and whether the Event's attendance is closed.
	SummaryState(ctx context.Context, claimed Mail) (told, closed bool, err error)
	// SummaryRows are the open rows, not held by another pass, that go with
	// the claimed summary: those of the address's other Tickets that day,
	// and the day's receipts of these Tickets still waiting, due or not,
	// tried or not.
	SummaryRows(ctx context.Context, claimed Mail, now time.Time) ([]Mail, error)
	// Release gives the claimed row back untried, due at at.
	Release(ctx context.Context, claimed Mail, at time.Time) error
}

// summaryClock is when a replica plans next, and whether it said since when
// the summary is on.
type summaryClock struct {
	next    time.Time
	armed   bool
	missing time.Time
}

// planErrors counts the plannings that failed in this process: a day's, or a
// whole pass's before it came to the days.
var planErrors atomic.Int64

// Metrics is the day's summary's counter for /v1/metrics
// (docs/attendance-mail.md). No Event or person appears.
type Metrics struct{}

func (Metrics) Prometheus() string {
	return fmt.Sprintf("# TYPE skylab_attendance_summary_plan_errors_total counter\nskylab_attendance_summary_plan_errors_total %d\n", planErrors.Load())
}

// plan plans the days that are over, at most once a planInterval. A day that
// fails is logged, counted and tried again by a later pass; it stops neither
// the other days nor the mails waiting.
func (s *Service) plan(ctx context.Context) (days, rows int, err error) {
	now := s.now().UTC()
	clock := &s.summary
	if s.config.SummaryType == "" || now.Before(clock.next) {
		return 0, 0, nil
	}
	if !clock.armed {
		if err := s.config.Queue.SummaryOn(ctx, now); err != nil {
			return 0, 0, err
		}
		clock.armed, clock.missing = true, time.Time{}
	}
	plan, err := s.config.Queue.PlanSummaries(ctx, now, s.config.SummaryDelay)
	if err != nil {
		return 0, 0, err
	}
	for _, failed := range plan.Failed {
		planErrors.Add(1)
		s.logger.Printf("attendance mail: a day's summary could not be planned and is tried again: %v", failed)
	}
	clock.next = now.Add(planInterval)
	switch {
	case plan.On:
		clock.missing = time.Time{}
	case clock.missing.IsZero():
		clock.missing = now
	case now.Sub(clock.missing) >= rearmAfter:
		clock.armed = false
	}
	return plan.Days, plan.Rows, nil
}

// settled is a row done with, and how.
type settled struct {
	row     Mail
	outcome Outcome
}

// summaryDelivery is one summary mail: the claimed row first and the
// address's other Tickets' (rows), the receipts it takes along, those
// rows found to be no news on the way (settled), and how it went.
type summaryDelivery struct {
	rows, receipts []Mail
	settled        []settled
	outcome        Outcome
}

// sendSummary sends the claimed summary and writes down how each row went.
func (s *Service) sendSummary(ctx context.Context, claimed Mail, report *Report) error {
	d := summaryDelivery{rows: []Mail{claimed}}
	sendErr := s.deliverSummary(ctx, &d, report)
	if sendErr != nil && ctx.Err() != nil {
		// Stopping: the leases run out and another pass takes the rows.
		return ctx.Err()
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	q, at := s.config.Queue, s.now().UTC()
	var errs []error
	for _, done := range d.settled {
		errs = append(errs, q.Finish(writeCtx, done.row, at, done.outcome))
	}
	if sendErr != nil {
		report.Retried++
		s.logger.Printf("attendance mail: a day's summary failed and is tried again: %v", sendErr)
		for _, m := range d.rows {
			errs = append(errs, q.Retry(writeCtx, m, at.Add(backoff(claimed.Attempts+1))))
		}
	} else {
		for i, m := range d.rows {
			outcome := d.outcome
			if i > 0 && (outcome == Sent || outcome == Uncertain) {
				outcome = Merged
			}
			errs = append(errs, q.Finish(writeCtx, m, at, outcome))
		}
	}
	// A summary that went said what the receipts would; one that did not
	// leaves them as they were.
	for _, m := range d.receipts {
		if sendErr == nil && (d.outcome == Sent || d.outcome == Uncertain) {
			errs = append(errs, q.Finish(writeCtx, m, at, Merged))
		} else {
			errs = append(errs, q.Release(writeCtx, m, at))
		}
	}
	return errors.Join(errs...)
}

// deliverSummary sends d's claimed row's mail with the rows that go along;
// an error when a later try may pass.
func (s *Service) deliverSummary(ctx context.Context, d *summaryDelivery, report *Report) error {
	claimed := d.rows[0]
	if s.now().Sub(claimed.CreatedAt) > GiveUpAfter {
		report.Expired++
		outbox.GaveUp(outbox.AttendanceMails, outbox.Expired, 1)
		d.outcome = Expired
		return nil
	}
	ev, err := s.config.Events.GetIncludingArchived(ctx, claimed.EventID)
	if err != nil && !errors.Is(err, event.ErrNotFound) {
		return err
	}
	if err != nil || ev.ArchivedAt != nil || ev.Status != event.StatusPublished ||
		s.config.SummaryType == "" || !on(ev.AttendanceSummaryMail) || claimed.EventDayID == nil {
		report.Dropped++
		d.outcome = Dropped
		return nil
	}
	told, closed, err := s.config.Queue.SummaryState(ctx, claimed)
	if err != nil {
		return err
	}
	if told {
		report.Merged++
		d.outcome = Merged
		return nil
	}
	first, outcome, err := s.summaryPart(ctx, ev, claimed)
	if err != nil {
		return err
	}
	if outcome != "" {
		report.count(outcome)
		d.outcome = outcome
		return nil
	}
	parts := []summaryPart{first}
	along, err := s.config.Queue.SummaryRows(ctx, claimed, s.now().UTC())
	if err != nil {
		return err
	}
	for _, m := range along {
		row, ok, err := s.config.Queue.ClaimSibling(ctx, m.ID, s.now().UTC(), lease)
		if err != nil {
			return err
		}
		if !ok {
			// Another pass sends it: it was on its way before this one.
			continue
		}
		if row.Kind == KindRecorded {
			// An undone Check-in's receipt is dropped, not merged: a new scan
			// queues it again.
			present, err := s.config.Queue.Present(ctx, row)
			if err != nil {
				d.receipts = append(d.receipts, row)
				return err
			}
			if present {
				d.receipts = append(d.receipts, row)
			} else {
				report.Dropped++
				d.settled = append(d.settled, settled{row, Dropped})
			}
			continue
		}
		part, outcome, err := s.summaryPart(ctx, ev, row)
		if err != nil {
			d.rows = append(d.rows, row)
			return err
		}
		if outcome != "" {
			report.count(outcome)
			d.settled = append(d.settled, settled{row, outcome})
			continue
		}
		d.rows = append(d.rows, row)
		parts = append(parts, part)
	}
	to := first
	for _, part := range parts {
		if part.to.Sub != uuid.Nil {
			// A member hears in their inbox too.
			to = part
			break
		}
	}
	source := mail.NotificationSource{Kind: "event", Ref: ev.ID.String()}
	// No expiry: the Event is over by now, and with its end the inbox item
	// would be gone minutes after it came.
	err = s.config.Mail.AttendanceMail(ctx, s.config.SummaryType, summaryKey(claimed), to.to,
		s.summaryVars(ev, claimed, to.firstName, parts, closed), source, nil)
	var refused *mail.SendError
	switch {
	case errors.Is(err, mail.ErrMaybeDelivered):
		report.Uncertain++
		d.outcome = Uncertain
		return nil
	case errors.As(err, &refused) && refused.NotificationKeyReused():
		// An earlier try went, its answer was lost and the counts changed
		// since.
	case errors.As(err, &refused) && refused.Permanent():
		report.Rejected++
		outbox.GaveUp(outbox.AttendanceMails, outbox.Refused, 1)
		d.outcome = Rejected
		return nil
	case err != nil:
		return err
	}
	report.Sent++
	report.Merged += len(d.rows) - 1 + len(d.receipts)
	d.outcome = Sent
	return nil
}

// count adds a row that is not sent.
func (r *Report) count(outcome Outcome) {
	if outcome == Skipped {
		r.Skipped++
	} else {
		r.Dropped++
	}
}

// summaryKey is the summary's Idempotency-Key: the address's first Ticket
// and the day, whichever of its rows leads the try.
func summaryKey(claimed Mail) string {
	if claimed.LeadTicketID != nil {
		claimed.TicketID = *claimed.LeadTicketID
	}
	return IdempotencyKey(KindSummary, []Mail{claimed})
}

// summaryPart is one Ticket of the summary: its holder and its Check-ins.
type summaryPart struct {
	to        mail.TicketHolder
	firstName string
	progress  Progress
}

// summaryPart reads the Ticket of m as it is now. An outcome other than
// empty is how the row is done with instead: Dropped when the Ticket is not
// active, the day is not over (put off since it was planned), gone or without
// a live Session, or the Ticket has no Check-in left on it; Skipped when
// there is nobody to write to.
func (s *Service) summaryPart(ctx context.Context, ev event.Event, m Mail) (summaryPart, Outcome, error) {
	t, err := s.config.Tickets.Get(ctx, m.TicketID)
	if errors.Is(err, ticket.ErrNotFound) {
		return summaryPart{}, Dropped, nil
	}
	if err != nil {
		return summaryPart{}, "", err
	}
	if !t.Active() || t.EventID != ev.ID {
		return summaryPart{}, Dropped, nil
	}
	progress, err := s.config.Queue.Progress(ctx, ev.ID, t.ID, nil)
	if err != nil {
		return summaryPart{}, "", err
	}
	sessions, over := daySessions(progress, *m.EventDayID, s.now())
	attended := false
	for _, sess := range sessions {
		attended = attended || progress.Attended[sess.ID]
	}
	if !over || !attended {
		return summaryPart{}, Dropped, nil
	}
	to, firstName, ok, err := s.recipientOf(ctx, t)
	if err != nil {
		return summaryPart{}, "", err
	}
	if !ok {
		return summaryPart{}, Skipped, nil
	}
	return summaryPart{to: to, firstName: firstName, progress: progress}, "", nil
}

// daySessions are the live Sessions of the current day, in order, and
// whether the last of them is over at now.
func daySessions(p Progress, day uuid.UUID, now time.Time) ([]Session, bool) {
	if dayIndex(p, day) < 0 {
		return nil, false
	}
	var out []Session
	for _, sess := range p.Sessions {
		if sess.DayID != day {
			continue
		}
		if sess.Ends == nil || sess.Ends.After(now) {
			return nil, false
		}
		out = append(out, sess)
	}
	return out, len(out) > 0
}

func dayIndex(p Progress, day uuid.UUID) int {
	for i, d := range p.Days {
		if d.ID == day {
			return i
		}
	}
	return -1
}

// daySlot is a Session of the day as the summary lists it.
type daySlot struct {
	Time     string `json:"Time"`
	Title    string `json:"Title"`
	Attended bool   `json:"Attended"`
}

// summaryVars are the type's variables, exactly those of skynotify-frontend
// emails/event-attendance-day-summary.tsx, every one always there. The day's
// Sessions are attended on any of the address's Tickets; the certificate goes
// to one Ticket, so its counts are the Ticket's nearest to it.
func (s *Service) summaryVars(ev event.Event, m Mail, firstName string, parts []summaryPart, closed bool) map[string]any {
	day := *m.EventDayID
	p := parts[0].progress
	sessions, _ := daySessions(p, day, s.now())
	slots, dayAttended := []daySlot{}, 0
	for _, sess := range sessions {
		slot := daySlot{Time: s.span(sess.Start, sess.End), Title: sess.Title}
		for _, part := range parts {
			slot.Attended = slot.Attended || part.progress.Attended[sess.ID]
		}
		if slot.Attended {
			dayAttended++
		}
		slots = append(slots, slot)
	}
	c := s.counts(ev, p)
	for _, part := range parts[1:] {
		other := s.counts(ev, part.progress)
		if (other.eligible() && !c.eligible()) || (other.eligible() == c.eligible() && other.attended > c.attended) {
			c, p = other, part.progress
		}
	}
	last := lastDay(p, day)
	return map[string]any{
		"FirstName":       firstName,
		"EventName":       ev.Name,
		"EventId":         ev.ID.String(),
		"OwnerTeam":       organizer.Name(ev.OwnerTeam),
		"DayLabel":        s.dayLabel(m.EntryDate, dayIndex(p, day), len(p.Days)),
		"DaySessions":     slots,
		"DayAttended":     dayAttended,
		"DayTotal":        len(slots),
		"HasRule":         c.hasRule,
		"Attended":        c.attended,
		"CountedTotal":    c.counted,
		"MinRequired":     c.min,
		"Remaining":       c.remaining(),
		"MissingRequired": c.missingRequired,
		"MissedRequired":  c.missedRequired,
		"Eligible":        c.eligible(),
		"IsLastDay":       last,
		"CertificateNote": s.certificateNote(ev, c, p, last, closed),
	}
}

// eligible is the certificate rule's decision (certificate.Eligible) on the
// counts.
func (c counts) eligible() bool {
	return c.hasRule && c.attended >= c.min && len(c.missingRequired) == 0 && len(c.missedRequired) == 0
}

// remaining is how many counted Sessions the threshold still takes.
func (c counts) remaining() int { return max(c.min-c.attended, 0) }

// lastDay reports whether no live Session of another day ends after the
// day's last one.
func lastDay(p Progress, day uuid.UUID) bool {
	var end time.Time
	for _, sess := range p.Sessions {
		if sess.DayID == day && sess.Ends != nil && sess.Ends.After(end) {
			end = *sess.Ends
		}
	}
	for _, sess := range p.Sessions {
		if sess.DayID != day && (sess.Ends == nil || sess.Ends.After(end)) {
			return false
		}
	}
	return true
}

// The summary's one line about the certificate.
const (
	noteSoon     = "Sertifikan katılım kapanınca gelecek."
	noteByHand   = "Sertifikan, düzenleyen katılımı kapatınca gelecek."
	noteMet      = "Sertifika koşulunu sağladın."
	noteNotMet   = "Bu etkinlikte sertifika koşulu sağlanmadı."
	noteRequired = "Sertifika için zorunlu oturumlara katılman gerekiyor."
)

// certificateNote says what is left for the certificate; empty without a
// rule. The condition is out of reach before the last day too once a required
// Session was missed, or fewer counted Sessions are left than it takes.
func (s *Service) certificateNote(ev event.Event, c counts, p Progress, last, closed bool) string {
	switch {
	case !c.hasRule:
		return ""
	case c.eligible() && last && !closed && ev.AttendanceAutoFinalize:
		return noteSoon
	case c.eligible() && last && !closed:
		return noteByHand
	case c.eligible():
		return noteMet
	case last || len(c.missedRequired) > 0 || c.remaining() > s.toCome(p):
		return noteNotMet
	case c.remaining() > 0:
		return "Sertifika için " + strconv.Itoa(c.remaining()) + " oturum daha gerekiyor."
	default:
		return noteRequired
	}
}

// toCome counts the counted Sessions not attended that are not over.
func (s *Service) toCome(p Progress) int {
	n := 0
	for _, sess := range p.Sessions {
		if sess.Counted && !p.Attended[sess.ID] && (sess.Ends == nil || sess.Ends.After(s.now())) {
			n++
		}
	}
	return n
}
