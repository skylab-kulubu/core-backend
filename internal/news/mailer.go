package news

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The News e-mails' sending (docs/news-workflow.md "E-mail"). A row is written
// as inscribed takes the approved version (oweMails) and sent here, once.

// The states of an e-mail (EmailSend.State).
const (
	// MailWaiting: approved, its version not at inscribed yet (no row).
	MailWaiting   = "waiting"
	MailPending   = "pending"
	MailSent      = "sent"
	MailFailed    = "failed"
	MailCancelled = "cancelled"
)

// The sending's bounds.
const (
	// MailInterval is how often the due e-mails are looked for.
	MailInterval = 15 * time.Second
	mailLease    = 2 * time.Minute
	// mailBudget bounds one try, within its lease.
	mailBudget = 90 * time.Second
	// mailGiveUp: a mail not taken this long after it was due is old news.
	mailGiveUp = 24 * time.Hour
	mailBatch  = 100
	// How SkyNotify's sending goes is asked every few minutes the first day,
	// then hourly for a week; one that ended is asked for an hour more, while
	// mails may still come back. One that waits for its time there is asked
	// hourly, and all this counts from when it no longer does.
	mailCheckFirst  = time.Minute
	mailCheckEarly  = 5 * time.Minute
	mailCheckLate   = time.Hour
	mailCheckFor    = 7 * 24 * time.Hour
	mailCheckSettle = time.Hour
	mailCheckBudget = 20 * time.Second
	// mailPausedFor is how long a send paused there is asked about, hourly: one
	// paused this long is as good as forgotten.
	mailPausedFor = 90 * 24 * time.Hour
)

// The codes of a mail core itself gave up (SkyNotify's are its own).
const (
	mailExpired  = "expired"
	mailTeamGone = "team_gone"
	// mailUnknown is a mail SkyNotify took, whose outcome core gave up asking
	// for. It may well have gone: it stays MailSent, its audience taken.
	mailUnknown = "result_unknown"
)

// SkyNotify's statuses of a send core acts on.
const (
	notifyScheduled  = "scheduled"
	notifyFireFailed = "fire_failed"
	notifyCancelled  = "cancelled"
)

// How SkyNotify says a send was stopped (EmailDelivery.Stopped).
const (
	notifyPaused          = "paused"
	notifyCancelledPartly = "cancelled_partway"
	notifyCancelledBefore = "cancelled_before_time"
)

// SkyNotify's 409s that do not refuse the mail.
const (
	notifyCancelFinishing = "news_send.cancel_finishing"
	notifyAlreadySent     = "news_send.already_sent"
)

// MailReport is what one pass did.
type MailReport struct{ Sent, Retried, Failed, Checked int }

func (r MailReport) String() string {
	return fmt.Sprintf("%d sent, %d tried again, %d given up", r.Sent, r.Retried, r.Failed)
}

// MailPass hands the due e-mails to SkyNotify and asks how those gone stand.
// Two cores may run it at once. With e-mails off (NEWS_MAIL) it only gives up
// what has waited a day: while one deployment replaces another, the core that
// does not send yet leaves the rest to the one that does.
func (s *Service) MailPass(ctx context.Context) (MailReport, error) {
	var report MailReport
	if !s.Enabled() {
		return report, nil
	}
	var errs []error
	for i := 0; i < mailBatch && ctx.Err() == nil; i++ {
		now := s.now().UTC().Truncate(time.Microsecond)
		m, err := s.store.claimMail(ctx, now, s.mail != nil)
		if errors.Is(err, ErrNotFound) {
			break
		}
		if err != nil {
			errs = append(errs, err)
			break
		}
		r := mailResult{state: MailFailed, code: mailExpired}
		if now.Sub(m.createdAt) < mailGiveUp {
			tryCtx, cancel := context.WithTimeout(ctx, mailBudget)
			r = s.tryMail(tryCtx, m)
			cancel()
			if ctx.Err() != nil && r.state == MailPending {
				// Stopping: the lease runs out and the mail goes again, under its key.
				break
			}
		}
		now = s.now().UTC().Truncate(time.Microsecond)
		if r.state == MailPending {
			r.next = now.Add(retryAfter(m.attempts))
		}
		// An answer is recorded though the core stops.
		held, err := s.store.finishMail(context.WithoutCancel(ctx), m, now, r)
		if err != nil {
			errs = append(errs, fmt.Errorf("mail of %s: %w", m.newsID, err))
			continue
		}
		if !held {
			continue
		}
		switch r.state {
		case MailSent:
			report.Sent++
		case MailPending:
			report.Retried++
			s.logf("news mail: %s version %d not taken (%d %s), tried again", m.newsID, m.number, r.status, r.code)
		case MailFailed:
			report.Failed++
			reason := outbox.Refused
			if r.code == mailExpired {
				reason = outbox.Expired
			}
			outbox.GaveUp(outbox.NewsMailOutbox, reason, 1)
			s.logf("news mail: %s version %d given up (%d %s)", m.newsID, m.number, r.status, r.code)
		}
	}
	if s.mail != nil && ctx.Err() == nil {
		if err := s.checkMails(ctx, &report); err != nil {
			errs = append(errs, err)
		}
	}
	return report, errors.Join(errs...)
}

