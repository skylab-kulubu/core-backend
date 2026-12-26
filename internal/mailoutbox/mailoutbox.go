// Package mailoutbox is core's outbox for the mails that used to be posted
// once, inline, with nothing told back (docs/mail-outbox.md): the contact
// consent's confirm link and the "attendance closed by itself" mail to an
// Event's publisher.
//
// A mail is written in the transaction that makes it owed (Enqueue): it is
// sent if and only if that transaction commits. A worker (Worker) claims due
// rows, asks the kind's Deliverer to send each one under the row's own
// Idempotency-Key, the same on every try, and settles it: sent, skipped
// (nothing is owed any more), refused for good, or tried again with
// backoff until MailRetryWindow from the first try has passed. SkyNotify
// keeps a key 72 hours; no try is made after MailKeyLimit.
//
// A row holds ids only. The Deliverer reads the address, name and
// variables when it sends, so a row of an erased person has nothing left
// to send.
package mailoutbox

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
)

// Kind is what a row is: one Deliverer sends each kind.
type Kind string

const (
	// KindConsentConfirmation is a pending contact consent's confirm link
	// (docs/contact-consents.md); the row's ref is the consent's id.
	KindConsentConfirmation Kind = "consent_confirmation"
	// KindCertificateAutoFinalized tells an Event's publisher that its
	// attendance closed by itself (docs/certificate-rule.md); the row's
	// ref is the finalization's batch id.
	KindCertificateAutoFinalized Kind = "certificate_auto_finalized"
	// KindProblemAnswered sends a problem report's answer to its reporter
	// (docs/problem-reports.md); the row's ref is the report. The answer is
	// read when it is sent; a changed answer replaces the row (Replace).
	KindProblemAnswered Kind = "problem_answered"
	// KindProblemReported tells an app's owner team leaders how many new
	// problem reports came in; the row's ref is a problem_report_team_notices
	// row. It is written due when the notice may go (EnqueueAt).
	KindProblemReported Kind = "problem_reported"
	// KindTaskAssigned tells a person of a team workspace's task assigned to
	// them, KindTaskReviewed that their submission was returned or accepted
	// (docs/team-workspace.md "Task notifications"); the row's ref is the
	// assignment. Both are written due workspace.TaskNoticeDelay later and
	// say what holds then; a new review replaces the row.
	KindTaskAssigned Kind = "task_assigned"
	KindTaskReviewed Kind = "task_reviewed"
	// KindSecurityNotice tells a person that their account changed
	// (docs/account-security-notices.md); the row's ref is an
	// account_security_notices row.
	KindSecurityNotice Kind = "security_notice"
	// KindGuestItemsLinked tells a person that guest Tickets and
	// certificates were linked to their account (docs/record-notices.md);
	// the row's ref is the account.
	KindGuestItemsLinked Kind = "guest_items_linked"
	// KindAppRoleChanged tells a person that somebody gave them an app role
	// or took it back; the row's ref is the Team audit row.
	KindAppRoleChanged Kind = "app_role_changed"
	// KindCertificateRevoked tells a certificate's person that somebody
	// revoked it; the row's ref is the certificate.
	KindCertificateRevoked Kind = "certificate_revoked"
	// KindCompetitionEntryAdded and KindCompetitionEntryRemoved tell a person
	// that somebody entered them in a competition or took them out; the row's
	// ref is the competitor.
	KindCompetitionEntryAdded   Kind = "competition_entry_added"
	KindCompetitionEntryRemoved Kind = "competition_entry_removed"
	// KindCompetitionResultPublished tells the people of an Entrant that
	// their Competition's result was published (docs/competitions.md
	// "Telling the competitors"); the row's ref is the Entrant.
	KindCompetitionResultPublished Kind = "competition_result_published"
	// KindClubMembershipRecorded and KindClubMembershipCancelled tell a person
	// that their yearly club membership was recorded, or that the record was a
	// mistake (docs/club-membership.md "Mails"); the row's ref is the record.
	KindClubMembershipRecorded  Kind = "club_membership_recorded"
	KindClubMembershipCancelled Kind = "club_membership_cancelled"
	// KindClubMembershipRenewal asks a member of last year to renew
	// (docs/club-membership.md "The renewal mail"); the row's ref is last
	// year's record.
	KindClubMembershipRenewal Kind = "club_membership_renewal"

	// What a Team's people are told of its work (docs/team-workspace.md
	// "Work notifications"). The ref of a meeting's minutes, a poll opened
	// and a notice written is that record; every other's is a
	// team_work_notices row, which names what it is about and the time it
	// stands for. All are written due later and say what holds then.
	KindTeamMeetingReminder  Kind = "team_meeting_reminder"
	KindTeamMeetingChanged   Kind = "team_meeting_changed"
	KindTeamMinutesPublished Kind = "team_minutes_published"
	KindTeamTaskDueSoon      Kind = "team_task_due_soon"
	KindTeamTaskChanged      Kind = "team_task_changed"
	KindTeamPollOpened       Kind = "team_poll_opened"
	KindTeamPollClosing      Kind = "team_poll_closing"
	KindTeamNoticePosted     Kind = "team_notice_posted"
	KindTeamWeeklyDigest     Kind = "team_weekly_digest"
	KindTeamStatusReminder   Kind = "team_status_reminder"
)

