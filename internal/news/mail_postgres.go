package news

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The News e-mails' rows (news_mail_outbox, migration 20261224610000).

// EmailSend is one e-mail of a News.
type EmailSend struct {
	VersionNumber int `json:"versionNumber"`
	// State is waiting, pending (to be handed to the mail service), sent,
	// failed or cancelled. A waiting one without createdAt is approved for
	// later and goes with its version; with it, its version is published and
	// the sites do not have it yet.
	State string `json:"state"`
	// Sending: a pending one that is being handed over, or whose last try got
	// no answer. It cannot be taken back now (409 news_email_sending).
	Sending  bool          `json:"sending,omitempty"`
	Audience EmailAudience `json:"audience"`
	Subject  string        `json:"subject,omitempty"`
	// Format is what was asked for; SentFormat what went.
	Format     string `json:"format"`
	SentFormat string `json:"sentFormat,omitempty"`
	// TaskID is the send in SkyNotify; Code why it failed, or why the last try
	// did; result_unknown on a sent one: core could not learn how it went.
	TaskID *uuid.UUID `json:"taskId,omitempty"`
	Code   string     `json:"code,omitempty"`
	// MaybeSent: cancelled or failed, though a try got no answer: SkyNotify
	// may have sent it.
	MaybeSent bool `json:"maybeSent,omitempty"`
	// Counts are who it went to when it was handed over; Delivery how the
	// sending went since.
	Counts    *EmailSendCounts `json:"counts,omitempty"`
	Delivery  *EmailDelivery   `json:"delivery,omitempty"`
	CreatedAt *time.Time       `json:"createdAt,omitempty"`
	DoneAt    *time.Time       `json:"doneAt,omitempty"`

	unanswered   bool
	claimedUntil *time.Time
}

// unsure: SkyNotify may have it. A try had no answer, or has none yet: it is
// under way, or its core stopped in the middle.
func (m EmailSend) unsure() bool { return m.unanswered || m.claimedUntil != nil }

// EmailSendCounts are a send's recipients: Total the audience, of whom
// AlreadyReceived had this News by an earlier send.
type EmailSendCounts struct {
	Members         int `json:"members"`
	Followers       int `json:"followers"`
	Total           int `json:"total"`
	AlreadyReceived int `json:"alreadyReceived"`
	Queued          int `json:"queued"`
	Failed          int `json:"failed"`
}

// EmailDelivery is how a send stands, as SkyNotify last said.
type EmailDelivery struct {
	// Status is SkyNotify's: sending, sent, scheduled, failed, fire_failed or
	// cancelled.
	Status string `json:"status"`
	// Waiting are the people it has yet to go to: a failed one with some is
	// still going out.
	Waiting int64 `json:"waiting"`
	Sent    int64 `json:"sent"`
	Failed  int64 `json:"failed"`
	// Undelivered came back; null while it is not known.
	Undelivered *int64 `json:"undelivered"`
	// Stopped is paused (somebody resumes it in SkyNotify), cancelled_partway or
	// cancelled_before_time; left out of a send nobody stopped. Read it before
	// Status, which may be failed for a paused one.
	Stopped string `json:"stopped,omitempty"`
	// Remaining is how many a paused one has yet to go to, or how many a
	// cancelled_partway one did not go to for that.
	Remaining *int64    `json:"remaining,omitempty"`
	CheckedAt time.Time `json:"checkedAt"`
}

