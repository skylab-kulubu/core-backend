package eventmessage

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestPostgresEventMessageSource(t *testing.T) {
	f := postgresMessages(t)
	events, tickets, users := event.NewPostgresStore(f.pool), ticket.NewPostgresStore(f.pool), user.NewPostgresStore(f.pool)
	guest := f.guest(t)
	other, err := events.Create(f.ctx, event.Event{Name: "Başka etkinlik", OwnerTeam: "WEBLAB", Location: "Salon", Status: event.StatusPublished})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := tickets.Create(f.ctx, ticket.Ticket{EventID: other.ID, TicketType: ticket.Guest, GuestEmail: guest.GuestEmail})
	if err != nil {
		t.Fatal(err)
	}
	item := f.send(t)
	f.due(t, item.ID)
	job := f.claim(t, item.ID)
	var proof commpref.VerifiedAddress
	source := deliverySource{
		event: events.GetIncludingArchived, tickets: tickets.ListByEventStatus, accounts: users.Accounts,
		address: func(context.Context, string) (commpref.VerifiedAddress, bool, error) {
			return proof, len(proof.Holders) > 0, nil
		},
		current: f.store.deliveryCheck, page: ticket.PageConfig{URL: "https://example.org/bilet/{key}"}, preferencesURL: "https://example.org/preferences", now: time.Now,
	}
	snapshot, err := source.Snapshot(f.ctx, job)
	if err != nil {
		t.Fatal(err)
	}
	recipients, versions, err := snapshot.audience(job)
	if err != nil || len(recipients) != 2 {
		t.Fatal("unexpected snapshot audience")
	}
	verify := func(r Recipient, want bool) {
		t.Helper()
		state, ok, err := source.Verify(f.ctx, job, r, versions)
		if err != nil || !state.Published || ok != want {
			t.Fatalf("current eligibility = %t, want %t, error %v", ok, want, err)
		}
	}
	member := Recipient{Sub: *f.holder.OwnerID, TicketIDs: []uuid.UUID{f.holder.ID}}
	visitor := Recipient{Email: guest.GuestEmail, AccessKey: guest.AccessKey, TicketIDs: []uuid.UUID{guest.ID}}
	verify(member, true)
	verify(visitor, true)
	verify(Recipient{Email: foreign.GuestEmail, AccessKey: foreign.AccessKey, TicketIDs: []uuid.UUID{foreign.ID}}, false)
	// Neither role nor Event edit access confers ownership.
	verify(Recipient{Sub: uuid.MustParse(f.editor.ID), TicketIDs: member.TicketIDs}, false)
	proof = commpref.VerifiedAddress{Enabled: true, Holders: []uuid.UUID{member.Sub}}
	verify(visitor, false)
	resolved := Recipient{Sub: member.Sub, TicketIDs: visitor.TicketIDs}
	verify(resolved, true)
	proof = commpref.VerifiedAddress{Enabled: true, Holders: []uuid.UUID{member.Sub, f.person(t)}}
	verify(resolved, false)
	verify(visitor, false)
	proof = commpref.VerifiedAddress{}
	refreshGuest := func() {
		t.Helper()
		current, err := tickets.Get(f.ctx, guest.ID)
		if err != nil {
			t.Fatal(err)
		}
		versions[guest.ID] = ticketVersion(current)
	}
	newKey, err := ticket.NewAccessKey()
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, "UPDATE tickets SET access_key=$1,updated_at=clock_timestamp() WHERE id=$2", newKey, guest.ID)
	refreshGuest()
	verify(visitor, false)
	visitor.AccessKey = newKey
	verify(visitor, true)
	f.exec(t, "UPDATE tickets SET guest_email=$1,updated_at=clock_timestamp() WHERE id=$2", member.Sub.String()+"@example.org", guest.ID)
	refreshGuest()
	verify(visitor, false)
	visitor.Email = member.Sub.String() + "@example.org"
	verify(visitor, false)
	if _, err := users.RequestDeletion(f.ctx, member.Sub, nil); err != nil {
		t.Fatal(err)
	}
	verify(member, false)
	verify(visitor, false)
}
