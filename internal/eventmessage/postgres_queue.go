package eventmessage

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Job belongs to one claim. Attempts starts at one. StartedAt remains the
// first claim's Ticket cutoff even when the worker changes or loses a reply.
type Job struct {
	Message
	Token     uuid.UUID
	StartedAt time.Time
	Attempts  int
}

var ErrLeaseLost = errors.New("event message: lease lost")

var ErrTicketChanged = errors.New("event message: ticket changed")

// Expire runs even with delivery disabled. It also removes reservations of
// workers that disappeared without a response. No lease extends the deadline.
func (s *PostgresStore) Expire(ctx context.Context) (int64, error) {
	var n int64
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE event_messages SET status='failed',claim_token=NULL,claimed_until=NULL
            WHERE status IN ('queued','sending') AND created_at<=statement_timestamp()-interval '2 hours'
            RETURNING id`)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil || len(ids) == 0 {
			return err
		}
		// The update can wait for a concurrent Reserve. A separate command
		// takes a fresh snapshot that includes its just-committed ledger row.
		if _, err := tx.Exec(ctx, `DELETE FROM event_message_sends
            WHERE message_id=ANY($1::uuid[]) AND pending_hash IS NOT NULL`, ids); err != nil {
			return err
		}
		n = int64(len(ids))
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// Claim and undo compete for the same row. Once taken, the row stays in
// sending across retries. An expired claim is reclaimed with a new token.
func (s *PostgresStore) Claim(ctx context.Context, lease time.Duration) (Job, bool, error) {
	if lease < time.Microsecond {
		return Job{}, false, ErrNotReady
	}
	var j Job
	var claimed bool
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `SELECT `+messageCols+`
            FROM event_messages m
            WHERE m.status IN ('queued','sending') AND m.next_attempt_at<=statement_timestamp()
            ORDER BY m.next_attempt_at,m.id LIMIT 1 FOR UPDATE SKIP LOCKED`)
		err := row.Scan(j.fields()...)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		// Read after taking the message lock. No other transaction waits
		// here on the Event while holding a lock needed by Cancel.
		var e event.Event
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT status,archived_at,cancelled_at,start_date,end_date,clock_timestamp()
            FROM events WHERE id=$1`, j.EventID).Scan(&e.Status, &e.ArchivedAt, &e.CancelledAt, &e.StartDate, &e.EndDate, &now); err != nil {
			return err
		}
		current := messageEvent(e)
		if err := j.CheckDelivery(now, current); err != nil {
			if j.Status == Failed {
				return finish(ctx, tx, j.ID, Failed, now)
			}
			return err
		}
		j.Status = Sending
		j.Token = uuid.New()
		until := minTime(now.Add(lease), j.CreatedAt.Add(GiveUpAfter))
		if err := tx.QueryRow(ctx, `UPDATE event_messages SET status='sending',started_at=coalesce(started_at,$2),
            attempts=attempts+1,claim_token=$3,claimed_until=$4,next_attempt_at=$4
            WHERE id=$1 RETURNING started_at,attempts`, j.ID, now, j.Token, until).Scan(&j.StartedAt, &j.Attempts); err != nil {
			return err
		}
		claimed = true
		return nil
	})
	if err != nil || !claimed {
		return Job{}, false, err
	}
	return j, true, nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// Lock the claim before looking at its clock. The token fences writes even
// if the old worker wakes up after another worker has taken the row.
func lockClaim(ctx context.Context, tx pgx.Tx, j Job) (time.Time, error) {
	var until time.Time
	err := tx.QueryRow(ctx, `SELECT claimed_until FROM event_messages
        WHERE id=$1 AND event_id=$2 AND status='sending' AND claim_token=$3
          AND started_at=$4 AND created_at=$5 AND attempts=$6 FOR UPDATE`,
		j.ID, j.EventID, j.Token, j.StartedAt, j.CreatedAt, j.Attempts).Scan(&until)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ErrLeaseLost
	}
	return until, err
}

func (s *PostgresStore) withClaim(ctx context.Context, j Job, fn func(pgx.Tx, time.Time) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		until, err := lockClaim(ctx, tx, j)
		if err != nil {
			return err
		}
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			return err
		}
		if !now.Before(until) {
			return ErrLeaseLost
		}
		return fn(tx, now)
	})
}

func (s *PostgresStore) Retry(ctx context.Context, j Job, delay time.Duration) error {
	if delay < 0 {
		return ErrNotReady
	}
	return s.withClaim(ctx, j, func(tx pgx.Tx, now time.Time) error {
		next := minTime(now.Add(delay), j.CreatedAt.Add(GiveUpAfter))
		_, err := tx.Exec(ctx, `UPDATE event_messages SET claim_token=NULL,claimed_until=NULL,next_attempt_at=$2 WHERE id=$1`, j.ID, next)
		return err
	})
}

