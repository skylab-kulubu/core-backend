package eventmessage

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type workerFixture struct {
	t            *testing.T
	job          Job
	snap         Snapshot
	now          time.Time
	on           bool
	claimed      atomic.Bool
	releases     int
	afterReserve func()
	reserved     map[uuid.UUID]string
	firstOff     map[uuid.UUID]bool
	done         map[uuid.UUID]bool
	channels     []commpref.Channel
	calls        []Delivery
	response     error
	renew        func() error
	verify       func() (Event, bool, error)
	delay        time.Duration
	result       Status
}

func newWorkerFixture(t *testing.T) (*workerFixture, Worker) {
	eventID, sub := uuid.New(), uuid.New()
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	f := &workerFixture{t: t, on: true, now: now, channels: []commpref.Channel{}, reserved: map[uuid.UUID]string{}, firstOff: map[uuid.UUID]bool{}, done: map[uuid.UUID]bool{}}
	f.job = Job{Message: Message{ID: uuid.New(), EventID: eventID, Draft: Draft{Title: "Saat", Body: "Yeni saat", Audience: []Group{Active}, AboutThisEvent: true}, Schedule: Schedule{Status: Sending, CreatedAt: now.Add(-time.Minute)}}, Token: uuid.New(), StartedAt: now, Attempts: 1}
	f.snap = Snapshot{Event: Event{Published: true}, Template: TemplateData{EventID: eventID, EventName: "Atölye", PreferencesURL: "https://example.org/prefs"},
		Owners: map[uuid.UUID]user.User{sub: {ID: sub, AccountState: user.AccountActive}}, Verified: map[string]commpref.VerifiedAddress{"guest@example.org": {}},
		Tickets: []ticket.Ticket{
			{ID: uuid.UUID{1}, EventID: eventID, TicketType: ticket.Registered, OwnerID: &sub, CreatedAt: now.Add(-time.Second), UpdatedAt: now},
			{ID: uuid.UUID{2}, EventID: eventID, TicketType: ticket.Guest, GuestEmail: "guest@example.org", AccessKey: strings.Repeat("A", ticket.AccessKeyLength), CreatedAt: now, UpdatedAt: now},
		}}
	return f, Worker{Queue: f, Source: f, Preferences: f, Page: ticket.PageConfig{URL: "https://example.org/{key}"}, Enabled: func() bool { return f.on }, Now: func() time.Time { return f.now },
		Send: func(ctx context.Context, d Delivery) error {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("send without timeout")
			}
			f.calls = append(f.calls, d)
			return f.response
		}}
}
func (f *workerFixture) Expire(context.Context) (int64, error) { return 0, nil }
func (f *workerFixture) Claim(context.Context, time.Duration) (Job, bool, error) {
	if !f.claimed.CompareAndSwap(false, true) {
		return Job{}, false, nil
	}
	return f.job, true, nil
}
func (f *workerFixture) Reserve(_ context.Context, j Job, r Recipient, versions map[uuid.UUID]TicketVersion, lease time.Duration, emailOff bool) (bool, bool, error) {
	fresh := true
	if lease != deliveryLease {
		f.t.Error("unexpected reservation lifetime")
	}
	if f.renew != nil {
		if err := f.renew(); err != nil {
			return false, false, err
		}
	}
	if (r.Email == "") == (r.Sub == uuid.Nil) || r.AccessKey != "" {
		f.t.Error("sensitive reservation")
	}
	key := DeliveryKey(j.ID, r.Sub, r.TicketIDs[0])
	if r.Sub == uuid.Nil {
		key += "\x00" + r.Email
	}
	for _, id := range r.TicketIDs {
		v, ok := versions[id]
		pos := slices.IndexFunc(f.snap.Tickets, func(t ticket.Ticket) bool { return t.ID == id })
		if !ok || pos < 0 || !v.sameOwner(f.snap.Tickets[pos]) || !v.UpdatedAt.Equal(f.snap.Tickets[pos].UpdatedAt) {
			return false, false, ErrTicketChanged
		}
		if f.done[id] || (f.reserved[id] != "" && f.reserved[id] != key) {
			return false, false, nil
		}
	}
	for _, id := range r.TicketIDs {
		if f.reserved[id] == "" {
			f.firstOff[id] = emailOff
		} else {
			fresh = false
		}
		f.reserved[id] = key
	}
	if f.afterReserve != nil {
		f.afterReserve()
	}
	return true, fresh, nil
}

