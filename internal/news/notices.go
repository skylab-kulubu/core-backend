package news

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
)

// The notices (spec §7.5): what the workflow tells people, through Notify
// (ADR-0070). Each is written with its transition (news_notices) and sent
// by the scheduler.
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
	// NoticePublished: the submitter's version went live at its time. One
	// that went live as it was approved is told by NoticeDecided alone.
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
	// NoticeMailFailed: an approved e-mail did not go (Decision is why): told
	// to YK.
	NoticeMailFailed = "mail_failed"
)

// NoticeTemplates are the Notify types (and template keys) of the notices;
// internal/newsnotice writes their variables.
var NoticeTemplates = map[string]string{
	NoticeSyncFailing:       "news.sync-failing",
	NoticeSyncDrift:         "news.sync-drift",
	NoticeMailFailed:        "news.mail-failed",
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
	// BatchID is the first notice of its batch; nil until it is taken.
	BatchID *uuid.UUID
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

// Notifier sends a batch through Notify (newsnotice.Sender): it reads who the
// audience is now and tells each person by their subject. key is the same on
// every try of the same batch, which has the same items. ErrNothingToTell and
// ErrNoticeRefused end the batch; any other error is tried again later.
type Notifier interface {
	NewsNotice(ctx context.Context, key string, b NoticeBatch) error
}

var (
	// ErrNothingToTell: what the batch says is no longer so, or nobody is
	// there to be told.
	ErrNothingToTell = errors.New("news: nothing to tell")
	// ErrNoticeRefused: Notify refused the batch for good.
	ErrNoticeRefused = errors.New("news: Notify refused the notice")
)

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
	// noticeSend bounds one batch's sending, within its lease.
	noticeSend = noticeLease - 15*time.Second
	// noticeUnsentAfter is how long a core that sends no notices leaves a due
	// one alone. While one deployment replaces another, the old core may not
	// send yet and the new one does: the new one has this long to take it.
	noticeUnsentAfter = 10 * time.Minute
)

// batched are the kinds gathered into one notification per audience.
var batched = []string{NoticeReviewRequested, NoticeApprovalRequested, NoticeRestricted, NoticeSyncFailing, NoticeSyncDrift,
	NoticeMailFailed}