func (s *PostgresStore) Finish(ctx context.Context, j Job, status Status) error {
	if err := j.Schedule.Finish(status); err != nil {
		return err
	}
	return s.withClaim(ctx, j, func(tx pgx.Tx, now time.Time) error {
		return finish(ctx, tx, j.ID, status, now)
	})
}

func discardPending(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, `DELETE FROM event_message_sends WHERE message_id=$1 AND pending_hash IS NOT NULL`, id)
	return err
}

func finish(ctx context.Context, tx pgx.Tx, id uuid.UUID, status Status, now time.Time) error {
	var at *time.Time
	if status == Sent {
		at = &now
	}
	if err := discardPending(ctx, tx, id); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE event_messages SET status=$2,sent_at=$3,claim_token=NULL,claimed_until=NULL WHERE id=$1`, id, status, at)
	return err
}

// deliveryHash links an uncertain response only to the same remote key.
// A guest's representative and a member's subject are never stored as keys.
func deliveryHash(j Job, r Recipient) ([]byte, error) {
	if len(r.TicketIDs) == 0 || r.Sub == user.DeletedSubject {
		return nil, ErrTicketChanged
	}
	key := DeliveryKey(j.ID, r.Sub, r.TicketIDs[0])
	if key == "" {
		return nil, ErrTicketChanged
	}
	if r.Sub == uuid.Nil {
		// The same Ticket can be edited to a different address. Bind that
		// address only to this temporary, message-specific reservation.
		email := recipientEmail(r.Email)
		if email == "" {
			return nil, ErrTicketChanged
		}
		key += "\x00" + email
	}
	digest := sha256.Sum256([]byte(key))
	return digest[:], nil
}

// Reserve is the last check before the request. Overlap with a definitive
// result or a different delivery key closes the group to another send. A
// stale snapshot forces a reread. A change of updated_at alone between
// attempts does not change the delivery identity.
func (s *PostgresStore) Reserve(ctx context.Context, j Job, r Recipient, versions map[uuid.UUID]TicketVersion, lease time.Duration, emailOff bool) (bool, bool, error) {
	if lease < time.Microsecond {
		return false, false, ErrNotReady
	}
	hash, err := deliveryHash(j, r)
	if err != nil {
		return false, false, err
	}
	stamps := make([]time.Time, len(r.TicketIDs))
	owners := make([]*uuid.UUID, len(r.TicketIDs))
	for i, id := range r.TicketIDs {
		v := versions[id]
		if v.UpdatedAt.IsZero() {
			return false, false, ErrTicketChanged
		}
		stamps[i], owners[i] = v.UpdatedAt, v.OwnerID
	}
	var reserved, fresh, stopped bool
	err = s.withClaim(ctx, j, func(tx pgx.Tx, now time.Time) error {
		// Guest linking and unlinking leave updated_at alone. Check the
		// exact owner, including NULL for a verified unlinked address.
		var valid int
		var overlap bool
		var prior *bool
		err := tx.QueryRow(ctx, `WITH current_tickets AS (
            SELECT t.id
            FROM unnest($2::uuid[],$3::timestamptz[],$6::uuid[]) expected(id,version,owner_id)
            JOIN tickets t ON t.id=expected.id AND t.updated_at=expected.version
                AND t.owner_id IS NOT DISTINCT FROM expected.owner_id
            JOIN event_messages m ON m.id=$1 AND m.event_id=t.event_id
            WHERE t.created_at<=m.started_at AND t.status=ANY(m.audience)
              AND (cardinality(m.audience)=2 OR t.status_changed_at IS NULL OR t.status_changed_at<=m.started_at)
              AND (t.owner_id=$4 OR (t.ticket_type='GUEST' AND t.owner_id IS NULL))
              AND ($4='00000000-0000-0000-0000-000000000000'::uuid OR EXISTS (
                    SELECT 1 FROM users WHERE id=$4 AND account_state='active'))
            FOR SHARE OF t
        ) SELECT count(DISTINCT t.id),coalesce(bool_or(d.ticket_id IS NOT NULL
                AND d.pending_hash IS DISTINCT FROM $5),false),bool_or(d.pending_email_off)
            FROM current_tickets t LEFT JOIN event_message_sends d ON d.message_id=$1 AND d.ticket_id=t.id`,
			j.ID, r.TicketIDs, stamps, r.Sub, hash, owners).Scan(&valid, &overlap, &prior)
		if err != nil {
			return err
		}
		if valid != len(r.TicketIDs) {
			return ErrTicketChanged
		}
		if overlap {
			return nil
		}
		fresh = prior == nil
		if !fresh {
			emailOff = *prior
		}
		if _, err := tx.Exec(ctx, `INSERT INTO event_message_sends(message_id,ticket_id,pending_hash,pending_email_off,pending_attempt)
            SELECT $1,id,$3,$4,$5 FROM unnest($2::uuid[]) AS tickets(id)
            ON CONFLICT (message_id,ticket_id) DO NOTHING`, j.ID, r.TicketIDs, hash, emailOff, j.Attempts); err != nil {
			return err
		}
		until := minTime(now.Add(lease), j.CreatedAt.Add(GiveUpAfter))
		// Verification may have waited on a directory. Take a new snapshot
		// in the lease update itself, after any Ticket lock wait. Reading
		// the Event without locking it avoids reversing Cancel's lock order.
		// Keep the date fallback and boundary in sync with event.EndsAt
		// and Event.Check, including undated Events.
		var status Status
		err = tx.QueryRow(ctx, `WITH gate AS (
            SELECT status='published' AND cancelled_at IS NULL AND archived_at IS NULL AND
                (end_date IS NULL AND start_date IS NULL OR
                 clock_timestamp()<coalesce(end_date,start_date+interval '24 hours')+$4::interval) AS eligible
            FROM events WHERE id=$3
        )
        UPDATE event_messages m SET
            status=CASE WHEN gate.eligible THEN m.status ELSE 'failed' END,
            claim_token=CASE WHEN gate.eligible THEN m.claim_token END,
            claimed_until=CASE WHEN gate.eligible THEN $2::timestamptz END,next_attempt_at=$2
        FROM gate WHERE m.id=$1 AND m.claimed_until>clock_timestamp() AND $2>clock_timestamp()
        RETURNING m.status`, j.ID, until, j.EventID, afterEnd).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrLeaseLost
		}
		if err != nil {
			return err
		}
		if status == Failed {
			stopped = true
			return discardPending(ctx, tx, j.ID)
		}
		reserved = true
		return nil
	})
	if err != nil {
		return false, false, err
	}
	// Let the terminal state commit before telling the caller to stop.
	if stopped {
		return false, false, ErrLeaseLost
	}
	return reserved, fresh, nil
}

// Release is only for a fresh reservation known not to have reached the
// destination. An earlier uncertain attempt must survive later refusals.
func (s *PostgresStore) Release(ctx context.Context, j Job, r Recipient) error {
	hash, err := deliveryHash(j, r)
	if err != nil {
		return err
	}
	// A slow Reserve response can outlive the lease before any call
	// leaves the process. Only this cleanup may ignore the lease clock.
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := lockClaim(ctx, tx, j); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM event_message_sends
            WHERE message_id=$1 AND ticket_id=ANY($2::uuid[]) AND pending_hash=$3 AND pending_attempt=$4`, j.ID, r.TicketIDs, hash, j.Attempts)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != int64(len(r.TicketIDs)) {
			return ErrTicketChanged
		}
		return nil
	})
}

