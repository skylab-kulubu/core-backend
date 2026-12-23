package eventmessage

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/organizer"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

var _ Audience = (*deliverySource)(nil)

type deliverySource struct {
	event          func(context.Context, uuid.UUID) (event.Event, error)
	tickets        func(context.Context, uuid.UUID, []ticket.Status) ([]ticket.Ticket, error)
	accounts       func(context.Context, []uuid.UUID) (map[uuid.UUID]user.Account, error)
	address        func(context.Context, string) (commpref.VerifiedAddress, bool, error)
	current        func(context.Context, uuid.UUID, Recipient) (deliveryCheck, error)
	page           ticket.PageConfig
	preferencesURL string
	now            func() time.Time
}

// NewDeliverySource uses core's existing stores and shared address directory.
// Construct it only when delivery is on. Expiration needs the queue alone.
func NewDeliverySource(store *PostgresStore, events *event.PostgresStore, tickets *ticket.PostgresStore, users user.Store, addresses *commpref.Recipients, page ticket.PageConfig, config commpref.Config) (DeliverySource, error) {
	preferencesURL := config.EventMessageLink()
	if store == nil || store.pool == nil || events == nil || tickets == nil || users == nil ||
		!addresses.Enabled() || !validPage(page) || preferencesURL == "" {
		return nil, ErrWorker
	}
	return &deliverySource{
		event: events.GetIncludingArchived, tickets: tickets.ListByEventStatus,
		accounts: users.Accounts, address: addresses.VerifiedAddressOf, current: store.deliveryCheck,
		page: page, preferencesURL: preferencesURL, now: time.Now,
	}, nil
}

// A private access key belongs in the path, never in a host or query.
func validPage(page ticket.PageConfig) bool {
	u, err := url.Parse(page.URL)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil &&
		u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" &&
		strings.Count(page.URL, ticket.KeyPlaceholder) == 1 && strings.Count(u.Path, ticket.KeyPlaceholder) == 1 &&
		page.Grace >= 0 && page.Grace <= ticket.MaxPageGrace
}

func messageEvent(e event.Event) Event {
	return Event{Published: e.Status == event.StatusPublished, Cancelled: e.Status == event.StatusCancelled || e.CancelledAt != nil, Archived: e.ArchivedAt != nil, EndsAt: e.EndsAt()}
}

// Snapshot reads the whole Event once. Only retain the columns used by
// selection, reservation and rendering. In particular no check-ins, profile
// names, form answers or unrelated contact details travel with a delivery.
func (s *deliverySource) Snapshot(ctx context.Context, j Job) (Snapshot, error) {
	e, err := s.event(ctx, j.EventID)
	if errors.Is(err, event.ErrNotFound) {
		return Snapshot{}, ErrNotFound
	}
	if err != nil {
		return Snapshot{}, ErrWorker
	}
	if e.ID != j.EventID || e.ID == uuid.Nil {
		return Snapshot{}, ErrNotFound
	}
	// A zero cutoff would admit every Ticket. Only Current reads without one.
	if j.StartedAt.IsZero() {
		return Snapshot{}, ErrWorker
	}
	out := Snapshot{Event: messageEvent(e), Template: TemplateData{EventID: e.ID, EventName: e.Name, OrganizerName: organizer.Name(e.OwnerTeam), PreferencesURL: s.preferencesURL}}
	if out.Event.Check(s.now()) != nil {
		return out, nil
	}
	if err := s.read(ctx, j.EventID, j.Audience, j.StartedAt, &out); err != nil {
		return Snapshot{}, err
	}
	return out, nil
}

// Current reads the Event's Tickets as they are now, for any Event state
// and without a claim's cutoff, so that a Ticket registered after a send
// counts as well.
func (s *deliverySource) Current(ctx context.Context, eventID uuid.UUID, audience []Group) (Snapshot, error) {
	if eventID == uuid.Nil || !validAudience(audience) {
		return Snapshot{}, ErrNotFound
	}
	var out Snapshot
	if err := s.read(ctx, eventID, audience, time.Time{}, &out); err != nil {
		return Snapshot{}, err
	}
	return out, nil
}

// unlinkedGuest is a guest Ticket of the audience whose recipient only the
// address directory can decide. A zero cutoff admits every Ticket.
func unlinkedGuest(t ticket.Ticket, audience []Group, cutoff time.Time) bool {
	return t.TicketType == ticket.Guest && t.OwnerID == nil && (cutoff.IsZero() || !t.CreatedAt.After(cutoff)) &&
		slices.Contains(audience, Group(t.StatusOf()))
}