func (f *workerFixture) Release(_ context.Context, j Job, r Recipient) error {
	f.releases++
	if j.Token != f.job.Token {
		return ErrLeaseLost
	}
	for _, id := range r.TicketIDs {
		delete(f.reserved, id)
		delete(f.firstOff, id)
	}
	return nil
}
func (f *workerFixture) RecordSend(_ context.Context, _ Job, r Recipient, accepted, emailOff, reused bool) error {
	if reused {
		emailOff = f.firstOff[r.TicketIDs[0]]
	}
	if (r.Email == "") == (r.Sub == uuid.Nil) || r.AccessKey != "" {
		f.t.Error("sensitive receipt")
	}
	for _, id := range r.TicketIDs {
		f.done[id] = true
	}
	if accepted {
		f.job.Counts.People++
		if r.Sub == uuid.Nil {
			f.job.Counts.Guests++
		}
		if emailOff {
			f.job.Counts.EmailOff++
		}
	}
	return nil
}
func (f *workerFixture) Retry(_ context.Context, _ Job, delay time.Duration) error {
	f.job.Attempts++
	f.delay = delay
	f.now = f.now.Add(delay)
	f.claimed.Store(false)
	return nil
}
func (f *workerFixture) Finish(_ context.Context, j Job, s Status) error {
	if err := j.Schedule.Finish(s); err != nil {
		return err
	}
	f.result = s
	return nil
}
func (f *workerFixture) Snapshot(context.Context, Job) (Snapshot, error) { return f.snap, nil }
func (f *workerFixture) Verify(context.Context, Job, Recipient, map[uuid.UUID]TicketVersion) (Event, bool, error) {
	if f.verify != nil {
		return f.verify()
	}
	return f.snap.Event, true, nil
}
func (f *workerFixture) EventChannels(_ context.Context, kind commpref.Kind, subs []uuid.UUID) (map[uuid.UUID][]commpref.Channel, error) {
	if kind != commpref.KindMessages || len(subs) != 1 || subs[0] == uuid.Nil {
		f.t.Fatal("invalid preference request")
	}
	return map[uuid.UUID][]commpref.Channel{subs[0]: f.channels}, nil
}

func TestWorkerRecipients(t *testing.T) {
	f, w := newWorkerFixture(t)
	member, guest := f.snap.Tickets[0], f.snap.Tickets[1]
	duplicate := member
	duplicate.ID = uuid.UUID{3}
	late := guest
	late.ID, late.CreatedAt = uuid.UUID{4}, f.now.Add(time.Second)
	promoted := member
	promoted.ID, promoted.StatusChangedAt = uuid.UUID{5}, &late.CreatedAt
	cancelled := member
	cancelled.ID, cancelled.Status = uuid.UUID{6}, ticket.StatusCancelled
	f.snap.Tickets = append(f.snap.Tickets, duplicate, late, promoted, cancelled)
	r, err := w.Pass(t.Context())
	if err != nil || f.result != Sent || r.Accepted != 2 || len(f.calls) != 2 || len(f.done) != 3 || !f.done[duplicate.ID] || f.job.Counts != (Counts{People: 2, Guests: 1, EmailOff: 1}) {
		t.Fatal("wrong audience, deduplication or counts")
	}
	m, g := f.calls[0], f.calls[1]
	if m.Key != DeliveryKey(f.job.ID, *member.OwnerID, uuid.Nil) || m.Email != "" || m.AllowedChannels == nil || len(m.AllowedChannels) != 0 || m.Variables["TicketUrl"] != "" || m.Variables["PreferencesUrl"] == "" {
		t.Fatal("member delivery violated preferences")
	}
	if g.Key != DeliveryKey(f.job.ID, uuid.Nil, guest.ID) || g.Email != guest.GuestEmail || g.AllowedChannels != nil || g.Variables["TicketUrl"] != w.Page.Link(guest.AccessKey) || g.Variables["PreferencesUrl"] != "" {
		t.Fatal("guest delivery used the wrong link")
	}
}

