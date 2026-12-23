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
	// Count even the round trip against an answer's remaining time.
	started := time.Now()
	rows, err := s.pool.Query(ctx, `
		WITH picked AS (
			SELECT q.id FROM mail_outbox q
			WHERE done_at IS NULL AND next_attempt_at <= now() AND kind = ANY($1::text[])
			  -- A row whose last try got no answer keeps its lease without a
			  -- token (Finish) and may go again itself, under the same key.
			  AND (claimed_until IS NULL OR claimed_until < now() OR claim_token IS NULL)
			  AND (q.kind <> 'problem_answered' OR q.created_at > now() - make_interval(secs => $5))
			  -- The row this one replaced may still be on its way (Replace).
			  AND NOT EXISTS (
				SELECT 1 FROM mail_outbox old
				WHERE old.kind = q.kind AND old.ref_id = q.ref_id AND old.id <> q.id AND old.claimed_until >= now()
			  )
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

// Finish settles a claimed row, or makes it due again retryIn from now. A
// row replaced during its send is settled already: Finish lets go of the
// claim that holds the new row back, records the mail if it went and returns
// ErrSuperseded.
//
// A problem report's answer that SkyNotify gave no answer to keeps its lease
// (without the token): the request may still be worked on, and a correction
// must not overtake it. A task review's replacement waits longer than a send
// lasts, and the other kinds have no row that replaces another.
func (s *PostgresStore) Finish(ctx context.Context, id, token uuid.UUID, outcome Outcome, code string, retryIn time.Duration) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE mail_outbox
		SET done_at = CASE WHEN $3 <> '' THEN now() END,
			outcome = NULLIF($3, ''),
			error_code = NULLIF($4, ''),
			next_attempt_at = CASE WHEN $3 = '' THEN now() + make_interval(secs => $5) ELSE next_attempt_at END,
			claimed_until = CASE WHEN kind = 'problem_answered' AND $4 = $6 THEN claimed_until END,
			claim_token = NULL
		WHERE id = $1 AND claim_token = $2 AND done_at IS NULL
		  AND (kind <> 'problem_answered' OR claimed_until > clock_timestamp())`,
		id, token, string(outcome), code, retryIn.Seconds(), noAnswer)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	tag, err = s.pool.Exec(ctx, `
		UPDATE mail_outbox
		SET claimed_until = CASE WHEN $4 = $5 THEN claimed_until END,
			claim_token = NULL,
			outcome = CASE WHEN $3 = 'sent' THEN $3 ELSE outcome END,
			error_code = CASE WHEN $3 = 'sent' THEN NULLIF($4, '') ELSE error_code END
		WHERE id = $1 AND claim_token = $2 AND done_at IS NOT NULL AND claimed_until > clock_timestamp()`,
		id, token, string(outcome), code, noAnswer)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return ErrSuperseded
	}
	return ErrLeaseLost
}

