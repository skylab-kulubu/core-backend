package eventmail

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

var (
	ErrForbidden    = errors.New("eventmail: forbidden")
	ErrNotFound     = errors.New("eventmail: not found")
	ErrNoRecipients = errors.New("eventmail: no recipients")
	ErrUnavailable  = errors.New("eventmail: unavailable")
)

type Result struct {
	MailListID     uuid.UUID `json:"mailListId"`
	Name           string    `json:"name"`
	RecipientCount int       `json:"recipientCount"`
}

type Service interface {
	Sync(ctx context.Context, p authz.Principal, eventID uuid.UUID, ticketIDs []uuid.UUID) (Result, error)
}

// Users is what the lists read of the people (user.PostgresStore).
type Users interface {
	Get(ctx context.Context, id uuid.UUID) (user.User, error)
	// ErasingAddresses are those of addresses that an account being erased
	// holds, trimmed and lower case.
	ErasingAddresses(ctx context.Context, addresses []string) ([]string, error)
}

type service struct {
	events    event.Store
	tickets   ticket.Store
	users     Users
	lists     mail.Lists
	authz     authz.Authorizer
	snapshots SnapshotStore
}

func New(events event.Store, tickets ticket.Store, users Users, lists mail.Lists, az authz.Authorizer, snapshots ...SnapshotStore) Service {
	var snapshotStore SnapshotStore
	if len(snapshots) > 0 {
		snapshotStore = snapshots[0]
	}
	return &service{events: events, tickets: tickets, users: users, lists: lists, authz: az, snapshots: snapshotStore}
}

func (s *service) Sync(ctx context.Context, p authz.Principal, eventID uuid.UUID, ticketIDs []uuid.UUID) (Result, error) {
	if s.lists == nil {
		return Result{}, ErrUnavailable
	}
	ev, err := s.events.Get(ctx, eventID)
	if err != nil {
		if errors.Is(err, event.ErrNotFound) {
			return Result{}, ErrNotFound
		}
		return Result{}, err
	}
	// A draft does not exist for who may not see it (ADR 0066); who may
	// see it syncs its list as on a published Event.
	if !event.VisibleTo(s.authz, &p, ev) {
		return Result{}, ErrNotFound
	}
	// A sync writes: it creates the Event's SkyNotify list and puts the
	// applicants' names and addresses on it. Reading the applicants is not
	// enough (a Privileged reader such as DK reads
	// them); the caller must also operate the Event: update it or assign its
	// Tickets, as for a guest application.
	now := time.Now()
	if !s.authz.Allow(p, event.AuthzResource(ev, authz.TypeTicket, now), authz.Read) ||
		!(s.authz.Allow(p, event.AuthzResource(ev, authz.TypeEvent, now), authz.Update) ||
			s.authz.Allow(p, event.AuthzResource(ev, authz.TypeTicket, now), authz.Assign)) {
		return Result{}, ErrForbidden
	}
	want, err := s.recipients(ctx, eventID, ticketIDs)
	if err != nil {
		return Result{}, err
	}
	name := ListName(ev.OwnerTeam, ev.Name)
	var listID uuid.UUID
	if ticketIDs != nil {
		if len(want) == 0 {
			return Result{}, ErrNoRecipients
		}
		if s.snapshots == nil {
			return Result{}, ErrUnavailable
		}
		name = fmt.Sprintf("%s · Seçili %d · %s", name, len(want), time.Now().Format("2006-01-02 15:04"))
		listID, err = s.lists.CreateList(ctx, name)
		if err == nil {
			err = s.snapshots.Track(ctx, Snapshot{
				MailListID: listID,
				EventID:    ev.ID,
				ExpiresAt:  time.Now().UTC().Add(SnapshotRetention),
			})
			if err != nil {
				if cleanupErr := s.lists.DeleteList(ctx, listID); cleanupErr != nil && !errors.Is(cleanupErr, mail.ErrListNotFound) {
					err = errors.Join(err, cleanupErr)
				}
			}
		}
		if err == nil {
			err = s.add(ctx, listID, want)
		}
	} else {
		listID, err = s.ensureList(ctx, ev, name)
		if err == nil {
			want, err = s.mirror(ctx, eventID, listID, want)
		}
	}
	if err != nil {
		return Result{}, err
	}
	return Result{MailListID: listID, Name: name, RecipientCount: len(want)}, nil
}