// read fills the Tickets, owners and address proofs SelectRecipients needs.
func (s *deliverySource) read(ctx context.Context, eventID uuid.UUID, audience []Group, cutoff time.Time, out *Snapshot) error {
	all, err := s.tickets(ctx, eventID, nil)
	if err != nil {
		return ErrWorker
	}
	ids := make(map[uuid.UUID]bool)
	for _, t := range all {
		if t.EventID != eventID || t.ID == uuid.Nil {
			continue
		}
		row := ticket.Ticket{
			ID: t.ID, EventID: t.EventID, TicketType: t.TicketType, OwnerID: t.OwnerID,
			Status: t.Status, StatusChangedAt: t.StatusChangedAt, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
		}
		if t.OwnerID != nil {
			ids[*t.OwnerID] = true
		}
		if t.TicketType == ticket.Guest {
			row.GuestEmail = t.GuestEmail
			if unlinkedGuest(t, audience, cutoff) {
				row.AccessKey = t.AccessKey
			}
		}
		out.Tickets = append(out.Tickets, row)
	}
	if err := s.proofs(ctx, audience, cutoff, out); err != nil {
		return err
	}
	for i := range out.Tickets {
		t := &out.Tickets[i]
		// A verified, shared or disabled address never receives a guest link.
		if t.AccessKey != "" && len(out.Verified[recipientEmail(t.GuestEmail)].Holders) > 0 {
			t.AccessKey = ""
		}
	}
	for _, v := range out.Verified {
		if sub, ok := v.Owner(); ok {
			ids[sub] = true
		}
	}
	subs := make([]uuid.UUID, 0, len(ids))
	for id := range ids {
		if id != uuid.Nil && id != user.DeletedSubject {
			subs = append(subs, id)
		}
	}
	out.Owners = make(map[uuid.UUID]user.User, len(subs))
	for batch := range slices.Chunk(subs, commpref.MaxEventRecipients) {
		accounts, err := s.accounts(ctx, batch)
		if err != nil {
			return ErrWorker
		}
		for _, id := range batch {
			a := accounts[id]
			if !a.Stored {
				continue
			}
			if a.User.ID != id {
				return ErrWorker
			}
			u := user.User{ID: id, Email: a.User.Email, AccountState: a.User.AccountState}
			// Keep the address to prevent disabled owners falling back to guest mail.
			if a.Blocked {
				u.AccountState = user.AccountDeletionPending
			}
			out.Owners[id] = u
		}
	}
	return nil
}

// VerifiedAddressOf shares a bulk directory. A negative answer is explicit.
// Never turn an unavailable directory into an unowned address.
func (s *deliverySource) proofs(ctx context.Context, audience []Group, cutoff time.Time, out *Snapshot) error {
	out.Verified = make(map[string]commpref.VerifiedAddress)
	for _, t := range out.Tickets {
		if !unlinkedGuest(t, audience, cutoff) {
			continue
		}
		email := recipientEmail(t.GuestEmail)
		if _, seen := out.Verified[email]; seen || email == "" {
			continue
		}
		proof, found, err := s.address(ctx, email)
		if err != nil || found != (len(proof.Holders) > 0) {
			return commpref.ErrAddressDirectoryUnavailable
		}
		out.Verified[email] = proof
	}
	return nil
}

// Verify reselects only the original Tickets. It cannot substitute a new
// account, another guest link or a different group under the old permission.
func (s *deliverySource) Verify(ctx context.Context, j Job, r Recipient, versions map[uuid.UUID]TicketVersion) (Event, bool, error) {
	if len(r.TicketIDs) == 0 || j.EventID == uuid.Nil || j.StartedAt.IsZero() {
		return Event{}, false, ErrNotFound
	}
	check, err := s.current(ctx, j.EventID, r)
	if errors.Is(err, ErrNotFound) {
		return Event{}, false, ErrNotFound
	}
	if err != nil {
		return Event{}, false, ErrWorker
	}
	e := messageEvent(check.event)
	now := s.now()
	if check.event.ID != j.EventID {
		return Event{}, false, ErrNotFound
	}
	if e.Check(now) != nil || !check.allowed || len(check.tickets) != len(r.TicketIDs) {
		return e, false, nil
	}
	if r.Sub == uuid.Nil && (!validPage(s.page) || s.page.Closed(check.event, now) || s.page.Link(r.AccessKey) == "") {
		return e, false, nil
	}
	for _, t := range check.tickets {
		version, ok := versions[t.ID]
		if !ok || !version.sameOwner(t) {
			return e, false, nil
		}
		if !version.UpdatedAt.Equal(t.UpdatedAt) {
			return e, false, ErrTicketChanged
		}
	}
	current := Snapshot{Tickets: check.tickets}
	if r.Sub != uuid.Nil {
		// The narrow query has already checked the account and deletion marker.
		current.Owners = map[uuid.UUID]user.User{r.Sub: {ID: r.Sub, AccountState: user.AccountActive}}
	}
	if err := s.proofs(ctx, j.Audience, j.StartedAt, &current); err != nil {
		return e, false, err
	}
	selected, _, err := current.audience(j)
	if err != nil {
		return e, false, err
	}
	if len(selected) != 1 {
		return e, false, nil
	}
	latest := selected[0]
	return e, latest.Sub == r.Sub && latest.Email == r.Email && latest.AccessKey == r.AccessKey && slices.Equal(latest.TicketIDs, r.TicketIDs), nil
}
