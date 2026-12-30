package ticket

import (
	"context"
	"errors"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticketqr"
)

// The Event's door (docs/venue-entry.md): Venue entry without picking a
// Session, the only door of an Event that has none.

// EventClosedError refuses the Event's door; Reason is event_not_published,
// event_cancelled, event_archived or event_ended. It is ErrEventClosed.
type EventClosedError struct{ Reason string }

func (e *EventClosedError) Error() string { return "ticket: event closed: " + e.Reason }

// Unwrap makes it ErrEventClosed.
func (e *EventClosedError) Unwrap() error { return ErrEventClosed }

// eventDoor is the Event eventID whose door p is about to use, asked
// before any code is read: ErrNotFound for none (or a draft p may not
// see); to write (write), an *EventClosedError for a draft, a cancelled or
// archived Event or one ended over a day ago (the Ticket QR's own window),
// then ErrForbidden unless p may take check-ins at its door (canUseDoor);
// to read, who may read its Tickets reads too (DK). An archived Event is
// read for the write alone, to answer event_archived; to read it is
// ErrNotFound, as its Tickets are.
func (s *service) eventDoor(ctx context.Context, p authz.Principal, eventID uuid.UUID, write bool) (event.Event, error) {
	var ev event.Event
	var err error
	if write {
		ev, err = s.eventOfIncludingArchived(ctx, eventID)
	} else {
		ev, err = s.eventOf(ctx, eventID)
	}
	if err != nil {
		return event.Event{}, err
	}
	if err := s.seen(&p, ev); err != nil {
		return event.Event{}, err
	}
	if !write {
		if s.canUseDoor(ctx, p, ev) ||
			s.authz.Allow(p, eventResource(ev, authz.TypeTicket), authz.Read) {
			return ev, nil
		}
		return event.Event{}, ErrForbidden
	}
	// A scan sent later is judged at the moment it was taken
	// (docs/offline-door.md).
	if reason := closedReason(ev, s.scanTime(ctx)); reason != "" {
		return event.Event{}, &EventClosedError{Reason: reason}
	}
	if !s.canUseDoor(ctx, p, ev) {
		return event.Event{}, ErrForbidden
	}
	return ev, nil
}

// closedReason is why ev's door takes no entry at now, "" when it is open.
func closedReason(ev event.Event, now time.Time) string {
	switch {
	case ev.Status == event.StatusDraft:
		return "event_not_published"
	case ev.Status == event.StatusCancelled:
		return "event_cancelled"
	case ev.ArchivedAt != nil:
		return "event_archived"
	}
	if doorEnded(ev, now) {
		return "event_ended"
	}
	return ""
}

// doorEnded reports whether ev ended over a day before now, by its own
// dates (the Ticket QR's own window). An undated Event never ends.
func doorEnded(ev event.Event, now time.Time) bool {
	return overADayAgo(ev.EndsAt(), now)
}

func overADayAgo(end *time.Time, now time.Time) bool {
	return end != nil && !now.Before(end.Add(ticketqr.AfterEnd))
}

// sessionDoor is nil when p may work the door of ev's Session: ErrForbidden
// for who may not take check-ins there (canUseDoor). Over a day after the
// Event and the Session have both ended (at the moment a scan sent later was
// taken) only who runs the Event still corrects its attendance; who works
// the door alone gets ErrSessionEnded. The later end counts: a postponed
// Event's Session may still have its old date, and an Event with no end date
// counts as a day long however many days its Sessions take. sessionID
// uuid.Nil asks for the Event's last live Session.
func (s *service) sessionDoor(ctx context.Context, p authz.Principal, ev event.Event, sessionID uuid.UUID) error {
	if !s.canUseDoor(ctx, p, ev) {
		return ErrForbidden
	}
	now := s.scanTime(ctx)
	if !doorEnded(ev, now) || s.runsEvent(p, ev) {
		return nil
	}
	end, err := s.sessionEnd(ctx, ev, sessionID)
	if err != nil {
		return err
	}
	if end != nil && !overADayAgo(end, now) {
		return nil
	}
	return ErrSessionEnded
}

// sessionEnd is when ev's Session ends: its end time, else its day's end,
// else a day after its start or its day's, as an Event with no end date.
// For uuid.Nil it is the last end among the Event's live Sessions. Nil when
// none has one, and for a Session that is not there or is another Event's.
func (s *service) sessionEnd(ctx context.Context, ev event.Event, sessionID uuid.UUID) (*time.Time, error) {
	ends := func(day event.Day, sess event.Session) *time.Time {
		if sess.EndTime != nil {
			return sess.EndTime
		}
		if day.EndDate != nil {
			return day.EndDate
		}
		start := sess.StartTime
		if start == nil {
			start = day.StartDate
		}
		return event.Event{StartDate: start}.EndsAt()
	}
	if sessionID != uuid.Nil {
		sess, day, err := s.ticketSessionDay(ctx, Ticket{EventID: ev.ID}, sessionID)
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrInvalid) {
			return nil, nil
		}
		return ends(day, sess), err
	}
	days, err := s.events.ListDays(ctx, ev.ID)
	if err != nil {
		return nil, err
	}
	var last *time.Time
	for _, day := range days {
		sessions, err := s.events.ListSessions(ctx, day.ID)
		if err != nil {
			return nil, err
		}
		for _, sess := range sessions {
			if end := ends(day, sess); !sess.Cancelled && end != nil && (last == nil || end.After(*last)) {
				last = end
			}
		}
	}
	return last, nil
}