// TeamWorkKinds are the kinds of a Team's work.
var TeamWorkKinds = []Kind{KindTeamMeetingReminder, KindTeamMeetingChanged, KindTeamMinutesPublished, KindTeamTaskDueSoon, KindTeamTaskChanged,
	KindTeamPollOpened, KindTeamPollClosing, KindTeamNoticePosted, KindTeamWeeklyDigest, KindTeamStatusReminder}

// RecordNoticeDelay is how long a notice of a person's own record waits
// (docs/record-notices.md), so that what one pass links is one notice and
// what is put right at once is none.
const RecordNoticeDelay = 2 * time.Minute

// ProblemReportedSpacing is the least time between two team notices of the
// same app and team (problemreport.TeamNoticeInterval). Purge keeps a tried
// notice this long so that the next one can be timed after it.
const ProblemReportedSpacing = time.Hour

// Outcome is how a row ended.
type Outcome string

const (
	// Sent: SkyNotify took the mail (or had taken it under the same key).
	Sent Outcome = "sent"
	// Skipped: nothing is owed any more (the consent confirmed, ended or
	// erased; the publisher gone; the answer changed), or the mail is
	// turned off.
	Skipped Outcome = "skipped"
	// Refused: SkyNotify refused the request for good (400, 422).
	Refused Outcome = "refused"
	// Expired: SkyNotify did not take it within MailRetryWindow, or the
	// row's key may be forgotten (MailKeyLimit).
	Expired Outcome = "expired"
)

const (
	// MailRetryWindow is how long a row is tried while SkyNotify does not
	// take it, from its first try: tries 1, 2, 4 … 60 minutes apart, then
	// hourly (docs/certificate-mail.md's rule).
	MailRetryWindow = 24 * time.Hour
	// MailKeyLimit is the hard end of a row's tries, from its first:
	// SkyNotify keeps an Idempotency-Key 72 hours, and a try after that
	// could mail twice.
	MailKeyLimit = 48 * time.Hour
	// SendTimeout bounds one row's send (the token and at most two posts).
	SendTimeout = 45 * time.Second
	// Batch is how many rows one claim takes.
	Batch = 10
	// Retention is how long a settled row is kept (ids, outcome and code
	// only) before the worker deletes it.
	Retention = 30 * 24 * time.Hour
	// DefaultInterval is how often the worker looks for due rows when it is
	// not kicked.
	DefaultInterval = 10 * time.Second
)

// IdempotencyKeyPrefix names a row at SkyNotify: the prefix, the kind and
// the row's id, the same on every try.
const IdempotencyKeyPrefix = "core-mail-outbox:"