// recipients is who holds an active Ticket of the Event now, or one of the
// Tickets named. An account that is not active (being erased, erased) is
// left out, as in the Event's other mails, and so is a guest Ticket under its
// address: SkyNotify erases the person too, and a sync may not put them back.
func (s *service) recipients(ctx context.Context, eventID uuid.UUID, ticketIDs []uuid.UUID) ([]Recipient, error) {
	rows, err := s.tickets.ListByEvent(ctx, eventID)
	if err != nil {
		return nil, err
	}
	if ticketIDs != nil {
		selected := make(map[uuid.UUID]struct{}, len(ticketIDs))
		for _, id := range ticketIDs {
			selected[id] = struct{}{}
		}
		filtered := make([]ticket.Ticket, 0, len(selected))
		for _, row := range rows {
			if _, ok := selected[row.ID]; ok {
				filtered = append(filtered, row)
			}
		}
		rows = filtered
	}
	people := map[uuid.UUID]user.User{}
	for _, row := range rows {
		if row.OwnerID == nil {
			continue
		}
		if _, ok := people[*row.OwnerID]; ok {
			continue
		}
		u, err := s.users.Get(ctx, *row.OwnerID)
		if err != nil {
			if errors.Is(err, user.ErrNotFound) || errors.Is(err, user.ErrAccountBlocked) {
				continue
			}
			return nil, err
		}
		if u.AccountState == user.AccountActive {
			people[u.ID] = u
		}
	}
	var guests []string
	for _, row := range rows {
		if row.TicketType == ticket.Guest {
			guests = append(guests, normalAddress(row.GuestEmail))
		}
	}
	if len(guests) > 0 {
		erasing, err := s.users.ErasingAddresses(ctx, guests)
		if err != nil {
			return nil, err
		}
		rows = slices.DeleteFunc(rows, func(row ticket.Ticket) bool {
			if row.TicketType != ticket.Guest {
				return false
			}
			if row.OwnerID != nil {
				// Linked to an account (docs/guest-account-links.md).
				if _, active := people[*row.OwnerID]; !active {
					return true
				}
			}
			return slices.Contains(erasing, normalAddress(row.GuestEmail))
		})
	}
	return RecipientsFromTickets(rows, people), nil
}

func normalAddress(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// mirrorRounds bounds how often mirror starts over while the Tickets keep
// changing under it.
const mirrorRounds = 3

// mirror makes the Event's list hold want and nobody else, then reads the
// Tickets again: when they changed meanwhile it starts over with who holds
// one now. So of two that write the same list at once (the panel's request on
// one replica, the Keeper on another), the one that read the older Tickets
// puts right what it undid. It answers who the list holds.
func (s *service) mirror(ctx context.Context, eventID, listID uuid.UUID, want []Recipient) ([]Recipient, error) {
	for round := 1; ; round++ {
		if err := s.replace(ctx, listID, want); err != nil {
			return nil, err
		}
		if round == mirrorRounds {
			return want, nil
		}
		now, err := s.recipients(ctx, eventID, nil)
		if err != nil {
			return nil, err
		}
		if sameAddresses(now, want) {
			return want, nil
		}
		want = now
	}
}

// replace takes off the list who is not in want and adds who is missing.
func (s *service) replace(ctx context.Context, listID uuid.UUID, want []Recipient) error {
	have, err := s.lists.Recipients(ctx, listID)
	if err != nil {
		return err
	}
	wanted := make(map[string]struct{}, len(want))
	for _, r := range want {
		wanted[r.Email] = struct{}{}
	}
	held := make(map[string]struct{}, len(have))
	for _, r := range have {
		email := strings.ToLower(strings.TrimSpace(r.Email))
		held[email] = struct{}{}
		if _, ok := wanted[email]; !ok {
			if err := s.lists.RemoveRecipient(ctx, listID, r.ID); err != nil {
				return err
			}
		}
	}
	missing := make([]Recipient, 0, len(want))
	for _, r := range want {
		if _, ok := held[r.Email]; !ok {
			missing = append(missing, r)
		}
	}
	return s.add(ctx, listID, missing)
}

func (s *service) add(ctx context.Context, listID uuid.UUID, people []Recipient) error {
	for _, r := range people {
		if err := s.lists.AddRecipient(ctx, listID, mail.ListRecipient{FullName: r.FullName, Email: r.Email}); err != nil {
			return err
		}
	}
	return nil
}

// sameAddresses reports whether a and b, each without a repeated address,
// hold the same ones.
func sameAddresses(a, b []Recipient) bool {
	if len(a) != len(b) {
		return false
	}
	addresses := make(map[string]struct{}, len(a))
	for _, r := range a {
		addresses[r.Email] = struct{}{}
	}
	for _, r := range b {
		if _, ok := addresses[r.Email]; !ok {
			return false
		}
	}
	return true
}

func (s *service) ensureList(ctx context.Context, ev event.Event, name string) (uuid.UUID, error) {
	if ev.MailListID != nil && *ev.MailListID != uuid.Nil {
		err := s.lists.GetList(ctx, *ev.MailListID)
		if err == nil {
			return *ev.MailListID, nil
		}
		if !errors.Is(err, mail.ErrListNotFound) {
			return uuid.Nil, err
		}
	}
	id, err := s.lists.CreateList(ctx, name)
	if err != nil {
		return uuid.Nil, err
	}
	if _, err := s.events.SetMailListID(ctx, ev.ID, id); err != nil {
		return uuid.Nil, err
	}
	return id, nil
}