// runsEvent reports whether p edits ev or gives out its Tickets: an
// organizer team's Leader, a Co-organizer person, a member of a team whose
// members edit its Events, Privileged. Door staff, the Team door scan and
// the ticket:validate role do not make one.
func (s *service) runsEvent(p authz.Principal, ev event.Event) bool {
	return s.authz.Allow(p, eventResource(ev, authz.TypeEvent), authz.Update) ||
		s.authz.Allow(p, eventResource(ev, authz.TypeTicket), authz.Assign)
}

// DoorEvents reads an Event for a route about its door: to write (write) for
// who may take check-ins there while the Event is open (*EventClosedError
// otherwise), to read for who may read its Tickets too (DK). The ticket
// service is one.
type DoorEvents interface {
	DoorEvent(ctx context.Context, p authz.Principal, eventID uuid.UUID, write bool) (event.Event, error)
	// ClosedDoorEvent is DoorEvent to write, whether the Event is open or
	// not: for taking back what the door gave out.
	ClosedDoorEvent(ctx context.Context, p authz.Principal, eventID uuid.UUID) (event.Event, error)
}

func (s *service) DoorEvent(ctx context.Context, p authz.Principal, eventID uuid.UUID, write bool) (event.Event, error) {
	return s.eventDoor(ctx, p, eventID, write)
}

func (s *service) ClosedDoorEvent(ctx context.Context, p authz.Principal, eventID uuid.UUID) (event.Event, error) {
	ev, err := s.eventOfIncludingArchived(ctx, eventID)
	if err != nil {
		return event.Event{}, err
	}
	if err := s.seen(&p, ev); err != nil {
		return event.Event{}, err
	}
	if !s.canUseDoor(ctx, p, ev) {
		return event.Event{}, ErrForbidden
	}
	return ev, nil
}

func (s *service) AuthorizeEventDoor(ctx context.Context, p authz.Principal, eventID uuid.UUID) error {
	_, err := s.eventDoor(ctx, p, eventID, true)
	return err
}

// EnterTicketQR writes today's Venue entry of the Ticket a Ticket QR names
// (source scan). The Ticket QR's refusals are CheckInTicketQR's.
func (s *service) EnterTicketQR(ctx context.Context, p authz.Principal, eventID uuid.UUID, token string) (DoorEntry, error) {
	entry, err := s.enterTicketQR(ctx, p, eventID, token)
	s.scans.record(err)
	return entry, err
}

func (s *service) enterTicketQR(ctx context.Context, p authz.Principal, eventID uuid.UUID, token string) (DoorEntry, error) {
	ev, err := s.eventDoor(ctx, p, eventID, true)
	if err != nil {
		return DoorEntry{}, err
	}
	t, err := s.ticketOfQR(ctx, ev, token)
	if err != nil {
		return DoorEntry{}, err
	}
	return s.enterEvent(ctx, ev, t, staffEntry(EntryScan, p))
}

// EnterUser writes today's Venue entry of userID's Ticket (a SkyPass,
// Wallet code or card the door scanned; source scan).
func (s *service) EnterUser(ctx context.Context, p authz.Principal, eventID, userID uuid.UUID) (DoorEntry, error) {
	ev, err := s.eventDoor(ctx, p, eventID, true)
	if err != nil {
		return DoorEntry{}, err
	}
	t, err := s.tickets.GetByOwnerEvent(ctx, userID, ev.ID)
	if err != nil {
		return DoorEntry{}, err
	}
	return s.enterEvent(ctx, ev, t, staffEntry(EntryScan, p))
}

// ResolveEntry writes today's Venue entry of the one Ticket the desk's
// target names (source desk), as the Session desk finds it.
func (s *service) ResolveEntry(ctx context.Context, p authz.Principal, eventID uuid.UUID, target DoorCheckInTarget) (DoorEntry, error) {
	ev, err := s.eventDoor(ctx, p, eventID, true)
	if err != nil {
		return DoorEntry{}, err
	}
	t, name, err := s.findDoorTicket(ctx, ev, target)
	if err != nil {
		return DoorEntry{}, err
	}
	entry, err := s.enterEvent(ctx, ev, t, staffEntry(EntryDesk, p))
	if err == nil && entry.Name == "" {
		entry.Name = name
	}
	return entry, err
}

