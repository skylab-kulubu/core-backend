package outbox

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
)

var testDelays = Delays{EventUpdate: 15 * time.Minute, Attendance: 2 * time.Minute, DoorStaff: 2 * time.Minute, CoOrganizer: 2 * time.Minute}

// The one statement reads every outbox on the real schema: rows still to be
// delivered, and how long the oldest has been due, from when it first
// became due (a scheduled row is no age before its time; a row done with is
// not pending).
func TestPostgresGaugesReadEveryOutbox(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	read := postgresReader(pool, testDelays)

	empty, err := read(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(empty) != len(Outboxes) {
		t.Fatalf("%d readings for %d outboxes", len(empty), len(Outboxes))
	}
	for i, r := range empty {
		if r.Outbox != Outboxes[i].Name || r.Pending != 0 || r.OldestDue != nil {
			t.Fatalf("empty reading %+v", r)
		}
	}

	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	id := uuid.New
	// The rows name Events, Tickets and people that are not there: the
	// foreign keys and triggers are off for this transaction alone.
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
			return err
		}
		for _, s := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO team_membership_mails (id, subject_id, group_path, action, occurred_at, next_attempt_at) VALUES ($1, $2, '/UYELER/ARGE', 'added', $3, $4)`,
				[]any{id(), id(), ago(2 * time.Hour), now.Add(time.Hour)}},
			{`INSERT INTO team_membership_mails (id, subject_id, group_path, action, occurred_at, next_attempt_at) VALUES ($1, $2, '/UYELER/ARGE', 'added', $3, $3)`,
				[]any{id(), id(), ago(10 * time.Minute)}},
			{`INSERT INTO privilege_notice_mails (id, change_id, event, group_path, occurred_at, next_attempt_at) VALUES ($1, $2, 'member_added', '/ADMIN', $3, $4)`,
				[]any{id(), id(), ago(2 * time.Hour), now.Add(time.Hour)}},
			{`INSERT INTO management_term_mails (id, recipient_id, notice, occurred_at, next_attempt_at) VALUES ($1, $2, 'warning_14d', $3, $4)`,
				[]any{id(), id(), ago(2 * time.Hour), now.Add(time.Hour)}},
			// A resent mail counts from the resend; one SkyNotify took waits
			// for nothing.
			{`INSERT INTO team_invitations (id, group_id, group_path, email, inviter_id, created_at, expires_at, mail_queued_at, mail_next_attempt_at)
				VALUES ($1, $2, '/UYELER/ARGE/WEBLAB', 'a@example.test', $3, $4, $5, $6, $7)`,
				[]any{id(), id(), id(), ago(50 * time.Hour), now.Add(200 * time.Hour), ago(2 * time.Hour), now.Add(time.Hour)}},
			{`INSERT INTO team_invitations (id, group_id, group_path, email, inviter_id, created_at, expires_at, last_sent_at)
				VALUES ($1, $2, '/UYELER/ARGE/WEBLAB', 'b@example.test', $3, $4, $5, $4)`,
				[]any{id(), id(), id(), ago(50 * time.Hour), now.Add(200 * time.Hour)}},
			// A summary written at night is due in the morning.
			{`WITH review AS (INSERT INTO access_reviews (id, kind, scopes, dry_run, opens_at, closes_at, created_at) VALUES ($1, 'manual', '{admin}', false, $3, $4, $3) RETURNING id)
				INSERT INTO access_review_mails (id, review_id, notice, recipient_id, content, due_at, next_attempt_at)
				SELECT gen_random_uuid(), id, 'opened', $2::uuid, '{}'::jsonb, $3::timestamptz, $4::timestamptz FROM review
				UNION ALL SELECT gen_random_uuid(), id, 'summary', $2, '{}', $4, $4 FROM review`,
				[]any{id(), id(), ago(2 * time.Hour), now.Add(time.Hour)}},
			{`INSERT INTO access_request_mails (id, request_id, notice, occurred_at, next_attempt_at) VALUES ($1, $2, 'new', $3, $4)`,
				[]any{id(), id(), ago(2 * time.Hour), now.Add(time.Hour)}},
			{`INSERT INTO event_status_mails (id, event_id, kind, created_at, next_attempt_at) VALUES ($1, $2, 'cancelled', $3, $4)`,
				[]any{id(), id(), ago(2 * time.Hour), now.Add(time.Hour)}},
			{`INSERT INTO event_status_mails (id, event_id, kind, created_at, next_attempt_at, done_at) VALUES ($1, $2, 'cancelled', $3, $3, $4)`,
				[]any{id(), id(), ago(5 * time.Hour), ago(4 * time.Hour)}},
			{`INSERT INTO ticket_notifications (ticket_id, created_at, next_attempt_at, attempts) VALUES ($1, $2, $3, 3)`,
				[]any{id(), ago(2 * time.Hour), now.Add(time.Hour)}},
			// An Event message is due once its undo minute has elapsed.
			// A retry still counts from that instant. A cancellation is final.
			{`INSERT INTO event_messages (id, event_id, title, body, audience, created_at, due_at, next_attempt_at, status, attempts, started_at)
				VALUES ($1, $2, 'T', 'B', '{active}', $3, $4, $5, 'sending', 1, $4),
				       ($6, $2, 'T', 'B', '{active}', $7, $8, $8, 'queued', 0, NULL),
				       ($9, $2, 'T', 'B', '{active}', $3, $4, $4, 'cancelled', 0, NULL)`,
				[]any{id(), id(), ago(time.Hour), ago(59 * time.Minute), now.Add(time.Minute), id(), now, now.Add(time.Minute), id()}},
			// Gathered for UpdateNotificationWindow: due 15 minutes after.
			{`INSERT INTO event_update_notifications (id, event_id, created_at, next_attempt_at) VALUES ($1, $2, $3, $4)`,
				[]any{id(), id(), ago(2 * time.Hour), now.Add(time.Hour)}},
			{`INSERT INTO event_update_notifications (id, event_id, created_at, next_attempt_at) VALUES ($1, $2, $3, $4)`,
				[]any{id(), id(), ago(5 * time.Minute), now.Add(10 * time.Minute)}},
			// Untried, planned 30 minutes ago (queued long before); tried and
			// failed, queued 2 hours ago; done.
			{`INSERT INTO feedback_mails (id, event_id, ticket_id, created_at, next_attempt_at) VALUES ($1, $2, $3, $4, $5)`,
				[]any{id(), id(), id(), ago(5 * time.Hour), ago(30 * time.Minute)}},
			{`INSERT INTO feedback_mails (id, event_id, ticket_id, created_at, next_attempt_at, attempts) VALUES ($1, $2, $3, $4, $5, 2)`,
				[]any{id(), id(), id(), ago(2 * time.Hour), now.Add(time.Minute)}},
			{`INSERT INTO feedback_mails (id, event_id, ticket_id, created_at, next_attempt_at, done_at) VALUES ($1, $2, $3, $4, $4, $5)`,
				[]any{id(), id(), id(), ago(10 * time.Hour), ago(9 * time.Hour)}},
			// Not yet due: planned for tomorrow's reminder.
			{`INSERT INTO feedback_mails (id, event_id, ticket_id, created_at, next_attempt_at) VALUES ($1, $2, $3, $4, $5)`,
				[]any{id(), id(), id(), ago(6 * time.Hour), now.Add(20 * time.Hour)}},
			{`INSERT INTO event_reminder_mails (id, event_id, ticket_id, starts_at, created_at, next_attempt_at) VALUES ($1, $2, $3, $4, $5, $6)`,
				[]any{id(), id(), id(), now.Add(24 * time.Hour), ago(2 * time.Hour), now.Add(time.Hour)}},
			{`INSERT INTO event_reminder_mails (id, event_id, ticket_id, starts_at, created_at, next_attempt_at, done_at, outcome) VALUES ($1, $2, $3, $4, $5, $5, $6, 'sent')`,
				[]any{id(), id(), id(), now.Add(24 * time.Hour), ago(5 * time.Hour), ago(4 * time.Hour)}},
			{`INSERT INTO certificate_mails (id, certificate_id, event_id, reason, created_at, next_attempt_at, attempts) VALUES ($1, $2, $3, 'issued', $4, $5, 4)`,
				[]any{id(), id(), id(), ago(2 * time.Hour), now.Add(time.Hour)}},
			{`INSERT INTO certificate_mails (id, certificate_id, event_id, reason, status, created_at, sent_at) VALUES ($1, $2, $3, 'issued', 'sent', $4, $5)`,
				[]any{id(), id(), id(), ago(5 * time.Hour), ago(4 * time.Hour)}},
			{`INSERT INTO certificate_mails (id, certificate_id, event_id, reason, status, created_at) VALUES ($1, $2, $3, 'issued', 'failed', $4)`,
				[]any{id(), id(), id(), ago(6 * time.Hour)}},
			// Due AttendanceMailDelay after it was queued.
			{`INSERT INTO attendance_mails (id, kind, ticket_id, event_id, entry_date, created_at, next_attempt_at) VALUES ($1, 'welcome', $2, $3, '2026-12-04', $4, $5)`,
				[]any{id(), id(), id(), ago(2 * time.Hour), now.Add(time.Hour)}},
			{`INSERT INTO attendance_mails (id, kind, ticket_id, event_id, entry_date, created_at, next_attempt_at, done_at, outcome) VALUES ($1, 'welcome', $2, $3, '2026-12-03', $4, $4, $5, 'sent')`,
				[]any{id(), id(), id(), ago(30 * time.Hour), ago(29 * time.Hour)}},
			// Waited three days for its draft Event, untried, looked at again
			// an hour ago; failed twice, queued two hours ago.
			{`INSERT INTO door_staff_notifications (id, event_id, user_id, created_at, next_attempt_at) VALUES ($1, $2, $3, $4, $5)`,
				[]any{id(), id(), id(), ago(72 * time.Hour), ago(time.Hour)}},
			{`INSERT INTO door_staff_notifications (id, event_id, user_id, created_at, next_attempt_at, attempts) VALUES ($1, $2, $3, $4, $5, 2)`,
				[]any{id(), id(), id(), ago(2 * time.Hour), now.Add(time.Minute)}},
			{`INSERT INTO co_organizer_notifications (id, event_id, kind, user_id, created_at, next_attempt_at) VALUES ($1, $2, 'added', $3, $4, $5)`,
				[]any{id(), id(), id(), ago(2 * time.Hour), now.Add(time.Hour)}},
			// Never failed, due two hours ago (written ten hours ago for
			// later); failed first an hour ago; done.
			{`INSERT INTO news_publications (id, news_id, op, reason, version_id, created_at, next_attempt_at) VALUES ($1, $2, 'upsert', 'media_ready', $3, $4, $5)`,
				[]any{id(), id(), id(), ago(10 * time.Hour), ago(2 * time.Hour)}},
			{`INSERT INTO news_publications (id, news_id, op, reason, version_id, created_at, next_attempt_at, attempts, first_failed_at) VALUES ($1, $2, 'upsert', 'published', $3, $4, $5, 3, $6)`,
				[]any{id(), id(), id(), ago(10 * time.Hour), now.Add(time.Minute), ago(time.Hour)}},
			{`INSERT INTO news_publications (id, news_id, op, reason, version_id, created_at, next_attempt_at, state, outcome, done_at) VALUES ($1, $2, 'upsert', 'published', $3, $4, $4, 'done', 'written', $5)`,
				[]any{id(), id(), id(), ago(20 * time.Hour), ago(19 * time.Hour)}},
			{`INSERT INTO news_publications (id, news_id, op, reason, version_id, created_at, next_attempt_at, state, outcome, done_at) VALUES ($1, $2, 'upsert', 'published', $3, $4, $4, 'stopped', 'stopped', $5)`,
				[]any{id(), id(), id(), ago(20 * time.Hour), ago(19 * time.Hour)}},
			{`INSERT INTO news_notices (id, kind, news_id, audience, created_at, due_at) VALUES ($1, 'reminder', $2, 'approvers', $3, $4)`,
				[]any{id(), id(), ago(3 * time.Hour), ago(2 * time.Hour)}},
			{`INSERT INTO news_notices (id, kind, news_id, audience, created_at, due_at) VALUES ($1, 'reminder', $2, 'approvers', $3, $4)`,
				[]any{id(), id(), ago(3 * time.Hour), now.Add(time.Hour)}},
			{`INSERT INTO news_notices (id, kind, news_id, audience, created_at, due_at, done_at, outcome) VALUES ($1, 'reminder', $2, 'approvers', $3, $3, $4, 'failed')`,
				[]any{id(), id(), ago(30 * time.Hour), ago(6 * time.Hour)}},
			// A News e-mail waits since it was due, tried again later; one sent.
			{`WITH n AS (INSERT INTO news (id, kind, created_at, updated_at) VALUES ($2, 'haber', now(), now()) RETURNING id)
				INSERT INTO news_mail_outbox (id, news_id, version_id, version_number, audience_key, idempotency_key, audience, format, slug,
				inscribed_version, created_at, next_attempt_at, attempts) SELECT $1::uuid, n.id, $1::uuid, 1, 'members', 'a', '{"all":true}', 'full', 'a', 1, $3::timestamptz, $4::timestamptz, 3 FROM n`,
				[]any{id(), id(), ago(2 * time.Hour), now.Add(time.Minute)}},
			{`WITH n AS (INSERT INTO news (id, kind, created_at, updated_at) VALUES ($2, 'haber', now(), now()) RETURNING id)
				INSERT INTO news_mail_outbox (id, news_id, version_id, version_number, audience_key, idempotency_key, audience, format, slug,
				inscribed_version, created_at, next_attempt_at, state, done_at, task_id) SELECT $1::uuid, n.id, $1::uuid, 1, 'members', 'b', '{"all":true}', 'full', 'a', 1, $3::timestamptz, $3::timestamptz, 'sent', $4::timestamptz, $1::uuid FROM n`,
				[]any{id(), id(), ago(20 * time.Hour), ago(19 * time.Hour)}},
			{`INSERT INTO news_revalidations (id, news_id, surface, slug, kind, event, created_at, next_attempt_at, attempts) VALUES ($1, $2, 'ana-site', 'a', 'haber', 'published', $3, $4, 2)`,
				[]any{id(), id(), ago(2 * time.Hour), now.Add(time.Minute)}},
			{`INSERT INTO media_cdn_purges (url, queued_at, next_attempt_at, attempts) VALUES ('https://cdn.example/a.webp', $1, $2, 5)`,
				[]any{ago(2 * time.Hour), now.Add(time.Hour)}},
			// A mail waiting since it was written (retried); one sent.
			{`INSERT INTO mail_outbox (id, kind, ref_id, created_at, next_attempt_at, attempts) VALUES ($1, 'consent_confirmation', $2, $3, $4, 2)`,
				[]any{id(), id(), ago(2 * time.Hour), now.Add(time.Minute)}},
			{`INSERT INTO mail_outbox (id, kind, ref_id, created_at, next_attempt_at, done_at, outcome) VALUES ($1, 'certificate_auto_finalized', $2, $3, $3, $4, 'sent')`,
				[]any{id(), id(), ago(20 * time.Hour), ago(19 * time.Hour)}},
			// A team notice whose first report came three hours ago, due in
			// half an hour, is not late; one first tried an hour ago after
			// waiting since five hours ago is an hour late.
			{`INSERT INTO mail_outbox (id, kind, ref_id, created_at, next_attempt_at) VALUES ($1, 'problem_reported', $2, $3, $4)`,
				[]any{id(), id(), ago(3 * time.Hour), now.Add(30 * time.Minute)}},
			{`INSERT INTO mail_outbox (id, kind, ref_id, created_at, next_attempt_at, attempts, first_tried_at) VALUES ($1, 'problem_reported', $2, $3, $4, 1, $5)`,
				[]any{id(), id(), ago(5 * time.Hour), now.Add(time.Minute), ago(time.Hour)}},
			// A task's notice waits its two minutes: written long ago or
			// not, it is late only from when it was due.
			{`INSERT INTO mail_outbox (id, kind, ref_id, created_at, next_attempt_at) VALUES ($1, 'task_assigned', $2, $3, $4)`,
				[]any{id(), id(), ago(4 * time.Hour), now.Add(time.Minute)}},
			{`INSERT INTO mail_outbox (id, kind, ref_id, created_at, next_attempt_at) VALUES ($1, 'task_reviewed', $2, $3, $4)`,
				[]any{id(), id(), ago(4 * time.Hour), now.Add(time.Minute)}},
			{`INSERT INTO mail_outbox (id, kind, ref_id, created_at, next_attempt_at) VALUES ($1, 'guest_items_linked', $2, $3, $4)`,
				[]any{id(), id(), ago(4 * time.Hour), now.Add(time.Minute)}},
			{`INSERT INTO users (id, email, welcome_tried_at) VALUES ($1, 'tried@example.com', $2)`,
				[]any{id(), ago(2 * time.Hour)}},
			{`INSERT INTO users (id, email, welcome_tried_at, welcome_sent_at) VALUES ($1, 'sent@example.com', NULL, $2)`,
				[]any{id(), ago(time.Hour)}},
			{`INSERT INTO users (id, email) VALUES ($1, 'untried@example.com')`,
				[]any{id()}},
			// core's events: a row waiting since it was written, put off
			// after failures; a mark first made two hours ago, due later.
			{`INSERT INTO core_event_outbox (id, type, body, created_at, next_attempt_at, attempts) VALUES ($1, 'core.member.left', '\x7b7d', $2, $3, 4)`,
				[]any{id(), ago(2 * time.Hour), now.Add(time.Minute)}},
			{`INSERT INTO member_state_checks (sub, created_at, requested_at, due_at, attempts) VALUES ($1, $2, $3, $4, 3)`,
				[]any{id(), ago(2 * time.Hour), ago(time.Minute), now.Add(time.Minute)}},
		} {
			if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
				return &insertError{sql: s.sql, err: err}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := read(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		pending int64
		age     time.Duration
	}{
		TeamMembershipMails:      {2, 2 * time.Hour},
		PrivilegeNoticeMails:     {1, 2 * time.Hour},
		ManagementTermMails:      {1, 2 * time.Hour},
		TeamInvitations:          {1, 2 * time.Hour},
		AccessRequestMails:       {1, 2 * time.Hour},
		AccessReviewMails:        {2, 2 * time.Hour},
		EventStatusMails:         {1, 2 * time.Hour},
		TicketNotifications:      {1, 2 * time.Hour},
		EventUpdateNotifications: {2, 2*time.Hour - 15*time.Minute},
		EventMessages:            {2, 59 * time.Minute},
		FeedbackMails:            {3, 2 * time.Hour},
		EventReminderMails:       {1, 2 * time.Hour},
		CertificateMails:         {1, 2 * time.Hour},
		AttendanceMails:          {1, 2*time.Hour - 2*time.Minute},
		DoorStaffNotifications:   {2, 2*time.Hour - 2*time.Minute},
		CoOrganizerNotifications: {1, 2*time.Hour - 2*time.Minute},
		NewsPublications:         {2, 2 * time.Hour},
		NewsNotices:              {2, 2 * time.Hour},
		NewsMailOutbox:           {1, 2 * time.Hour},
		NewsRevalidations:        {1, 2 * time.Hour},
		MediaCDNPurges:           {1, 2 * time.Hour},
		MailOutbox:               {6, 2 * time.Hour},
		UserWelcomes:             {1, 2 * time.Hour},
		CoreEventOutbox:          {1, 2 * time.Hour},
		MemberStateChecks:        {1, 2 * time.Hour},
	}
	if len(got) != len(want) {
		t.Fatalf("readings %+v", got)
	}
	for _, r := range got {
		w := want[r.Outbox]
		if r.Pending != w.pending || r.OldestDue == nil || now.Sub(*r.OldestDue) != w.age {
			var due string
			if r.OldestDue != nil {
				due = now.Sub(*r.OldestDue).String()
			}
			t.Errorf("%s: pending %d oldest %s, want %d %s", r.Outbox, r.Pending, due, w.pending, w.age)
		}
	}

	// Through the gauges, as /v1/metrics shows them.
	g := newGauges(read, newCounters())
	g.now = func() time.Time { return now }
	if err := g.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if text := g.Prometheus(); !strings.Contains(text, `skylab_outbox_oldest_pending_seconds{outbox="attendance_mails"} 7080`+"\n") ||
		!strings.Contains(text, `skylab_outbox_pending{outbox="feedback_mails"} 3`+"\n") {
		t.Fatalf("metrics:\n%s", text)
	}
}

type insertError struct {
	sql string
	err error
}

func (e *insertError) Error() string { return e.sql + ": " + e.err.Error() }