// oweMails writes the e-mails of the approved versions inscribed has now (up
// to number), in the publication's own transaction: while the publication
// fails there is none, and it is written once.
func oweMails(ctx context.Context, tx pgx.Tx, newsID uuid.UUID, number int, slug string, inscribed int64, now time.Time) error {
	rows, err := tx.Query(ctx, `UPDATE news_versions SET email_due = false
		WHERE news_id = $1 AND email_due AND number <= $2 AND state IN ('live', 'superseded')
		RETURNING id, number, approved_email, self_approved, decided_by, submitted_by`, newsID, number)
	if err != nil {
		return err
	}
	type owed struct {
		id          uuid.UUID
		number      int
		email       []byte
		self        bool
		by, request *uuid.UUID
	}
	list, err := collect(rows, func(row pgx.Row) (owed, error) {
		var o owed
		return o, row.Scan(&o.id, &o.number, &o.email, &o.self, &o.by, &o.request)
	})
	if err != nil {
		return err
	}
	for _, o := range list {
		var e Email
		if err := json.Unmarshal(o.email, &e); err != nil {
			return err
		}
		audience, err := json.Marshal(e.Audience)
		if err != nil {
			return err
		}
		for _, person := range []**uuid.UUID{&o.by, &o.request} {
			if err := forgetErased(ctx, tx, person); err != nil {
				return err
			}
		}
		key := e.Audience.key()
		if _, err := tx.Exec(ctx, `INSERT INTO news_mail_outbox (id, news_id, version_id, version_number, audience_key, idempotency_key,
				audience, format, subject, preheader, slug, inscribed_version, self_approved, approved_by, requested_by, created_at,
				next_attempt_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8, $9, $10, $11, $12, $13, $14, $15, $16, $16) ON CONFLICT DO NOTHING`,
			uuid.New(), newsID, o.id, o.number, key, mailKey(newsID, o.number, key), audience, e.Format, e.Subject, e.Preheader, slug,
			inscribed, o.self, o.by, o.request, now); err != nil {
			return err
		}
	}
	return nil
}

// forgetErased empties person if their account was erased, or waits for it,
// since the version named them. An erasure under way is waited for; one that
// comes later finds the row written.
func forgetErased(ctx context.Context, tx pgx.Tx, person **uuid.UUID) error {
	if *person == nil {
		return nil
	}
	erased := false
	err := tx.QueryRow(ctx, `SELECT account_state <> 'active' FROM users WHERE id = $1 FOR SHARE`, **person).Scan(&erased)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if erased {
		*person = nil
	}
	return nil
}

// mailFree refuses an audience the News already went, or is about to go, to.
// One approved for later does not count: a newer version takes its place.
func (s *PostgresStore) mailFree(ctx context.Context, q querier, newsID uuid.UUID, a EmailAudience) error {
	if a.empty() {
		return nil
	}
	mails, err := s.mails(ctx, q, newsID)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(mails, func(m EmailSend) bool {
		return (m.State == MailWaiting && m.CreatedAt != nil || m.State == MailPending || m.State == MailSent) &&
			m.Audience.key() == a.key()
	}) {
		return errAlreadySent
	}
	return nil
}

// mails are a News's e-mails, the latest version first: its rows, and the
// approved ones that wait for their version's publication (created with it).
func (s *PostgresStore) mails(ctx context.Context, q querier, newsID uuid.UUID) ([]EmailSend, error) {
	rows, err := q.Query(ctx, `SELECT version_number, state, audience, subject, format, COALESCE(sent_format, ''), task_id,
			COALESCE(last_code, ''), counts, delivery_status, recipients, checked_at, created_at, done_at, unanswered, claimed_until
		FROM news_mail_outbox WHERE news_id = $1
		UNION ALL
		SELECT number, 'waiting', approved_email -> 'audience', COALESCE(approved_email ->> 'subject', ''), approved_email ->> 'format', '',
			NULL, '', NULL, NULL, NULL, NULL, published_at, NULL, false, NULL
		FROM news_versions WHERE news_id = $1 AND email_due AND state IN ('approved', 'live', 'superseded')
		ORDER BY 1 DESC, 13 DESC`, newsID)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row pgx.Row) (EmailSend, error) {
		var m EmailSend
		var audience, counts, recipients []byte
		var status *string
		var checked *time.Time
		if err := row.Scan(&m.VersionNumber, &m.State, &audience, &m.Subject, &m.Format, &m.SentFormat, &m.TaskID, &m.Code, &counts,
			&status, &recipients, &checked, &m.CreatedAt, &m.DoneAt, &m.unanswered, &m.claimedUntil); err != nil {
			return m, err
		}
		m.Sending = m.State == MailPending && m.unsure()
		m.MaybeSent = (m.State == MailCancelled || m.State == MailFailed) && m.unsure()
		if err := json.Unmarshal(audience, &m.Audience); err != nil {
			return m, err
		}
		if len(counts) > 0 {
			if err := json.Unmarshal(counts, &m.Counts); err != nil {
				return m, err
			}
		}
		if status != nil && checked != nil {
			m.Delivery = &EmailDelivery{}
			if err := json.Unmarshal(recipients, m.Delivery); err != nil {
				return m, err
			}
			m.Delivery.Status, m.Delivery.CheckedAt = *status, checked.UTC()
		}
		utc(&m.CreatedAt, &m.DoneAt, &m.claimedUntil)
		return m, nil
	})
}

