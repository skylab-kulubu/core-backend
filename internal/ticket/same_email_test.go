package ticket_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/doorqr"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// guestAsGrace writes a guest Ticket under the member Grace's account
// e-mail, as registering before having an account does.
func (f selfFixture) guestAsGrace(t *testing.T) ticket.Ticket {
	t.Helper()
	applied, err := f.svc.ApplyGuest(context.Background(), weblabLead, f.ev.ID, ticket.GuestInfo{FirstName: "Grace", LastName: "Hopper", Email: "grace@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	return applied.Ticket
}

func (f selfFixture) graceTicket(t *testing.T) ticket.Ticket {
	t.Helper()
	mine, err := f.svc.GetByUserEvent(context.Background(), weblabLead, f.member, f.ev.ID)
	if err != nil {
		t.Fatal(err)
	}
	return mine
}

func (f selfFixture) cancel(t *testing.T, id uuid.UUID) {
	t.Helper()
	if _, err := f.svc.CancelTicket(context.Background(), weblabLead, id, ""); err != nil {
		t.Fatal(err)
	}
}

// One address, a guest Ticket and a member's: the active one checks in,
// whichever it is. Only when neither is active does the door say why.
func TestSelfCheckInTakesTheActiveTicketOfTheAddress(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, tc := range map[string]struct {
		cancelGuest, cancelMember bool
		want                      string
	}{
		"guest cancelled":  {cancelGuest: true, want: "member"},
		"member cancelled": {cancelMember: true, want: "guest"},
		"both active":      {want: "guest"},
		"both cancelled":   {cancelGuest: true, cancelMember: true},
	} {
		f := newSelfFixture(t)
		guest, mine := f.guestAsGrace(t), f.graceTicket(t)
		if guest.ID == mine.ID {
			t.Fatal("one Ticket, want two")
		}
		if tc.cancelGuest {
			f.cancel(t, guest.ID)
		}
		if tc.cancelMember {
			f.cancel(t, mine.ID)
		}
		ci, err := f.svc.CheckInGuest(ctx, f.sess.ID, ticket.GuestCheckIn{Email: "grace@example.com", DoorToken: f.token(t)})
		switch tc.want {
		case "":
			if !errors.Is(err, ticket.ErrTicketCancelled) {
				t.Errorf("%s: %v, want the cancellation's answer", name, err)
			}
		case "member":
			if err != nil || ci.TicketID != mine.ID {
				t.Errorf("%s: %+v %v, want the member's", name, ci, err)
			}
		case "guest":
			if err != nil || ci.TicketID != guest.ID {
				t.Errorf("%s: %+v %v, want the guest's", name, ci, err)
			}
		}
	}
}

// Without a door token (open mode) an e-mail still finds a guest Ticket
// alone: a cancelled one does not open the member's.
func TestSelfCheckInWithoutATokenStaysWithTheGuestTicket(t *testing.T) {
	t.Parallel()
	f := newSelfFixtureMode(t, doorqr.ModeOpen)
	f.cancel(t, f.guestAsGrace(t).ID)
	if _, err := f.svc.CheckInGuest(context.Background(), f.sess.ID, ticket.GuestCheckIn{Email: "grace@example.com"}); !errors.Is(err, ticket.ErrTicketCancelled) {
		t.Fatalf("no token: %v", err)
	}
}

// Two accounts under one address (one's account e-mail is the other's school
// e-mail), the first one's Ticket cancelled: the other's checks in.
func TestSelfCheckInPassesACancelledAccountsTicket(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newSelfFixture(t)
	mine := f.graceTicket(t)
	other := uuid.New()
	if _, _, err := f.users.Upsert(ctx, user.User{ID: other, Email: "grace.hopper@std.yildiz.edu.tr", FirstName: "Grace", LastName: "Hopper"}); err != nil {
		t.Fatal(err)
	}
	second, err := f.svc.ApplyForOther(ctx, weblabLead, f.ev.ID, other)
	if err != nil {
		t.Fatal(err)
	}
	f.cancel(t, second.ID)
	ci, err := f.svc.CheckInGuest(ctx, f.sess.ID, ticket.GuestCheckIn{Email: "grace.hopper@std.yildiz.edu.tr", DoorToken: f.token(t)})
	if err != nil || ci.TicketID != mine.ID {
		t.Fatalf("%+v %v, want %s", ci, err, mine.ID)
	}
}

// A Walk-in at the desk finds the active Ticket of the address too.
func TestWalkInTakesTheActiveTicketOfTheAddress(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	grace := ticket.WalkIn{FirstName: "Grace", LastName: "H", Email: "grace@example.com"}
	for name, tc := range map[string]struct {
		cancelGuest, cancelMember bool
		want                      string
	}{
		"guest cancelled":  {cancelGuest: true, want: "member"},
		"member cancelled": {cancelMember: true, want: "guest"},
		"both cancelled":   {cancelGuest: true, cancelMember: true},
	} {
		d := newWalkInDoor(t, event.Event{})
		guest, err := d.tickets.Create(ctx, ticket.Ticket{EventID: d.ev.ID, TicketType: ticket.Guest,
			GuestFirstName: "Grace", GuestLastName: "Hopper", GuestEmail: "grace@example.com"})
		if err != nil {
			t.Fatal(err)
		}
		if tc.cancelGuest {
			if _, _, err := d.tickets.Cancel(ctx, guest.ID, ticket.CancelledByOperator, ""); err != nil {
				t.Fatal(err)
			}
		}
		if tc.cancelMember {
			if _, _, err := d.tickets.Cancel(ctx, d.memberT.ID, ticket.CancelledByOperator, ""); err != nil {
				t.Fatal(err)
			}
		}
		out, err := d.walkIn(d.staff, grace)
		if tc.want == "" {
			if !errors.Is(err, ticket.ErrTicketCancelled) {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		want := guest.ID
		if tc.want == "member" {
			want = d.memberT.ID
		}
		if err != nil || out.Result != ticket.WalkInExisting || out.Entry == nil || out.Entry.TicketID != want {
			t.Errorf("%s: %+v %v, want %s", name, out, err, want)
		}
	}
}

// The memory store stops a cancellation as the database does: a Venue entry
// on an Event with no live Session.
func TestVenueEntryStopsTheCancellation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := newWalkInDoor(t, event.Event{})
	entry, err := d.svc.ResolveEntry(ctx, d.staff, d.ev.ID, ticket.DoorCheckInTarget{Query: "ada@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.tickets.Cancel(ctx, d.guest.ID, ticket.CancelledByOperator, ""); !errors.Is(err, ticket.ErrTicketCheckedIn) {
		t.Fatalf("entered: %v", err)
	}
	day := seedDay(t, d.events, d.ev.ID, "Gün 1")
	seedSession(t, d.events, day.ID, "Açılış")
	if blocked, err := d.tickets.CancelBlocked(ctx, []uuid.UUID{d.guest.ID}); err != nil || blocked[d.guest.ID] {
		t.Fatalf("with a live Session: %v %v", blocked, err)
	}
	if err := d.svc.UndoEntry(ctx, d.staff, d.ev.ID, entry.ID); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := d.tickets.Cancel(ctx, d.guest.ID, ticket.CancelledByOperator, ""); err != nil || !changed {
		t.Fatalf("after the undo: %v %v", changed, err)
	}
}
