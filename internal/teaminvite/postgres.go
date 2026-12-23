package teaminvite

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// PostgresStore keeps the invitations in team_invitations and the club-wide
// count of an address in team_invitation_address_counts.
type PostgresStore struct {
	pool *pgxpool.Pool
	// settling is this process's turn to Settle: one holds a connection
	// while decide takes others, and two could wait for each other.
	settling chan struct{}
}

// NewPostgresStore builds the store over pool.
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool, settling: make(chan struct{}, 1)}
}

const columns = `id, group_id, group_path, COALESCE(email, ''), inviter_id, status, created_at, expires_at, finished_at, accepted_user_id,
	resend_count, resent_at, last_sent_at, mail_queued_at`

// endSQL is what every ending writes beside its status: the address, the
// decline key and the queued mail go with it.
const endSQL = `email = NULL, decline_digests = '{}',
	mail_queued_at = NULL, mail_next_attempt_at = NULL, mail_claimed_at = NULL`

func scan(row pgx.Row) (Invitation, error) {
	var i Invitation
	err := row.Scan(&i.ID, &i.GroupID, &i.GroupPath, &i.Email, &i.InviterID, &i.Status, &i.CreatedAt, &i.ExpiresAt, &i.FinishedAt, &i.AcceptedBy,
		&i.ResendCount, &i.ResentAt, &i.LastSentAt, &i.MailQueuedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Invitation{}, ErrNotFound
	}
	return i, err
}

