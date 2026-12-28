package accessreview

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
)

// untried are the remove answers left to carry out: never tried, or failed
// fewer than maxTries ($2) times.
const untried = `review_id = $1 AND decision = 'remove' AND gone_at IS NULL
	AND (apply_outcome IS NULL OR (apply_outcome = 'failed' AND apply_attempts < $2))`

// Due are the review's remove answers to carry out now: the ones never
// tried, and the failed ones whose last try is no later than before.
func (s *PostgresStore) Due(ctx context.Context, review uuid.UUID, before time.Time) ([]Item, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+itemColumns+` FROM access_review_items
		WHERE `+untried+` AND (apply_outcome IS NULL OR applied_at <= $3) ORDER BY `+itemOrder, review, maxTries, before)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanItem)
}

// Waiting is how many of the review's remove answers are still to be tried.
func (s *PostgresStore) Waiting(ctx context.Context, review uuid.UUID) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM access_review_items WHERE `+untried, review, maxTries).Scan(&n)
	return n, err
}

// GiveUp records the ones still to be tried as failed for good, and answers
// how many they were.
func (s *PostgresStore) GiveUp(ctx context.Context, review uuid.UUID, now time.Time) (int, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE access_review_items i SET apply_outcome = 'failed', apply_attempts = $2, applied_at = $3
		FROM (SELECT id FROM access_review_items WHERE `+untried+` ORDER BY id FOR UPDATE) AS found
		WHERE i.id = found.id`, review, maxTries, now)
	return int(tag.RowsAffected()), err
}

// Try records a try of one removal before it is made; false when there is
// none to make: its person's account was erased meanwhile, or it was tried
// after before, which Due's list, read earlier, may not know.
func (s *PostgresStore) Try(ctx context.Context, item uuid.UUID, before, now time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE access_review_items
		SET apply_outcome = 'failed', apply_attempts = apply_attempts + 1, applied_at = $3
		WHERE id = $1 AND decision = 'remove' AND gone_at IS NULL
		  AND (apply_outcome IS NULL OR (apply_outcome = 'failed' AND apply_attempts < $2 AND applied_at <= $4))`, item, maxTries, now, before)
	return tag.RowsAffected() == 1, err
}

// Untry takes a try back: item is as it was before Try.
func (s *PostgresStore) Untry(ctx context.Context, item Item) error {
	_, err := s.pool.Exec(ctx, `UPDATE access_review_items SET apply_outcome = NULLIF($2, ''), apply_attempts = $3, applied_at = $4
		WHERE id = $1`, item.ID, string(item.Outcome), item.Attempts, item.AppliedAt)
	return err
}

// Applied records what became of a removal. A person taken out, or found
// out, is gone from the review.
func (s *PostgresStore) Applied(ctx context.Context, item uuid.UUID, outcome Outcome, now time.Time) error {
	return applied(ctx, s.pool, item, outcome, now)
}

func applied(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, item uuid.UUID, outcome Outcome, now time.Time) error {
	_, err := db.Exec(ctx, `UPDATE access_review_items SET apply_outcome = $2, applied_at = $3,
			gone_at = CASE WHEN $2 IN ('removed', 'gone') THEN COALESCE(gone_at, $3) ELSE gone_at END
		WHERE id = $1`, item, string(outcome), now)
	return err
}

// Held is an item locked while its person is taken out, in a transaction of
// its own: an answer to it waits, and then finds the item gone or answers it.
type Held struct {
	tx   pgx.Tx
	item uuid.UUID
}

// Hold locks an item for the removal by answered. nil when that is not the
// item's answer any more, or the item is gone.
func (s *PostgresStore) Hold(ctx context.Context, item, by uuid.UUID) (*Held, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	held := &Held{tx: tx, item: item}
	tag, err := tx.Exec(ctx, `SELECT FROM access_review_items
		WHERE id = $1 AND decision = 'remove' AND decided_by = $2 AND gone_at IS NULL FOR UPDATE`, item, by)
	if err != nil || tag.RowsAffected() == 0 {
		held.Release()
		return nil, err
	}
	return held, nil
}

// Applied records what became of the removal and lets the item go.
func (h *Held) Applied(ctx context.Context, outcome Outcome, now time.Time) error {
	if err := applied(ctx, h.tx, h.item, outcome, now); err != nil {
		return err
	}
	return h.tx.Commit(ctx)
}

// Release lets the item go as it was; nothing after Applied.
func (h *Held) Release() {
	ctx, cancel := context.WithTimeout(context.Background(), storeTimeout)
	defer cancel()
	_ = h.tx.Rollback(ctx)
}

// RemovalsBy are the items by answered remove that are not carried out:
// fresh, in itemOrder, were not tried since they were answered; refused were,
// by an early apply, the one tried longest ago first.
func (s *PostgresStore) RemovalsBy(ctx context.Context, review, by uuid.UUID) (fresh, refused []uuid.UUID, err error) {
	rows, err := s.pool.Query(ctx, `SELECT id, applied_at >= decided_at IS TRUE AS tried FROM access_review_items
		WHERE review_id = $1 AND decided_by = $2 AND decision = 'remove' AND gone_at IS NULL AND apply_outcome IS NULL
		ORDER BY tried, CASE WHEN applied_at >= decided_at THEN applied_at END, `+itemOrder, review, by)
	if err != nil {
		return nil, nil, err
	}
	var id uuid.UUID
	var tried bool
	_, err = pgx.ForEachRow(rows, []any{&id, &tried}, func() error {
		if tried {
			refused = append(refused, id)
		} else {
			fresh = append(fresh, id)
		}
		return nil
	})
	return fresh, refused, err
}

// Refused records when an early apply tried item in vain. It has no outcome:
// the close tries it as if nobody had. An answer given since is left alone.
func (s *PostgresStore) Refused(ctx context.Context, item Item, now time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE access_review_items SET applied_at = $3
		WHERE id = $1 AND decided_at = $2 AND gone_at IS NULL AND apply_outcome IS NULL`, item.ID, item.DecidedAt, now)
	return err
}

