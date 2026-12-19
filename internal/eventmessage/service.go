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
// time after each lock. List returns newest first. HolderGroups is based on
// current Ticket ownership, never on an email or a guest access key.
type Tx interface {
	Event() event.Event
	Now() time.Time
	Replay(ctx context.Context, actor uuid.UUID, hash string) (Message, bool, error)
	History(ctx context.Context) ([]Schedule, error)
	HasRecipients(ctx context.Context, audience []Group) (bool, error)
	Insert(ctx context.Context, actor uuid.UUID, hash string, d Draft) (Message, error)
	LockMessage(ctx context.Context, id uuid.UUID) (Message, error)
	Cancel(ctx context.Context, id uuid.UUID) error
	List(ctx context.Context) ([]Message, error)
	HolderGroups(ctx context.Context, sub uuid.UUID) ([]Group, error)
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
type Service struct {
	Store Store
	Authz authz.Authorizer
	Audit ticket.EventAuditor
}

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
// outside either transaction. The locked pass repeats the checks. Only the
// locked pass can make a change.
func (s *Service) change(ctx context.Context, p authz.Principal, eventID uuid.UUID, action teamaudit.Action, apply func(Tx, uuid.UUID, bool) error) error {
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
		anyRecipients, err := tx.HasRecipients(ctx, d.Audience)
		if err != nil {
			return err
		}
		if !anyRecipients {
			return ErrNoRecipients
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
	})
	if err != nil {
		return Item{}, err
	}
	return out, nil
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
	})
}

func (s *Service) List(ctx context.Context, p authz.Principal, eventID uuid.UUID) ([]Item, error) {
	sub, ok := person(p)
	if !ok {
		return nil, ErrForbidden
	}
	out := []Item{}
	err := s.Store.WithEvent(ctx, eventID, false, func(tx Tx) error {
		v, err := s.viewer(p, eventID, tx)
		if err != nil {
			return err
		}
		all := CanReadAll(v)
		var groups []Group
		if !all {
			groups, err = tx.HolderGroups(ctx, sub)
			if err != nil {
				return err
			}
			if !slices.Contains(groups, Active) && !slices.Contains(groups, Waitlisted) {
				return ErrForbidden
			}
		}
		rows, err := tx.List(ctx)
		if err != nil {
			return err
		}
		for _, m := range rows {
			if m.EventID != eventID {
				return ErrNotFound
			}
			if all || slices.ContainsFunc(groups, func(g Group) bool { return m.VisibleToHolder(m.Status, g) }) {
				out = append(out, m.item(all))
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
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
