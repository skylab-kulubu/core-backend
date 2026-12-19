package eventmessage

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type PostgresStore struct{ pool *pgxpool.Pool }

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore { return &PostgresStore{pool: pool} }

type eventTx struct {
	tx    pgx.Tx
	ev    event.Event
	now   time.Time
	actor uuid.UUID
}

func (t *eventTx) Event() event.Event { return t.ev }
func (t *eventTx) Now() time.Time     { return t.now }

// A read sees one snapshot of the Event, the caller's rights, Tickets and
// messages. A writer takes the same Event lock as the Ticket writers. Read
// committed makes history, replays and Co-organizers reflect the preceding
// writer even when we waited for that lock.
func (s *PostgresStore) WithEvent(ctx context.Context, id uuid.UUID, write bool, fn func(Tx) error) error {
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	query := `SELECT id, name, owner_team, status, start_date, end_date, cancelled_at, archived_at
        FROM events WHERE id=$1`
	if write {
		opts = pgx.TxOptions{IsoLevel: pgx.ReadCommitted}
		query += " FOR NO KEY UPDATE"
	}
	return pgx.BeginTxFunc(ctx, s.pool, opts, func(tx pgx.Tx) error {
		t := &eventTx{tx: tx}
		ev := &t.ev
		err := tx.QueryRow(ctx, query, id).Scan(&ev.ID, &ev.Name, &ev.OwnerTeam, &ev.Status, &ev.StartDate, &ev.EndDate, &ev.CancelledAt, &ev.ArchivedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if write {
			actor, ok := teamaudit.ActorFrom(ctx)
			if !ok || actor.ID == uuid.Nil || actor.ID == user.DeletedSubject {
				return ErrForbidden
			}
			// Follow other Event writers: lock the Event, then its actor.
			// Do not start the undo window while waiting on erasure.
			if err := subjectlock.Lock(ctx, tx, actor.ID); err != nil {
				return err
			}
			var blocked bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM account_deletion_requests WHERE subject_id=$1)
                OR EXISTS (SELECT 1 FROM users WHERE id=$1 AND account_state<>'active')`, actor.ID).Scan(&blocked); err != nil {
				return err
			}
			if blocked {
				return ErrForbidden
			}
			t.actor = actor.ID
		}
		rows, err := tx.Query(ctx, `SELECT team_code, management, visibility, user_id FROM event_co_organizers WHERE event_id=$1`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var code, management, visibility *string
			var person *uuid.UUID
			if err := rows.Scan(&code, &management, &visibility, &person); err != nil {
				return err
			}
			if person != nil {
				ev.CoOrganizerIDs = append(ev.CoOrganizerIDs, *person)
			} else if code != nil && management != nil && visibility != nil {
				ev.CoOrganizers = append(ev.CoOrganizers, event.CoOrganizerTeam{Code: *code, Management: event.Management(*management), Visibility: event.Visibility(*visibility)})
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if err := t.refreshTime(ctx); err != nil {
			return err
		}
		return fn(t)
	})
}

// now() would give the transaction's start, potentially before a lock wait.
func (t *eventTx) refreshTime(ctx context.Context) error {
	if err := t.tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&t.now); err != nil {
		return err
	}
	t.now = t.now.UTC()
	return nil
}

const messageCols = `m.id, m.event_id, m.title, m.body, m.audience, m.created_at, m.status,
    m.sent_at, m.people, m.guests, m.email_off`

const readMessage = `SELECT ` + messageCols + `,
    CASE WHEN u.account_state <> 'active' THEN NULL ELSE m.created_by END,
    CASE WHEN u.account_state = 'active' THEN btrim(concat_ws(' ',u.first_name,u.last_name)) ELSE '' END
    FROM event_messages m LEFT JOIN users u ON u.id=m.created_by
    WHERE m.event_id=$1`

func (m *Message) fields() []any {
	m.AboutThisEvent = true
	return []any{&m.ID, &m.EventID, &m.Title, &m.Body, &m.Audience, &m.CreatedAt, &m.Status, &m.SentAt, &m.Counts.People, &m.Counts.Guests, &m.Counts.EmailOff}
}

func scanMessage(row pgx.Row) (Message, error) {
	var m Message
	var creator *uuid.UUID
	if err := row.Scan(append(m.fields(), &creator, &m.CreatorName)...); err != nil {
		return Message{}, err
	}
	if creator != nil {
		m.CreatedBy = *creator
	}
	return m, nil
}

func (t *eventTx) Replay(ctx context.Context, actor uuid.UUID, hash string) (Message, bool, error) {
	m, err := scanMessage(t.tx.QueryRow(ctx, readMessage+` AND m.created_by=$2 AND m.request_hash=$3`, t.ev.ID, actor, hash))
	if errors.Is(err, pgx.ErrNoRows) {
		return Message{}, false, nil
	}
	return m, err == nil, err
}

func (t *eventTx) History(ctx context.Context) ([]Schedule, error) {
	rows, err := t.tx.Query(ctx, `SELECT created_at,status FROM event_messages
        WHERE event_id=$1 AND created_at>$2 AND created_at<=$3 AND status<>'cancelled'`, t.ev.ID, t.now.Add(-window), t.now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Schedule])
}

func (t *eventTx) HasRecipients(ctx context.Context, audience []Group) (bool, error) {
	var anyRecipients bool
	err := t.tx.QueryRow(ctx, `SELECT EXISTS (
        SELECT 1 FROM tickets t LEFT JOIN users u ON u.id=t.owner_id
        WHERE t.event_id=$1 AND t.status=ANY($2::text[])
          AND ((u.account_state='active' AND u.id<>$3 AND t.ticket_type IN ('REGISTERED','GUEST'))
            OR (t.owner_id IS NULL AND t.ticket_type='GUEST' AND btrim(t.guest_email)<>'' AND t.access_key ~ '^[A-Z2-7]{26}$')))`,
		t.ev.ID, audience, user.DeletedSubject).Scan(&anyRecipients)
	return anyRecipients, err
}

func (t *eventTx) Insert(ctx context.Context, actor uuid.UUID, hash string, d Draft) (Message, error) {
	if actor == uuid.Nil || actor != t.actor {
		return Message{}, ErrForbidden
	}
	id := uuid.New()
	_, err := t.tx.Exec(ctx, `INSERT INTO event_messages
        (id,event_id,created_by,request_hash,title,body,audience,created_at,due_at,next_attempt_at)
        VALUES ($1,$2,$3,NULLIF($4,''),$5,$6,$7,$8,$9,$9)`,
		id, t.ev.ID, actor, hash, d.Title, d.Body, d.Audience, t.now, t.now.Add(undoWindow))
	if err != nil {
		return Message{}, err
	}
	return scanMessage(t.tx.QueryRow(ctx, readMessage+` AND m.id=$2`, t.ev.ID, id))
}

func (t *eventTx) LockMessage(ctx context.Context, id uuid.UUID) (Message, error) {
	m, err := scanMessage(t.tx.QueryRow(ctx, readMessage+` AND m.id=$2 FOR UPDATE OF m`, t.ev.ID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	if err != nil {
		return Message{}, err
	}
	return m, t.refreshTime(ctx)
}

func (t *eventTx) Cancel(ctx context.Context, id uuid.UUID) error {
	tag, err := t.tx.Exec(ctx, `UPDATE event_messages SET status='cancelled'
        WHERE event_id=$1 AND id=$2 AND status='queued' AND clock_timestamp()<due_at`, t.ev.ID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrAlreadySending
	}
	return nil
}

func (t *eventTx) List(ctx context.Context) ([]Message, error) {
	rows, err := t.tx.Query(ctx, readMessage+` ORDER BY m.created_at DESC,m.id DESC`, t.ev.ID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Message, error) { return scanMessage(row) })
}

// Eligibility follows today's Ticket, including a registration after the send.
func (t *eventTx) HolderGroups(ctx context.Context, sub uuid.UUID) ([]Group, error) {
	rows, err := t.tx.Query(ctx, `SELECT DISTINCT t.status FROM tickets t JOIN users u ON u.id=t.owner_id
        WHERE event_id=$1 AND owner_id=$2 AND u.account_state='active'
          AND t.status IN ('active','waitlisted')`, t.ev.ID, sub)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[Group])
}
