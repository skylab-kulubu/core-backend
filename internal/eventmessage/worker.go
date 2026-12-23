package eventmessage

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// TicketVersion freezes the actual ownership column, not the subject
// inferred from a verified address. Unlink can clear it without touching
// updated_at. An unowned Ticket and a linked Ticket are distinct even
// when both currently resolve to the same subject.
type TicketVersion struct {
	OwnerID   *uuid.UUID
	UpdatedAt time.Time
}

func ticketVersion(t ticket.Ticket) TicketVersion {
	v := TicketVersion{UpdatedAt: t.UpdatedAt}
	if t.OwnerID != nil {
		owner := *t.OwnerID
		v.OwnerID = &owner
	}
	return v
}

func (v TicketVersion) sameOwner(t ticket.Ticket) bool {
	if v.OwnerID == nil || t.OwnerID == nil {
		return v.OwnerID == t.OwnerID
	}
	return *v.OwnerID == *t.OwnerID
}

// Queue fences every write by claim token. Reserve records the delivery
// identity before a request can leave core. A replay under a different
// identity, or a group overlapping a completed send, must return false.
// Reserve also renews the lease atomically and preserves the original
// email preference on uncertain retries. RecordSend uses that preference
// only when the remote endpoint confirms a prior, different request.
type Queue interface {
	Expire(context.Context) (int64, error)
	Claim(context.Context, time.Duration) (Job, bool, error)
	Reserve(context.Context, Job, Recipient, map[uuid.UUID]TicketVersion, time.Duration, bool) (reserved, fresh bool, err error)
	Release(context.Context, Job, Recipient) error
	RecordSend(context.Context, Job, Recipient, bool, bool, bool) error
	Retry(context.Context, Job, time.Duration) error
	Finish(context.Context, Job, Status) error
}

var _ Queue = (*PostgresStore)(nil)

type Snapshot struct {
	Event    Event
	Template TemplateData
	Tickets  []ticket.Ticket
	Owners   map[uuid.UUID]user.User
	Verified map[string]commpref.VerifiedAddress
}

// DeliverySource reads all statuses, owners and address proofs on each
// claim. Verify checks the current Event and that the exact recipient
// (including guest address, access key and ownership) is still eligible.
// Uncertain reads must return an error. A definite withdrawal returns false.
type DeliverySource interface {
	Snapshot(context.Context, Job) (Snapshot, error)
	Verify(context.Context, Job, Recipient, map[uuid.UUID]TicketVersion) (Event, bool, error)
}

type Preferences interface {
	EventChannels(context.Context, commpref.Kind, []uuid.UUID) (map[uuid.UUID][]commpref.Channel, error)
}

// Delivery is for the event.message transport only. Members always have
// explicit AllowedChannels, even when only the inbox remains. The transport
// must use the supplied key for either endpoint and honor context deadlines.
type Delivery struct {
	Key             string         `json:"-"`
	Sub             uuid.UUID      `json:"-"`
	Email           string         `json:"-"`
	Variables       map[string]any `json:"-"`
	AllowedChannels []string       `json:"-"`
	ExpiresAt       time.Time      `json:"-"`
}

type Worker struct {
	Queue       Queue
	Source      DeliverySource
	Preferences Preferences
	Page        ticket.PageConfig
	Send        func(context.Context, Delivery) error
	Enabled     func() bool
	Now         func() time.Time
}

type Report struct {
	Expired                     int64
	Accepted, Rejected, Skipped int
	Retried, Failed             bool
	// Claimed says that the pass took a message, so another may be due.
	Claimed bool
}

const deliveryLease = time.Minute

var ErrWorker = errors.New("event message: worker unavailable")

func (w Worker) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

func (w Worker) stopped(ctx context.Context) bool {
	return ctx.Err() != nil || w.Enabled == nil || !w.Enabled()
}

// Pass expires old messages even with sending off, then handles at most
// one claim. Do not expose errors from a directory, database or transport.
func (w Worker) Pass(ctx context.Context) (Report, error) {
	var report Report
	if w.Queue == nil {
		return report, ErrWorker
	}
	n, err := w.Queue.Expire(ctx)
	if err != nil {
		return report, ErrWorker
	}
	report.Expired = n
	if w.stopped(ctx) {
		return report, ctx.Err()
	}
	if w.Source == nil || w.Preferences == nil || w.Send == nil {
		return report, ErrWorker
	}
	job, ok, err := w.Queue.Claim(ctx, deliveryLease)
	if err != nil {
		return report, ErrWorker
	}
	if !ok {
		return report, nil
	}
	report.Claimed = true
	err = w.deliver(ctx, job, &report)
	if ctx.Err() != nil {
		return report, ctx.Err()
	}
	if errors.Is(err, ErrLeaseLost) {
		return report, ErrLeaseLost
	}
	if err != nil {
		return report, ErrWorker
	}
	return report, nil
}