func TestWorkerRetry(t *testing.T) {
	f, w := newWorkerFixture(t)
	f.snap.Tickets = f.snap.Tickets[1:]
	for i, reason := range []error{errors.New("private"), &mail.SendError{Status: 422, Code: "notification.type_unknown"}, &mail.SendError{Status: 404}, &mail.SendError{Status: 401}, &mail.SendError{Status: 403}, &mail.SendError{Status: 503}} {
		f.response = reason
		r, err := w.Pass(t.Context())
		if err != nil || !r.Retried || f.delay != 30*time.Second<<i || len(f.done) != 0 {
			t.Fatal("unexpected retry")
		}
	}
	f.response = &mail.SendError{Status: 422, Code: "mail_task.idempotency_key_reused"}
	r, err := w.Pass(t.Context())
	if err != nil || r.Accepted != 1 || f.result != Sent || len(f.calls) != 7 {
		t.Fatal("lost reply failed")
	}
	for _, call := range f.calls {
		if call.Key != f.calls[0].Key {
			t.Fatal("retry changed key")
		}
	}
}

func TestWorkerPermanentRejection(t *testing.T) {
	f, w := newWorkerFixture(t)
	f.channels = []commpref.Channel{commpref.ChannelPush}
	send := w.Send
	w.Send = func(ctx context.Context, d Delivery) error {
		if d.Sub != uuid.Nil {
			f.response = &mail.SendError{Status: 400}
		} else {
			f.response = nil
		}
		return send(ctx, d)
	}
	r, err := w.Pass(t.Context())
	if err != nil || r.Rejected != 1 || r.Accepted != 1 || f.result != Sent || !slices.Equal(f.calls[0].AllowedChannels, []string{"push"}) || f.job.Counts.EmailOff != 0 {
		t.Fatal("permanent rejection blocked a later recipient")
	}
}

func TestWorkerChecksBeforeSend(t *testing.T) {
	for _, tc := range []string{"disabled", "stop", "lease", "expired", "cancelled", "archived", "draft", "withdrawn", "directory", "preference", "storage"} {
		t.Run(tc, func(t *testing.T) {
			f, w := newWorkerFixture(t)
			switch tc {
			case "disabled":
				f.on = false
			case "stop":
				f.renew = func() error { f.on = false; return nil }
			case "lease":
				f.renew = func() error { return ErrLeaseLost }
			case "storage":
				f.renew = func() error { return errors.New("private") }
			case "expired":
				f.renew = func() error { f.now = f.job.CreatedAt.Add(GiveUpAfter); return nil }
			case "directory":
				f.snap.Verified = nil
			case "preference":
				f.channels = nil
			default:
				f.verify = func() (Event, bool, error) {
					return Event{Published: tc != "draft", Cancelled: tc == "cancelled", Archived: tc == "archived"}, tc != "withdrawn", nil
				}
			}
			r, err := w.Pass(t.Context())
			if len(f.calls) != 0 {
				t.Fatal("unsafe send")
			}
			switch tc {
			case "lease":
				if err != ErrLeaseLost {
					t.Fatal("lease loss hidden")
				}
			case "storage":
				if err != nil || !r.Retried {
					t.Fatal("storage error not redacted")
				}
			case "directory", "preference":
				if err != nil || !r.Retried {
					t.Fatal("missing dependency not retried")
				}
			case "disabled", "stop":
				if err != nil || f.result != "" {
					t.Fatal("disabled worker completed claim")
				}
			default:
				if err != nil || f.result != Failed {
					t.Fatal("unsafe claim not failed")
				}
			}
		})
	}
}

func TestWorkerLostReplyRegroup(t *testing.T) {
	for _, link := range []bool{false, true} {
		f, w := newWorkerFixture(t)
		sub := *f.snap.Tickets[0].OwnerID
		guest := f.snap.Tickets[1]
		other := guest
		other.ID = uuid.UUID{3}
		f.snap.Tickets = []ticket.Ticket{guest, other}
		f.response = errors.New("lost reply")
		if r, err := w.Pass(t.Context()); err != nil || !r.Retried {
			t.Fatal("missing retry")
		}
		if link {
			f.snap.Verified[guest.GuestEmail] = commpref.VerifiedAddress{Holders: []uuid.UUID{sub}, Enabled: true}
		} else {
			f.snap.Tickets[0].Status = ticket.StatusCancelled
		}
		f.response = nil
		if r, err := w.Pass(t.Context()); err != nil || r.Skipped != 1 || len(f.calls) != 1 {
			t.Fatal("changed identity was sent again")
		}
	}
}

