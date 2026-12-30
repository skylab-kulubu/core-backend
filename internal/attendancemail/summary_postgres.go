package attendancemail

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Plan is what one planning did.
type Plan struct {
	// Days and Rows are the days planned and the rows queued.
	Days, Rows int
	// Failed are the days that could not be planned, one error each; a later
	// planning tries them again.
	Failed []error
	// On is false, and nothing planned, while no one said since when the
	// summary is on.
	On bool
}

// planLock is the advisory lock a pass takes while it plans the days'
// summaries: one replica plans at a time, another one skips.
const planLock = 2750961834407719263

// sessionEndsSQL is the end of a Session (s, on day d of Event e): its end
// time, else its day's end, else its Event's, as the feedback mail and the
// automatic finalization read it.
const sessionEndsSQL = `COALESCE(s.end_time, d.end_date, e.end_date, e.start_date + interval '24 hours')`

// SummaryOn records that the summary is on since now, unless it says so
// already.
func (q *PostgresQueue) SummaryOn(ctx context.Context, now time.Time) error {
	_, err := q.pool.Exec(ctx, `INSERT INTO attendance_summary_since (since) VALUES ($1) ON CONFLICT (only_row) DO NOTHING`, now)
	return err
}

// SummaryOff forgets since when it was on.
func (q *PostgresQueue) SummaryOff(ctx context.Context) error {
	_, err := q.pool.Exec(ctx, `DELETE FROM attendance_summary_since`)
	return err
}

