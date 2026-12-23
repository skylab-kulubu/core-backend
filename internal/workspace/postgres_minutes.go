package workspace

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
)

// The minutes' store (migration 20261222180000).

// Minutes reads a meeting's minutes; ErrNotFound when there are none.
func (s *PostgresStore) Minutes(ctx context.Context, meetingID uuid.UUID) (Minutes, error) {
	out := Minutes{MeetingID: meetingID, State: MinutesDraft}
	var created, updated time.Time
	err := s.pool.QueryRow(ctx, `SELECT version, notes, decisions, created_by, created_at, updated_at, published_at, corrected_at, corrected_by, chair_id
		FROM team_meeting_minutes WHERE meeting_id = $1`, meetingID).
		Scan(&out.Version, &out.Notes, &out.Decisions, &out.createdBy, &created, &updated, &out.PublishedAt, &out.CorrectedAt, &out.correctedBy, &out.chair)
	if errors.Is(err, pgx.ErrNoRows) {
		return Minutes{}, ErrNotFound
	}
	if err != nil {
		return Minutes{}, err
	}
	created, updated = created.UTC(), updated.UTC()
	out.CreatedAt, out.UpdatedAt = &created, &updated
	if out.PublishedAt != nil {
		at := out.PublishedAt.UTC()
		out.PublishedAt, out.State = &at, MinutesPublished
	}
	if out.CorrectedAt != nil {
		at := out.CorrectedAt.UTC()
		out.CorrectedAt = &at
	}
	return out, nil
}

// lockHeld holds the meeting as it is until tx ends and refuses one that
// takes no minutes (minutesRefusal): a series edit deletes the ones to come.
func lockHeld(ctx context.Context, tx pgx.Tx, meetingID uuid.UUID, now time.Time) error {
	var status Status
	var startsAt time.Time
	err := tx.QueryRow(ctx, `SELECT status, starts_at FROM team_meetings WHERE id = $1 AND archived_at IS NULL FOR SHARE`, meetingID).
		Scan(&status, &startsAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return minutesRefusal(status, startsAt, now)
}

// minutesChanged refuses a version that is no longer the last.
func minutesChanged() error {
	return problem(http.StatusConflict, CodeMinutesChanged, "the minutes changed since; read them again")
}

// WriteMinutes writes the text over version, or the first text when version
// is 0; 409 minutes_changed when it is no longer the last, errErased when the
// chair newly named is being erased or is erased. A text changed after its
// publication keeps who corrected it and when.
func (s *PostgresStore) WriteMinutes(ctx context.Context, meetingID uuid.UUID, version int, notes string, decisions []string, chair *uuid.UUID, by uuid.UUID, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockHeld(ctx, tx, meetingID, now); err != nil {
		return err
	}
	var last int
	var named *uuid.UUID
	err = tx.QueryRow(ctx, `SELECT version, chair_id FROM team_meeting_minutes WHERE meeting_id = $1 FOR UPDATE`, meetingID).Scan(&last, &named)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if last != version {
		return minutesChanged()
	}
	if chair != nil && (named == nil || *named != *chair) {
		if err := eraseFree(ctx, tx, *chair); err != nil {
			return err
		}
	}
	sql := `UPDATE team_meeting_minutes SET notes = $3, decisions = $4, chair_id = $5, version = version + 1, updated_by = $6, updated_at = $7,
			corrected_at = CASE WHEN published_at IS NOT NULL AND (notes, decisions, chair_id) IS DISTINCT FROM ($3, $4, $5) THEN $7 ELSE corrected_at END,
			corrected_by = CASE WHEN published_at IS NOT NULL AND (notes, decisions, chair_id) IS DISTINCT FROM ($3, $4, $5) THEN $6 ELSE corrected_by END
		WHERE meeting_id = $1 AND version = $2`
	if version == 0 {
		sql = `INSERT INTO team_meeting_minutes (meeting_id, version, notes, decisions, chair_id, created_by, created_at, updated_by, updated_at)
			VALUES ($1, $2::int + 1, $3, $4, $5, $6, $7, $6, $7) ON CONFLICT (meeting_id) DO NOTHING`
	}
	tag, err := tx.Exec(ctx, sql, meetingID, version, notes, decisions, chair, by, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return minutesChanged()
	}
	return tx.Commit(ctx)
}

// PublishMinutes publishes version of a draft that says something, and raises
// it; 409 minutes_changed when it is no longer the last.
func (s *PostgresStore) PublishMinutes(ctx context.Context, meetingID uuid.UUID, version int, by uuid.UUID, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockHeld(ctx, tx, meetingID, now); err != nil {
		return err
	}
	var last int
	var published, empty bool
	err = tx.QueryRow(ctx, `SELECT version, published_at IS NOT NULL, notes = '' AND cardinality(decisions) = 0
		FROM team_meeting_minutes WHERE meeting_id = $1 FOR UPDATE`, meetingID).Scan(&last, &published, &empty)
	if errors.Is(err, pgx.ErrNoRows) {
		empty, err = true, nil
	}
	switch {
	case err != nil:
		return err
	case published:
		return problem(http.StatusConflict, CodeMinutesPublished, "the minutes are published already")
	case last != version:
		return minutesChanged()
	case empty:
		return problem(http.StatusConflict, CodeMinutesEmpty, "the minutes hold no notes and no decisions")
	}
	if _, err := tx.Exec(ctx, `UPDATE team_meeting_minutes SET published_at = $2, published_by = $3, version = version + 1 WHERE meeting_id = $1`, meetingID, now, by); err != nil {
		return err
	}
	if err := queueWork(ctx, tx, s.notify().Minutes, mailoutbox.KindTeamMinutesPublished, meetingID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ActionItemOf is the task the request of hash by by made from the meeting's
// minutes, and the digest of its body; ErrNotFound for none.
func (s *PostgresStore) ActionItemOf(ctx context.Context, meetingID, by uuid.UUID, hash string) (uuid.UUID, string, error) {
	var id uuid.UUID
	var body string
	err := s.pool.QueryRow(ctx, `SELECT task_id, body_hash FROM team_action_item_requests WHERE meeting_id = $1 AND user_id = $2 AND request_hash = $3`,
		meetingID, by, hash).Scan(&id, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, "", ErrNotFound
	}
	return id, body, err
}

// CreateActionItem writes t, published, with person's assignment and its
// notice, once for hash (no hash: every time), kept with its body's digest. Nothing is written with
// errErased, when person's account is being erased or is erased, or with
// errConflict, when a request of the same hash made one.
func (s *PostgresStore) CreateActionItem(ctx context.Context, meetingID uuid.UUID, t Task, person, by uuid.UUID, hash, body string, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockHeld(ctx, tx, meetingID, now); err != nil {
		return err
	}
	if err := insertTask(ctx, tx, t); err != nil {
		return err
	}
	if hash != "" {
		tag, err := tx.Exec(ctx, `INSERT INTO team_action_item_requests (meeting_id, user_id, request_hash, body_hash, task_id, created_at)
			VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT DO NOTHING`, meetingID, by, hash, body, t.ID, now)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errConflict
		}
	}
	if err := s.openAssignments(ctx, tx, t.ID, []uuid.UUID{person}, by, now); err != nil {
		return err
	}
	var opened bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM team_task_assignments WHERE task_id = $1 AND user_id = $2)`, t.ID, person).Scan(&opened); err != nil {
		return err
	}
	if !opened {
		return errErased
	}
	return tx.Commit(ctx)
}

// ActionItems are the meeting's action items: its published tasks, by due.
// One archived stays only in minutes that were published by then, and only
// once its person could be told (TaskNoticeDelay): one opened by mistake and
// archived at once shows nowhere. The person
// is the assignment's, gone with their account or once it no longer names one.
func (s *PostgresStore) ActionItems(ctx context.Context, teamID, meetingID uuid.UUID) ([]ActionItem, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT t.id, t.title, t.due_at, t.archived_at IS NOT NULL, a.user_id, COALESCE(a.person_removed_at IS NOT NULL, false)
		FROM team_tasks t
		LEFT JOIN team_meeting_minutes mn ON mn.meeting_id = t.source_meeting_id
		LEFT JOIN LATERAL (
			SELECT user_id, person_removed_at FROM team_task_assignments WHERE task_id = t.id ORDER BY created_at, id LIMIT 1
		) a ON true
		WHERE t.team_group_id = $1 AND t.source_meeting_id = $2 AND t.status = 'published'
		  AND (t.archived_at IS NULL OR (t.archived_at >= mn.published_at AND t.archived_at >= t.published_at + make_interval(secs => $3)))
		ORDER BY t.due_at, t.created_at, t.id`, teamID, meetingID, TaskNoticeDelay.Seconds())
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row pgx.Row) (ActionItem, error) {
		var item ActionItem
		err := row.Scan(&item.TaskID, &item.Title, &item.DueAt, &item.Archived, &item.Assignee.UserID, &item.Assignee.Removed)
		item.DueAt = item.DueAt.UTC()
		return item, err
	})
}