// Notify writes a notice's mails and records it as the review's last one, in
// one transaction, so each goes once; false when the review no longer takes
// answers or the notice was written before. Nobody whose account is erased
// or being erased gets one.
func (s *PostgresStore) Notify(ctx context.Context, review uuid.UUID, notice Notice, mails []Mail, now time.Time) (int, bool, error) {
	queued, planned := 0, false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockRecipients(ctx, tx, mails); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE access_reviews SET last_notice = $2
			WHERE id = $1 AND status = 'open' AND closes_at >= $3 AND last_notice IS DISTINCT FROM $2`, review, string(notice), now)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		planned = true
		queued, err = insertMails(ctx, tx, mails)
		return err
	})
	return queued, planned && err == nil, err
}

func lockRecipients(ctx context.Context, tx pgx.Tx, mails []Mail) error {
	people := make([]uuid.UUID, len(mails))
	for i, m := range mails {
		people[i] = m.Person
	}
	return subjectlock.LockMany(ctx, tx, people...)
}

func insertMails(ctx context.Context, tx pgx.Tx, mails []Mail) (int, error) {
	written := 0
	for _, m := range mails {
		content, err := json.Marshal(m.Content)
		if err != nil {
			return 0, err
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO access_review_mails (id, review_id, notice, recipient_id, content, due_at, next_attempt_at)
			SELECT $1, $2, $3, $4, $5, $6, $6
			WHERE NOT EXISTS (SELECT 1 FROM users u WHERE u.id = $4 AND u.account_state <> 'active')
			  AND NOT EXISTS (SELECT 1 FROM account_deletion_requests d WHERE d.subject_id = $4)
			ON CONFLICT DO NOTHING`, m.ID, m.ReviewID, string(m.Notice), m.Person, content, m.DueAt)
		if err != nil {
			return 0, err
		}
		written += int(tag.RowsAffected())
	}
	return written, nil
}

// ClaimMail takes the mail due longest for lease; nil when none is due.
func (s *PostgresStore) ClaimMail(ctx context.Context, now time.Time, lease time.Duration) (*Mail, error) {
	var m Mail
	var content []byte
	err := s.pool.QueryRow(ctx, `
		UPDATE access_review_mails m SET next_attempt_at = $2, claimed_at = $1
		FROM access_reviews r
		WHERE r.id = m.review_id AND m.id = (
			SELECT id FROM access_review_mails WHERE next_attempt_at <= $1
			ORDER BY next_attempt_at, id LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING m.id, m.review_id, m.notice, m.recipient_id, m.content, m.due_at, m.attempts, m.claimed_at,
			r.closes_at, r.status = 'open' AND r.closes_at >= $1`, now, now.Add(lease)).
		Scan(&m.ID, &m.ReviewID, &m.Notice, &m.Person, &content, &m.DueAt, &m.Attempts, &m.ClaimedAt, &m.ClosesAt, &m.Open)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, json.Unmarshal(content, &m.Content)
}

// RetryMail gives a claimed mail back until at.
func (s *PostgresStore) RetryMail(ctx context.Context, m Mail, at time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE access_review_mails SET attempts = attempts + 1, next_attempt_at = $3, claimed_at = NULL
		WHERE id = $1 AND claimed_at = $2`, m.ID, m.ClaimedAt, at)
	return err
}

// DoneMail deletes a claimed mail that needs no other try.
func (s *PostgresStore) DoneMail(ctx context.Context, m Mail) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM access_review_mails WHERE id = $1 AND claimed_at = $2`, m.ID, m.ClaimedAt)
	return err
}

// DropMails deletes the mails due before before and answers how many of
// each notice they were.
func (s *PostgresStore) DropMails(ctx context.Context, before time.Time) (map[Notice]int, error) {
	rows, err := s.pool.Query(ctx, `DELETE FROM access_review_mails WHERE due_at < $1 RETURNING notice`, before)
	if err != nil {
		return nil, err
	}
	notices, err := pgx.CollectRows(rows, pgx.RowTo[Notice])
	out := map[Notice]int{}
	for _, notice := range notices {
		out[notice]++
	}
	return out, err
}