// IdempotencyKey is the row's key at SkyNotify.
func IdempotencyKey(kind Kind, id uuid.UUID) string {
	return IdempotencyKeyPrefix + string(kind) + ":" + id.String()
}

// ErrNothingToSend: the row's mail is no longer owed. The row is settled as
// skipped and not counted as given up.
var ErrNothingToSend = errors.New("mailoutbox: nothing to send")

// ErrUnconfigured: the mail is turned off (no template key, no SkyNotify);
// mail.ErrTemplateUnconfigured, for a Deliverer that does not import mail.
// The row is settled as skipped.
var ErrUnconfigured = mail.ErrTemplateUnconfigured

// ErrLeaseLost: the row is not claimed under the token any more.
var ErrLeaseLost = errors.New("mailoutbox: lease lost")

// ErrSuperseded: the row was replaced while it was being sent (Replace).
var ErrSuperseded = errors.New("mailoutbox: row superseded")

// NoAnswer is the code of a try SkyNotify did not answer: it may have taken
// the mail, or still be working on it.
const NoAnswer = "skynotify_unreachable"

// Deliverer sends one kind's mail for ref under key. It returns nil once
// SkyNotify took it, ErrNothingToSend when nothing is owed any more,
// mail.ErrTemplateUnconfigured when the mail is turned off, a *mail.SendError
// with what SkyNotify answered, or any other error for a failure of its own
// (tried again).
type Deliverer interface {
	DeliverMail(ctx context.Context, ref uuid.UUID, key string) error
}