// RecordSend closes all Tickets together after acceptance or permanent
// refusal. Only acceptance increments the person count, once per group,
// and marks the Tickets delivered for the holder's list.
func (s *PostgresStore) RecordSend(ctx context.Context, j Job, r Recipient, accepted, emailOff, reused bool) error {
	hash, err := deliveryHash(j, r)
	if err != nil {
		return err
	}
	return s.withClaim(ctx, j, func(tx pgx.Tx, _ time.Time) error {
		if reused {
			if err := tx.QueryRow(ctx, `SELECT pending_email_off FROM event_message_sends
                WHERE message_id=$1 AND ticket_id=$2 AND pending_hash=$3`, j.ID, r.TicketIDs[0], hash).Scan(&emailOff); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE event_message_sends SET pending_hash=NULL,pending_email_off=NULL,pending_attempt=NULL,
            delivered=$4 WHERE message_id=$1 AND ticket_id=ANY($2::uuid[]) AND pending_hash=$3`, j.ID, r.TicketIDs, hash, accepted)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != int64(len(r.TicketIDs)) {
			return ErrTicketChanged
		}
		if !accepted {
			return nil
		}
		_, err = tx.Exec(ctx, `UPDATE event_messages SET people=people+1,
            guests=guests+$2::boolean::int,email_off=email_off+$3::boolean::int WHERE id=$1`,
			j.ID, r.Sub == uuid.Nil, r.Sub != uuid.Nil && emailOff)
		return err
	})
}
