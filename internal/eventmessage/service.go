package eventmessage

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

var (
	ErrForbidden    = errors.New("event message: forbidden")
	ErrNoRecipients = errors.New("event_message_no_recipients")
)

type RateLimitError struct{ RetryAfter time.Duration }

func (*RateLimitError) Error() string { return "event_message_rate_limited" }

type access struct{ edit, readOnly bool }

func (a access) CanEditEvent() bool { return a.edit }
func (a access) ReadOnly() bool     { return a.readOnly }

func person(p authz.Principal) (uuid.UUID, bool) {
	id, err := uuid.Parse(p.ID)
	return id, err == nil && id != uuid.Nil && id != user.DeletedSubject && !p.ServiceAccount && p.Product == ""
}

// ReadFull also includes editors. A read-only auditor must not write via
// another team. YK and ADMIN can hold both global:read and event:manage.
func accessFor(az authz.Authorizer, p authz.Principal, ev event.Event, now time.Time) Viewer {
	if _, ok := person(p); !ok || ev.ArchivedAt != nil {
		return nil
	}
	r := event.AuthzResource(ev, authz.TypeEvent, now)
	if !az.Allow(p, r, authz.ReadFull) {
		return nil
	}
	readOnly := authz.EventMessageReaderOnly(az, p)
	return access{edit: az.Allow(p, r, authz.Update), readOnly: readOnly}
}

// Store scopes every Tx to a single Event. A read uses one consistent
// snapshot. A write holds the Event row before it reads any other row.
type Store interface {
	WithEvent(ctx context.Context, eventID uuid.UUID, write bool, fn func(Tx) error) error
}

// Tx reads the full Event (including its Co-organizers) and the database
// time after each lock. List returns newest first. Delivered names, per
// message of this Event, which of the given Tickets an accepted delivery
// reached.
type Tx interface {
	Event() event.Event
	Now() time.Time
	Replay(ctx context.Context, actor uuid.UUID, hash string) (Message, bool, error)
	History(ctx context.Context) ([]Schedule, error)
	Insert(ctx context.Context, actor uuid.UUID, hash string, d Draft) (Message, error)
	LockMessage(ctx context.Context, id uuid.UUID) (Message, error)
	Cancel(ctx context.Context, id uuid.UUID) error
	List(ctx context.Context) ([]Message, error)
	Delivered(ctx context.Context, tickets []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error)
}

// Audience reads what the delivery rule needs about the Event's current
// Tickets: owners and address proofs included (see SelectRecipients). It
// may wait for the address directory and uses its own connections, so
// never call it inside a Store transaction.
type Audience interface {
	Current(ctx context.Context, eventID uuid.UUID, audience []Group) (Snapshot, error)
}

type Message struct {
	ID, EventID, CreatedBy uuid.UUID
	CreatorName            string
	Draft
	Schedule
	SentAt *time.Time
	Counts Counts
}

type Counts struct {
	People   int `json:"people"`
	Guests   int `json:"guests"`
	EmailOff int `json:"emailOff"`
}

// Item deliberately holds only what a Ticket holder can see. Only an
// editor or auditor gets the additional Details.
type Item struct {
	ID     uuid.UUID  `json:"id"`
	Title  string     `json:"title"`
	Body   string     `json:"body"`
	SentAt *time.Time `json:"sentAt,omitempty"`
	*Details
}
type Details struct {
	Audience  []Group   `json:"audience" validate:"min=1,max=2,unique"`
	Status    Status    `json:"status"`
	CreatedAt time.Time `json:"createdAt"`
	SendsAt   time.Time `json:"sendsAt"`
	CreatedBy Creator   `json:"createdBy"`
	Counts    Counts    `json:"counts"`
}
type Creator struct {
	ID   *uuid.UUID `json:"id"`
	Name string     `json:"name"`
}

// Service handles the organizer's and Ticket holder's requests. Its Store
// has no connection to SkyNotify. The worker takes a queued row separately.
// Audience answers who a message would reach, by the worker's own rule.
type Service struct {
	Store    Store
	Authz    authz.Authorizer
	Audit    ticket.EventAuditor
	Audience Audience
}

// holderGroups are the Ticket statuses a holder can read messages for.
var holderGroups = []Group{Active, Waitlisted}

