package eventstatusmail_test

import (
	"context"
	"errors"
	"io"
	"log"
	"maps"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/eventstatusmail"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type sent struct {
	kind    mail.EventStatusKind
	key     string
	sub     uuid.UUID
	to      string
	name    string
	eventID uuid.UUID
	vars    map[string]string
	expires *time.Time
}

// fakeMail records each send; fail answers an error for an address.
type fakeMail struct {
	// onSend runs after each send, outside the lock.
	onSend func()
	mu     sync.Mutex
	off    map[mail.EventStatusKind]bool
	fail   map[string]error
	sent   []sent
	// tried are the sends that failed.
	tried []sent
}

func (m *fakeMail) EventStatusConfigured(kind mail.EventStatusKind) bool { return !m.off[kind] }

func (m *fakeMail) EventStatus(ctx context.Context, kind mail.EventStatusKind, key string, to mail.EventStatusRecipient, eventID uuid.UUID, vars map[string]string, expiresAt *time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ctx.Err() != nil {
		return &mail.SendError{}
	}
	if err := m.fail[to.Email]; err != nil {
		m.tried = append(m.tried, sent{kind: kind, key: key, to: to.Email})
		return err
	}
	m.sent = append(m.sent, sent{kind, key, to.Sub, to.Email, to.FullName, eventID, vars, expiresAt})
	if hook := m.onSend; hook != nil {
		m.mu.Unlock()
		hook()
		m.mu.Lock()
	}
	return nil
}

func (m *fakeMail) to(kind mail.EventStatusKind) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, s := range m.sent {
		if s.kind == kind {
			out = append(out, s.to)
		}
	}
	sort.Strings(out)
	return out
}

// stoppableQueue records a send as PostgreSQL would: not under a context that
// has ended.
type stoppableQueue struct{ *event.MemoryStore }

func (q stoppableQueue) RecordStatusMailSend(ctx context.Context, mailID, ticketID uuid.UUID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return q.MemoryStore.RecordStatusMailSend(ctx, mailID, ticketID)
}

