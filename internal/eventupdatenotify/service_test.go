package eventupdatenotify_test

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/eventupdatenotify"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// memQueue is the Queue in memory.
type memQueue struct {
	mu    sync.Mutex
	rows  []eventupdatenotify.Queued
	due   map[uuid.UUID]time.Time
	sends map[uuid.UUID][]uuid.UUID
}

func (q *memQueue) add(row eventupdatenotify.Queued, due time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.due == nil {
		q.due, q.sends = map[uuid.UUID]time.Time{}, map[uuid.UUID][]uuid.UUID{}
	}
	q.rows = append(q.rows, row)
	q.due[row.ID] = due
}

func (q *memQueue) Claim(_ context.Context, now time.Time, lease time.Duration) (eventupdatenotify.Queued, bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range q.rows {
		if q.due[q.rows[i].ID].After(now) {
			continue
		}
		q.rows[i].ClaimedAt = now
		q.due[q.rows[i].ID] = now.Add(lease)
		return q.rows[i], true, nil
	}
	return eventupdatenotify.Queued{}, false, nil
}

func (q *memQueue) Renew(_ context.Context, c eventupdatenotify.Queued, until time.Time) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.due[c.ID] = until
	return nil
}

func (q *memQueue) Sends(_ context.Context, id uuid.UUID) ([]uuid.UUID, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.sends[id]), nil
}

func (q *memQueue) RecordSend(ctx context.Context, id, ticketID uuid.UUID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if !slices.Contains(q.sends[id], ticketID) {
		q.sends[id] = append(q.sends[id], ticketID)
	}
	return nil
}

func (q *memQueue) Complete(_ context.Context, c eventupdatenotify.Queued) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.rows = slices.DeleteFunc(q.rows, func(r eventupdatenotify.Queued) bool { return r.ID == c.ID && r.ClaimedAt.Equal(c.ClaimedAt) })
	return nil
}

func (q *memQueue) Retry(_ context.Context, c eventupdatenotify.Queued, at time.Time) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range q.rows {
		if q.rows[i].ID == c.ID && q.rows[i].ClaimedAt.Equal(c.ClaimedAt) {
			q.rows[i].Attempts++
			q.rows[i].ClaimedAt = time.Time{}
			q.due[c.ID] = at
		}
	}
	return nil
}

func (q *memQueue) len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.rows)
}

type call struct {
	key    string
	holder mail.TicketHolder
	vars   map[string]string
	source mail.NotificationSource
	expiry *time.Time
}

// fakeMail answers err to the holders in fail, nil to the rest.
type fakeMail struct {
	calls []call
	fail  map[string]error
	// onSend runs during each send.
	onSend func(mail.TicketHolder)
}

func (m *fakeMail) EventUpdated(ctx context.Context, key string, holder mail.TicketHolder, vars map[string]string, source mail.NotificationSource, expiresAt *time.Time) error {
	if ctx.Err() != nil {
		return &mail.SendError{}
	}
	m.calls = append(m.calls, call{key, holder, vars, source, expiresAt})
	if m.onSend != nil {
		m.onSend(holder)
	}
	name := holder.Email
	if holder.Sub != uuid.Nil {
		name = holder.Sub.String()
	}
	return m.fail[name]
}

// EventChanged records the call as EventUpdated does; the key names the type.
func (m *fakeMail) EventChanged(ctx context.Context, key string, holder mail.TicketHolder, vars map[string]string, source mail.NotificationSource, expiresAt *time.Time) error {
	return m.EventUpdated(ctx, key, holder, vars, source, expiresAt)
}

type tickets []ticket.Ticket

func (t tickets) ListByEvent(_ context.Context, eventID uuid.UUID) ([]ticket.Ticket, error) {
	var out []ticket.Ticket
	for _, tk := range t {
		if tk.EventID == eventID {
			out = append(out, tk)
		}
	}
	return out, nil
}

type events map[uuid.UUID]event.Event