// claimNotices takes the next notice that was due by due and, for a gathered
// kind, every other one of its kind and audience written by now that is in no
// batch yet: the batch, leased to this core until lease. A notice taken before
// (a try that failed, a lease that ran out) brings its own batch and no
// others. One core claims at a time, so no batch is split.
func (s *PostgresStore) claimNotices(ctx context.Context, now, due, lease time.Time) ([]Notice, error) {
	var out []Notice
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('news_notices claim', 0))`); err != nil {
			return err
		}
		lead, err := scanNotice(tx.QueryRow(ctx, `SELECT `+noticeColumns+` FROM news_notices
			WHERE done_at IS NULL AND due_at <= $2
			  AND (next_attempt_at IS NULL OR next_attempt_at <= $1) AND (claimed_until IS NULL OR claimed_until < $1)
			ORDER BY due_at, id LIMIT 1 FOR UPDATE SKIP LOCKED`, now, due))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out = []Notice{lead}
		batch := lead.ID
		if lead.BatchID != nil {
			batch = *lead.BatchID
		}
		if slices.Contains(batched, lead.Kind) {
			// A core that sends nothing (due is before now) gathers only
			// what has waited as long.
			rows, err := tx.Query(ctx, `SELECT `+noticeColumns+` FROM news_notices
				WHERE done_at IS NULL AND id <> $2 AND kind = $3 AND audience = $4
				  AND team_group_id IS NOT DISTINCT FROM $5 AND person_id IS NOT DISTINCT FROM $6
				  AND batch_id IS NOT DISTINCT FROM $7 AND created_at <= $1 AND ($8 OR due_at <= $9)
				  AND (claimed_until IS NULL OR claimed_until < $1)
				ORDER BY created_at, id LIMIT 200 FOR UPDATE SKIP LOCKED`,
				now, lead.ID, lead.Kind, lead.Audience, lead.TeamID, lead.PersonID, lead.BatchID, due.Equal(now), due)
			if err != nil {
				return err
			}
			more, err := collect(rows, scanNotice)
			if err != nil {
				return err
			}
			out = append(out, more...)
		}
		// The same order on every try: the text is the same.
		slices.SortFunc(out, func(a, b Notice) int {
			return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), bytes.Compare(a.ID[:], b.ID[:]))
		})
		ids := make([]uuid.UUID, len(out))
		for i := range out {
			out[i].BatchID, ids[i] = &batch, out[i].ID
		}
		_, err = tx.Exec(ctx, `UPDATE news_notices SET claimed_until = $2, batch_id = $3 WHERE id = ANY($1::uuid[])`,
			uuidStrings(ids), lease, batch)
		return err
	})
	return out, err
}

const noticeColumns = `id, kind, news_id, version_id, version_number, audience, team_group_id, person_id, COALESCE(decision, ''),
	late, created_at, due_at, attempts, batch_id`

func scanNotice(row pgx.Row) (Notice, error) {
	var n Notice
	err := row.Scan(&n.ID, &n.Kind, &n.NewsID, &n.VersionID, &n.VersionNumber, &n.Audience, &n.TeamID, &n.PersonID, &n.Decision,
		&n.Late, &n.CreatedAt, &n.DueAt, &n.Attempts, &n.BatchID)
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

// NoticeReport is what one NoticePass did, in batches.
type NoticeReport struct{ Sent, Unsent, Retried, Failed int }

func (r NoticeReport) String() string {
	return fmt.Sprintf("%d sent, %d unsent, %d tried again, %d given up", r.Sent, r.Unsent, r.Retried, r.Failed)
}

// NoticePass sends the due notices and deletes those done long ago. It is
// apart from Pass: a Notify that does not answer holds no publication up.
func (s *Service) NoticePass(ctx context.Context) (NoticeReport, error) {
	var report NoticeReport
	if !s.Enabled() {
		return report, nil
	}
	err := s.deliverNotices(ctx, &report)
	if _, pruned := s.store.pruneNotices(ctx, s.now().UTC().Add(-noticeKeep)); pruned != nil {
		err = errors.Join(err, fmt.Errorf("pruning: %w", pruned))
	}
	return report, err
}

// deliverNotices sends the due notices until none is left (or ctx ends):
// a batch at a time. Without a Notifier a batch due noticeUnsentAfter ago is
// logged and counted as unsent, so nothing waits for good. A batch Notify does
// not take is tried again with a growing pause and given up a day after it was
// due.
func (s *Service) deliverNotices(ctx context.Context, report *NoticeReport) error {
	for ctx.Err() == nil {
		now := s.now().UTC().Truncate(time.Microsecond)
		due, lease := now, now.Add(noticeLease)
		if s.notifier == nil {
			due = now.Add(-noticeUnsentAfter)
		}
		claimed, err := s.store.claimNotices(ctx, now, due, lease)
		if err != nil || len(claimed) == 0 {
			return err
		}
		lead := claimed[0]
		ids := make([]uuid.UUID, 0, len(claimed))
		batch := NoticeBatch{Template: NoticeTemplates[lead.Kind], Kind: lead.Kind, Audience: lead.Audience, TeamID: lead.TeamID,
			PersonID: lead.PersonID}
		since, attempts := lead.DueAt, lead.Attempts
		for _, n := range claimed {
			ids = append(ids, n.ID)
			batch.Items = append(batch.Items, NoticeItem{NewsID: n.NewsID, VersionID: n.VersionID, VersionNumber: n.VersionNumber,
				Decision: n.Decision, Late: n.Late, At: n.CreatedAt})
			if n.DueAt.Before(since) {
				since = n.DueAt
			}
			attempts = max(attempts, n.Attempts)
		}
		outcome, ended := NoticeSent, now
		if s.notifier == nil {
			s.logf("news: notice %s to %s not sent (no Notify client is configured): %d items", batch.Template, batch.Audience, len(batch.Items))
			outcome = NoticeUnsent
		} else {
			sendCtx, cancel := context.WithTimeout(ctx, noticeSend)
			err = s.notifier.NewsNotice(sendCtx, "core:news-notice:"+lead.BatchID.String(), batch)
			cancel()
			// The try may have taken its whole time: the pause starts now.
			ended = s.now().UTC().Truncate(time.Microsecond)
			switch {
			case err == nil:
			case ctx.Err() != nil:
				// Stopping: the lease runs out and the batch goes again.
				return ctx.Err()
			case errors.Is(err, ErrNothingToTell):
				outcome = NoticeUnsent
			case errors.Is(err, ErrNoticeRefused):
				s.logf("news: notice %s to %s refused by Notify", batch.Template, batch.Audience)
				outbox.GaveUp(outbox.NewsNotices, outbox.Refused, 1)
				outcome = NoticeFailed
			case now.Sub(since) >= noticeGiveUp:
				s.logf("news: notice %s to %s given up after a day: %v", batch.Template, batch.Audience, err)
				outbox.GaveUp(outbox.NewsNotices, outbox.Expired, 1)
				outcome = NoticeFailed
			default:
				wait := noticeRetryBase
				for i := 0; i < attempts && wait < noticeRetryMax; i++ {
					wait *= 2
				}
				report.Retried++
				if err := s.store.retryNotices(ctx, ids, lease, ended.Add(min(wait, noticeRetryMax))); err != nil {
					return err
				}
				continue
			}
		}
		s.metrics.notice(lead.Kind, outcome)
		switch outcome {
		case NoticeSent:
			report.Sent++
		case NoticeUnsent:
			report.Unsent++
		case NoticeFailed:
			report.Failed++
		}
		if err := s.store.finishNotices(ctx, ids, lease, ended, outcome); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// SendNoticesWith sets who sends the notices (Options.Notifier), before the
// scheduler starts.
func (s *Service) SendNoticesWith(n Notifier) { s.notifier = n }

// NoticeNews is what a notice says of a version: read when it is sent.
type NoticeNews struct {
	Title   string
	Kind    string
	OwnerID *uuid.UUID
	// Waiting is the version's state while it is the one waiting for a decision,
	// else empty.
	Waiting string
	// Live: the version went out with its approval, replaced or taken off
	// since or not. One published later has a notice of its own.
	Live        bool
	SubmittedBy *uuid.UUID
}

// NoticeNews reads what the items say, in their order; nil for one whose
// version is gone. An item without a version is its News's live one, else the
// latest.
func (s *PostgresStore) NoticeNews(ctx context.Context, items []NoticeItem) ([]*NoticeNews, error) {
	news, versions := make([]string, len(items)), make([]string, len(items))
	for i, item := range items {
		news[i] = item.NewsID.String()
		if item.VersionID != nil {
			versions[i] = item.VersionID.String()
		}
	}
	rows, err := s.pool.Query(ctx, `SELECT i.at, v.title, n.kind, n.owner_team_group_id,
			CASE WHEN n.pending_version_id = v.id AND n.trashed_at IS NULL AND n.archived_at IS NULL THEN v.state ELSE '' END, (v.published_at = v.decided_at) IS TRUE, v.submitted_by
		FROM unnest($1::text[], $2::text[]) WITH ORDINALITY AS i(news_id, version_id, at)
		JOIN news n ON n.id = i.news_id::uuid
		JOIN LATERAL (SELECT id, title, state, submitted_by, published_at, decided_at FROM news_versions
			WHERE news_id = n.id AND (i.version_id = '' OR id = NULLIF(i.version_id, '')::uuid)
			ORDER BY (id = n.live_version_id) IS TRUE DESC, number DESC LIMIT 1) v ON true`, news, versions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*NoticeNews, len(items))
	for rows.Next() {
		var at int
		var n NoticeNews
		if err := rows.Scan(&at, &n.Title, &n.Kind, &n.OwnerID, &n.Waiting, &n.Live, &n.SubmittedBy); err != nil {
			return nil, err
		}
		out[at-1] = &n
	}
	return out, rows.Err()
}