// Create opens inv, one creation at a time: the limits count rows no index
// can hold back. The inviter's subject lock comes first, as an erasure takes
// it before it touches the rows.
func (s *PostgresStore) Create(ctx context.Context, inv Invitation) (Invitation, bool, error) {
	if inv.InviterID == nil {
		return Invitation{}, false, identity.ErrForbidden
	}
	var out Invitation
	var created bool
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := subjectlock.Lock(ctx, tx, *inv.InviterID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('core-backend team invitations', 0))`); err != nil {
			return err
		}
		now := inv.CreatedAt
		// One past its last day that the job has not ended yet holds the
		// place of no new one.
		if _, err := tx.Exec(ctx, `UPDATE team_invitations SET status = 'expired', finished_at = $3, `+endSQL+`
			WHERE status = 'pending' AND group_id = $1 AND email = $2 AND expires_at < $3`, inv.GroupID, inv.Email, now); err != nil {
			return err
		}
		open, err := scan(tx.QueryRow(ctx, `SELECT `+columns+` FROM team_invitations
			WHERE status = 'pending' AND group_id = $1 AND email = $2`, inv.GroupID, inv.Email))
		if err == nil {
			out = open
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		digest := user.InvitationCountDigest(inv.Email)
		day := today(now)
		var mine, team, address int
		if err := tx.QueryRow(ctx, `SELECT
				(SELECT count(*) FROM team_invitations WHERE inviter_id = $1 AND created_at > $2),
				(SELECT count(*) FROM team_invitations WHERE group_id = $3 AND status = 'pending' AND expires_at >= $4),
				(SELECT COALESCE(sum(n), 0) FROM team_invitation_address_counts WHERE email_sha256 = $5 AND day > $6)`,
			*inv.InviterID, now.Add(-24*time.Hour), inv.GroupID, now, digest, day.AddDate(0, 0, -AddressWindow)).Scan(&mine, &team, &address); err != nil {
			return err
		}
		switch {
		case mine >= InvitesPerDay || address >= PerAddress:
			return errRate
		case team >= OpenPerTeam:
			return errFull
		}
		if _, err := tx.Exec(ctx, `INSERT INTO team_invitation_address_counts (email_sha256, day, n) VALUES ($1, $2, 1)
			ON CONFLICT (email_sha256, day) DO UPDATE SET n = team_invitation_address_counts.n + 1`, digest, day); err != nil {
			return err
		}
		out, err = scan(tx.QueryRow(ctx, `INSERT INTO team_invitations
				(id, group_id, group_path, email, inviter_id, status, created_at, expires_at, mail_queued_at, mail_next_attempt_at)
			VALUES ($1, $2, $3, $4, $5, 'pending', $6, $7, $6, $6) RETURNING `+columns,
			inv.ID, inv.GroupID, inv.GroupPath, inv.Email, *inv.InviterID, now, inv.ExpiresAt))
		created = err == nil
		return err
	})
	if subjectlock.IsInactiveAccountReference(err) {
		return Invitation{}, false, identity.ErrForbidden
	}
	if err != nil {
		return Invitation{}, false, err
	}
	return out, created, nil
}

func (s *PostgresStore) Get(ctx context.Context, id uuid.UUID) (Invitation, error) {
	return scan(s.pool.QueryRow(ctx, `SELECT `+columns+` FROM team_invitations WHERE id = $1`, id))
}

func (s *PostgresStore) List(ctx context.Context, groupID uuid.UUID, since time.Time) ([]Invitation, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+columns+` FROM team_invitations
		WHERE group_id = $1 AND (status = 'pending' OR finished_at > $2)
		ORDER BY created_at DESC, id`, groupID, since)
	if err != nil {
		return nil, err
	}
	return scanAll(rows)
}

func scanAll(rows pgx.Rows) ([]Invitation, error) {
	defer rows.Close()
	var out []Invitation
	for rows.Next() {
		i, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

func (s *PostgresStore) Resend(ctx context.Context, id uuid.UUID, now time.Time) (Invitation, error) {
	i, err := scan(s.pool.QueryRow(ctx, `UPDATE team_invitations
		SET resend_count = resend_count + 1, resent_at = $2,
			mail_queued_at = $2, mail_next_attempt_at = $2, mail_claimed_at = NULL, mail_attempts = 0, group_missing_at = NULL
		WHERE id = $1 AND status = 'pending' AND expires_at >= $2 AND mail_queued_at IS NULL
		  AND resend_count < $3 AND (resent_at IS NULL OR resent_at <= $4) AND (last_sent_at IS NULL OR last_sent_at <= $4)
		RETURNING `+columns, id, now, MaxResends, now.Add(-ResendInterval)))
	if !errors.Is(err, ErrNotFound) {
		return i, err
	}
	i, err = s.Get(ctx, id)
	switch {
	case err != nil:
		return Invitation{}, err
	case i.StatusAt(now) != StatusPending:
		return Invitation{}, errClosed
	}
	return Invitation{}, errRate
}

func (s *PostgresStore) Revoke(ctx context.Context, id uuid.UUID, now time.Time) error {
	tag, err := s.pool.Exec(ctx, `UPDATE team_invitations SET status = 'revoked', finished_at = $2, `+endSQL+`
		WHERE id = $1 AND status = 'pending'`, id, now)
	if err != nil || tag.RowsAffected() == 1 {
		return err
	}
	i, err := s.Get(ctx, id)
	switch {
	case err != nil:
		return err
	case i.Status == StatusRevoked:
		return nil
	}
	return errClosed
}

func (s *PostgresStore) Expire(ctx context.Context, now time.Time) (int, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE team_invitations SET status = 'expired', finished_at = $1, `+endSQL+`
		WHERE status = 'pending' AND expires_at < $1`, now)
	return int(tag.RowsAffected()), err
}

func (s *PostgresStore) Void(ctx context.Context, id uuid.UUID, now time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE team_invitations SET status = 'void', finished_at = $2, `+endSQL+`
		WHERE id = $1 AND status = 'pending'`, id, now)
	return err
}

func (s *PostgresStore) WaitingFor(ctx context.Context, addresses []string, now time.Time) ([]Invitation, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+columns+` FROM team_invitations
		WHERE status = 'pending' AND email = ANY($1) AND expires_at >= $2
		ORDER BY created_at DESC, id`, addresses, now)
	if err != nil {
		return nil, err
	}
	return scanAll(rows)
}

func (s *PostgresStore) Settle(ctx context.Context, id uuid.UUID, now time.Time, decide func(ctx context.Context, i Invitation) (Ending, error)) error {
	select {
	case s.settling <- struct{}{}:
		defer func() { <-s.settling }()
	case <-ctx.Done():
		return fmt.Errorf("%w: waiting for its turn", ErrUnavailable)
	}
	decided := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '5s'`); err != nil {
			return err
		}
		i, err := scan(tx.QueryRow(ctx, `SELECT `+columns+` FROM team_invitations WHERE id = $1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		end, err := decide(ctx, i)
		if err != nil || end.Status == "" {
			return err
		}
		decided = true
		if end.AcceptedBy == nil {
			_, err = tx.Exec(ctx, `UPDATE team_invitations SET status = $2, finished_at = $3, `+endSQL+`
				WHERE id = $1`, id, end.Status, now)
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE team_invitations SET status = $2, finished_at = $3, accepted_user_id = $4, `+endSQL+`
			WHERE id = $1`, id, end.Status, now, *end.AcceptedBy)
		return err
	})
	var pg *pgconn.PgError
	switch {
	case subjectlock.IsInactiveAccountReference(err):
		return identity.ErrForbidden
	case errors.As(err, &pg) && (pg.Code == lockNotAvailable || pg.Code == deadlockDetected):
		return fmt.Errorf("%w: held by another", ErrUnavailable)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%w: took too long", ErrUnavailable)
	case err != nil && decided:
		return fmt.Errorf("%w: the ending was not written: %s", ErrUnavailable, errorCode(err))
	}
	return err
}