func (e events) GetIncludingArchived(_ context.Context, id uuid.UUID) (event.Event, error) {
	if got, ok := e[id]; ok {
		return got, nil
	}
	return event.Event{}, event.ErrNotFound
}

type users map[uuid.UUID]user.User

func (u users) Get(_ context.Context, id uuid.UUID) (user.User, error) {
	if got, ok := u[id]; ok {
		return got, nil
	}
	return user.User{}, user.ErrNotFound
}

var now = time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)

func at(t time.Time) *time.Time { return &t }

type fixture struct {
	queue   *memQueue
	mail    *fakeMail
	svc     *eventupdatenotify.Service
	ev      event.Event
	member  uuid.UUID
	tickets tickets
}

// setup is a published Event moved a day later and to another hall, with a
// member's Ticket, a guest's, a guest Ticket under the member's own address,
// an erased member's and a guest's without an address.
func setup(t *testing.T) *fixture {
	t.Helper()
	ev := event.Event{
		ID: uuid.New(), Name: "Gece Kodu", Location: "Kongre Merkezi", Status: event.StatusPublished,
		StartDate: at(time.Date(2026, 11, 20, 15, 30, 0, 0, time.UTC)), EndDate: at(time.Date(2026, 11, 20, 18, 0, 0, 0, time.UTC)),
	}
	member, erased := uuid.New(), uuid.New()
	tks := tickets{
		{ID: uuid.New(), EventID: ev.ID, TicketType: ticket.Registered, OwnerID: &member},
		{ID: uuid.New(), EventID: ev.ID, TicketType: ticket.Guest, GuestEmail: " Can@Example.com ", GuestFirstName: "Can", GuestLastName: "Er"},
		{ID: uuid.New(), EventID: ev.ID, TicketType: ticket.Guest, GuestEmail: "ayse@example.com", GuestFirstName: "Ayşe"},
		{ID: uuid.New(), EventID: ev.ID, TicketType: ticket.Registered, OwnerID: &erased},
		{ID: uuid.New(), EventID: ev.ID, TicketType: ticket.Guest},
	}
	us := users{
		member: {ID: member, Email: "Ayse@Example.com", AccountState: user.AccountActive},
		erased: {ID: erased, AccountState: user.AccountDeletionPending},
	}
	f := &fixture{queue: &memQueue{}, mail: &fakeMail{}, ev: ev, member: member, tickets: tks}
	svc, err := eventupdatenotify.NewService(eventupdatenotify.Config{
		Queue: f.queue, Tickets: tks, Events: events{ev.ID: ev}, Users: us, Mail: f.mail,
		Now: func() time.Time { return now }, Logger: log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	f.svc = svc
	return f
}

// queue1 queues a row for f's Event whose before is the Event a day earlier
// in another hall, unless mutate changes it.
func (f *fixture) queue1(mutate func(*eventupdatenotify.Queued)) eventupdatenotify.Queued {
	row := eventupdatenotify.Queued{
		ID: uuid.New(), EventID: f.ev.ID, CreatedAt: now.Add(-event.UpdateNotificationWindow),
		BeforeStart: at(f.ev.StartDate.Add(-24 * time.Hour)), BeforeEnd: at(f.ev.EndDate.Add(-24 * time.Hour)), BeforeLocation: "D-Blok",
	}
	if mutate != nil {
		mutate(&row)
	}
	f.queue.add(row, now)
	return row
}

func TestAChangeTellsEachHolderOnceAndIsDoneWith(t *testing.T) {
	f := setup(t)
	row := f.queue1(nil)
	report, err := f.svc.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The member (with the guest Ticket under their address) and Can; the
	// erased member and the guest without an address are skipped.
	if report.Changes != 1 || report.Sent != 2 || report.Skipped != 2 || f.queue.len() != 0 {
		t.Fatalf("report %+v, rows %d", report, f.queue.len())
	}
	member, guest := f.mail.calls[0], f.mail.calls[1]
	if member.holder != (mail.TicketHolder{Sub: f.member}) || member.key != "core:event.updated:"+row.ID.String()+":"+f.member.String()+":v1" {
		t.Fatalf("member call %+v", member)
	}
	if guest.holder != (mail.TicketHolder{Email: "can@example.com", FullName: "Can Er"}) {
		t.Fatalf("guest call %+v", guest)
	}
	want := map[string]string{
		"EventId": f.ev.ID.String(), "EventName": "Gece Kodu", "ChangeSummary": "Etkinliğin saati ve yeri değişti.",
		"NewStartsAt": "20.11.2026 18:30", "NewEndsAt": "20.11.2026 21:00", "NewVenue": "Kongre Merkezi",
		"Theme": "", "EventBannerUrl": "",
	}
	for name, value := range want {
		if member.vars[name] != value {
			t.Fatalf("%s = %q, want %q (vars %v)", name, member.vars[name], value, member.vars)
		}
	}
	if len(member.vars) != len(want) {
		t.Fatalf("vars %v, want exactly %v", member.vars, want)
	}
	if member.source != (mail.NotificationSource{Kind: "event", Ref: f.ev.ID.String()}) || member.expiry == nil || !member.expiry.Equal(*f.ev.EndDate) {
		t.Fatalf("source %+v, expiry %v", member.source, member.expiry)
	}
	// Every Ticket a Notification reached is recorded: the member's two
	// and Can's.
	if got := f.queue.sends[row.ID]; len(got) != 3 || !slices.Contains(got, f.tickets[2].ID) {
		t.Fatalf("sends %v", got)
	}
}

func TestTheSummarySaysWhatChanged(t *testing.T) {
	for name, tc := range map[string]struct {
		before func(ev event.Event, r *eventupdatenotify.Queued)
		want   string
	}{
		"place": {func(ev event.Event, r *eventupdatenotify.Queued) {
			r.BeforeStart, r.BeforeEnd = ev.StartDate, ev.EndDate
		}, "Etkinliğin yeri değişti."},
		"time": {func(_ event.Event, r *eventupdatenotify.Queued) { r.BeforeLocation = " Kongre Merkezi " }, "Etkinliğin saati değişti."},
		"end": {func(ev event.Event, r *eventupdatenotify.Queued) {
			r.BeforeStart, r.BeforeLocation = ev.StartDate, ev.Location
		}, "Etkinliğin saati değişti."},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.queue1(func(r *eventupdatenotify.Queued) { tc.before(f.ev, r) })
			if _, err := f.svc.Pass(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := f.mail.calls[0].vars["ChangeSummary"]; got != tc.want {
				t.Fatalf("ChangeSummary %q, want %q", got, tc.want)
			}
		})
	}
}

// Only the fields the editor said to tell are announced: a place changed by
// a save that said no is not in the summary (the mail still shows the
// Event's venue as it is), and a row whose told fields did not change is
// dropped. A row of an older release (no told fields) announces all.
func TestOnlyTheToldFieldsAreAnnounced(t *testing.T) {
	for name, tc := range map[string]struct {
		told    []string
		summary string
	}{
		"time told, place saved without telling": {[]string{event.FieldStart}, "Etkinliğin saati değişti."},
		"place told":                             {[]string{event.FieldLocation}, "Etkinliğin yeri değişti."},
		"an older release's row":                 {nil, "Etkinliğin saati ve yeri değişti."},
		"nothing told changed":                   {[]string{}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.queue1(func(r *eventupdatenotify.Queued) { r.ToldFields = tc.told })
			report, err := f.svc.Pass(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if tc.summary == "" {
				if report.Dropped != 1 || len(f.mail.calls) != 0 {
					t.Fatalf("report %+v, calls %d", report, len(f.mail.calls))
				}
				return
			}
			vars := f.mail.calls[0].vars
			if vars["ChangeSummary"] != tc.summary || vars["NewVenue"] != "Kongre Merkezi" || vars["NewStartsAt"] != "20.11.2026 18:30" {
				t.Fatalf("vars %v, want summary %q with the Event as it is", vars, tc.summary)
			}
		})
	}
}

// Details told alone go as event.changed, naming the fields, never their
// text, while Changed is on; undone within the window, or with Changed off,
// they tell nobody. With time or place told too, event.updated goes, once.
func TestToldDetailsGoAsEventChanged(t *testing.T) {
	changedService := func(f *fixture, ev event.Event, changed bool) *eventupdatenotify.Service {
		t.Helper()
		svc, err := eventupdatenotify.NewService(eventupdatenotify.Config{
			Queue: f.queue, Tickets: f.tickets, Events: events{ev.ID: ev}, Users: users{f.member: {ID: f.member, Email: "Ayse@Example.com", AccountState: user.AccountActive}}, Mail: f.mail,
			Changed: changed, Now: func() time.Time { return now }, Logger: log.New(io.Discard, "", 0),
		})
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	detailsOnly := func(f *fixture, before event.Event, fields ...string) eventupdatenotify.Queued {
		digests := event.DetailDigests(before)
		row := f.queue1(func(r *eventupdatenotify.Queued) {
			r.BeforeStart, r.BeforeEnd, r.BeforeLocation = f.ev.StartDate, f.ev.EndDate, f.ev.Location
			r.ToldFields = fields
			r.BeforeDetails = map[string]string{}
			for _, field := range fields {
				r.BeforeDetails[field] = digests[field]
			}
		})
		return row
	}

	f := setup(t)
	before := f.ev
	before.Name, before.Description, before.Capacity = "Gece Kodu (taslak ad)", "Eski açıklama", 30
	row := detailsOnly(f, before, event.FieldCapacity, event.FieldDescription, event.FieldName)
	report, err := changedService(f, f.ev, true).Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Sent != 2 || len(f.mail.calls) != 2 {
		t.Fatalf("report %+v, calls %d", report, len(f.mail.calls))
	}
	c := f.mail.calls[0]
	if c.key != "core:event.changed:"+row.ID.String()+":"+f.member.String()+":v1" {
		t.Fatalf("key %q", c.key)
	}
	want := map[string]string{
		"EventId": f.ev.ID.String(), "EventName": "Gece Kodu", "ChangedFields": "adı, açıklaması ve kontenjanı",
		"ChangeSummary": "Etkinliğin adı, açıklaması ve kontenjanı değişti.", "StartsAt": "20.11.2026 18:30", "Venue": "Kongre Merkezi",
		"Theme": "", "EventBannerUrl": "",
	}
	if len(c.vars) != len(want) {
		t.Fatalf("vars %v, want %v", c.vars, want)
	}
	for k, v := range want {
		if c.vars[k] != v {
			t.Fatalf("%s = %q, want %q", k, c.vars[k], v)
		}
	}

	// Undone within the window: the digests match again.
	g := setup(t)
	detailsOnly(g, g.ev, event.FieldName)
	if report, err := changedService(g, g.ev, true).Pass(context.Background()); err != nil || report.Dropped != 1 || len(g.mail.calls) != 0 {
		t.Fatalf("undone: report %+v, %v", report, err)
	}

	// Changed off: nobody.
	h := setup(t)
	detailsOnly(h, before, event.FieldName)
	if report, err := changedService(h, h.ev, false).Pass(context.Background()); err != nil || report.Dropped != 1 || len(h.mail.calls) != 0 {
		t.Fatalf("off: report %+v, %v", report, err)
	}

	// Time told too: event.updated alone.
	k := setup(t)
	k.queue1(func(r *eventupdatenotify.Queued) {
		r.ToldFields = []string{event.FieldStart, event.FieldName}
		r.BeforeDetails = map[string]string{event.FieldName: event.DetailDigests(before)[event.FieldName]}
	})
	if _, err := changedService(k, k.ev, true).Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(k.mail.calls) != 2 || !strings.HasPrefix(k.mail.calls[0].key, "core:event.updated:") || k.mail.calls[0].vars["ChangeSummary"] != "Etkinliğin saati değişti." {
		t.Fatalf("calls %+v", k.mail.calls)
	}
}

func TestNothingIsToldOfAnEventNoLongerNewsOrBackAsItWas(t *testing.T) {
	for name, mutate := range map[string]func(*event.Event, *eventupdatenotify.Queued){
		"undone within the window": func(ev *event.Event, r *eventupdatenotify.Queued) {
			r.BeforeStart, r.BeforeEnd, r.BeforeLocation = ev.StartDate, ev.EndDate, ev.Location
		},
		"cancelled": func(ev *event.Event, _ *eventupdatenotify.Queued) { ev.Status = event.StatusCancelled },
		"a draft":   func(ev *event.Event, _ *eventupdatenotify.Queued) { ev.Status = event.StatusDraft },
		"archived":  func(ev *event.Event, _ *eventupdatenotify.Queued) { ev.ArchivedAt = at(now) },
		"over":      func(ev *event.Event, _ *eventupdatenotify.Queued) { ev.EndDate = at(now.Add(-time.Minute)) },
		"gone":      func(ev *event.Event, _ *eventupdatenotify.Queued) { ev.ID = uuid.New() },
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			ev := f.ev
			row := eventupdatenotify.Queued{
				ID: uuid.New(), EventID: f.ev.ID, CreatedAt: now.Add(-event.UpdateNotificationWindow),
				BeforeStart: at(f.ev.StartDate.Add(-time.Hour)), BeforeEnd: f.ev.EndDate, BeforeLocation: f.ev.Location,
			}
			mutate(&ev, &row)
			f.queue.add(row, now)
			svc, err := eventupdatenotify.NewService(eventupdatenotify.Config{
				Queue: f.queue, Tickets: f.tickets, Events: events{ev.ID: ev}, Users: users{}, Mail: f.mail,
				Now: func() time.Time { return now }, Logger: log.New(io.Discard, "", 0),
			})
			if err != nil {
				t.Fatal(err)
			}
			report, err := svc.Pass(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if report.Dropped != 1 || report.Changes != 1 || len(f.mail.calls) != 0 || f.queue.len() != 0 {
				t.Fatalf("report %+v, calls %d, rows %d", report, len(f.mail.calls), f.queue.len())
			}
		})
	}
}

func TestAFailureKeepsTheRowAndTheRetryTellsOnlyWhoWasNotReached(t *testing.T) {
	f := setup(t)
	row := f.queue1(nil)
	f.mail.fail = map[string]error{"can@example.com": &mail.SendError{Status: http.StatusServiceUnavailable}}
	report, err := f.svc.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Retried != 1 || report.Sent != 1 || f.queue.len() != 1 {
		t.Fatalf("report %+v, rows %d", report, f.queue.len())
	}
	if f.queue.rows[0].Attempts != 1 || !f.queue.due[row.ID].Equal(now.Add(eventupdatenotify.RetryFirst)) {
		t.Fatalf("row %+v due %v", f.queue.rows[0], f.queue.due[row.ID])
	}
	// Due again: only Can is told; the member, reached, is not told twice.
	f.queue.due[row.ID] = now
	f.mail.fail, f.mail.calls = nil, nil
	report, err = f.svc.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Sent != 1 || len(f.mail.calls) != 1 || f.mail.calls[0].holder.Email != "can@example.com" || f.queue.len() != 0 {
		t.Fatalf("report %+v, calls %+v", report, f.mail.calls)
	}
}

func TestARefusalIsNotTriedAgain(t *testing.T) {
	f := setup(t)
	row := f.queue1(nil)
	f.mail.fail = map[string]error{f.member.String(): &mail.SendError{Status: http.StatusUnprocessableEntity}}
	report, err := f.svc.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Rejected != 1 || report.Sent != 1 || report.Retried != 0 || f.queue.len() != 0 {
		t.Fatalf("report %+v, rows %d", report, f.queue.len())
	}
	if got := f.queue.sends[row.ID]; len(got) != 1 || got[0] != f.tickets[1].ID {
		t.Fatalf("sends %v: the refused member does not count as reached", got)
	}
}

// A guest's mail that got no answer is tried again under the same key, made
// of the guest's Ticket; another guest's is another key.
func TestAnUnansweredGuestMailIsTriedAgainUnderItsKey(t *testing.T) {
	f := setup(t)
	f.tickets[4].GuestEmail = "ece@example.com"
	row := f.queue1(nil)
	f.mail.fail = map[string]error{"can@example.com": &mail.SendError{}}
	if report, err := f.svc.Pass(context.Background()); err != nil || report.Retried != 1 {
		t.Fatalf("report %+v err %v", report, err)
	}
	f.queue.due[row.ID] = now
	f.mail.fail = nil
	if report, err := f.svc.Pass(context.Background()); err != nil || report.Changes != 1 {
		t.Fatalf("report %+v err %v", report, err)
	}
	keys := map[string][]string{}
	for _, c := range f.mail.calls {
		keys[c.holder.Email] = append(keys[c.holder.Email], c.key)
	}
	can, ece := eventupdatenotify.IdempotencyKey(row.ID, f.tickets[1].ID), eventupdatenotify.IdempotencyKey(row.ID, f.tickets[4].ID)
	if got := keys["can@example.com"]; len(got) != 2 || got[0] != can || got[1] != can {
		t.Fatalf("keys %v, want %s twice", keys, can)
	}
	if got := keys["ece@example.com"]; len(got) != 1 || got[0] != ece || ece == can {
		t.Fatalf("keys %v, want %s", keys, ece)
	}
}

func TestAChangeTriedForADayIsGivenUp(t *testing.T) {
	f := setup(t)
	f.queue1(func(r *eventupdatenotify.Queued) { r.CreatedAt = now.Add(-eventupdatenotify.GiveUpAfter - time.Second) })
	report, err := f.svc.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Expired != 1 || len(f.mail.calls) != 0 || f.queue.len() != 0 {
		t.Fatalf("report %+v", report)
	}
}

func TestStoppingCoreLeavesTheRowToItsLease(t *testing.T) {
	f := setup(t)
	f.queue1(nil)
	ctx, cancel := context.WithCancel(context.Background())
	f.mail.fail = map[string]error{f.member.String(): errors.New("stopping")}
	cancel()
	if _, err := f.svc.Pass(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if f.queue.len() != 1 || f.queue.rows[0].Attempts != 0 {
		t.Fatalf("row %+v: kept, no failure counted", f.queue.rows)
	}
}

// Core stops while a guest's mail goes. Answered, the guest is recorded and
// not told again by the next core; cut off, the guest is told again under the
// same key, which SkyNotify answers without a second mail.
func TestStoppingCoreMidSendDoesNotMailAGuestTwice(t *testing.T) {
	for name, answered := range map[string]bool{"answered": true, "cut off": false} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.tickets[4].GuestEmail = "ece@example.com" // told after Can
			row := f.queue1(nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f.mail.onSend = func(holder mail.TicketHolder) {
				if holder.Email == "can@example.com" {
					cancel()
				}
			}
			if !answered {
				f.mail.fail = map[string]error{"can@example.com": &mail.SendError{}}
			}
			if _, err := f.svc.Pass(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("err %v", err)
			}
			f.queue.due[row.ID] = now
			f.mail.onSend, f.mail.fail = nil, nil
			if _, err := f.svc.Pass(context.Background()); err != nil {
				t.Fatal(err)
			}
			var keys []string
			for _, c := range f.mail.calls {
				if c.holder.Email == "can@example.com" {
					keys = append(keys, c.key)
				}
			}
			key := eventupdatenotify.IdempotencyKey(row.ID, f.tickets[1].ID)
			want := []string{key}
			if !answered {
				want = []string{key, key}
			}
			if !slices.Equal(keys, want) {
				t.Fatalf("keys %v, want %v", keys, want)
			}
		})
	}
}

