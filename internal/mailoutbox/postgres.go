package mailoutbox

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresStore is the Store in mail_outbox. Several cores share it: a claim
// skips the rows another holds.
type PostgresStore struct {
	pool *pgxpool.Pool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

// Claim takes due, unclaimed rows of kinds, oldest due first, counts the try
// and stamps the first try's time.
func (s *PostgresStore) Claim(ctx context.Context, kinds []Kind, limit int, lease time.Duration) ([]Row, error) {
	names := make([]string, len(kinds))
	for i, kind := range kinds {
		names[i] = string(kind)
	}
	token := uuid.New()
	// Count even the round trip against a private answer's remaining time.
	started := time.Now()
	rows, err := s.pool.Query(ctx, `
		WITH picked AS (
			SELECT q.id FROM mail_outbox q
			WHERE done_at IS NULL AND next_attempt_at <= now() AND kind = ANY($1::text[])
			  AND (claimed_until IS NULL OR claimed_until < now())
			  -- A retry, backoff or another replica's lease must never
			  -- let a later answer pass an earlier pending revision.
			  AND (q.kind <> 'problem_answered' OR (
				q.created_at > now() - make_interval(secs => $5)
				AND EXISTS (
					SELECT 1 FROM problem_report_answer_notices n WHERE n.id=q.ref_id
					  AND NOT EXISTS (
						SELECT 1 FROM problem_report_answer_notices older
						JOIN mail_outbox pending ON pending.kind='problem_answered' AND pending.ref_id=older.id
						WHERE older.report_id=n.report_id AND older.revision_at<n.revision_at
						  AND pending.done_at IS NULL
						  AND pending.created_at > now() - make_interval(secs => $5)
					  )
				)
			  ))
			ORDER BY next_attempt_at, created_at
			FOR UPDATE OF q SKIP LOCKED
			LIMIT $2
		)
		UPDATE mail_outbox m
		SET attempts = m.attempts + 1, claimed_until = now() + make_interval(secs => $3),
			claim_token = $4, first_tried_at = COALESCE(m.first_tried_at, now())
		FROM picked
		WHERE m.id = picked.id
		RETURNING m.id, m.kind, m.ref_id, m.attempts, m.first_tried_at, now(), m.created_at`,
		names, limit, lease.Seconds(), token, MailKeyLimit.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Row, 0)
	for rows.Next() {
		r := Row{ClaimToken: token}
		var kind string
		var created time.Time
		if err := rows.Scan(&r.ID, &kind, &r.Ref, &r.Attempts, &r.FirstTriedAt, &r.ClaimedAt, &created); err != nil {
			return nil, err
		}
		r.Kind = Kind(kind)
		if r.Kind == KindProblemAnswered {
			r.answerDeadline = started.Add(created.Add(MailKeyLimit).Sub(r.ClaimedAt))
			r.answerLeaseDeadline = started.Add(lease)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Finish settles a claimed row, or makes it due again retryIn from now.
func (s *PostgresStore) Finish(ctx context.Context, id, token uuid.UUID, outcome Outcome, code string, retryIn time.Duration) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE mail_outbox
		SET done_at = CASE WHEN $3 <> '' THEN now() END,
			outcome = NULLIF($3, ''),
			error_code = NULLIF($4, ''),
			next_attempt_at = CASE WHEN $3 = '' THEN now() + make_interval(secs => $5) ELSE next_attempt_at END,
			claimed_until = NULL, claim_token = NULL
		WHERE id = $1 AND claim_token = $2 AND done_at IS NULL
		  AND (kind <> 'problem_answered' OR claimed_until > clock_timestamp())`,
		id, token, string(outcome), code, retryIn.Seconds())
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLeaseLost
	}
	return nil
}

// Purge also runs when no problem report deliverer is registered. Settle
// expired private answers from enqueue time, including those never claimed.
// A report erased in the meantime has already lost its pending text by FK.
func (s *PostgresStore) Purge(ctx context.Context, olderThan time.Duration) (int64, error) {
	if _, err := s.pool.Exec(ctx, `
		UPDATE mail_outbox m SET done_at=now(), claimed_until=NULL, claim_token=NULL,
			outcome=CASE WHEN created_at <= now() - make_interval(secs => $1) THEN 'expired' ELSE 'skipped' END
		WHERE kind='problem_answered' AND done_at IS NULL AND (
			created_at <= now() - make_interval(secs => $1)
			OR NOT EXISTS (SELECT 1 FROM problem_report_answer_notices n WHERE n.id=m.ref_id)
		)`, MailKeyLimit.Seconds()); err != nil {
		return 0, err
	}
	// Normally the settlement trigger already removed these. Recover even
	// if it was disabled when a row was settled or removed.
	if _, err := s.pool.Exec(ctx, `
		DELETE FROM problem_report_answer_notices n WHERE NOT EXISTS (
			SELECT 1 FROM mail_outbox m
			WHERE m.kind='problem_answered' AND m.ref_id=n.id AND m.done_at IS NULL
		)`); err != nil {
		return 0, err
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM mail_outbox WHERE done_at IS NOT NULL AND done_at < now() - make_interval(secs => $1)`, olderThan.Seconds())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
