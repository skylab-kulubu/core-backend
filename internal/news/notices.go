package news

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
)

// The notices (spec §7.5): what the workflow tells people, through Notify
// (ADR-0070). Each is written with its transition (news_notices) and sent
// by the scheduler. Their Notify templates are not written yet.
const (
	// NoticeReviewRequested: a member's version waits for the Team's
	// Leaders (15 minutes gathered into one).
	NoticeReviewRequested = "review_requested"
	// NoticeApprovalRequested: a version waits for YK (15 minutes
	// gathered into one).
	NoticeApprovalRequested = "approval_requested"
	// NoticeReminder: a version waited 48 hours (its Leaders or YK).
	NoticeReminder = "reminder"
	// NoticeDecided: the submitter's version was forwarded, approved,
	// returned or rejected (Decision); Late when its time had passed.
	NoticeDecided = "decided"
	// NoticeDropped: seven days without a decision.
	NoticeDropped = "dropped"
	// NoticePublished: the submitter's version went live.
	NoticePublished = "published"
	// NoticeRestricted: a restrictive change or an unpublishing, told to YK
	// once a day.
	NoticeRestricted = "restricted"
	// NoticeSyncFailing: a News's publication to inscribed failed an hour,
	// or stopped (the publisher): told to YK once per failure
	// (Decision is the failure's class).
	NoticeSyncFailing = "sync_failing"
	// NoticeSyncDrift: the publisher found a News's record written by
	// someone else and wrote core's over it (what it found is kept with
	// the job): told to YK.
	NoticeSyncDrift = "sync_drift"
)

// NoticeTemplates are the Notify template keys of the notices (the
// templates themselves are not written yet).
var NoticeTemplates = map[string]string{
	NoticeSyncFailing:       "news.sync-failing",
	NoticeSyncDrift:         "news.sync-drift",
	NoticeReviewRequested:   "news.review-requested",
	NoticeApprovalRequested: "news.approval-requested",
	NoticeReminder:          "news.reminder",
	NoticeDecided:           "news.decided",
	NoticeDropped:           "news.dropped",
	NoticePublished:         "news.published",
	NoticeRestricted:        "news.restricted-digest",
}

// The audiences of a notice.
const (
	// AudienceLeaders: the owner Team's Leaders and coordinators (TeamID).
	AudienceLeaders = "leaders"
	// AudienceApprovers: those who hold news:approve (YK, ADMIN).
	AudienceApprovers = "approvers"
	// AudiencePerson: one person (PersonID): the submitter.
	AudiencePerson = "person"
)

// NoticeBatchWindow is how long a queue notice waits for others to go with
// it (spec §7.5: 15 minutes).
const NoticeBatchWindow = 15 * time.Minute

// Notice is one notice row (news_notices).
type Notice struct {
	ID            uuid.UUID
	Kind          string
	NewsID        uuid.UUID
	VersionID     *uuid.UUID
	VersionNumber *int
	Audience      string
	TeamID        *uuid.UUID
	PersonID      *uuid.UUID
	Decision      string
	Late          bool
	CreatedAt     time.Time
	DueAt         time.Time
	Attempts      int
}

// NoticeBatch is what one Notify notification tells one audience: one or
// more notices of one kind gathered (the queue notices of 15 minutes, the
// day's restrictive changes).
type NoticeBatch struct {
	// Template is the Notify template key (NoticeTemplates).
	Template string
	Kind     string
	Audience string
	TeamID   *uuid.UUID
	PersonID *uuid.UUID
	Items    []NoticeItem
}

// NoticeItem is one News a batch speaks of: ids and codes, no text.
type NoticeItem struct {
	NewsID        uuid.UUID  `json:"newsId"`
	VersionID     *uuid.UUID `json:"versionId,omitempty"`
	VersionNumber *int       `json:"versionNumber,omitempty"`
	Decision      string     `json:"decision,omitempty"`
	Late          bool       `json:"late,omitempty"`
	At            time.Time  `json:"at"`
}

// Notifier sends a batch through Notify (its implementation resolves the
// audience, a Team's Leaders or the approvers, to people and sends the
// template to each by their subject). idempotencyKey is the same on every
// try of the same batch. An error is tried again later.
type Notifier interface {
	NewsNotice(ctx context.Context, idempotencyKey string, b NoticeBatch) error
}

// The outcomes of a notice.
const (
	NoticeSent   = "sent"
	NoticeUnsent = "unsent"
	NoticeFailed = "failed"
)

// The notice delivery's bounds.
const (
	noticeLease     = 2 * time.Minute
	noticeGiveUp    = 24 * time.Hour
	noticeKeep      = 30 * 24 * time.Hour
	noticeRetryBase = time.Minute
	noticeRetryMax  = time.Hour
)

// batched are the kinds gathered into one notification per audience.
var batched = []string{NoticeReviewRequested, NoticeApprovalRequested, NoticeRestricted, NoticeSyncFailing, NoticeSyncDrift}