// PostgreSQL's lock_timeout, and a deadlock: erasing an account holds the
// person first and their invitations second.
const (
	lockNotAvailable = "55P03"
	deadlockDetected = "40P01"
)

func (s *PostgresStore) Decline(ctx context.Context, id uuid.UUID, now time.Time) error {
	tag, err := s.pool.Exec(ctx, `UPDATE team_invitations SET status = 'declined', finished_at = $2, `+endSQL+`
		WHERE id = $1 AND status = 'pending' AND expires_at >= $2`, id, now)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s *PostgresStore) DeclineByDigest(ctx context.Context, digest []byte, now time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE team_invitations SET status = 'declined', finished_at = $2, `+endSQL+`
		WHERE status = 'pending' AND expires_at >= $2 AND decline_digests @> ARRAY[$1::bytea]`, digest, now)
	return tag.RowsAffected() > 0, err
}

func (s *PostgresStore) ClaimMail(ctx context.Context, now time.Time, lease time.Duration) (*Mail, error) {
	// The lease is compared again by the later writes: PostgreSQL keeps
	// microseconds.
	now = now.Truncate(time.Microsecond)
	var m Mail
	err := s.pool.QueryRow(ctx, `
		UPDATE team_invitations SET mail_next_attempt_at = $2, mail_claimed_at = $1
		WHERE id = (
			SELECT id FROM team_invitations
			WHERE mail_queued_at IS NOT NULL AND mail_next_attempt_at <= $1 AND expires_at >= $1
			ORDER BY mail_next_attempt_at, mail_queued_at, id
			LIMIT 1
			FOR UPDATE SKIP LOCKED)
		RETURNING id, group_id, email, inviter_id, expires_at, resend_count, mail_attempts, group_missing_at, mail_claimed_at`, now, now.Add(lease)).
		Scan(&m.ID, &m.GroupID, &m.Email, &m.InviterID, &m.ExpiresAt, &m.Send, &m.Attempts, &m.GroupMissingAt, &m.ClaimedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func (s *PostgresStore) AddDeclineKey(ctx context.Context, m Mail, digest []byte) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE team_invitations
		SET decline_digests = CASE WHEN $3::bytea = ANY(decline_digests) THEN decline_digests ELSE decline_digests || $3::bytea END
		WHERE id = $1 AND status = 'pending' AND mail_claimed_at = $2`, m.ID, m.ClaimedAt, digest)
	return tag.RowsAffected() == 1, err
}

func (s *PostgresStore) RetryMail(ctx context.Context, m Mail, at time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE team_invitations
		SET mail_attempts = mail_attempts + 1, mail_next_attempt_at = $3, mail_claimed_at = NULL, group_missing_at = $4
		WHERE id = $1 AND mail_claimed_at = $2`, m.ID, m.ClaimedAt, at, m.GroupMissingAt)
	return err
}

func (s *PostgresStore) CompleteMail(ctx context.Context, m Mail, sentAt *time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE team_invitations
		SET last_sent_at = COALESCE($3, last_sent_at), mail_queued_at = NULL, mail_next_attempt_at = NULL, mail_claimed_at = NULL
		WHERE id = $1 AND mail_claimed_at = $2`, m.ID, m.ClaimedAt, sentAt)
	return err
}

func (s *PostgresStore) DropMailsBefore(ctx context.Context, before time.Time) (int, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE team_invitations
		SET mail_queued_at = NULL, mail_next_attempt_at = NULL, mail_claimed_at = NULL
		WHERE mail_queued_at < $1`, before)
	return int(tag.RowsAffected()), err
}