// tryMail makes one try of m. The body is the same on every try but for the
// people, whose accounts may be erased meanwhile: SkyNotify does not compare
// them.
func (s *Service) tryMail(ctx context.Context, m newsMail) mailResult {
	again := func(code string, err error) mailResult {
		s.logf("news mail: %s: %v", m.newsID, err)
		return mailResult{state: MailPending, code: code}
	}
	audience := mail.NewsSendAudience{Type: "members"}
	switch {
	case m.audience.All:
	case m.audience.YearMembers:
		// SkyNotify asks core for this year's members: once it is over they
		// are nobody, and the mail is given up.
		audience = mail.NewsSendAudience{Type: "year_members", SeasonID: m.audience.SeasonID}
	default:
		if len(m.teams) == 0 {
			c := s.callerOf(systemPrincipal)
			for _, id := range m.audience.TeamIDs {
				g, found, err := c.team(ctx, id)
				if err != nil {
					return again("directory_unavailable", err)
				}
				if !found {
					return mailResult{state: MailFailed, code: mailTeamGone}
				}
				m.teams = append(m.teams, g.Path)
			}
			if err := s.store.keepMailTeams(ctx, m); err != nil {
				return again("database", err)
			}
		}
		audience = mail.NewsSendAudience{Type: "teams", Teams: m.teams}
	}
	// SkyNotify wants an approver: one whose account was erased is nobody.
	by := user.DeletedSubject
	if m.by != nil {
		by = *m.by
	}
	sent, err := s.mail.Mailer.SendNews(ctx, m.key, mail.NewsSend{Slug: m.slug, Audience: audience, Format: m.format, Subject: m.subject,
		Preheader: m.preheader, CommercialContentAbsent: true, ExpectedVersion: m.inscribed, ApprovedIn: "core", ApprovedBy: by,
		RequestedBy: m.request, SelfApproved: m.self})
	if err == nil {
		return mailResult{state: MailSent, task: &sent.ID, format: sent.Format, counts: &EmailSendCounts{Members: sent.Counts.Members,
			Followers: sent.Counts.Followers, Total: sent.Counts.Total, AlreadyReceived: sent.Counts.AlreadyReceived,
			Queued: sent.Queued, Failed: sent.Failed}}
	}
	var refused *mail.NewsSendError
	if !errors.As(err, &refused) {
		return again("not_configured", err)
	}
	return resultOf(refused)
}

// resultOf is what SkyNotify's refusal makes of a mail.
func resultOf(refused *mail.NewsSendError) mailResult {
	r := mailResult{state: MailPending, status: refused.Status, code: refused.Code}
	switch {
	case refused.Code == notifyAlreadySent && refused.TaskID != nil:
		// This audience has it: by an earlier try whose answer was lost, or by a
		// send made in SkyNotify itself.
		r.state, r.task = MailSent, refused.TaskID
	case refused.Status == 0, refused.Status >= 500 && refused.Code == "":
		// No answer, or a proxy's: SkyNotify may have taken it.
		r.unanswered = true
	case refused.Status >= 500, refused.Code == notifyCancelFinishing,
		// Not allowed or not there yet: the settings are mended, not the mail.
		slices.Contains([]int{401, 403, 404, 405, 408, 425, 429}, refused.Status):
	default:
		if r.state = MailFailed; r.code == "" {
			r.code = "refused"
		}
	}
	return r
}

// fireErrors are why a scheduled send could not go out, as SkyNotify names it
// (fire_error of GET /v1/news_sends/{id}).
var fireErrors = []string{"sender_not_allowed", "audience_unavailable", "audience_empty", "template_unavailable", "content_invalid",
	"content_gone", "category_unknown", "account_erased", "restored", "too_late", "record_archived", "membership_year_over", "not_enabled",
	"keycloak_unavailable", "preference_unavailable", "record_unavailable", "internal_error"}