// cancelMails takes back every e-mail of the record that has not gone, each
// with its audit row. One SkyNotify may have already says so there; the answer
// of a try under way is recorded all the same. It is not asked about again:
// before inscribed has the News off, asking could send it.
func (w *wtx) cancelMails(ev Event) error {
	type cancelled struct {
		Version
		maybeSent bool
	}
	scan := func(row pgx.Row) (cancelled, error) {
		var c cancelled
		return c, row.Scan(&c.ID, &c.Number, &c.maybeSent)
	}
	rows, err := w.tx.Query(w.ctx, `UPDATE news_versions SET email_due = false
		WHERE news_id = $1 AND email_due AND state IN ('live', 'superseded') RETURNING id, number, false`, w.n.ID)
	if err != nil {
		return err
	}
	due, err := collect(rows, scan)
	if err != nil {
		return err
	}
	if rows, err = w.tx.Query(w.ctx, `UPDATE news_mail_outbox SET state = 'cancelled', done_at = $2
		WHERE news_id = $1 AND state = 'pending' RETURNING version_id, version_number, unanswered OR claimed_until IS NOT NULL`, w.n.ID, w.now); err != nil {
		return err
	}
	pending, err := collect(rows, scan)
	if err != nil {
		return err
	}
	for _, c := range append(due, pending...) {
		if ev.Sync = nil; c.maybeSent {
			ev.Sync = map[string]any{"maybeSent": true}
		}
		if err := w.versionEvent(EventEmailCancelled, c.Version, ev); err != nil {
			return err
		}
	}
	return nil
}

// takeEmailTest writes a test's audit row unless its person asked for
// emailTests within emailTestsWindow.
func (s *PostgresStore) takeEmailTest(ctx context.Context, ev Event) (bool, error) {
	ok := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('news_email_test:' || $1::text, 0))`, ev.ActorID.String()); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM news_events WHERE actor_id = $1 AND kind = 'email_test' AND occurred_at > $2`,
			ev.ActorID, ev.OccurredAt.Add(-emailTestsWindow)).Scan(&n); err != nil {
			return err
		}
		if ok = n < emailTests; !ok {
			return nil
		}
		return insertEvent(ctx, tx, ev)
	})
	return ok, err
}

// newsMail is a claimed row.
type newsMail struct {
	id, newsID, versionID      uuid.UUID
	number, attempts           int
	key                        string
	audience                   EmailAudience
	teams                      []string
	format, subject, preheader string
	slug                       string
	inscribed                  int64
	self                       bool
	by, request                *uuid.UUID
	createdAt, lease           time.Time
}

// claimMail takes the next row to try, no other core trying it; without send,
// only one due longer than mailGiveUp ago, to be given up. ErrNotFound: none.
func (s *PostgresStore) claimMail(ctx context.Context, now time.Time, send bool) (newsMail, error) {
	m := newsMail{lease: now.Add(mailLease)}
	var audience []byte
	err := s.pool.QueryRow(ctx, `UPDATE news_mail_outbox SET claimed_until = $2, attempts = attempts + 1 WHERE id = (
			SELECT id FROM news_mail_outbox
			WHERE state = 'pending' AND (claimed_until IS NULL OR claimed_until <= $1)
			  AND (created_at <= $3 OR $4 AND next_attempt_at <= $1)
			ORDER BY next_attempt_at, id LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING id, news_id, version_id, version_number, idempotency_key, audience, team_paths, format, subject, preheader, slug,
			inscribed_version, self_approved, approved_by, requested_by, created_at, attempts`,
		now, m.lease, now.Add(-mailGiveUp), send).
		Scan(&m.id, &m.newsID, &m.versionID, &m.number, &m.key, &audience, &m.teams, &m.format, &m.subject, &m.preheader, &m.slug,
			&m.inscribed, &m.self, &m.by, &m.request, &m.createdAt, &m.attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrNotFound
	}
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal(audience, &m.audience)
}