// Purge also runs when no problem report deliverer is registered. It
// settles the answers whose report or text is gone as skipped, and those that
// waited too long as expired, counted from enqueue and including those never
// claimed. No worker tries those again, so its count is the only sign of them.
func (s *PostgresStore) Purge(ctx context.Context, olderThan time.Duration) (expired, deleted int64, err error) {
	if err := s.pool.QueryRow(ctx, `
		WITH settled AS (
			UPDATE mail_outbox m SET done_at=now(), claimed_until=NULL, claim_token=NULL,
				outcome=CASE WHEN EXISTS (SELECT 1 FROM problem_reports r WHERE r.id=m.ref_id AND r.answer IS NOT NULL)
					THEN 'expired' ELSE 'skipped' END
			WHERE kind='problem_answered' AND done_at IS NULL AND (
				created_at <= now() - make_interval(secs => $1)
				OR NOT EXISTS (SELECT 1 FROM problem_reports r WHERE r.id=m.ref_id AND r.answer IS NOT NULL)
			)
			RETURNING outcome
		)
		SELECT count(*) FROM settled WHERE outcome='expired'`, MailKeyLimit.Seconds()).Scan(&expired); err != nil {
		return 0, 0, err
	}
	for _, purge := range []func(context.Context) (int64, error){s.purgeTeamNotices, s.purgeSecurityNotices} {
		notices, err := purge(ctx)
		expired += notices
		if err != nil {
			return expired, 0, err
		}
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM mail_outbox WHERE done_at IS NOT NULL AND done_at < now() - make_interval(secs => $1)`, olderThan.Seconds())
	if err != nil {
		return expired, 0, err
	}
	return expired, tag.RowsAffected(), nil
}

// purgeTeamNotices also runs when team notices are off. A notice row waits
// at most MailKeyLimit from its first report; one whose notice is gone has
// nothing to send. A notice is kept while its row waits and, once tried,
// ProblemReportedSpacing after the try, which the next notice is timed by.
// The leaders it recorded go with it. expired is how many waited too long.
func (s *PostgresStore) purgeTeamNotices(ctx context.Context) (expired int64, err error) {
	if err := s.pool.QueryRow(ctx, `
		WITH settled AS (
			UPDATE mail_outbox m SET done_at=now(), claimed_until=NULL, claim_token=NULL,
				outcome=CASE WHEN EXISTS (SELECT 1 FROM problem_report_team_notices n WHERE n.id=m.ref_id)
					THEN 'expired' ELSE 'skipped' END
			WHERE kind='problem_reported' AND done_at IS NULL
			  AND (claimed_until IS NULL OR claimed_until < now()) AND (
				created_at <= now() - make_interval(secs => $1)
				OR NOT EXISTS (SELECT 1 FROM problem_report_team_notices n WHERE n.id=m.ref_id)
			)
			RETURNING outcome
		)
		SELECT count(*) FROM settled WHERE outcome='expired'`, MailKeyLimit.Seconds()).Scan(&expired); err != nil {
		return 0, err
	}
	_, err = s.pool.Exec(ctx, `
		DELETE FROM problem_report_team_notices n
		WHERE (n.sealed_at IS NULL OR n.sealed_at <= now() - make_interval(secs => $1))
		  AND NOT EXISTS (
			SELECT 1 FROM mail_outbox m
			WHERE m.kind='problem_reported' AND m.ref_id=n.id AND m.done_at IS NULL
		)`, ProblemReportedSpacing.Seconds())
	return expired, err
}

// purgeSecurityNotices also runs when security notices are off. A row waits
// at most MailKeyLimit; one whose notice is gone (its person erased) has
// nothing to send. A notice goes, with the address it may hold, once its row
// has settled. So do the addresses of a person no longer active: an erasure
// deletes them itself, but not one made by a core older than the table.
// expired is how many waited too long.
func (s *PostgresStore) purgeSecurityNotices(ctx context.Context) (expired int64, err error) {
	if err := s.pool.QueryRow(ctx, `
		WITH settled AS (
			UPDATE mail_outbox m SET done_at=now(), claimed_until=NULL, claim_token=NULL,
				outcome=CASE WHEN EXISTS (SELECT 1 FROM account_security_notices n WHERE n.id=m.ref_id)
					THEN 'expired' ELSE 'skipped' END
			WHERE kind='security_notice' AND done_at IS NULL
			  AND (claimed_until IS NULL OR claimed_until < now()) AND (
				created_at <= now() - make_interval(secs => $1)
				OR NOT EXISTS (SELECT 1 FROM account_security_notices n WHERE n.id=m.ref_id)
			)
			RETURNING outcome
		)
		SELECT count(*) FROM settled WHERE outcome='expired'`, MailKeyLimit.Seconds()).Scan(&expired); err != nil {
		return 0, err
	}
	if _, err := s.pool.Exec(ctx, `
		DELETE FROM account_security_notices n
		WHERE NOT EXISTS (
			SELECT 1 FROM mail_outbox m
			WHERE m.kind='security_notice' AND m.ref_id=n.id AND m.done_at IS NULL
		)`); err != nil {
		return expired, err
	}
	_, err = s.pool.Exec(ctx, `
		DELETE FROM account_security_addresses a USING users u
		WHERE u.id=a.user_id AND u.account_state <> 'active'`)
	return expired, err
}