func (s *Service) viewer(p authz.Principal, eventID uuid.UUID, tx Tx) (Viewer, error) {
	ev := tx.Event()
	if ev.ID != eventID || ev.ArchivedAt != nil {
		return nil, ErrNotFound
	}
	v := accessFor(s.Authz, p, ev, tx.Now())
	if ev.Status == event.StatusDraft && !CanReadAll(v) {
		return nil, ErrNotFound
	}
	return v, nil
}

// change first checks access and looks for a replay without taking a write
// lock. Opening an audit row can contact the team directory, so it must run
// outside either transaction, as must unlocked. The locked pass repeats the
// checks except unlocked. Only the locked pass can make a change.
func (s *Service) change(ctx context.Context, p authz.Principal, eventID uuid.UUID, action teamaudit.Action, apply func(Tx, uuid.UUID, bool) error, unlocked func() error) error {
	actor, ok := person(p)
	if !ok {
		return ErrForbidden
	}
	var before event.Event
	pass := func(write bool) error {
		return s.Store.WithEvent(ctx, eventID, write, func(tx Tx) error {
			v, err := s.viewer(p, eventID, tx)
			if err != nil {
				return err
			}
			if !CanSend(v) {
				return ErrForbidden
			}
			if !write {
				before = tx.Event()
			} else if tx.Event().OwnerTeam != before.OwnerTeam {
				return ErrForbidden
			}
			return apply(tx, actor, write)
		})
	}
	err := pass(false)
	if errors.Is(err, errReplayed) {
		return nil
	}
	if err != nil {
		return err
	}
	if unlocked != nil {
		if err := unlocked(); err != nil {
			return err
		}
	}
	who, ok := teamaudit.ActorFrom(ctx)
	if !ok || who.ID != actor || s.Audit == nil {
		return teamaudit.ErrUnavailable
	}
	row, err := s.Audit.BeginEventAudit(ctx, p, before, action)
	if err != nil {
		return err
	}
	if row == nil {
		return teamaudit.ErrUnavailable
	}
	err = pass(true)
	if errors.Is(err, errReplayed) {
		// A concurrent submit won while this row was being opened.
		// Close the existing row as a replay without recording the key.
		row.Finish(ctx, nil, func(after *teamaudit.State) { after.Reason = "replayed" })
		return nil
	}
	row.Finish(ctx, err, nil)
	return err
}

var errReplayed = errors.New("event message: replayed")

func (s *Service) Send(ctx context.Context, p authz.Principal, eventID uuid.UUID, d Draft, requestKey string) (Item, error) {
	var out Item
	err := s.change(ctx, p, eventID, teamaudit.ActionEventMessageSend, func(tx Tx, actor uuid.UUID, write bool) error {
		hash, err := ticket.RequestHash(requestKey)
		if err != nil {
			return err
		}
		if hash != "" {
			prior, found, err := tx.Replay(ctx, actor, hash)
			if err != nil {
				return err
			}
			if found {
				if prior.EventID != eventID || prior.CreatedBy != actor {
					return ErrNotFound
				}
				out = prior.item(true)
				return errReplayed
			}
		}
		if err := d.Validate(); err != nil {
			return err
		}
		ev := tx.Event()
		current := Event{Published: ev.Status == event.StatusPublished, Cancelled: ev.Status == event.StatusCancelled, EndsAt: ev.EndsAt()}
		if err := current.Check(tx.Now()); err != nil {
			return err
		}
		history, err := tx.History(ctx)
		if err != nil {
			return err
		}
		if wait := RetryAfter(tx.Now(), history); wait > 0 {
			return &RateLimitError{RetryAfter: wait}
		}
		if !write {
			return nil
		}
		created, err := tx.Insert(ctx, actor, hash, d)
		if err != nil {
			return err
		}
		out = created.item(true)
		return nil
	}, func() error { return s.reachable(ctx, eventID, d.Audience) })
	if err != nil {
		return Item{}, err
	}
	return out, nil
}

// reachable refuses a message the worker would deliver to nobody, before
// it takes one of the Event's daily slots. It runs after the read pass and
// is not repeated under the Event lock: a Ticket cancelled in between can
// still leave the message without recipients, and the worker fails it.
func (s *Service) reachable(ctx context.Context, eventID uuid.UUID, audience []Group) error {
	if s.Audience == nil {
		return ErrWorker
	}
	snapshot, err := s.Audience.Current(ctx, eventID, audience)
	if err != nil {
		return err
	}
	recipients, err := snapshot.reach(eventID, audience)
	if err != nil {
		return err
	}
	if len(recipients) == 0 {
		return ErrNoRecipients
	}
	return nil
}

