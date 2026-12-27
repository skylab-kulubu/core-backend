package certificate

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// EnqueueMail writes one row of certificate_mails. The table's two unique
// indexes (one issued mail per certificate, one queued mail per
// certificate) turn a repeat into nothing: false.
func (s *PostgresStore) EnqueueMail(ctx context.Context, m Mail) (bool, error) {
	return enqueueMail(ctx, s.pool, m)
}

func enqueueMail(ctx context.Context, db interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}, m Mail) (bool, error) {
	tag, err := db.Exec(ctx, `
		INSERT INTO certificate_mails (id, certificate_id, event_id, reason, requested_by, resend_scope)
		VALUES ($1, $2, $3, $4, $5, CASE WHEN $4 = 'resend' THEN 'one' END)
		ON CONFLICT DO NOTHING`, m.ID, m.CertificateID, m.EventID, m.Reason, nullableUUIDPtr(m.RequestedBy))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// ResendMail holds the certificate for its transaction, so two requests with
// one key, or two at the limit, are answered one after the other. The limits
// are read after the insert, which alone says whether a mail is new: one over
// them is rolled back.
func (s *PostgresStore) ResendMail(ctx context.Context, m Mail, requestHash string, limits ticket.ResendLimits) (MailResend, error) {
	var out MailResend
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var locked uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM certificates WHERE id = $1 FOR NO KEY UPDATE`, m.CertificateID).Scan(&locked)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		var hash *string
		if requestHash != "" {
			hash = &requestHash
			var queued bool
			err := tx.QueryRow(ctx, `SELECT queued FROM certificate_mail_resends WHERE certificate_id = $1 AND request_hash = $2`, m.CertificateID, requestHash).Scan(&queued)
			if err == nil {
				out = oneResend(queued)
				out.Replayed = true
				return nil
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		queued, err := enqueueMail(ctx, tx, m)
		if err != nil {
			return err
		}
		if queued {
			var hour, day int
			if err := tx.QueryRow(ctx, `
				SELECT count(*) FILTER (WHERE created_at > now() - make_interval(secs => $2)),
				       count(*) FILTER (WHERE created_at > now() - make_interval(secs => $3))
				FROM certificate_mail_resends WHERE certificate_id = $1 AND queued`, m.CertificateID, limits.Window.Seconds(), limits.DayWindow.Seconds()).Scan(&hour, &day); err != nil {
				return err
			}
			if err := overResendLimits(limits, hour, day); err != nil {
				return err
			}
		}
		out = oneResend(queued)
		if !queued && hash == nil {
			return nil
		}
		_, err = tx.Exec(ctx, `INSERT INTO certificate_mail_resends (certificate_id, queued, request_hash) VALUES ($1, $2, $3)`, m.CertificateID, queued, hash)
		return err
	})
	if err != nil {
		return MailResend{}, err
	}
	return out, nil
}

// ClaimMails takes due rows whose lease is free, counts the try, decides how
// a row tried for the first time goes and reads each one's certificate in the
// same statement.
//
// A row's way (via_notification) changes after its first claim in one case:
// SkyNotify answered its Notification with 409 or 422 and it waits (no type
// or no text yet), so SkyNotify holds nothing under its key. claim_token is
// what tells that answer from an older one: a settled try clears it, a claim
// that died leaves it.
func (s *PostgresStore) ClaimMails(ctx context.Context, limit int, lease time.Duration, ways MailWays) ([]Mail, error) {
	if limit <= 0 {
		limit = 20
	}
	if lease <= 0 {
		lease = mailLeaseFor(limit)
	}
	token := uuid.New()
	rows, err := s.pool.Query(ctx, `
		WITH picked AS (
			SELECT id FROM certificate_mails
			WHERE status = 'queued' AND next_attempt_at <= now()
			  AND (claimed_until IS NULL OR claimed_until < now())
			  AND ($5 OR NOT EXISTS (SELECT 1 FROM certificates a WHERE a.id = certificate_id AND a.kind = 'award'))
			ORDER BY next_attempt_at, created_at
			FOR UPDATE SKIP LOCKED
			LIMIT $1
		)
		UPDATE certificate_mails m
		SET attempts = m.attempts + 1, claimed_until = now() + make_interval(secs => $2),
			claim_token = $3, updated_at = now(), first_tried_at = COALESCE(m.first_tried_at, now()),
			via_notification = CASE
				WHEN m.first_tried_at IS NULL
					OR (m.via_notification AND m.claim_token IS NULL AND m.error_code IN ('skynotify_409', 'skynotify_422'))
				THEN ($4 OR c.kind = 'award') AND c.owner_id IS NOT NULL AND t.ticket_type <> 'GUEST'
					AND (COALESCE(m.resend_scope, 'one') = 'one' OR NOT EXISTS (
						SELECT 1 FROM certificate_mails earlier
						WHERE earlier.certificate_id = m.certificate_id AND earlier.via_notification AND earlier.status = 'sent'))
				ELSE m.via_notification END
		FROM picked, certificates c, tickets t
		WHERE m.id = picked.id AND c.id = m.certificate_id AND t.id = c.ticket_id
		RETURNING m.id, m.certificate_id, m.event_id, m.reason, m.attempts, m.first_tried_at, m.via_notification,
			c.owner_id, c.serial, c.recipient_name, c.recipient_email, c.event_name, c.owner_team, c.verify_url, c.revoked_at,
			`+awardCols("c.")+``,
		limit, lease.Seconds(), token, ways.Notify, ways.Awards)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Mail, 0)
	for rows.Next() {
		m := Mail{Status: MailQueued, ClaimToken: token}
		c := &m.Certificate
		var award awardScan
		if err := rows.Scan(append([]any{&m.ID, &m.CertificateID, &m.EventID, &m.Reason, &m.Attempts, &m.FirstTriedAt, &m.ViaNotification,
			&c.OwnerID, &c.Serial, &c.RecipientName, &c.RecipientEmail, &c.EventName, &c.OwnerTeam, &c.VerifyURL, &c.RevokedAt}, award.dest()...)...); err != nil {
			return nil, err
		}
		c.ID, c.EventID, c.Award = m.CertificateID, m.EventID, award.award()
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *PostgresStore) RenewMailLease(ctx context.Context, id, token uuid.UUID, lease time.Duration) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE certificate_mails SET claimed_until = now() + make_interval(secs => $3), updated_at = now()
		WHERE id = $1 AND claim_token = $2 AND status = 'queued' AND claimed_until > now()`, id, token, lease.Seconds())
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLeaseLost
	}
	return nil
}