// keepMailTeams keeps the Teams' paths read at the first try: a Team moved
// since does not change what is asked under the same key.
func (s *PostgresStore) keepMailTeams(ctx context.Context, m newsMail) error {
	_, err := s.pool.Exec(ctx, `UPDATE news_mail_outbox SET team_paths = $3 WHERE id = $1 AND claimed_until = $2`, m.id, m.lease, m.teams)
	return err
}

// mailResult is what a try ended with.
type mailResult struct {
	// state is MailSent, MailFailed, or MailPending: tried again at next.
	state  string
	next   time.Time
	status int
	code   string
	// unanswered: SkyNotify may have taken it.
	unanswered bool
	task       *uuid.UUID
	format     string
	counts     *EmailSendCounts
}

// finishMail records a try, if this core's lease still holds the row: an end
// with its audit row, a failure with YK's notice. A row cancelled while the
// try was under way only ever changes to say that it went.
func (s *PostgresStore) finishMail(ctx context.Context, m newsMail, now time.Time, r mailResult) (bool, error) {
	held := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// The record before its row, as the transitions lock them.
		var owner *uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT owner_team_group_id FROM news WHERE id = $1 FOR SHARE`, m.newsID).Scan(&owner); errors.Is(err, pgx.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
		var status *int
		if r.status != 0 {
			status = &r.status
		}
		if r.state == MailPending {
			tag, err := tx.Exec(ctx, `UPDATE news_mail_outbox SET claimed_until = NULL, next_attempt_at = $3, last_status = $4,
				last_code = NULLIF($5, ''), unanswered = unanswered OR $6 WHERE id = $1 AND claimed_until = $2`,
				m.id, m.lease, r.next, status, r.code, r.unanswered)
			held = tag.RowsAffected() == 1
			return err
		}
		counts, err := jsonOrNil(r.counts)
		if err != nil {
			return err
		}
		var check *time.Time
		from := []string{MailPending}
		if r.state == MailSent {
			at := now.Add(mailCheckFirst)
			check, from = &at, append(from, MailCancelled)
		}
		tag, err := tx.Exec(ctx, `UPDATE news_mail_outbox SET state = $3, done_at = $4, claimed_until = NULL, last_status = $5,
			last_code = NULLIF($6, ''), task_id = $7, sent_format = NULLIF($8, ''), counts = $9::jsonb, check_at = $10
			WHERE id = $1 AND claimed_until = $2 AND state = ANY($11::text[])`,
			m.id, m.lease, r.state, now, status, r.code, r.task, r.format, counts, check, from)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			// Cancelled meanwhile, and refused: this try did not send it.
			_, err := tx.Exec(ctx, `UPDATE news_mail_outbox SET claimed_until = NULL WHERE id = $1 AND claimed_until = $2`, m.id, m.lease)
			return err
		}
		held = true
		ev := Event{ID: uuid.New(), NewsID: m.newsID, OwnerTeamID: owner, VersionID: &m.versionID, VersionNumber: &m.number,
			Kind: EventEmailSent, OccurredAt: now, ActorBasis: BasisSystem, Source: SourceSystem}
		if r.state == MailSent {
			ev.Sync = map[string]any{"taskId": r.task.String()}
			if r.counts != nil {
				ev.Sync["format"], ev.Sync["total"] = r.format, r.counts.Total
			}
			return insertEvent(ctx, tx, ev)
		}
		ev.Kind, ev.Sync = EventEmailFailed, map[string]any{"code": r.code, "status": r.status}
		if err := insertNotice(ctx, tx, Notice{ID: uuid.New(), Kind: NoticeMailFailed, NewsID: m.newsID, VersionID: &m.versionID,
			VersionNumber: &m.number, Audience: AudienceApprovers, Decision: r.code, CreatedAt: now, DueAt: now}); err != nil {
			return err
		}
		return insertEvent(ctx, tx, ev)
	})
	return held, err
}

// mailCheck is a claimed send to ask about.
type mailCheck struct {
	id, task uuid.UUID
	// last is what SkyNotify last said; since is when the send was on its
	// way: handed over or, had it waited for its time or been paused, first
	// seen not to be.
	last  EmailDelivery
	since time.Time
	// pausedAt is when it was first seen paused; nil unless it is.
	pausedAt *time.Time
}

// claimMailCheck takes the send to ask about next, no other core asking.
func (s *PostgresStore) claimMailCheck(ctx context.Context, now time.Time) (mailCheck, error) {
	var m mailCheck
	var status string
	var recipients []byte
	err := s.pool.QueryRow(ctx, `UPDATE news_mail_outbox SET check_at = $2 WHERE id = (
			SELECT id FROM news_mail_outbox WHERE check_at <= $1 ORDER BY check_at, id LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING id, task_id, COALESCE(delivery_status, ''), COALESCE((recipients ->> 'since')::timestamptz, done_at),
			(recipients ->> 'pausedAt')::timestamptz, recipients`,
		now, now.Add(mailCheckEarly)).Scan(&m.id, &m.task, &status, &m.since, &m.pausedAt, &recipients)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	if err == nil && len(recipients) > 0 {
		err = json.Unmarshal(recipients, &m.last)
	}
	m.last.Status = status
	return m, err
}

// unknownCode is mailUnknown for a send that stood as d and is not asked about
// again though it has no outcome yet, else nothing.
func unknownCode(d EmailDelivery, next *time.Time) string {
	if next == nil && !d.over() {
		return mailUnknown
	}
	return ""
}

// nextMailCheck is for a check that learnt nothing: asked again at at, or no
// more.
func (s *PostgresStore) nextMailCheck(ctx context.Context, m mailCheck, at *time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE news_mail_outbox SET check_at = $2, last_code = COALESCE(NULLIF($3, ''), last_code) WHERE id = $1`,
		m.id, at, unknownCode(m.last, at))
	return err
}