// claimNotices takes the next due notice and, for a gathered kind, every
// other one of its kind and audience written by now: the batch, leased to
// this core until lease. Another core skips them (SKIP LOCKED) and a lease
// that ran out is taken again.
func (s *PostgresStore) claimNotices(ctx context.Context, now, lease time.Time) ([]Notice, error) {
	var out []Notice
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		lead, err := scanNotice(tx.QueryRow(ctx, `UPDATE news_notices SET claimed_until = $2 WHERE id = (
			SELECT id FROM news_notices WHERE done_at IS NULL AND due_at <= $1
			  AND (next_attempt_at IS NULL OR next_attempt_at <= $1) AND (claimed_until IS NULL OR claimed_until < $1)
			ORDER BY due_at, id LIMIT 1 FOR UPDATE SKIP LOCKED)
			RETURNING `+noticeColumns, now, lease))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out = []Notice{lead}
		if !slices.Contains(batched, lead.Kind) {
			return nil
		}
		rows, err := tx.Query(ctx, `UPDATE news_notices SET claimed_until = $2 WHERE id IN (
			SELECT id FROM news_notices WHERE done_at IS NULL AND id <> $3 AND kind = $4 AND audience = $5
			  AND team_group_id IS NOT DISTINCT FROM $6 AND person_id IS NOT DISTINCT FROM $7 AND created_at <= $1
			  AND (claimed_until IS NULL OR claimed_until < $1)
			ORDER BY created_at, id LIMIT 200 FOR UPDATE SKIP LOCKED)
			RETURNING `+noticeColumns, now, lease, lead.ID, lead.Kind, lead.Audience, lead.TeamID, lead.PersonID)
		if err != nil {
			return err
		}
		more, err := collect(rows, scanNotice)
		if err != nil {
			return err
		}
		out = append(out, more...)
		return nil
	})
	return out, err
}

const noticeColumns = `id, kind, news_id, version_id, version_number, audience, team_group_id, person_id, COALESCE(decision, ''),
	late, created_at, due_at, attempts`

func scanNotice(row pgx.Row) (Notice, error) {
	var n Notice
	err := row.Scan(&n.ID, &n.Kind, &n.NewsID, &n.VersionID, &n.VersionNumber, &n.Audience, &n.TeamID, &n.PersonID, &n.Decision,
		&n.Late, &n.CreatedAt, &n.DueAt, &n.Attempts)
	n.CreatedAt, n.DueAt = n.CreatedAt.UTC(), n.DueAt.UTC()
	return n, err
}

// finishNotices ends the claimed notices with outcome, if this core's
// lease still holds them.
func (s *PostgresStore) finishNotices(ctx context.Context, ids []uuid.UUID, lease, now time.Time, outcome string) error {
	_, err := s.pool.Exec(ctx, `UPDATE news_notices SET done_at = $3, outcome = $4, claimed_until = NULL
		WHERE id = ANY($1::uuid[]) AND claimed_until = $2`, uuidStrings(ids), lease, now, outcome)
	return err
}

// retryNotices puts the claimed notices back for at.
func (s *PostgresStore) retryNotices(ctx context.Context, ids []uuid.UUID, lease, at time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE news_notices SET attempts = attempts + 1, next_attempt_at = $3, claimed_until = NULL
		WHERE id = ANY($1::uuid[]) AND claimed_until = $2`, uuidStrings(ids), lease, at)
	return err
}

// pruneNotices deletes the notices done before before.
func (s *PostgresStore) pruneNotices(ctx context.Context, before time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM news_notices WHERE id IN (
		SELECT id FROM news_notices WHERE done_at < $1 LIMIT 1000)`, before)
	return tag.RowsAffected(), err
}

func uuidStrings(ids []uuid.UUID) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, id.String())
	}
	return out
}

// deliverNotices sends the due notices until none is left (or ctx ends):
// a batch at a time. Without a Notifier each batch is
// logged and counted as unsent: nothing waits for a template that is not
// there. A batch Notify refuses is tried again with a growing pause and
// given up after a day.
func (s *Service) deliverNotices(ctx context.Context, report *SchedulerReport) error {
	for ctx.Err() == nil {
		now := s.now().UTC().Truncate(time.Microsecond)
		lease := now.Add(noticeLease)
		claimed, err := s.store.claimNotices(ctx, now, lease)
		if err != nil || len(claimed) == 0 {
			return err
		}
		lead := claimed[0]
		ids := make([]uuid.UUID, 0, len(claimed))
		batch := NoticeBatch{Template: NoticeTemplates[lead.Kind], Kind: lead.Kind, Audience: lead.Audience, TeamID: lead.TeamID,
			PersonID: lead.PersonID}
		for _, n := range claimed {
			ids = append(ids, n.ID)
			batch.Items = append(batch.Items, NoticeItem{NewsID: n.NewsID, VersionID: n.VersionID, VersionNumber: n.VersionNumber,
				Decision: n.Decision, Late: n.Late, At: n.CreatedAt})
		}
		if s.notifier == nil {
			s.logf("news: notice %s to %s not sent (no Notify client is configured): %d items", batch.Template, batch.Audience, len(batch.Items))
			s.metrics.notice(lead.Kind, NoticeUnsent)
			report.NoticesUnsent++
			if err := s.store.finishNotices(ctx, ids, lease, now, NoticeUnsent); err != nil {
				return err
			}
			continue
		}
		if err := s.notifier.NewsNotice(ctx, "news-notice:"+lead.ID.String(), batch); err != nil {
			if now.Sub(lead.CreatedAt) >= noticeGiveUp {
				s.logf("news: notice %s to %s given up after a day: %v", batch.Template, batch.Audience, err)
				s.metrics.notice(lead.Kind, NoticeFailed)
				report.NoticesFailed++
				outbox.GaveUp(outbox.NewsNotices, outbox.Expired, 1)
				if err := s.store.finishNotices(ctx, ids, lease, now, NoticeFailed); err != nil {
					return err
				}
				continue
			}
			wait := noticeRetryBase
			for i := 0; i < lead.Attempts && wait < noticeRetryMax; i++ {
				wait *= 2
			}
			report.NoticesRetried++
			if err := s.store.retryNotices(ctx, ids, lease, now.Add(min(wait, noticeRetryMax))); err != nil {
				return err
			}
			continue
		}
		s.metrics.notice(lead.Kind, NoticeSent)
		report.NoticesSent++
		if err := s.store.finishNotices(ctx, ids, lease, now, NoticeSent); err != nil {
			return err
		}
	}
	return ctx.Err()
}