// Drain repeats Pass while the previous one claimed a message, at most
// limit times, so that messages due together do not each wait for another
// tick. Every pass claims, leases and fences exactly as a single one. The
// first error or a pass without a claim ends the round. A claim moves the
// row's next attempt past the lease, so no message repeats within a round.
func (w Worker) Drain(ctx context.Context, limit int, record func(Report, error)) {
	for range limit {
		report, err := w.Pass(ctx)
		record(report, err)
		if err != nil || !report.Claimed || ctx.Err() != nil {
			return
		}
	}
}

func (w Worker) deliver(ctx context.Context, job Job, report *Report) error {
	deadline := job.CreatedAt.Add(GiveUpAfter)
	fail := func() error {
		report.Failed = true
		return w.Queue.Finish(ctx, job, Failed)
	}
	retry := func() error {
		remaining := deadline.Sub(w.now())
		if remaining <= 0 {
			return fail()
		}
		delay := 30 * time.Second
		for i := 1; i < job.Attempts && delay < remaining; i++ {
			delay *= 2
		}
		report.Retried = true
		return w.Queue.Retry(ctx, job, min(delay, remaining))
	}
	if job.Status != Sending || job.StartedAt.Before(job.DueAt()) || !w.now().Before(deadline) {
		return fail()
	}
	// The store and worker clocks can differ slightly after a claim.
	if job.StartedAt.After(w.now()) {
		return retry()
	}
	snapshot, err := w.Source.Snapshot(ctx, job)
	if errors.Is(err, ErrNotFound) {
		return fail()
	}
	if err != nil {
		return retry()
	}
	// CheckDelivery can transition a Schedule to Failed. The claim given
	// back to Finish must still be the original Sending row.
	schedule := job.Schedule
	if schedule.CheckDelivery(w.now(), snapshot.Event) != nil || snapshot.Template.EventID != job.EventID || job.Draft.Validate() != nil {
		return fail()
	}
	recipients, versions, err := snapshot.audience(job)
	if err != nil {
		return retry()
	}
	for _, r := range recipients {
		if w.stopped(ctx) {
			return ctx.Err()
		}
		if !w.now().Before(deadline) {
			return fail()
		}
		d, err := w.delivery(ctx, job, r, snapshot.Template)
		if err != nil {
			return retry()
		}
		event, current, err := w.Source.Verify(ctx, job, r, versions)
		if errors.Is(err, ErrNotFound) {
			return fail()
		}
		if err != nil {
			return retry()
		}
		if schedule.CheckDelivery(w.now(), event) != nil {
			return fail()
		}
		if !current {
			report.Skipped++
			continue
		}
		if w.stopped(ctx) {
			return ctx.Err()
		}
		guest := r.Sub == uuid.Nil
		emailOff := !guest && !slices.Contains(d.AllowedChannels, "email")
		// The transient guest address binds a reservation to its destination.
		// Never pass the guest link or access key to the queue.
		identity := Recipient{Sub: r.Sub, TicketIDs: r.TicketIDs, Email: r.Email}
		// Bound the HTTP attempt from BEFORE the database call. A late reply
		// does not extend the lease. No external reads remain after Reserve.
		started := w.now()
		if !started.Before(deadline) {
			return fail()
		}
		leaseEnd := started.Add(deliveryLease)
		ok, fresh, err := w.Queue.Reserve(ctx, job, identity, versions, deliveryLease, emailOff)
		if errors.Is(err, ErrLeaseLost) {
			return ErrLeaseLost
		}
		if err != nil {
			return retry()
		}
		if !ok {
			report.Skipped++
			continue
		}
		attempted, err := w.attempt(ctx, d, leaseEnd)
		// Never drop evidence from an earlier uncertain request. Only a fresh
		// reservation with a definitive non-send can be released, under this claim.
		if fresh && (!attempted || definitelyRefused(err)) {
			if releaseErr := w.Queue.Release(ctx, job, identity); releaseErr != nil {
				return releaseErr
			}
		}
		if !attempted {
			if errors.Is(err, ErrExpired) {
				return fail()
			}
			return err
		}
		accepted := err == nil
		replay := false
		if err != nil {
			var refused *mail.SendError
			if !errors.As(err, &refused) || !refused.Permanent() {
				return retry()
			}
			reused := "notification.idempotency_key_reused"
			if guest {
				reused = "mail_task.idempotency_key_reused"
			}
			replay = refused.Status == 422 && refused.Code == reused
			accepted = replay
		}
		if err := w.Queue.RecordSend(ctx, job, identity, accepted, emailOff, replay); err != nil {
			return err
		}
		if accepted {
			report.Accepted++
		} else {
			report.Rejected++
		}
	}
	if job.Counts.People+report.Accepted == 0 || !w.now().Before(deadline) {
		return fail()
	}
	return w.Queue.Finish(ctx, job, Sent)
}