// PlanSummaries queues the summaries of the days that are over: the last
// live Session ended delay ago or earlier, within SummaryWindow, the Event
// published and current with its switch on, and the summary already on when
// the day was due. The day is recorded with its rows, in one transaction
// under planLock, so it is planned once. A day that fails is undone alone:
// the others are planned all the same.
//
// A day planned and then put off (a live Session of it ends after now) is
// forgotten first: it is planned again once it is over. Whoever was told
// already is not told again; a row the worker dropped meanwhile is queued
// again.
func (q *PostgresQueue) PlanSummaries(ctx context.Context, now time.Time, delay time.Duration) (Plan, error) {
	plan := Plan{On: true}
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return plan, err
	}
	defer tx.Rollback(ctx)
	var locked bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, int64(planLock)).Scan(&locked); err != nil || !locked {
		return plan, err
	}
	var since time.Time
	err = tx.QueryRow(ctx, `SELECT since FROM attendance_summary_since`).Scan(&since)
	if errors.Is(err, pgx.ErrNoRows) {
		return Plan{}, nil
	}
	if err != nil {
		return plan, err
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM attendance_summary_days p
		WHERE p.planned_at > $2 AND EXISTS (
			SELECT 1 FROM event_days d
			JOIN events e ON e.id = d.event_id
			JOIN sessions s ON s.event_day_id = d.id AND s.archived_at IS NULL AND NOT s.cancelled
			WHERE d.id = p.event_day_id AND d.archived_at IS NULL AND `+sessionEndsSQL+` > $1)`, now, now.Add(-Keep)); err != nil {
		return plan, err
	}
	rows, err := tx.Query(ctx, `
		WITH ends AS (
			SELECT d.id, d.event_id, max(`+sessionEndsSQL+`) AS ends_at, COALESCE(d.start_date, min(s.start_time)) AS starts_at
			FROM events e
			JOIN event_days d ON d.event_id = e.id AND d.archived_at IS NULL
			JOIN sessions s ON s.event_day_id = d.id AND s.archived_at IS NULL AND NOT s.cancelled
			WHERE e.archived_at IS NULL AND e.status = 'published' AND e.attendance_summary_mail
			  AND NOT EXISTS (SELECT 1 FROM attendance_summary_days p WHERE p.event_day_id = d.id)
			GROUP BY d.id
			HAVING bool_and(`+sessionEndsSQL+` IS NOT NULL)
		)
		SELECT id, event_id, (COALESCE(starts_at, ends_at) AT TIME ZONE '`+timeZone+`')::date::text
		FROM ends
		WHERE ends_at + $2::float8 * interval '1 second' <= $1
		  AND ends_at + $2::float8 * interval '1 second' > $3
		  AND ends_at > $4
		ORDER BY ends_at, id`, now, delay.Seconds(), since, now.Add(-SummaryWindow))
	if err != nil {
		return plan, err
	}
	due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (dueDay, error) {
		var d dueDay
		return d, row.Scan(&d.id, &d.eventID, &d.date)
	})
	if err != nil {
		return plan, err
	}
	for _, day := range due {
		var rows int
		err := pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) (err error) {
			rows, err = planDay(ctx, tx, day, now)
			return err
		})
		if err != nil {
			if ctx.Err() != nil {
				return Plan{On: true}, ctx.Err()
			}
			plan.Failed = append(plan.Failed, fmt.Errorf("day %s: %w", day.id, err))
			continue
		}
		plan.Days++
		plan.Rows += rows
	}
	if err := tx.Commit(ctx); err != nil {
		return Plan{On: true}, err
	}
	return plan, nil
}

// dueDay is an EventDay to plan, with the Istanbul day its mails name.
type dueDay struct {
	id, eventID uuid.UUID
	date        string
}

// planDay records day and queues its rows.
func planDay(ctx context.Context, tx pgx.Tx, day dueDay, now time.Time) (int, error) {
	if _, err := tx.Exec(ctx, `INSERT INTO attendance_summary_days (event_day_id, planned_at) VALUES ($1, $2)`, day.id, now); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `
		WITH addressed AS (
			SELECT t.id, t.created_at, t.status, COALESCE(
				NULLIF(lower(btrim(CASE WHEN t.ticket_type = 'GUEST' THEN t.guest_email ELSE u.email END)), ''),
				t.id::text) AS address
			FROM tickets t LEFT JOIN users u ON u.id = t.owner_id
			WHERE t.event_id = $2
		), led AS (
			SELECT id, status, first_value(id) OVER (PARTITION BY address ORDER BY created_at, id) AS lead FROM addressed
		)
		INSERT INTO attendance_mails (id, kind, ticket_id, event_id, entry_date, event_day_id, lead_ticket_id, created_at, next_attempt_at)
		SELECT gen_random_uuid(), 'summary', led.id, $2, $3::date, $1, led.lead, $4, $4
		FROM led
		WHERE led.status = 'active' AND EXISTS (
			SELECT 1 FROM ticket_checkins c
			JOIN sessions s ON s.id = c.session_id AND s.event_day_id = $1 AND s.archived_at IS NULL AND NOT s.cancelled
			WHERE c.ticket_id = led.id)
		ON CONFLICT (event_day_id, ticket_id) WHERE kind = 'summary' DO UPDATE SET
			done_at = NULL, outcome = NULL, attempts = 0, claimed_at = NULL, attempted_at = NULL,
			entry_date = EXCLUDED.entry_date, lead_ticket_id = EXCLUDED.lead_ticket_id,
			created_at = EXCLUDED.created_at, next_attempt_at = EXCLUDED.next_attempt_at
		WHERE attendance_mails.outcome = 'dropped'`, day.id, day.eventID, day.date, now)
	return int(tag.RowsAffected()), err
}

// SummaryState reports whether a summary of the day went to the claimed
// one's address already ('uncertain' is an older release's row that may have
// gone), and whether the Event's attendance is closed.
func (q *PostgresQueue) SummaryState(ctx context.Context, claimed Mail) (told, closed bool, err error) {
	err = q.pool.QueryRow(ctx, `
		SELECT EXISTS (
				SELECT 1 FROM attendance_mails
				WHERE kind = 'summary' AND event_day_id = $1 AND lead_ticket_id = $2 AND id <> $3
				  AND outcome IN ('sent', 'uncertain')),
			EXISTS (SELECT 1 FROM certificate_event_state WHERE event_id = $4)`,
		claimed.EventDayID, claimed.LeadTicketID, claimed.ID, claimed.EventID).Scan(&told, &closed)
	return told, closed, err
}

// SummaryRows are the open rows that go with the claimed summary.
func (q *PostgresQueue) SummaryRows(ctx context.Context, claimed Mail, now time.Time) ([]Mail, error) {
	rows, err := q.pool.Query(ctx, `
		WITH summaries AS (
			SELECT id, ticket_id FROM attendance_mails
			WHERE kind = 'summary' AND event_day_id = $2 AND lead_ticket_id = $3 AND done_at IS NULL
		)
		SELECT `+mailCols+`
		FROM attendance_mails
		WHERE done_at IS NULL AND id <> $1 AND (claimed_at IS NULL OR next_attempt_at <= $4)
		  AND (id IN (SELECT id FROM summaries)
			OR (kind = 'recorded' AND ticket_id IN (SELECT ticket_id FROM summaries)
				AND session_id IN (SELECT id FROM sessions WHERE event_day_id = $2)))
		ORDER BY (kind = 'summary') DESC, created_at, id`, claimed.ID, claimed.EventDayID, claimed.LeadTicketID, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Mail, error) { return scanMail(row) })
}

// Release gives the claimed row back untried, due at at.
func (q *PostgresQueue) Release(ctx context.Context, claimed Mail, at time.Time) error {
	_, err := q.pool.Exec(ctx, `
		UPDATE attendance_mails SET next_attempt_at = $3, claimed_at = NULL
		WHERE id = $1 AND claimed_at = $2`, claimed.ID, claimed.ClaimedAt, at)
	return err
}