func TestWorkerConcurrentClaims(t *testing.T) {
	f, w := newWorkerFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	f.snap.Tickets = f.snap.Tickets[:1]
	f.renew = func() error { close(entered); <-release; return nil }
	done := make(chan error, 1)
	go func() { _, err := w.Pass(t.Context()); done <- err }()
	select {
	case <-entered:
	case <-done:
		t.Fatal("first worker did not claim")
	}
	second, err := w.Pass(t.Context())
	close(release)
	if first := <-done; first != nil || err != nil || second != (Report{}) || len(f.calls) != 1 {
		t.Fatal("concurrent workers sent twice")
	}
}

func TestWorkerPartialRetry(t *testing.T) {
	f, w := newWorkerFixture(t)
	w.Send = func(_ context.Context, d Delivery) error {
		f.calls = append(f.calls, d)
		if d.Sub != uuid.Nil {
			return &mail.SendError{Status: 422, Code: "notification.idempotency_key_reused"}
		}
		if len(f.calls) == 2 {
			return errors.New("lost reply")
		}
		return nil
	}
	if r, err := w.Pass(t.Context()); err != nil || !r.Retried || r.Accepted != 1 {
		t.Fatal("partial pass not recorded")
	}
	late := f.snap.Tickets[0]
	late.ID = uuid.UUID{3}
	late.CreatedAt = f.now
	f.snap.Tickets = append(f.snap.Tickets, late)
	slices.Reverse(f.snap.Tickets)
	if r, err := w.Pass(t.Context()); err != nil || r.Skipped != 1 || r.Accepted != 1 || f.result != Sent || len(f.calls) != 3 || f.calls[2].Key != f.calls[1].Key || f.job.Counts.People != 2 || len(f.done) != 2 {
		t.Fatal("retry replayed an accepted recipient or included a late registration")
	}
}

func TestWorkerDeadlineAndEndpoint(t *testing.T) {
	f, w := newWorkerFixture(t)
	f.now = f.job.CreatedAt.Add(GiveUpAfter - time.Second)
	f.response = &mail.SendError{Status: 429}
	if r, err := w.Pass(t.Context()); err != nil || !r.Retried || f.delay != time.Second {
		t.Fatal("retry exceeds deadline")
	}
	if r, err := w.Pass(t.Context()); err != nil || !r.Failed || len(f.calls) != 1 {
		t.Fatal("delivery at deadline")
	}
	f, w = newWorkerFixture(t)
	f.snap.Tickets = f.snap.Tickets[:1]
	f.response = &mail.SendError{Status: 422, Code: "mail_task.idempotency_key_reused"}
	if r, err := w.Pass(t.Context()); err != nil || !r.Failed || r.Rejected != 1 || r.Accepted != 0 {
		t.Fatal("wrong endpoint counted as a replay")
	}
}

func TestWorkerPreferenceFailureBeforeReservation(t *testing.T) {
	f, w := newWorkerFixture(t)
	f.channels = nil
	if r, err := w.Pass(t.Context()); err != nil || !r.Retried || len(f.reserved) != 0 || len(f.calls) != 0 {
		t.Fatal("preference failure left a phantom send")
	}
	// Keeping a form response updates the Ticket without changing its holder.
	f.snap.Tickets[0].UpdatedAt = f.now
	f.channels = []commpref.Channel{commpref.ChannelEmail}
	if r, err := w.Pass(t.Context()); err != nil || r.Accepted != 2 || len(f.calls) != 2 || f.result != Sent || f.job.Counts.EmailOff != 0 {
		t.Fatal("unchanged recipient was skipped after a Ticket update")
	}
}