func (w Worker) delivery(ctx context.Context, job Job, r Recipient, info TemplateData) (Delivery, error) {
	d := Delivery{Sub: r.Sub, Email: r.Email, Key: DeliveryKey(job.ID, r.Sub, r.TicketIDs[0]), ExpiresAt: job.CreatedAt.Add(GiveUpAfter)}
	if d.Key == "" {
		return Delivery{}, ErrWorker
	}
	guest := r.Sub == uuid.Nil
	if guest {
		info.TicketURL = w.Page.Link(r.AccessKey)
	} else {
		allowed, err := w.Preferences.EventChannels(ctx, commpref.KindMessages, []uuid.UUID{r.Sub})
		if err != nil || allowed[r.Sub] == nil {
			return Delivery{}, ErrWorker
		}
		d.AllowedChannels = make([]string, 0, len(allowed[r.Sub]))
		for _, ch := range allowed[r.Sub] {
			if ch != commpref.ChannelEmail && ch != commpref.ChannelPush {
				return Delivery{}, ErrWorker
			}
			d.AllowedChannels = append(d.AllowedChannels, string(ch))
		}
	}
	vars, err := job.Variables(info, guest)
	if err != nil {
		return Delivery{}, err
	}
	d.Variables = vars
	return d, nil
}

// audience restricts selection to the first claim without mutating the source.
func (snapshot Snapshot) audience(job Job) ([]Recipient, map[uuid.UUID]TicketVersion, error) {
	// Preserve the address safeguards of out-of-audience owners. A new
	// Ticket or a promotion into a different audience cannot join on retry.
	tickets := slices.Clone(snapshot.Tickets)
	versions := make(map[uuid.UUID]TicketVersion, len(tickets))
	for i := range tickets {
		t := &tickets[i]
		if t.CreatedAt.After(job.StartedAt) || (len(job.Audience) == 1 && t.StatusChangedAt != nil && t.StatusChangedAt.After(job.StartedAt)) {
			t.Status = ticket.StatusCancelled
		}
		versions[t.ID] = ticketVersion(*t)
	}
	recipients, err := SelectRecipients(job.EventID, job.Audience, tickets, snapshot.Owners, snapshot.Verified)
	return recipients, versions, err
}

// reach applies the delivery rule to audience on a snapshot from Current.
// Send and the holder's list use it, so they cannot disagree with delivery
// about a shared, disabled or otherwise known address.
func (snapshot Snapshot) reach(eventID uuid.UUID, audience []Group) ([]Recipient, error) {
	return SelectRecipients(eventID, audience, snapshot.Tickets, snapshot.Owners, snapshot.Verified)
}

// attempt caps the transport deadline by the remaining lease and message
// lifetime. The boolean says whether the transport was actually invoked.
func (w Worker) attempt(ctx context.Context, d Delivery, leaseEnd time.Time) (bool, error) {
	if w.stopped(ctx) {
		return false, ctx.Err()
	}
	clock := time.Now()
	now := w.now()
	timeout := min(deliveryLease/2, d.ExpiresAt.Sub(now), leaseEnd.Sub(now))
	call, cancel := context.WithDeadline(ctx, clock.Add(timeout))
	defer cancel()
	now = w.now()
	if !now.Before(d.ExpiresAt) {
		return false, ErrExpired
	}
	if call.Err() != nil || !now.Before(leaseEnd) {
		return false, ErrLeaseLost
	}
	return true, w.Send(call, d)
}

// A timeout, disconnection or 5xx may follow an accepted request.
func definitelyRefused(err error) bool {
	var refused *mail.SendError
	if !errors.As(err, &refused) {
		return false
	}
	switch refused.Status {
	case 401, 403, 404, 429:
		return true
	case 422:
		return refused.Code == "notification.type_unknown"
	}
	return false
}