type env struct {
	events  *event.MemoryStore
	tickets *ticket.MemoryStore
	users   *user.MemoryStore
	svc     event.Service
	mail    *fakeMail
	worker  *eventstatusmail.Service
	shift   time.Duration
	ev      event.Event
	leader  authz.Principal
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{
		events: event.NewMemoryStore(), tickets: ticket.NewMemoryStore(), users: user.NewMemoryStore(),
		mail:   &fakeMail{off: map[mail.EventStatusKind]bool{}, fail: map[string]error{}},
		leader: authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}},
	}
	e.svc = event.NewService(e.events, authz.NewAuthorizer(authz.DefaultPolicy()))
	worker, err := eventstatusmail.NewService(eventstatusmail.Config{
		Queue: stoppableQueue{e.events}, Events: e.events, Tickets: e.tickets, Users: e.users, Mail: e.mail,
		Now: func() time.Time { return time.Now().UTC().Add(e.shift) }, Logger: log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	e.worker = worker
	start := time.Date(2030, 3, 14, 16, 0, 0, 0, time.UTC)
	if e.ev, err = e.events.Create(t.Context(), event.Event{Name: "Gecekodu", Location: "YTÜ", OwnerTeam: "WEBLAB", StartDate: &start}); err != nil {
		t.Fatal(err)
	}
	return e
}

// member writes a registered Ticket for a person with an account.
func (e *env) member(t *testing.T, email, first string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, _, err := user.NewService(e.users).Ensure(t.Context(), id, user.Profile{Email: email, FirstName: first, LastName: "Soyad"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.tickets.Create(t.Context(), ticket.Ticket{EventID: e.ev.ID, TicketType: ticket.Registered, OwnerID: &id}); err != nil {
		t.Fatal(err)
	}
	return id
}

func (e *env) guest(t *testing.T, email, first string) {
	t.Helper()
	if _, err := e.tickets.Create(t.Context(), ticket.Ticket{EventID: e.ev.ID, TicketType: ticket.Guest, GuestEmail: email, GuestFirstName: first, GuestLastName: "Misafir"}); err != nil {
		t.Fatal(err)
	}
}

func (e *env) pass(t *testing.T) eventstatusmail.Report {
	t.Helper()
	report, err := e.worker.Pass(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestCancellationMailReachesEachHolderOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.member(t, "ada@example.com", "Ada")
	e.guest(t, "grace@example.com", "Grace")
	// The same address on a registered and a guest Ticket: one mail.
	e.member(t, "ikiz@example.com", "İkiz")
	e.guest(t, "IKIZ@example.com", "İkiz")
	// Erasure requested: no mail.
	gone := e.member(t, "gone@example.com", "Gone")
	if _, err := e.users.RequestDeletion(t.Context(), gone, nil); err != nil {
		t.Fatal(err)
	}
	// A guest without an address: none either.
	e.guest(t, "", "Adsız")

	cancelled, err := e.svc.Cancel(t.Context(), e.leader, e.ev.ID, "Hava koşulları", true)
	if err != nil {
		t.Fatal(err)
	}
	if cancelled.CancelNotifiedAt == nil {
		t.Fatalf("cancelNotifiedAt %+v", cancelled)
	}
	// A second cancel queues nothing again.
	if _, err := e.svc.Cancel(t.Context(), e.leader, e.ev.ID, "", true); err != nil {
		t.Fatal(err)
	}
	if mails := e.events.StatusMails(e.ev.ID); len(mails) != 1 || mails[0].Kind != event.StatusMailCancelled {
		t.Fatalf("queued %+v", mails)
	}

	report := e.pass(t)
	if got, want := e.mail.to(mail.EventStatusCancelled), []string{"ada@example.com", "grace@example.com", "ikiz@example.com"}; !slices.Equal(got, want) {
		t.Fatalf("sent to %v, want %v (report %+v)", got, want, report)
	}
	if report.Mails != 1 || report.Sent != 3 || report.Skipped != 2 {
		t.Fatalf("report %+v", report)
	}
	for _, s := range e.mail.sent {
		if s.vars["EventName"] != "Gecekodu" || s.vars["EventStart"] != "14.03.2030 19:00" || s.vars["CancelReason"] != "Hava koşulları" || s.vars["FirstName"] == "" {
			t.Fatalf("vars %+v", s.vars)
		}
	}
	// Done with: another pass sends nothing.
	e.shift += time.Hour
	if report := e.pass(t); report.Sent != 0 || len(e.mail.sent) != 3 {
		t.Fatalf("second pass %+v", report)
	}
}

func TestCancellationWithoutNotifyQueuesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.member(t, "ada@example.com", "Ada")
	cancelled, err := e.svc.Cancel(t.Context(), e.leader, e.ev.ID, "", false)
	if err != nil || cancelled.CancelNotifiedAt != nil {
		t.Fatalf("%+v %v", cancelled.CancelNotifiedAt, err)
	}
	if mails := e.events.StatusMails(e.ev.ID); len(mails) != 0 {
		t.Fatalf("queued %+v", mails)
	}
	// Undoing with notify sends nothing: no cancellation mail went.
	if _, err := e.svc.Uncancel(t.Context(), e.leader, e.ev.ID, true); err != nil {
		t.Fatal(err)
	}
	if mails := e.events.StatusMails(e.ev.ID); len(mails) != 0 {
		t.Fatalf("queued after uncancel %+v", mails)
	}
}

// A failure a later try may pass keeps the mail for its backoff; whom it
// reached is not written to again. A refusal of one address does not hold
// the others back.
func TestFailedSendIsRetriedForTheOthersOnly(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.member(t, "ada@example.com", "Ada")
	e.guest(t, "grace@example.com", "Grace")
	e.guest(t, "bad@example.com", "Bad")
	e.mail.fail["grace@example.com"] = &mail.SendError{Status: 503}
	e.mail.fail["bad@example.com"] = &mail.SendError{Status: 422}
	if _, err := e.svc.Cancel(t.Context(), e.leader, e.ev.ID, "", true); err != nil {
		t.Fatal(err)
	}
	if report := e.pass(t); report.Retried != 1 || report.Mails != 0 {
		t.Fatalf("first pass %+v", report)
	}
	delete(e.mail.fail, "grace@example.com")
	if report := e.pass(t); report.Sent != 0 {
		t.Fatalf("before the backoff %+v", report)
	}
	e.shift += time.Hour
	report := e.pass(t)
	if report.Mails != 1 || report.Rejected != 1 {
		t.Fatalf("after the backoff %+v", report)
	}
	got := e.mail.to(mail.EventStatusCancelled)
	// Each once, whichever the first pass reached before its failure.
	if !slices.Equal(got, []string{"ada@example.com", "grace@example.com"}) {
		t.Fatalf("sent to %v", got)
	}
}

// A guest's mail that got no answer is tried again under the same key, made
// of the guest's Ticket; two guests never share one.
func TestAnUnansweredGuestMailIsTriedAgainUnderItsKey(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.guest(t, "ada@example.com", "Ada")
	e.guest(t, "grace@example.com", "Grace")
	e.mail.fail["ada@example.com"] = &mail.SendError{}
	e.mail.fail["grace@example.com"] = &mail.SendError{}
	if _, err := e.svc.Cancel(t.Context(), e.leader, e.ev.ID, "", true); err != nil {
		t.Fatal(err)
	}
	if report := e.pass(t); report.Retried != 1 {
		t.Fatalf("first pass %+v", report)
	}
	clear(e.mail.fail)
	e.shift += time.Hour
	if report := e.pass(t); report.Sent != 2 || report.Mails != 1 {
		t.Fatalf("after the backoff %+v", report)
	}
	tickets, err := e.tickets.ListByEvent(t.Context(), e.ev.ID)
	if err != nil {
		t.Fatal(err)
	}
	row := e.events.StatusMails(e.ev.ID)[0]
	want := map[string]string{}
	for _, tk := range tickets {
		want[tk.GuestEmail] = eventstatusmail.IdempotencyKey(mail.EventStatusCancelled, row.ID, tk.ID)
	}
	got := map[string]string{}
	for _, s := range append(e.mail.tried, e.mail.sent...) {
		if before, ok := got[s.to]; ok && before != s.key {
			t.Fatalf("%s: key %s, then %s", s.to, before, s.key)
		}
		got[s.to] = s.key
	}
	if len(got) != 2 || !maps.Equal(got, want) || want["ada@example.com"] == want["grace@example.com"] {
		t.Fatalf("keys %v, want %v", got, want)
	}
}

// Core stops while a guest's mail goes and SkyNotify answers it: the guest is
// recorded, so the core that takes the mail next does not send it again.
func TestStoppingCoreMidSendDoesNotMailAGuestTwice(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.guest(t, "ada@example.com", "Ada")
	e.guest(t, "grace@example.com", "Grace")
	if _, err := e.svc.Cancel(t.Context(), e.leader, e.ev.ID, "", true); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	e.mail.onSend = cancel
	if _, err := e.worker.Pass(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	e.mail.onSend = nil
	e.shift += time.Hour
	if report := e.pass(t); report.Sent != 1 || report.Mails != 1 {
		t.Fatalf("the next core %+v", report)
	}
	if got := e.mail.to(mail.EventStatusCancelled); !slices.Equal(got, []string{"ada@example.com", "grace@example.com"}) {
		t.Fatalf("sent to %v", got)
	}
}

// Undone before the worker sent it, the cancellation mail is dropped.
func TestUndoneCancellationMailIsDropped(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.member(t, "ada@example.com", "Ada")
	if _, err := e.svc.Cancel(t.Context(), e.leader, e.ev.ID, "", true); err != nil {
		t.Fatal(err)
	}
	back, err := e.svc.Uncancel(t.Context(), e.leader, e.ev.ID, true)
	if err != nil || back.CancelNotifiedAt != nil {
		t.Fatalf("%+v %v", back.CancelNotifiedAt, err)
	}
	// The reinstated mail queued by the undo reaches nobody: the
	// cancellation mail reached nobody.
	report := e.pass(t)
	if len(e.mail.sent) != 0 || report.Dropped != 1 || report.Mails != 2 {
		t.Fatalf("report %+v, sent %+v", report, e.mail.sent)
	}
}

// The reinstated mail goes to whom the cancellation mail reached, and to
// nobody who came since or who did not get it.
func TestReinstatedMailGoesToWhomTheCancellationReached(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.member(t, "ada@example.com", "Ada")
	e.guest(t, "grace@example.com", "Grace")
	if _, err := e.svc.Cancel(t.Context(), e.leader, e.ev.ID, "", true); err != nil {
		t.Fatal(err)
	}
	e.pass(t)
	e.guest(t, "sonra@example.com", "Sonra")
	if _, err := e.svc.Uncancel(t.Context(), e.leader, e.ev.ID, true); err != nil {
		t.Fatal(err)
	}
	mails := e.events.StatusMails(e.ev.ID)
	if len(mails) != 2 || mails[1].Kind != event.StatusMailReinstated || mails[1].Follows == nil || *mails[1].Follows != mails[0].ID {
		t.Fatalf("queued %+v", mails)
	}
	e.pass(t)
	if got := e.mail.to(mail.EventStatusReinstated); !slices.Equal(got, []string{"ada@example.com", "grace@example.com"}) {
		t.Fatalf("reinstated to %v", got)
	}
	for _, s := range e.mail.sent {
		if _, has := s.vars["CancelReason"]; s.kind == mail.EventStatusReinstated && has {
			t.Fatalf("reinstated vars %+v", s.vars)
		}
	}

	// Cancelled and undone again without notify: nothing more.
	if _, err := e.svc.Cancel(t.Context(), e.leader, e.ev.ID, "", true); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Uncancel(t.Context(), e.leader, e.ev.ID, false); err != nil {
		t.Fatal(err)
	}
	if mails := e.events.StatusMails(e.ev.ID); len(mails) != 3 {
		t.Fatalf("queued %+v", mails)
	}
}

// A mail whose template key is empty is done with unsent.
func TestMailOffIsDoneWithUnsent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.member(t, "ada@example.com", "Ada")
	e.mail.off[mail.EventStatusCancelled] = true
	if _, err := e.svc.Cancel(t.Context(), e.leader, e.ev.ID, "", true); err != nil {
		t.Fatal(err)
	}
	if report := e.pass(t); report.Off != 1 || len(e.mail.sent) != 0 {
		t.Fatalf("report %+v", report)
	}
	if report := e.pass(t); report.Mails != 0 {
		t.Fatalf("again %+v", report)
	}
}

func TestNewServiceNeedsItsParts(t *testing.T) {
	t.Parallel()
	if _, err := eventstatusmail.NewService(eventstatusmail.Config{}); err == nil {
		t.Fatal("an empty config was accepted")
	}
}

// Cancelled, undone before its mail went, and cancelled again: the first
// cancellation's mail is dropped, so each holder gets one cancellation mail
// A reinstated mail queued in between is dropped too: a later
// cancellation was mailed.
func TestRecancellationMailsOnce(t *testing.T) {
	t.Parallel()
	for _, notifyUndo := range []bool{false, true} {
		e := newEnv(t)
		e.member(t, "ada@example.com", "Ada")
		e.guest(t, "grace@example.com", "Grace")
		if _, err := e.svc.Cancel(t.Context(), e.leader, e.ev.ID, "Birinci", true); err != nil {
			t.Fatal(err)
		}
		if _, err := e.svc.Uncancel(t.Context(), e.leader, e.ev.ID, notifyUndo); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
		if _, err := e.svc.Cancel(t.Context(), e.leader, e.ev.ID, "İkinci", true); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			e.pass(t)
		}
		if got := e.mail.to(mail.EventStatusCancelled); !slices.Equal(got, []string{"ada@example.com", "grace@example.com"}) {
			t.Fatalf("notifyUndo=%v: cancellation mails to %v", notifyUndo, got)
		}
		if got := e.mail.to(mail.EventStatusReinstated); len(got) != 0 {
			t.Fatalf("notifyUndo=%v: reinstated mails to %v", notifyUndo, got)
		}
		for _, s := range e.mail.sent {
			if s.vars["CancelReason"] != "İkinci" {
				t.Fatalf("an old cancellation's mail went: %+v", s.vars)
			}
		}
	}
}

// Undone while its mail is going, the cancellation mail stops where it is.
func TestCancellationMailStopsWhenUndoneMidway(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, email := range []string{"a@example.com", "b@example.com", "c@example.com"} {
		e.guest(t, email, "Misafir")
	}
	if _, err := e.svc.Cancel(t.Context(), e.leader, e.ev.ID, "", true); err != nil {
		t.Fatal(err)
	}
	e.mail.onSend = func() {
		e.mail.onSend = nil
		if _, err := e.svc.Uncancel(t.Context(), e.leader, e.ev.ID, false); err != nil {
			t.Error(err)
		}
	}
	e.pass(t)
	if got := e.mail.to(mail.EventStatusCancelled); len(got) != 1 {
		t.Fatalf("sent after the undo: %v", got)
	}
}

// A cancelled Ticket's holder is not told the Event was cancelled
// (docs/ticket-cancellation.md): only active Tickets are its holders.
func TestCancellationMailSkipsCancelledTickets(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.member(t, "ada@example.com", "Ada")
	e.guest(t, "grace@example.com", "Grace")
	listed, err := e.tickets.ListByEvent(t.Context(), e.ev.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, tk := range listed {
		if tk.GuestEmail == "grace@example.com" {
			if _, _, err := e.tickets.Cancel(t.Context(), tk.ID, ticket.CancelledByOperator, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := e.svc.Cancel(t.Context(), e.leader, e.ev.ID, "Hava koşulları", true); err != nil {
		t.Fatal(err)
	}
	e.pass(t)
	if got, want := e.mail.to(mail.EventStatusCancelled), []string{"ada@example.com"}; !slices.Equal(got, want) {
		t.Fatalf("sent to %v, want %v", got, want)
	}
}

// A member is named by their subject under a key of the mail and the person,
// so SkyNotify can tell them in the inbox; a guest Ticket under their address
// is theirs, whichever came first, and a guest alone has no subject: their
// Ticket is in the key.
func TestMembersAreNamedByTheirSubject(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ada := e.member(t, "ada@example.com", "Ada")
	e.guest(t, "IKIZ@example.com", "İkiz")
	ikiz := e.member(t, "ikiz@example.com", "İkiz")
	e.guest(t, "grace@example.com", "Grace")
	if _, err := e.svc.Cancel(t.Context(), e.leader, e.ev.ID, "", true); err != nil {
		t.Fatal(err)
	}
	e.pass(t)
	if _, err := e.svc.Uncancel(t.Context(), e.leader, e.ev.ID, true); err != nil {
		t.Fatal(err)
	}
	e.pass(t)

	mails := e.events.StatusMails(e.ev.ID)
	want := map[string]uuid.UUID{"ada@example.com": ada, "ikiz@example.com": ikiz, "grace@example.com": uuid.Nil}
	if len(mails) != 2 || len(e.mail.sent) != 2*len(want) {
		t.Fatalf("%d mails queued, sent %+v", len(mails), e.mail.sent)
	}
	tickets, err := e.tickets.ListByEvent(t.Context(), e.ev.ID)
	if err != nil {
		t.Fatal(err)
	}
	holder := map[string]uuid.UUID{"ada@example.com": ada, "ikiz@example.com": ikiz}
	for _, tk := range tickets {
		if tk.GuestEmail == "grace@example.com" {
			holder[tk.GuestEmail] = tk.ID
		}
	}
	for _, s := range e.mail.sent {
		typ, row := "core.event-cancelled", mails[0].ID
		if s.kind == mail.EventStatusReinstated {
			typ, row = "core.event-reinstated", mails[1].ID
		}
		if s.sub != want[s.to] {
			t.Errorf("%s: subject %s, want %s", s.to, s.sub, want[s.to])
		}
		if key := "core:" + typ + ":" + row.String() + ":" + holder[s.to].String() + ":v1"; s.key != key {
			t.Errorf("%s: key %s, want %s", s.to, s.key, key)
		}
		if s.eventID != e.ev.ID || s.expires == nil || !s.expires.Equal(*e.ev.EndsAt()) {
			t.Errorf("%s: event %s, expires %v", s.to, s.eventID, s.expires)
		}
	}
}

// A mail the release before this one, or the switch off, half sent goes on
// with those it has not reached.
func TestAHalfSentMailGoesOnWithTheRest(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.member(t, "ada@example.com", "Ada")
	e.member(t, "grace@example.com", "Grace")
	if _, err := e.svc.Cancel(t.Context(), e.leader, e.ev.ID, "", true); err != nil {
		t.Fatal(err)
	}
	listed, err := e.tickets.ListByEvent(t.Context(), e.ev.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.events.RecordStatusMailSend(t.Context(), e.events.StatusMails(e.ev.ID)[0].ID, listed[0].ID); err != nil {
		t.Fatal(err)
	}
	if report := e.pass(t); report.Sent != 1 || len(e.mail.sent) != 1 || e.mail.sent[0].sub != *listed[1].OwnerID {
		t.Fatalf("report %+v, sent %+v", report, e.mail.sent)
	}
}

// A type SkyNotify does not know yet keeps the mail waiting for the seed; a
// key it has seen with another body means an earlier try went.
func TestSkyNotifysAnswersToANotification(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.member(t, "ada@example.com", "Ada")
	e.mail.fail["ada@example.com"] = &mail.SendError{Status: 422, Code: "notification.type_unknown"}
	if _, err := e.svc.Cancel(t.Context(), e.leader, e.ev.ID, "", true); err != nil {
		t.Fatal(err)
	}
	if report := e.pass(t); report.Retried != 1 || report.Rejected != 0 {
		t.Fatalf("unknown type %+v", report)
	}
	e.mail.fail["ada@example.com"] = &mail.SendError{Status: 500, Code: "notification.idempotency_key_reused"}
	e.shift += time.Hour
	if report := e.pass(t); report.Retried != 1 || report.Sent != 0 {
		t.Fatalf("a server failure is not a receipt: %+v", report)
	}
	e.mail.fail["ada@example.com"] = &mail.SendError{Status: 422, Code: "notification.idempotency_key_reused"}
	e.shift += time.Hour
	if report := e.pass(t); report.Mails != 1 || report.Sent != 1 || report.Rejected != 0 {
		t.Fatalf("key reused %+v", report)
	}
	// Reached: the reinstated mail goes to them.
	delete(e.mail.fail, "ada@example.com")
	if _, err := e.svc.Uncancel(t.Context(), e.leader, e.ev.ID, true); err != nil {
		t.Fatal(err)
	}
	if e.pass(t); !slices.Equal(e.mail.to(mail.EventStatusReinstated), []string{"ada@example.com"}) {
		t.Fatalf("reinstated to %v", e.mail.to(mail.EventStatusReinstated))
	}
}