// SearchMinutes finds the Team's minutes, drafts too, whose meeting's title
// or agenda, notes or decisions hold text, the latest meeting first.
func (s *PostgresStore) SearchMinutes(ctx context.Context, teamID uuid.UUID, text string, seasonID *uuid.UUID) ([]FoundMinutes, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT m.id, m.title, m.starts_at, m.season_id,
			COALESCE((SELECT array_agg(sc.group_id::text ORDER BY sc.group_id) FROM team_meeting_scope sc WHERE sc.meeting_id = m.id), '{}'),
			mn.published_at, mn.notes, mn.decisions, m.agenda
		FROM team_meeting_minutes mn JOIN team_meetings m ON m.id = mn.meeting_id
		WHERE m.team_group_id = $1 AND m.archived_at IS NULL AND ($3::uuid IS NULL OR m.season_id = $3)
		  AND ($2 = '' OR strpos(core_name_fold(concat_ws(E'\n', m.title, m.agenda, mn.notes, array_to_string(mn.decisions, E'\n'))), core_name_fold($2)) > 0)
		ORDER BY m.starts_at DESC, m.id LIMIT 1000`, teamID, text, seasonID)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row pgx.Row) (FoundMinutes, error) {
		f := FoundMinutes{State: MinutesDraft}
		var notes, agenda string
		var decisions []string
		if err := row.Scan(&f.MeetingID, &f.Title, &f.StartsAt, &f.SeasonID, &f.Scope, &f.PublishedAt, &notes, &decisions, &agenda); err != nil {
			return FoundMinutes{}, err
		}
		f.StartsAt = f.StartsAt.UTC()
		if f.PublishedAt != nil {
			at := f.PublishedAt.UTC()
			f.PublishedAt, f.State = &at, MinutesPublished
		}
		f.lines = append(append(strings.Split(notes, "\n"), decisions...), strings.Split(agenda, "\n")...)
		return f, nil
	})
}