// ResendEventMails writes the Event's resend rows in one INSERT … SELECT;
// the unique index on queued rows skips a certificate with one waiting. A
// resend to all first moves the Event's cooldown row, in the same
// transaction, or is refused.
func (s *PostgresStore) ResendEventMails(ctx context.Context, eventID uuid.UUID, scope string, by *uuid.UUID, cooldown time.Duration) (MailResend, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return MailResend{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if scope == ResendAll {
		var gate int
		err := tx.QueryRow(ctx, `
			INSERT INTO certificate_mail_resend_all (event_id, last_at) VALUES ($1, now())
			ON CONFLICT (event_id) DO UPDATE SET last_at = now()
			WHERE certificate_mail_resend_all.last_at <= now() - make_interval(secs => $2)
			RETURNING 1`, eventID, cooldown.Seconds()).Scan(&gate)
		if errors.Is(err, pgx.ErrNoRows) {
			return MailResend{}, ErrResendTooSoon
		}
		if err != nil {
			return MailResend{}, err
		}
	}
	var picked, queued int
	if err := tx.QueryRow(ctx, `
		WITH picked AS (
			SELECT c.id FROM certificates c
			WHERE c.event_id = $1 AND c.revoked_at IS NULL AND c.kind = 'participation'
			  AND (($2 = 'all' AND c.recipient_email <> '') OR (
				SELECT m.status FROM certificate_mails m
				WHERE m.event_id = $1 AND m.certificate_id = c.id
				ORDER BY m.created_at DESC, m.id DESC LIMIT 1) = 'failed')
		), written AS (
			INSERT INTO certificate_mails (id, certificate_id, event_id, reason, requested_by, resend_scope)
			SELECT gen_random_uuid(), picked.id, $1, 'resend', $3, $2 FROM picked
			ON CONFLICT DO NOTHING
			RETURNING 1
		)
		SELECT (SELECT count(*) FROM picked), (SELECT count(*) FROM written)`,
		eventID, scope, nullableUUIDPtr(by)).Scan(&picked, &queued); err != nil {
		return MailResend{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return MailResend{}, err
	}
	return MailResend{Queued: queued, AlreadyQueued: picked - queued}, nil
}

func (s *PostgresStore) FinishMail(ctx context.Context, id, token uuid.UUID, status, errorCode string, retryAt time.Time) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE certificate_mails
		SET status = $3, error_code = $4, next_attempt_at = $5,
			claimed_until = NULL, claim_token = NULL, updated_at = now(),
			sent_at = CASE WHEN $3 = 'sent' THEN now() ELSE NULL END
		WHERE id = $1 AND claim_token = $2 AND status = 'queued'`, id, token, status, errorCode, retryAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLeaseLost
	}
	return nil
}

func (s *PostgresStore) MailStates(ctx context.Context, eventID uuid.UUID) (map[string]MailState, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT ON (m.certificate_id) c.serial, m.status, m.attempts, m.error_code, m.sent_at, m.updated_at
		FROM certificate_mails m
		JOIN certificates c ON c.id = m.certificate_id
		WHERE m.event_id = $1
		ORDER BY m.certificate_id, m.created_at DESC, m.id DESC`, eventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]MailState{}
	for rows.Next() {
		var serial string
		var state MailState
		if err := rows.Scan(&serial, &state.Status, &state.Attempts, &state.ErrorCode, &state.SentAt, &state.UpdatedAt); err != nil {
			return nil, err
		}
		out[serial] = state
	}
	return out, rows.Err()
}
