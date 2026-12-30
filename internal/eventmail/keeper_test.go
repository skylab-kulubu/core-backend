package eventmail

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// listedEvents digests the Tickets as PostgresListedEvents does.
type listedEvents struct {
	events  *event.MemoryStore
	tickets *ticket.MemoryStore
	users   *user.MemoryStore
	ids     []uuid.UUID
}

func (l *listedEvents) ListedEvents(ctx context.Context, now time.Time) ([]ListedEvent, error) {
	var out []ListedEvent
	for _, id := range l.ids {
		ev, err := l.events.Get(ctx, id)
		if err != nil || ev.MailListID == nil || ev.EndedAt(now) {
			continue
		}
		people, err := (&service{tickets: l.tickets, users: l.users}).recipients(ctx, id, nil)
		if err != nil {
			return nil, err
		}
		state := ev.MailListID.String()
		for _, r := range people {
			state += " " + r.Email
		}
		out = append(out, ListedEvent{EventID: id, MailListID: *ev.MailListID, State: state})
	}
	return out, nil
}

type fakeLock struct{ held bool }

func (l *fakeLock) Hold(context.Context) (bool, error) { return l.held, nil }
func (l *fakeLock) Release()                           {}

// hookedLists counts the reads of a list and lets a test act between them.
type hookedLists struct {
	*memoryLists
	reads  int
	onRead func()
	fail   error
}

func (l *hookedLists) Recipients(ctx context.Context, id uuid.UUID) ([]mail.ListRecipient, error) {
	l.reads++
	if l.fail != nil {
		return nil, l.fail
	}
	if err := l.GetList(ctx, id); err != nil {
		return nil, err
	}
	have, err := l.memoryLists.Recipients(ctx, id)
	if l.onRead != nil {
		l.onRead()
	}
	return have, err
}

type keeperFixture struct {
	t       *testing.T
	events  *event.MemoryStore
	tickets *ticket.MemoryStore
	users   *user.MemoryStore
	lists   *hookedLists
	listed  *listedEvents
	lock    *fakeLock
	keeper  *Keeper
	now     time.Time
	ev      event.Event
	list    uuid.UUID
}