// saveDelivery records how a send stands. One cancelled before its time, or
// that could not go at it, reached nobody: its row ends too, with its audit
// row, and the audience is free for a new version. reason is the code of one that
// could not go.
func (s *PostgresStore) saveDelivery(ctx context.Context, m mailCheck, d EmailDelivery, reason string, next *time.Time) error {
	raw, err := json.Marshal(struct {
		EmailDelivery
		Since    time.Time  `json:"since"`
		PausedAt *time.Time `json:"pausedAt,omitempty"`
	}{d, m.since, m.pausedAt})
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// The record before its row, as the transitions lock them.
		var owner *uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT owner_team_group_id FROM news WHERE id = (SELECT news_id FROM news_mail_outbox WHERE id = $1)
			FOR SHARE`, m.id).Scan(&owner); errors.Is(err, pgx.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE news_mail_outbox SET delivery_status = $2, recipients = $3::jsonb, checked_at = $4, check_at = $5,
			last_code = COALESCE(NULLIF($6, ''), last_code) WHERE id = $1`, m.id, d.Status, raw, d.CheckedAt, next, unknownCode(d, next)); err != nil {
			return err
		}
		state, kind, code := MailCancelled, EventEmailCancelled, ""
		switch d.Status {
		case notifyCancelled:
		case notifyFireFailed:
			state, kind, code = MailFailed, EventEmailFailed, reason
		default:
			return nil
		}
		ev := Event{ID: uuid.New(), OwnerTeamID: owner, Kind: kind, OccurredAt: d.CheckedAt, ActorBasis: BasisSystem, Source: SourceSystem,
			Sync: map[string]any{"taskId": m.task.String()}}
		err := tx.QueryRow(ctx, `UPDATE news_mail_outbox SET state = $2, last_code = COALESCE(NULLIF($3, ''), last_code), unanswered = false
			WHERE id = $1 AND state = 'sent' RETURNING news_id, version_id, version_number`, m.id, state, code).
			Scan(&ev.NewsID, &ev.VersionID, &ev.VersionNumber)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if state == MailFailed {
			ev.Sync["code"] = code
			if err := insertNotice(ctx, tx, Notice{ID: uuid.New(), Kind: NoticeMailFailed, NewsID: ev.NewsID, VersionID: ev.VersionID,
				VersionNumber: ev.VersionNumber, Audience: AudienceApprovers, Decision: code, CreatedAt: d.CheckedAt, DueAt: d.CheckedAt}); err != nil {
				return err
			}
		}
		return insertEvent(ctx, tx, ev)
	})
}