// enterEvent writes t's Venue entry for the venue day now falls on
// (entryDay: the EventDay whose window holds now, a short Event's start
// day, else today). Only an active Ticket enters; a second entry the same
// day is an *EntryConflictError naming who is in.
func (s *service) enterEvent(ctx context.Context, ev event.Event, t Ticket, how entryBy) (DoorEntry, error) {
	if refused := inactiveErr(t); refused != nil {
		return DoorEntry{}, refused
	}
	date, dayID, err := s.eventDay(ctx, ev, s.scanTime(ctx))
	if err != nil {
		return DoorEntry{}, err
	}
	scannedAt, late := s.scanned(ctx)
	e := VenueEntry{TicketID: t.ID, EventID: ev.ID, EntryDate: date, EventDayID: dayID, Source: how.source, ByUserID: how.by,
		ScannedAt: scannedAt, NoMail: late}
	name, _ := s.doorTicketIdentity(ctx, t)
	written, err := s.tickets.AddVenueEntry(ctx, e)
	var conflict *EntryConflictError
	if errors.As(err, &conflict) {
		return DoorEntry{}, s.duplicate(ctx, &EntryConflictError{Name: name}, t.ID, date, uuid.Nil)
	}
	if err != nil {
		return DoorEntry{}, err
	}
	if scannedAt != nil {
		s.scans.recordOffline(nil)
	}
	s.scans.recordEntry(written.Source)
	s.logger.Printf(`{"event":"venue_entry","actorId":%q,"eventId":%q,"source":%q}`,
		actorOf(how), ev.ID, written.Source)
	return DoorEntry{
		ID: written.ID, Kind: KindEntry, TicketID: t.ID, EntryDate: written.EntryDate,
		EventDayID: written.EventDayID, Source: written.Source, Name: name, CreatedAt: written.CreatedAt,
		ScannedAt: written.ScannedAt,
	}, nil
}

// actorOf is the door staff's id for a log line, "" for nobody.
func actorOf(how entryBy) string {
	if how.by == nil {
		return ""
	}
	return how.by.String()
}

// UndoEntry takes back a Venue entry of the Event at its desk: the day's
// Check-ins stay (attendance does not depend on the door). ErrNotFound for
// an entry of another Event.
func (s *service) UndoEntry(ctx context.Context, p authz.Principal, eventID, entryID uuid.UUID) error {
	ev, err := s.eventDoor(ctx, p, eventID, true)
	if err != nil {
		return err
	}
	entry, err := s.tickets.VenueEntryByID(ctx, entryID)
	if err != nil {
		return err
	}
	if entry.EventID != ev.ID {
		return ErrNotFound
	}
	removed, err := s.tickets.RemoveVenueEntry(ctx, entryID, undoerOf(p))
	if err != nil {
		return err
	}
	if !removed {
		return ErrNotFound
	}
	s.logger.Printf(`{"event":"venue_entry_undo","actorId":%q,"eventId":%q,"entryId":%q}`, p.ID, ev.ID, entryID)
	return nil
}

// EntrySummary counts the Event's Venue entries by day and source.
func (s *service) EntrySummary(ctx context.Context, p authz.Principal, eventID uuid.UUID) (EntrySummary, error) {
	ev, err := s.eventDoor(ctx, p, eventID, false)
	if err != nil {
		return EntrySummary{}, err
	}
	days, err := s.tickets.VenueEntryDays(ctx, ev.ID)
	if err != nil {
		return EntrySummary{}, err
	}
	return EntrySummary{Days: days}, nil
}

var entryDatePattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// ListEntries is the Event's Venue entries on date (YYYY-MM-DD; the
// venue day now falls on when empty, as an entry written now gets),
// newest first: name, time, source, no e-mail. The door's rule comes
// before the date: ErrInvalid for a date that is not one.
func (s *service) ListEntries(ctx context.Context, p authz.Principal, eventID uuid.UUID, date string) ([]DoorEntry, error) {
	ev, err := s.eventDoor(ctx, p, eventID, false)
	if err != nil {
		return nil, err
	}
	if date == "" {
		if date, _, err = s.eventDay(ctx, ev, s.now()); err != nil {
			return nil, err
		}
	}
	if !entryDatePattern.MatchString(date) {
		return nil, invalid(CodeEntryDateInvalid)
	}
	if _, err := time.Parse(time.DateOnly, date); err != nil {
		return nil, invalid(CodeEntryDateInvalid)
	}
	return s.namedEntries(ctx, ev.ID, date)
}

// now is the service's time.
func (s *service) now() time.Time {
	if s.clock != nil {
		return s.clock()
	}
	return time.Now()
}