// Execer is a transaction (or a pool) Enqueue writes in.
type Execer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// Enqueue writes a row of kind for ref in tx, due now. A row of the same
// kind and ref still waiting (and a finalization's mail written before)
// turns it into nothing: false.
func Enqueue(ctx context.Context, tx Execer, kind Kind, ref uuid.UUID) (bool, error) {
	tag, err := tx.Exec(ctx, `
		INSERT INTO mail_outbox (id, kind, ref_id) VALUES ($1, $2, $3)
		ON CONFLICT DO NOTHING`, uuid.New(), string(kind), ref)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// Replace is Enqueue for a ref whose mail now says something else. The row
// still waiting is settled as skipped, code superseded, and a new one takes
// its place. SkyNotify keeps one body a key, so a new text needs a new row:
// the old key may already have carried the old one. A worker sending the old
// row keeps its claim on it, and no other row of this kind and ref is
// claimed until that send has ended, or its lease has if SkyNotify gave no
// answer. Call it in the transaction that changes what the mail reads, so a
// row never stands for two texts.
func Replace(ctx context.Context, tx Execer, kind Kind, ref uuid.UUID) error {
	return ReplaceAfter(ctx, tx, kind, ref, 0)
}

// ReplaceAfter is Replace with the new row due wait from the database's now.
func ReplaceAfter(ctx context.Context, tx Execer, kind Kind, ref uuid.UUID, wait time.Duration) error {
	if _, err := tx.Exec(ctx, `
		UPDATE mail_outbox SET done_at = now(), outcome = 'skipped', error_code = 'superseded'
		WHERE kind = $1 AND ref_id = $2 AND done_at IS NULL`, string(kind), ref); err != nil {
		return err
	}
	added, err := EnqueueAfter(ctx, tx, kind, []uuid.UUID{ref}, wait)
	if err == nil && added != 1 {
		err = errors.New("mailoutbox: replacement not written")
	}
	return err
}

// Cancel settles the waiting row of kind for ref as skipped, code superseded,
// and answers whether there was one. A row tried before may have been sent
// and is left as it is.
func Cancel(ctx context.Context, tx Execer, kind Kind, ref uuid.UUID) (bool, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE mail_outbox SET done_at = now(), outcome = 'skipped', error_code = 'superseded'
		WHERE kind = $1 AND ref_id = $2 AND done_at IS NULL AND attempts = 0`, string(kind), ref)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// EnqueueAfter is Enqueue for each of refs in one statement, due wait from
// the database's now. It answers how many rows it wrote.
func EnqueueAfter(ctx context.Context, tx Execer, kind Kind, refs []uuid.UUID, wait time.Duration) (int64, error) {
	if len(refs) == 0 {
		return 0, nil
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO mail_outbox (id, kind, ref_id, next_attempt_at)
		SELECT gen_random_uuid(), $1, r.id, now() + make_interval(secs => $3) FROM unnest($2::uuid[]) AS r(id)
		ON CONFLICT DO NOTHING`, string(kind), refs, wait.Seconds())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// EnqueueAt is Enqueue with the row due at due instead of now. Pass a time
// read from the database, so the application's clock never moves it.
func EnqueueAt(ctx context.Context, tx Execer, kind Kind, ref uuid.UUID, due time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `
		INSERT INTO mail_outbox (id, kind, ref_id, next_attempt_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT DO NOTHING`, uuid.New(), string(kind), ref, due)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// EnqueueEach is EnqueueAt for each of refs in one statement, the row of
// refs[i] due at dues[i]. It answers how many rows it wrote.
func EnqueueEach(ctx context.Context, tx Execer, kind Kind, refs []uuid.UUID, dues []time.Time) (int64, error) {
	if len(refs) != len(dues) {
		return 0, errors.New("mailoutbox: a due for each ref")
	}
	if len(refs) == 0 {
		return 0, nil
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO mail_outbox (id, kind, ref_id, next_attempt_at)
		SELECT gen_random_uuid(), $1, r.id, r.due FROM unnest($2::uuid[], $3::timestamptz[]) AS r(id, due)
		ON CONFLICT DO NOTHING`, string(kind), refs, dues)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// Row is a claimed row.
type Row struct {
	ID           uuid.UUID
	Kind         Kind
	Ref          uuid.UUID
	Attempts     int
	FirstTriedAt time.Time
	ClaimToken   uuid.UUID
	// ClaimedAt is the database's clock at the claim: the retry window and
	// the key limit are read against it, as first_tried_at was written by
	// it, so the application's clock never shifts them.
	ClaimedAt time.Time
	// Only for a problem report's answer. The database's remaining time at
	// Claim, carried on a monotonic clock so time spent on earlier rows counts.
	answerDeadline time.Time
	// Losing a lease leaves the row for another worker. Only the answer
	// deadline above expires it.
	answerLeaseDeadline time.Time
}

// Store keeps the rows (PostgresStore).
type Store interface {
	// Claim takes up to limit due rows of kinds for lease, counting the try.
	Claim(ctx context.Context, kinds []Kind, limit int, lease time.Duration) ([]Row, error)
	// Finish settles a claimed row with outcome, or with outcome "" makes
	// it due again retryIn from the database's now. ErrLeaseLost unless it
	// is still claimed under token, ErrSuperseded when it was replaced.
	Finish(ctx context.Context, id, token uuid.UUID, outcome Outcome, code string, retryIn time.Duration) error
	// Purge deletes the rows settled longer than olderThan ago, once it has
	// settled the problem report answers, team notices and security notices
	// that can no longer go: expired is how many of those had waited too long.
	Purge(ctx context.Context, olderThan time.Duration) (expired, deleted int64, err error)
}

// Worker sends the rows of the kinds it has a Deliverer for.
type Worker struct {
	store      Store
	deliverers map[Kind]Deliverer
	kinds      []Kind
	logf       func(string, ...any)
	kick       chan struct{}

	mu       sync.Mutex
	purgedAt time.Time
}

// NewWorker sends the rows of every kind in deliverers through store. logf
// takes a line with no address, name or variable.
func NewWorker(store Store, deliverers map[Kind]Deliverer, logf func(string, ...any)) *Worker {
	w := &Worker{store: store, deliverers: map[Kind]Deliverer{}, logf: logf, kick: make(chan struct{}, 1)}
	kinds := append([]Kind{KindConsentConfirmation, KindCertificateAutoFinalized, KindProblemAnswered, KindProblemReported, KindTaskAssigned, KindTaskReviewed, KindSecurityNotice, KindGuestItemsLinked, KindAppRoleChanged, KindCertificateRevoked, KindCompetitionEntryAdded, KindCompetitionEntryRemoved, KindCompetitionResultPublished, KindClubMembershipRecorded, KindClubMembershipCancelled, KindClubMembershipRenewal}, TeamWorkKinds...)
	for _, kind := range kinds {
		if d, ok := deliverers[kind]; ok && d != nil {
			w.deliverers[kind] = d
			w.kinds = append(w.kinds, kind)
		}
	}
	if w.logf == nil {
		w.logf = func(string, ...any) {}
	}
	return w
}

// Kick asks a running worker to look for due rows now: a request that
// wrote one calls it after its commit, so the mail does not wait for the
// next tick.
func (w *Worker) Kick() {
	if w == nil {
		return
	}
	select {
	case w.kick <- struct{}{}:
	default:
	}
}

// leaseFor is how long a claim of n rows holds them: every send at its
// longest, and a minute's slack.
func leaseFor(n int) time.Duration {
	return time.Duration(max(n, 1))*SendTimeout + time.Minute
}

// Pass sends up to limit due rows and returns how many it claimed.
func (w *Worker) Pass(ctx context.Context, limit int) (int, error) {
	if len(w.kinds) == 0 {
		return 0, nil
	}
	if limit <= 0 {
		limit = Batch
	}
	rows, err := w.store.Claim(ctx, w.kinds, limit, leaseFor(limit))
	if err != nil {
		return 0, err
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			// Stopping: the rows not tried wait for their lease to run out
			// and are taken up again, under the same key.
			break
		}
		outcome, code, retryIn := w.deliver(ctx, row)
		if row.Kind == KindProblemAnswered && (outcome == leaseLost || time.Until(row.answerLeaseDeadline) <= 0) {
			continue
		}
		// The send is done; its result is written even while stopping.
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err := w.store.Finish(finishCtx, row.ID, row.ClaimToken, outcome, code, retryIn)
		cancel()
		switch {
		case err == nil:
			// Counted once settled, by the worker that settled it. A row
			// replaced during its send is not: the new one owes the mail.
			gaveUp(outcome, 1)
		case !errors.Is(err, ErrLeaseLost) && !errors.Is(err, ErrSuperseded):
			w.logf("ERROR mail outbox %s %s: not settled, it waits for its lease to run out (%s)", row.Kind, row.ID, errorClass(err))
		}
	}
	return len(rows), nil
}

// gaveUp counts n rows settled as outcome, when that is a giving up.
func gaveUp(outcome Outcome, n int) {
	switch outcome {
	case Expired:
		outbox.GaveUp(outbox.MailOutbox, outbox.Expired, n)
	case Refused:
		outbox.GaveUp(outbox.MailOutbox, outbox.Refused, n)
	}
}

// leaseLost is local to a worker. Never persist it as an outcome.
const leaseLost Outcome = "lease_lost"

// deliver sends one claimed row and says how it ends: an outcome, or ""
// and how long until it is tried again. Every time it compares is the
// database's (ClaimedAt, FirstTriedAt).
func (w *Worker) deliver(ctx context.Context, row Row) (Outcome, string, time.Duration) {
	if row.Kind == KindProblemAnswered && time.Until(row.answerLeaseDeadline) <= 0 {
		return leaseLost, "", 0
	}
	now := row.ClaimedAt
	first := row.FirstTriedAt
	if first.IsZero() {
		first = now
	}
	if now.After(first.Add(MailKeyLimit)) {
		// SkyNotify may have forgotten the key: a try could mail twice.
		w.logf("WARN mail outbox %s %s: expired before it went", row.Kind, row.ID)
		return Expired, "expired", 0
	}
	timeout := SendTimeout
	if row.Kind == KindProblemAnswered {
		timeout = min(timeout, time.Until(row.answerDeadline))
		if timeout <= 0 {
			return Expired, "expired", 0
		}
		timeout = min(timeout, time.Until(row.answerLeaseDeadline))
		if timeout <= 0 {
			return leaseLost, "", 0
		}
	}
	sendCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err := w.deliverers[row.Kind].DeliverMail(sendCtx, row.Ref, IdempotencyKey(row.Kind, row.ID))
	var refused *mail.SendError
	switch {
	case row.Kind == KindProblemAnswered && errors.Is(err, ErrLeaseLost):
		return leaseLost, "", 0
	case err == nil:
		return Sent, "", 0
	case errors.Is(err, ErrNothingToSend):
		return Skipped, "", 0
	case errors.Is(err, mail.ErrTemplateUnconfigured):
		w.logf("WARN mail outbox %s %s: not sent, the mail is not configured", row.Kind, row.ID)
		return Skipped, "mail_unconfigured", 0
	case errors.As(err, &refused) && refused.KeyReused():
		// The first request under this key went: the variables read since
		// differ (an Event renamed), and SkyNotify keeps one body a key.
		return Sent, "key_reused", 0
	case errors.As(err, &refused) && refused.Permanent():
		code := "skynotify_" + strconv.Itoa(refused.Status)
		w.logf("WARN mail outbox %s %s: SkyNotify refused it (%s)", row.Kind, row.ID, code)
		return Refused, code, 0
	}
	code := "failed"
	if errors.As(err, &refused) {
		code = NoAnswer
		if refused.Status != 0 {
			code = "skynotify_" + strconv.Itoa(refused.Status)
		}
	}
	wait := backoff(row.Attempts)
	if now.Add(wait).After(first.Add(MailRetryWindow)) {
		w.logf("WARN mail outbox %s %s: given up after %d tries (%s)", row.Kind, row.ID, row.Attempts, code)
		return Expired, code, 0
	}
	return "", code, wait
}

// backoff is the wait after the attempts-th try: 1, 2, 4 … minutes, at most
// an hour.
func backoff(attempts int) time.Duration {
	return min(time.Duration(1<<min(max(attempts-1, 0), 6))*time.Minute, time.Hour)
}

// purge deletes the rows settled longer than Retention ago, at most once
// an hour.
func (w *Worker) purge(ctx context.Context) {
	now := time.Now()
	w.mu.Lock()
	due := now.Sub(w.purgedAt) >= time.Hour
	if due {
		w.purgedAt = now
	}
	w.mu.Unlock()
	if !due {
		return
	}
	expired, _, err := w.store.Purge(ctx, Retention)
	if expired > 0 {
		gaveUp(Expired, int(expired))
		w.logf("WARN mail outbox: %d expired before they went, settled by the clean-up", expired)
	}
	if err != nil {
		w.logf("ERROR mail outbox: settled rows not purged (%s)", errorClass(err))
	}
}

// Run sends due rows every interval and whenever kicked, until ctx is
// cancelled; the channel closes once the pass in flight has returned.
func (w *Worker) Run(ctx context.Context, interval time.Duration) <-chan struct{} {
	if interval <= 0 {
		interval = DefaultInterval
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-w.kick:
			}
			for {
				n, err := w.Pass(ctx, Batch)
				// Check the hourly schedule even when the queue never drains.
				w.purge(ctx)
				if err != nil {
					w.logf("ERROR mail outbox: claim failed (%s)", errorClass(err))
					break
				}
				if n < Batch {
					break
				}
			}
		}
	}()
	return done
}

// errorClass names a failure without its text, which may quote a value.
func errorClass(err error) string {
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &pgErr):
		return "sqlstate " + pgErr.Code
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "context " + strings.TrimPrefix(fmt.Sprint(err), "context ")
	default:
		return "database"
	}
}
