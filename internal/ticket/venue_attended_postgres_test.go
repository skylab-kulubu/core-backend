package ticket_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// On an Event with no live Session the Venue entry is the attendance: the
// Ticket is not cancelled, by an operator or its holder, until the entry is
// taken back, and the panel's answers say so (venueAttended). With a live
// Session the entry is not attendance and stops nothing, as before.
func TestVenueEntryStopsTheCancellationOnPostgres(t *testing.T) {
	e := newResendEnv(t)
	ctx := context.Background()
	entry, err := e.svc.ResolveEntry(ctx, weblabLead, e.ev.ID, ticket.DoorCheckInTarget{Query: "ada@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	said := func(want bool) {
		t.Helper()
		got, err := e.svc.Get(ctx, weblabLead, e.guest.ID)
		if err != nil || got.VenueAttended != want {
			t.Fatalf("ticket says %v, want %v (%v)", got.VenueAttended, want, err)
		}
		listed, err := e.svc.ListByEvent(ctx, weblabLead, e.ev.ID)
		if err != nil || len(listed) != 1 || listed[0].VenueAttended != want {
			t.Fatalf("list %+v, want %v (%v)", listed, want, err)
		}
		all, err := e.svc.ListByEventStatus(ctx, weblabLead, e.ev.ID, nil)
		if err != nil || len(all) != 1 || all[0].VenueAttended != want {
			t.Fatalf("list of every status %+v, want %v (%v)", all, want, err)
		}
		blocked, err := e.store.CancelBlocked(ctx, []uuid.UUID{e.guest.ID, uuid.New()})
		if err != nil || blocked[e.guest.ID] != want || len(blocked) > 1 {
			t.Fatalf("blocked %v, want %v (%v)", blocked, want, err)
		}
	}
	// The Event has a live Session: the entry changes nothing.
	said(false)

	if _, err := e.pool.Exec(ctx, `UPDATE sessions SET cancelled = true WHERE id = $1`, e.sess.ID); err != nil {
		t.Fatal(err)
	}
	said(true)
	if _, err := e.svc.CancelTicket(ctx, weblabLead, e.guest.ID, ""); !errors.Is(err, ticket.ErrTicketCheckedIn) {
		t.Fatalf("operator: %v", err)
	}
	if _, _, err := e.store.CancelTelling(ctx, e.guest.ID, ticket.CancelledByHolder, "", true); !errors.Is(err, ticket.ErrTicketCheckedIn) {
		t.Fatalf("holder: %v", err)
	}
	if err := e.svc.UndoEntry(ctx, weblabLead, e.ev.ID, entry.ID); err != nil {
		t.Fatal(err)
	}
	said(false)
	if got, err := e.svc.CancelTicket(ctx, weblabLead, e.guest.ID, ""); err != nil || got.Status != ticket.StatusCancelled {
		t.Fatalf("after the undo %+v %v", got, err)
	}
}

// With a live Session a Ticket whose only mark is a Venue entry is cancelled
// as before.
func TestVenueEntryWithALiveSessionStopsNothingOnPostgres(t *testing.T) {
	e := newResendEnv(t)
	ctx := context.Background()
	if _, err := e.svc.ResolveEntry(ctx, weblabLead, e.ev.ID, ticket.DoorCheckInTarget{Query: "ada@example.com"}); err != nil {
		t.Fatal(err)
	}
	if got, err := e.svc.CancelTicket(ctx, weblabLead, e.guest.ID, ""); err != nil || got.Status != ticket.StatusCancelled {
		t.Fatalf("%+v %v", got, err)
	}
}