// fireCode is the code of a send that could not go out: SkyNotify's reason, or
// fire_failed for none and for one core does not know.
func fireCode(reason *string) string {
	if reason != nil && slices.Contains(fireErrors, *reason) {
		return *reason
	}
	return notifyFireFailed
}

// sendOver reports whether a send of SkyNotify's status has its outcome.
func sendOver(status string) bool {
	return slices.Contains([]string{"sent", "failed", notifyCancelled, notifyFireFailed}, status)
}

// over reports whether d is a send's outcome. A paused one's is not, whatever
// its status: SkyNotify pauses by itself one too many of whose mails fail, and
// that one reads failed. Nor is a failed one's that still has people to go to,
// which one lasting failure makes of it, or a cancelled_partway one's whose
// last mails are under way: who is left out is not known yet.
func (d EmailDelivery) over() bool {
	if d.Stopped == notifyPaused || d.Waiting > 0 && (d.Status == "failed" || d.Stopped == notifyCancelledPartly) {
		return false
	}
	return sendOver(d.Status)
}

// nextMailCheck is when m, which stands as d now, is asked about again; nil: no more.
// One that waits for its time is asked about right after at, if SkyNotify says
// it, and every few minutes while it is late.
func nextMailCheck(m mailCheck, now time.Time, d EmailDelivery, at *time.Time) *time.Time {
	age := now.Sub(m.since)
	if m.pausedAt != nil {
		if now.Sub(*m.pausedAt) >= mailPausedFor {
			return nil
		}
		next := now.Add(mailCheckLate)
		return &next
	}
	if d.Status == notifyScheduled {
		next := now.Add(mailCheckLate)
		if at != nil {
			if due := at.Add(mailCheckFirst); !due.After(now) {
				next = now.Add(mailCheckEarly)
			} else if due.Before(next) {
				next = due
			}
		}
		return &next
	}
	if age >= mailCheckFor || d.over() && age >= mailCheckSettle {
		return nil
	}
	next := now.Add(mailCheckEarly)
	if age >= 24*time.Hour {
		next = now.Add(mailCheckLate)
	}
	return &next
}

// checkMails reads how the e-mails gone stand.
func (s *Service) checkMails(ctx context.Context, report *MailReport) error {
	for i := 0; i < mailBatch && ctx.Err() == nil; i++ {
		now := s.now().UTC().Truncate(time.Microsecond)
		m, err := s.store.claimMailCheck(ctx, now)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		readCtx, cancel := context.WithTimeout(ctx, mailCheckBudget)
		got, err := s.mail.Mailer.NewsSendStatus(readCtx, m.task)
		cancel()
		var refused *mail.NewsSendError
		if errors.As(err, &refused) && refused.Status == 404 {
			// A send that is not core's own: there is nothing to learn.
			if err := s.store.nextMailCheck(ctx, m, nil); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			// SkyNotify does not answer now: the others wait too.
			return s.store.nextMailCheck(ctx, m, nextMailCheck(mailCheck{since: m.since}, now, EmailDelivery{}, nil))
		}
		d := EmailDelivery{Status: got.Status, Waiting: got.Recipients.Pending + got.Recipients.Processing, Sent: got.Recipients.Sent,
			Failed: got.Recipients.Failed, Undelivered: got.Recipients.Undelivered, CheckedAt: now}
		if got.Stopped != nil && slices.Contains([]string{notifyPaused, notifyCancelledPartly, notifyCancelledBefore}, *got.Stopped) {
			d.Stopped, d.Remaining = *got.Stopped, got.Remaining
		}
		paused := d.Stopped == notifyPaused
		if m.last.Status == notifyScheduled || got.Status == notifyScheduled || m.pausedAt != nil || paused {
			// It waited for its time, or was paused, at the last answer, or is.
			m.since = now
		}
		if !paused {
			m.pausedAt = nil
		} else if m.pausedAt == nil {
			m.pausedAt = &now
		}
		if err := s.store.saveDelivery(ctx, m, d, fireCode(got.FireError), nextMailCheck(m, now, d, got.ScheduledAt)); err != nil {
			return err
		}
		report.Checked++
	}
	return ctx.Err()
}

// RunMailer runs MailPass every MailInterval until ctx is cancelled; the
// channel closes once it has stopped. With the workflow off it does nothing.
func (s *Service) RunMailer(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		if !s.Enabled() {
			return
		}
		ticker := time.NewTicker(MailInterval)
		defer ticker.Stop()
		for {
			report, err := s.MailPass(ctx)
			if err != nil && ctx.Err() == nil {
				s.logf("news mail: %v", err)
			}
			if report.Sent+report.Retried+report.Failed > 0 {
				s.logf("news mail: %s", report)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}
