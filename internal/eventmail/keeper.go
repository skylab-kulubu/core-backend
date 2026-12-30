package eventmail

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

const (
	// KeepInterval is a pass's period. What changed on an Event between two
	// passes is one sync, however many registered, and a send scheduled in
	// SkyNotify reads a list at most about this old.
	KeepInterval = time.Minute
	// keepTimeout bounds one Event's sync. A sync cut short goes on from
	// where it stopped: the next one writes only what is still missing.
	keepTimeout = 2 * time.Minute
	// keepRetryMax is the longest wait after failed syncs in a row; the
	// first one is KeepInterval, and it doubles.
	keepRetryMax = 10 * time.Minute
)

// ListedEvent is a current Event with a list in SkyNotify. State changes
// whenever who belongs on the list does: a Ticket is written, cancelled or
// restored, a holder's address changes, their account's erasure begins, or
// the Event gets another list.
type ListedEvent struct {
	EventID    uuid.UUID
	MailListID uuid.UUID
	State      string
}

// ListedEvents reads the Events the Keeper keeps: not archived, not ended at
// now, with a list.
type ListedEvents interface {
	ListedEvents(ctx context.Context, now time.Time) ([]ListedEvent, error)
}

// Lock is held by one replica at a time (sessionlock.Lock).
type Lock interface {
	Hold(ctx context.Context) (bool, error)
	Release()
}

// Keeper keeps the Events' SkyNotify lists on who holds a Ticket, so that a
// send scheduled for later goes to the attendees of that moment
// (docs/event-mail-list.md). It never makes a list: the panel does, the first
// time someone writes to the attendees. What each list was last synced to is
// kept in memory: the first pass after a start, or after another replica held
// the lock, syncs every list once.
type Keeper struct {
	events ListedEvents
	lock   Lock
	svc    *service
	now    func() time.Time
	kept   map[uuid.UUID]keptList
}

type keptList struct {
	// state is the State the list was last synced to; empty before that.
	state string
	// wait is the last wait after a failure, retryAt its end.
	wait    time.Duration
	retryAt time.Time
}

func NewKeeper(events ListedEvents, tickets ticket.Store, users Users, lists mail.Lists, lock Lock) *Keeper {
	return &Keeper{
		events: events, lock: lock, now: time.Now,
		svc: &service{tickets: tickets, users: users, lists: lists},
	}
}

// Keep makes one pass: every listed Event whose State is not the one its list
// was last synced to is synced. A failed Event is tried again later and keeps
// no other from its sync.
func (k *Keeper) Keep(ctx context.Context) error {
	held, err := k.lock.Hold(ctx)
	if err != nil || !held {
		k.kept = nil
		return err
	}
	events, err := k.events.ListedEvents(ctx, k.now())
	if err != nil {
		return err
	}
	kept := make(map[uuid.UUID]keptList, len(events))
	var errs []error
	for _, ev := range events {
		list := k.kept[ev.EventID]
		if list.state != ev.State && !k.now().Before(list.retryAt) {
			if err := k.sync(ctx, ev); err == nil {
				list = keptList{state: ev.State}
			} else {
				list.wait = min(max(2*list.wait, KeepInterval), keepRetryMax)
				list.retryAt = k.now().Add(list.wait)
				// A list archived in SkyNotify is nobody's failure.
				if !errors.Is(err, mail.ErrListNotFound) {
					errs = append(errs, err)
				}
			}
		}
		kept[ev.EventID] = list
	}
	k.kept = kept
	return errors.Join(errs...)
}

func (k *Keeper) sync(ctx context.Context, ev ListedEvent) error {
	ctx, cancel := context.WithTimeout(ctx, keepTimeout)
	defer cancel()
	// The people are read after State: a Ticket written in between is on the
	// list already when the next pass sees the State it changed.
	want, err := k.svc.recipients(ctx, ev.EventID, nil)
	if err != nil {
		return err
	}
	_, err = k.svc.mirror(ctx, ev.EventID, ev.MailListID, want)
	return err
}

// Run makes a pass every interval until ctx is cancelled. The channel closes
// once it has stopped.
func (k *Keeper) Run(ctx context.Context, interval time.Duration, onError func(error)) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer k.lock.Release()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := k.Keep(ctx); err != nil && ctx.Err() == nil && onError != nil {
					onError(err)
				}
			}
		}
	}()
	return done
}

// PostgresListedEvents is the ListedEvents of core's database.
type PostgresListedEvents struct {
	pool *pgxpool.Pool
}

func NewPostgresListedEvents(pool *pgxpool.Pool) *PostgresListedEvents {
	return &PostgresListedEvents{pool: pool}
}

// ListedEvents digests the addresses service.recipients would put on each
// list. The end is event.Event.EndsAt; an undated Event never ends.
func (s *PostgresListedEvents) ListedEvents(ctx context.Context, now time.Time) ([]ListedEvent, error) {
	rows, err := s.pool.Query(ctx, `
		WITH erasing AS (
			SELECT lower(trim(a)) AS email FROM users, unnest(ARRAY[email, school_email]) a
			WHERE account_state = 'deletion_pending' AND trim(a) <> ''
		)
		SELECT e.id, e.mail_list_id, e.mail_list_id::text || ' ' || count(DISTINCT a.email) || ' ' ||
			COALESCE(encode(sha256(convert_to(string_agg(DISTINCT a.email, E'\n' ORDER BY a.email), 'UTF8')), 'hex'), '')
		FROM events e
		LEFT JOIN LATERAL (
			SELECT NULLIF(lower(trim(CASE WHEN t.ticket_type = 'GUEST' THEN t.guest_email ELSE u.email END)), '') AS email
			FROM tickets t LEFT JOIN users u ON u.id = t.owner_id
			WHERE t.event_id = e.id AND t.status = 'active'
			  AND (t.owner_id IS NULL OR u.account_state = 'active')
			  AND (t.ticket_type <> 'GUEST' OR lower(trim(t.guest_email)) NOT IN (SELECT email FROM erasing))
		) a ON true
		WHERE e.mail_list_id IS NOT NULL AND e.archived_at IS NULL
		  AND COALESCE(e.end_date, e.start_date + interval '24 hours', 'infinity') > $1
		GROUP BY e.id
		ORDER BY e.id`, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ListedEvent, error) {
		var ev ListedEvent
		err := row.Scan(&ev.EventID, &ev.MailListID, &ev.State)
		return ev, err
	})
}