func TestWorkerReservationDeadline(t *testing.T) {
	for _, delay := range []time.Duration{deliveryLease - time.Second, deliveryLease, deliveryLease + time.Second} {
		f, w := newWorkerFixture(t)
		f.snap.Tickets = f.snap.Tickets[:1]
		f.renew = func() error { f.now = f.now.Add(delay); return nil }
		send := w.Send
		w.Send = func(ctx context.Context, d Delivery) error {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) > time.Second {
				t.Fatal("delayed reservation granted a fresh transport window")
			}
			return send(ctx, d)
		}
		r, err := w.Pass(t.Context())
		if delay < deliveryLease {
			if err != nil || r.Accepted != 1 {
				t.Fatal("short valid lease rejected")
			}
			continue
		}
		if err != ErrLeaseLost || len(f.calls) != 0 || len(f.reserved) != 0 || f.releases != 1 {
			t.Fatal("stale lease permitted a send or left an unattempted reservation")
		}
		f.job.Token = uuid.New()
		f.job.Attempts++
		f.claimed.Store(false)
		f.renew = nil
		w.Send = send
		if r, err := w.Pass(t.Context()); err != nil || r.Accepted != 1 || len(f.calls) != 1 {
			t.Fatal("new lease could not send")
		}
	}
}

func TestWorkerPreferenceOnReplay(t *testing.T) {
	for _, initialOff := range []bool{true, false} {
		f, w := newWorkerFixture(t)
		f.snap.Tickets = f.snap.Tickets[:1]
		enabled := []commpref.Channel{commpref.ChannelEmail}
		if !initialOff {
			f.channels = enabled
		}
		f.response = &mail.SendError{Status: 408}
		if r, err := w.Pass(t.Context()); err != nil || !r.Retried || len(f.reserved) != 1 {
			t.Fatal("lost reply did not preserve original intent")
		}
		f.channels = []commpref.Channel{}
		if initialOff {
			f.channels = enabled
		}
		f.snap.Tickets[0].UpdatedAt = f.now
		f.response = &mail.SendError{Status: 401}
		if r, err := w.Pass(t.Context()); err != nil || !r.Retried || len(f.reserved) != 1 {
			t.Fatal("later refusal erased an earlier uncertain attempt")
		}
		f.response = &mail.SendError{Status: 422, Code: "notification.idempotency_key_reused"}
		if r, err := w.Pass(t.Context()); err != nil || r.Accepted != 1 || (f.job.Counts.EmailOff == 1) != initialOff {
			t.Fatal("replay counted a different preference")
		}
		if len(f.calls) != 3 || f.calls[0].Key != f.calls[2].Key || slices.Contains(f.calls[2].AllowedChannels, "email") != initialOff {
			t.Fatal("retry changed key or ignored current preference")
		}
	}
}

func TestWorkerFreshRefusal(t *testing.T) {
	f, w := newWorkerFixture(t)
	f.snap.Tickets = f.snap.Tickets[:1]
	f.response = &mail.SendError{Status: 422, Code: "notification.type_unknown"}
	if r, err := w.Pass(t.Context()); err != nil || !r.Retried || len(f.reserved) != 0 {
		t.Fatal("known refusal left an uncertain receipt")
	}
	f.channels = []commpref.Channel{commpref.ChannelEmail}
	f.response = nil
	if r, err := w.Pass(t.Context()); err != nil || r.Accepted != 1 || f.job.Counts.EmailOff != 0 {
		t.Fatal("successful send used an old preference")
	}
}

func TestWorkerUncertainGuestAddressChange(t *testing.T) {
	f, w := newWorkerFixture(t)
	f.snap.Tickets = f.snap.Tickets[1:]
	f.response = &mail.SendError{Status: 503}
	if r, err := w.Pass(t.Context()); err != nil || !r.Retried || len(f.calls) != 1 {
		t.Fatal("missing uncertain guest attempt")
	}
	const replacement = "replacement@example.org"
	f.snap.Verified[replacement] = commpref.VerifiedAddress{}
	f.snap.Tickets[0].GuestEmail = replacement
	f.snap.Tickets[0].UpdatedAt = f.now
	f.response = nil
	if r, err := w.Pass(t.Context()); err != nil || r.Skipped != 1 || len(f.calls) != 1 || r.Accepted != 0 {
		t.Fatal("prior guest send transferred to another address")
	}
}