func (s *Service) Cancel(ctx context.Context, p authz.Principal, eventID, id uuid.UUID) error {
	return s.change(ctx, p, eventID, teamaudit.ActionEventMessageCancel, func(tx Tx, _ uuid.UUID, write bool) error {
		if !write {
			return nil
		}
		m, err := tx.LockMessage(ctx, id)
		if err != nil {
			return err
		}
		if m.EventID != eventID || m.ID != id {
			return ErrNotFound
		}
		if !CanSend(accessFor(s.Authz, p, tx.Event(), tx.Now())) {
			return ErrForbidden
		}
		if err := m.Schedule.Cancel(tx.Now()); err != nil {
			return err
		}
		return tx.Cancel(ctx, id)
	}, nil)
}

// List answers a Ticket holder by the delivery rule, read outside any
// transaction. The holder must be selected for the message's audience now,
// so an address shared by two accounts, a disabled account or a cancelled
// Ticket shows nothing, and a guest address or link alone grants no access.
func (s *Service) List(ctx context.Context, p authz.Principal, eventID uuid.UUID) ([]Item, error) {
	sub, ok := person(p)
	if !ok {
		return nil, ErrForbidden
	}
	var all bool
	var rows []Message
	var delivered map[uuid.UUID][]uuid.UUID
	read := func(holder *Recipient) error {
		return s.Store.WithEvent(ctx, eventID, false, func(tx Tx) error {
			v, err := s.viewer(p, eventID, tx)
			if err != nil {
				return err
			}
			all = CanReadAll(v)
			if !all && holder == nil {
				return nil
			}
			if rows, err = tx.List(ctx); err != nil {
				return err
			}
			if !all {
				delivered, err = tx.Delivered(ctx, holder.TicketIDs)
			}
			return err
		})
	}
	if err := read(nil); err != nil {
		return nil, err
	}
	var reached func([]Group) (Recipient, bool, error)
	if !all {
		if s.Audience == nil {
			return nil, ErrWorker
		}
		snapshot, err := s.Audience.Current(ctx, eventID, holderGroups)
		if err != nil {
			return nil, err
		}
		reach := make(map[string]Recipient)
		reached = func(audience []Group) (Recipient, bool, error) {
			key := ""
			for _, g := range holderGroups {
				if slices.Contains(audience, g) {
					key += string(g) + ","
				}
			}
			r, found := reach[key]
			if found {
				return r, r.Sub == sub, nil
			}
			recipients, err := snapshot.reach(eventID, audience)
			if err != nil {
				return Recipient{}, false, err
			}
			for _, candidate := range recipients {
				if candidate.Sub == sub {
					r = candidate
				}
			}
			reach[key] = r
			return r, r.Sub == sub, nil
		}
		holder, ok, err := reached(holderGroups)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrForbidden
		}
		if err := read(&holder); err != nil {
			return nil, err
		}
	}
	out := []Item{}
	for _, m := range rows {
		if m.EventID != eventID {
			return nil, ErrNotFound
		}
		if all {
			out = append(out, m.item(true))
			continue
		}
		if !VisibleToHolder(m.Status, true) {
			continue
		}
		r, ok, err := reached(m.Audience)
		if err != nil {
			return nil, err
		}
		got := slices.ContainsFunc(delivered[m.ID], func(id uuid.UUID) bool { return slices.Contains(r.TicketIDs, id) })
		if ok && VisibleToHolder(m.Status, got) {
			out = append(out, m.item(false))
		}
	}
	return out, nil
}

func (m Message) item(full bool) Item {
	out := Item{ID: m.ID, Title: m.Title, Body: m.Body, SentAt: m.SentAt}
	if full {
		creator := Creator{ID: &m.CreatedBy, Name: m.CreatorName}
		if m.CreatedBy == uuid.Nil || m.CreatedBy == user.DeletedSubject {
			creator = Creator{Name: user.DeletedDisplayName}
		}
		out.Details = &Details{Audience: m.Audience, Status: m.Status, CreatedAt: m.CreatedAt, SendsAt: m.DueAt(), CreatedBy: creator, Counts: m.Counts}
	}
	return out
}