// A type not seeded yet keeps the row, tried again with the backoff: the
// member is told once the Template seed has run.
func TestAnUnseededTypeKeepsTheRowForLater(t *testing.T) {
	f := setup(t)
	row := f.queue1(nil)
	f.mail.fail = map[string]error{f.member.String(): &mail.SendError{Status: http.StatusUnprocessableEntity, Code: "notification.type_unknown"}}
	report, err := f.svc.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Retried != 1 || report.Rejected != 0 || f.queue.len() != 1 || !f.queue.due[row.ID].Equal(now.Add(eventupdatenotify.RetryFirst)) {
		t.Fatalf("report %+v, rows %d", report, f.queue.len())
	}
}

// While TICKET_PAGE_URL is set, each holder's mail carries their Ticket's
// page and code: a member holding a guest Ticket under
// their address too gets their own registered Ticket's. Unset: as before.
func TestTheMailCarriesTheHoldersTicketPage(t *testing.T) {
	for _, pageURL := range []string{"https://yildizskylab.com/bilet/{key}", ""} {
		f := setup(t)
		keys := []string{"MEMBERKEYABCDEFGHIJKLMNOPQ", "CANKEYABCDEFGHIJKLMNOPQRST", "AYSEGUESTKEYABCDEFGHIJKLMN"}
		codes := []string{"K7M2-QX9F", "AB12-CD34", "ZZ99-YY88"}
		for i := range keys {
			f.tickets[i].AccessKey, f.tickets[i].Code = keys[i], codes[i]
		}
		svc, err := eventupdatenotify.NewService(eventupdatenotify.Config{
			Queue: f.queue, Tickets: f.tickets, Events: events{f.ev.ID: f.ev},
			Users: users{f.member: {ID: f.member, Email: "Ayse@Example.com", AccountState: user.AccountActive}},
			Mail:  f.mail, Page: ticket.PageConfig{URL: pageURL, Grace: ticket.DefaultPageGrace},
			Now: func() time.Time { return now }, Logger: log.New(io.Discard, "", 0),
		})
		if err != nil {
			t.Fatal(err)
		}
		f.queue1(nil)
		if _, err := svc.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(f.mail.calls) != 2 {
			t.Fatalf("%d calls", len(f.mail.calls))
		}
		member, guest := f.mail.calls[0], f.mail.calls[1]
		if pageURL == "" {
			for _, c := range f.mail.calls {
				if _, ok := c.vars["TicketUrl"]; ok || len(c.vars) != 8 {
					t.Fatalf("unset: vars %v", c.vars)
				}
			}
			continue
		}
		if member.vars["TicketUrl"] != "https://yildizskylab.com/bilet/"+keys[0] || member.vars["TicketCode"] != codes[0] || len(member.vars) != 10 {
			t.Fatalf("member vars %v", member.vars)
		}
		if guest.vars["TicketUrl"] != "https://yildizskylab.com/bilet/"+keys[1] || guest.vars["TicketCode"] != codes[1] {
			t.Fatalf("guest vars %v", guest.vars)
		}
	}
}

// A cancelled Ticket's holder is not told of the change
// (docs/ticket-cancellation.md).
func TestAChangeSkipsCancelledTickets(t *testing.T) {
	f := setup(t)
	f.tickets[1].Status = ticket.StatusCancelled
	f.queue1(nil)
	report, err := f.svc.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Sent != 1 || len(f.mail.calls) != 1 || f.mail.calls[0].holder.Sub != f.member {
		t.Fatalf("report %+v calls %+v", report, f.mail.calls)
	}
}