func TestWorkerReleaseFence(t *testing.T) {
	for _, tc := range []string{"new claim", "uncertain first response"} {
		t.Run(tc, func(t *testing.T) {
			f, w := newWorkerFixture(t)
			f.snap.Tickets = f.snap.Tickets[:1]
			if tc == "uncertain first response" {
				f.response = errors.New("response lost")
				if r, err := w.Pass(t.Context()); err != nil || !r.Retried || f.releases != 0 {
					t.Fatal("uncertain response released")
				}
				f.job.Token = uuid.New()
			}
			f.afterReserve = func() {
				f.now = f.now.Add(deliveryLease + time.Second)
				if tc == "new claim" {
					f.job.Token = uuid.New()
				}
			}
			_, err := w.Pass(t.Context())
			if err != ErrLeaseLost || len(f.reserved) != 1 {
				t.Fatal("expired worker removed the reservation")
			}
			if tc == "new claim" && (f.releases != 1 || len(f.calls) != 0) {
				t.Fatal("new claim was not fenced")
			}
			if tc == "uncertain first response" && (f.releases != 0 || len(f.calls) != 1) {
				t.Fatal("expired retry released an earlier uncertain request")
			}
		})
	}
}

func TestWorkerOwnershipChangeAfterVerify(t *testing.T) {
	for _, tc := range []string{"unlink", "link same subject", "replace owner"} {
		t.Run(tc, func(t *testing.T) {
			f, w := newWorkerFixture(t)
			sub := *f.snap.Tickets[0].OwnerID
			f.snap.Tickets = f.snap.Tickets[1:]
			guest := &f.snap.Tickets[0]
			f.snap.Verified[guest.GuestEmail] = commpref.VerifiedAddress{Holders: []uuid.UUID{sub}, Enabled: true}
			if tc != "link same subject" {
				guest.OwnerID = &sub
			}
			f.verify = func() (Event, bool, error) {
				// A write after successful verification leaves updated_at unchanged.
				switch tc {
				case "unlink":
					guest.OwnerID = nil
				case "link same subject":
					guest.OwnerID = &sub
				case "replace owner":
					*guest.OwnerID = uuid.New()
				}
				return f.snap.Event, true, nil
			}
			if r, err := w.Pass(t.Context()); err != nil || !r.Retried || len(f.calls) != 0 || len(f.reserved) != 0 {
				t.Fatal("ownership changed between verification and reservation")
			}
		})
	}
}

// drainQueue hands out the fixture's message a limited number of times.
type drainQueue struct {
	*workerFixture
	left, claims int
	err          error
}

func (q *drainQueue) Claim(context.Context, time.Duration) (Job, bool, error) {
	if q.err != nil {
		return Job{}, false, q.err
	}
	if q.left == 0 {
		return Job{}, false, nil
	}
	q.left--
	q.claims++
	return q.job, true, nil
}

func TestWorkerDrain(t *testing.T) {
	f, w := newWorkerFixture(t)
	q := &drainQueue{workerFixture: f, left: 3}
	w.Queue = q
	var reports []Report
	record := func(r Report, err error) {
		if err != nil {
			t.Fatal(err)
		}
		reports = append(reports, r)
	}
	// Messages due together go out in one round, which ends at the first
	// pass without a claim.
	w.Drain(t.Context(), 10, record)
	if q.claims != 3 || len(reports) != 4 || reports[3].Claimed || !reports[0].Claimed || reports[0].Accepted != 2 || f.result != Sent {
		t.Fatalf("round: %d claims, %+v", q.claims, reports)
	}
	q.left, q.claims, reports = 5, 0, nil
	w.Drain(t.Context(), 2, record)
	if q.claims != 2 || len(reports) != 2 {
		t.Fatal("limit did not bound the round")
	}
	q.err = errors.New("private")
	calls := 0
	w.Drain(t.Context(), 10, func(r Report, err error) {
		calls++
		if !errors.Is(err, ErrWorker) || r.Claimed {
			t.Fatal("unexpected failed pass")
		}
	})
	if calls != 1 {
		t.Fatal("a failed pass did not end the round")
	}
	q.err, q.left = nil, 5
	f.on = false
	calls = 0
	w.Drain(t.Context(), 10, func(r Report, _ error) { calls++ })
	if calls != 1 || q.left != 5 {
		t.Fatal("disabled delivery claimed")
	}
}