// newKeeperFixture is an Event starting tomorrow, whose list the panel made
// while ada held a Ticket.
func newKeeperFixture(t *testing.T) *keeperFixture {
	t.Helper()
	f := &keeperFixture{
		t: t, events: event.NewMemoryStore(), tickets: ticket.NewMemoryStore(), users: user.NewMemoryStore(),
		lists: &hookedLists{memoryLists: newMemoryLists()}, lock: &fakeLock{held: true}, now: time.Now(),
	}
	start := f.now.Add(24 * time.Hour)
	ev, err := f.events.Create(t.Context(), event.Event{Name: "SkyDays", Location: "YTÜ", OwnerTeam: "WEBLAB", StartDate: &start})
	if err != nil {
		t.Fatal(err)
	}
	f.ev = ev
	f.register("ada")
	result, err := f.service().Sync(t.Context(), mailLeader(), ev.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.list = result.MailListID
	f.listed = &listedEvents{events: f.events, tickets: f.tickets, users: f.users, ids: []uuid.UUID{ev.ID}}
	f.keeper = NewKeeper(f.listed, f.tickets, f.users, f.lists, f.lock)
	f.keeper.now = func() time.Time { return f.now }
	return f
}

func (f *keeperFixture) service() Service {
	return New(f.events, f.tickets, f.users, f.lists, authz.NewAuthorizer(authz.DefaultPolicy()), NewMemorySnapshotStore())
}

func (f *keeperFixture) register(name string) ticket.Ticket {
	f.t.Helper()
	tk, err := f.tickets.Create(f.t.Context(), ticket.Ticket{
		EventID: f.ev.ID, TicketType: ticket.Guest, GuestFirstName: name, GuestEmail: name + "@example.com",
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return tk
}

func (f *keeperFixture) keep() {
	f.t.Helper()
	if err := f.keeper.Keep(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *keeperFixture) wantOnList(list uuid.UUID, names ...string) {
	f.t.Helper()
	got := []string{}
	for _, r := range f.lists.recs[list] {
		got = append(got, strings.TrimSuffix(r.Email, "@example.com"))
	}
	slices.Sort(got)
	if !slices.Equal(got, names) {
		f.t.Fatalf("on the list %v, want %v", got, names)
	}
}

func TestKeeperFollowsTheTickets(t *testing.T) {
	t.Parallel()
	f := newKeeperFixture(t)
	f.keep()
	reads := f.lists.reads
	f.keep()
	if f.lists.reads != reads {
		t.Fatal("a list nothing changed on was read again")
	}

	grace := f.register("grace")
	f.register("alan")
	f.keep()
	f.wantOnList(f.list, "ada", "alan", "grace")

	if _, _, err := f.tickets.Cancel(t.Context(), grace.ID, ticket.CancelledByOperator, ""); err != nil {
		t.Fatal(err)
	}
	f.keep()
	f.wantOnList(f.list, "ada", "alan")

	if _, _, err := f.tickets.Reopen(t.Context(), grace.ID); err != nil {
		t.Fatal(err)
	}
	f.keep()
	f.wantOnList(f.list, "ada", "alan", "grace")
}

// account makes one, whose address name's Tickets have.
func (f *keeperFixture) account(name string) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	if _, _, err := user.NewService(f.users).Ensure(f.t.Context(), id, user.Profile{Email: name + "@example.com", FirstName: name}); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// Someone whose erasure began is taken off the list and put back by nothing:
// not by a pass, not by the first pass after a start, not by the panel. grace
// holds a registered Ticket and a guest one, linus only a guest one under his
// account's address.
func TestAPersonBeingErasedIsOnNoList(t *testing.T) {
	t.Parallel()
	f := newKeeperFixture(t)
	grace, linus, alan := f.account("grace"), f.account("linus"), f.account("alan")
	for _, id := range []uuid.UUID{grace, alan} {
		if _, err := f.tickets.Create(t.Context(), ticket.Ticket{EventID: f.ev.ID, TicketType: ticket.Registered, OwnerID: &id}); err != nil {
			t.Fatal(err)
		}
	}
	graceAsGuest := f.register("Grace")
	f.register("linus")
	f.keep()
	f.wantOnList(f.list, "ada", "alan", "grace", "linus")

	for _, id := range []uuid.UUID{grace, linus} {
		if _, err := f.users.RequestDeletion(t.Context(), id, nil); err != nil {
			t.Fatal(err)
		}
	}
	f.keep()
	f.wantOnList(f.list, "ada", "alan")

	// Core starts again: every list is synced once.
	f.register("ece")
	f.keeper = NewKeeper(f.listed, f.tickets, f.users, f.lists, f.lock)
	f.keep()
	f.wantOnList(f.list, "ada", "alan", "ece")

	if _, err := f.service().Sync(t.Context(), mailLeader(), f.ev.ID, nil); err != nil {
		t.Fatal(err)
	}
	f.wantOnList(f.list, "ada", "alan", "ece")
	if _, err := f.service().Sync(t.Context(), mailLeader(), f.ev.ID, []uuid.UUID{graceAsGuest.ID}); !errors.Is(err, ErrNoRecipients) {
		t.Fatalf("a list of the person's Ticket alone: err %v", err)
	}
}

// However many register between two passes, the list is synced once.
func TestKeeperGathersABurst(t *testing.T) {
	t.Parallel()
	f := newKeeperFixture(t)
	f.keep()
	reads := f.lists.reads
	want := []string{"ada"}
	for i := range 200 {
		name := fmt.Sprintf("kisi%03d", i)
		f.register(name)
		want = append(want, name)
	}
	f.keep()
	f.wantOnList(f.list, want...)
	if got := f.lists.reads - reads; got != 1 {
		t.Fatalf("the list was read %d times for one burst", got)
	}
}

func TestKeeperLeavesAnEndedEventAndSelectedLists(t *testing.T) {
	t.Parallel()
	f := newKeeperFixture(t)
	rows, err := f.tickets.ListByEvent(t.Context(), f.ev.ID)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := f.service().Sync(t.Context(), mailLeader(), f.ev.ID, []uuid.UUID{rows[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	f.register("grace")
	f.keep()
	f.wantOnList(f.list, "ada", "grace")
	f.wantOnList(selected.MailListID, "ada")

	f.now = f.now.Add(49 * time.Hour)
	f.register("alan")
	f.keep()
	f.wantOnList(f.list, "ada", "grace")
}

func TestKeeperMakesNoList(t *testing.T) {
	t.Parallel()
	f := newKeeperFixture(t)
	other, err := f.events.Create(t.Context(), event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB"})
	if err != nil {
		t.Fatal(err)
	}
	f.listed.ids = append(f.listed.ids, other.ID)
	// Someone archived the Event's list in SkyNotify.
	if err := f.lists.DeleteList(t.Context(), f.list); err != nil {
		t.Fatal(err)
	}
	f.register("grace")
	f.keep()
	if f.lists.creates != 1 {
		t.Fatalf("%d lists were made", f.lists.creates)
	}
}

// SkyNotify down: the sync waits longer each time, then puts everything right.
func TestKeeperTriesAFailedSyncAgain(t *testing.T) {
	t.Parallel()
	f := newKeeperFixture(t)
	down := errors.New("connection refused")
	f.lists.fail = down
	f.register("grace")
	for _, step := range []struct {
		after time.Duration
		tried bool
	}{
		{0, true},
		{30 * time.Second, false},
		{30 * time.Second, true},
		{time.Minute, false},
		{time.Minute, true},
	} {
		f.now = f.now.Add(step.after)
		reads := f.lists.reads
		err := f.keeper.Keep(t.Context())
		if tried := f.lists.reads > reads; tried != step.tried || errors.Is(err, down) != step.tried {
			t.Fatalf("after %s: tried %v err %v, want a try %v", step.after, tried, err, step.tried)
		}
	}
	f.lists.fail = nil
	f.now = f.now.Add(keepRetryMax)
	f.keep()
	f.wantOnList(f.list, "ada", "grace")
}

// Another replica held the lock meanwhile: what this one remembers is stale.
func TestKeeperSyncsAnewAfterAnotherReplicaHeldTheLock(t *testing.T) {
	t.Parallel()
	f := newKeeperFixture(t)
	f.keep()
	f.lock.held = false
	reads := f.lists.reads
	f.register("grace")
	f.keep()
	if f.lists.reads != reads {
		t.Fatal("a replica without the lock touched a list")
	}
	f.lock.held = true
	f.keep()
	f.wantOnList(f.list, "ada", "grace")
}

// The panel's request read the Tickets before grace registered; the Keeper
// put her on the list while the request was still writing. The request may
// not leave the list without her.
func TestSyncDoesNotUndoANewerOne(t *testing.T) {
	t.Parallel()
	f := newKeeperFixture(t)
	f.lists.onRead = func() {
		f.lists.onRead = nil
		f.register("grace")
		f.keep()
	}
	if _, err := f.service().Sync(t.Context(), mailLeader(), f.ev.ID, nil); err != nil {
		t.Fatal(err)
	}
	f.wantOnList(f.list, "ada", "grace")
}

func TestSelectedListsOutliveTheLongestSchedule(t *testing.T) {
	t.Parallel()
	const scheduleMaxAhead = 30 * 24 * time.Hour // SkyNotify's ScheduleMaxAhead
	if SnapshotRetention < scheduleMaxAhead+24*time.Hour {
		t.Fatalf("a selected list is kept %s", SnapshotRetention)
	}
}
