package workspace

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The minutes' store (migration 20261222180000).

// Minutes reads a meeting's minutes; ErrNotFound when there are none.
func (s *PostgresStore) Minutes(ctx context.Context, meetingID uuid.UUID) (Minutes, error) {
	out := Minutes{MeetingID: meetingID, State: MinutesDraft}
	var created, updated time.Time
	err := s.pool.QueryRow(ctx, `SELECT version, notes, decisions, created_by, created_at, updated_at, published_at
		FROM team_meeting_minutes WHERE meeting_id = $1`, meetingID).
		Scan(&out.Version, &out.Notes, &out.Decisions, &out.createdBy, &created, &updated, &out.PublishedAt)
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

// WriteMinutes writes the text over version, or the first text when version
// is 0; errConflict when it is no longer the last.
func (s *PostgresStore) WriteMinutes(ctx context.Context, meetingID uuid.UUID, version int, notes string, decisions []string, by uuid.UUID, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockHeld(ctx, tx, meetingID, now); err != nil {
		return err
	}
	sql := `UPDATE team_meeting_minutes SET notes = $3, decisions = $4, version = version + 1, updated_by = $5, updated_at = $6
		WHERE meeting_id = $1 AND version = $2`
	if version == 0 {
		sql = `INSERT INTO team_meeting_minutes (meeting_id, version, notes, decisions, created_by, created_at, updated_by, updated_at)
			VALUES ($1, $2::int + 1, $3, $4, $5, $6, $5, $6) ON CONFLICT (meeting_id) DO NOTHING`
	}
	tag, err := tx.Exec(ctx, sql, meetingID, version, notes, decisions, by, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errConflict
	}
	return tx.Commit(ctx)
}

// PublishMinutes publishes a draft that says something.
func (s *PostgresStore) PublishMinutes(ctx context.Context, meetingID, by uuid.UUID, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockHeld(ctx, tx, meetingID, now); err != nil {
		return err
	}
	var published, empty bool
	err = tx.QueryRow(ctx, `SELECT published_at IS NOT NULL, notes = '' AND cardinality(decisions) = 0
		FROM team_meeting_minutes WHERE meeting_id = $1 FOR UPDATE`, meetingID).Scan(&published, &empty)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && empty:
		return problem(http.StatusConflict, CodeMinutesEmpty, "the minutes hold no notes and no decisions")
	case err != nil:
		return err
	case published:
		return problem(http.StatusConflict, CodeMinutesPublished, "the minutes are published already")
	}
	if _, err := tx.Exec(ctx, `UPDATE team_meeting_minutes SET published_at = $2, published_by = $3 WHERE meeting_id = $1`, meetingID, now, by); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// CreateActionItem writes t, published, with person's assignment and its
// notice; errErased, and nothing written, when person's account is being
// erased or is erased.
func (s *PostgresStore) CreateActionItem(ctx context.Context, meetingID uuid.UUID, t Task, person, by uuid.UUID, now time.Time) error {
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

// ActionItems are the meeting's action items: its published tasks, not
// archived, by due. The person is the assignment's, gone with their account.
func (s *PostgresStore) ActionItems(ctx context.Context, teamID, meetingID uuid.UUID) ([]ActionItem, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT t.id, t.title, t.due_at, (SELECT a.user_id FROM team_task_assignments a WHERE a.task_id = t.id ORDER BY a.created_at, a.id LIMIT 1)
		FROM team_tasks t
		WHERE t.team_group_id = $1 AND t.source_meeting_id = $2 AND t.status = 'published' AND t.archived_at IS NULL
		ORDER BY t.due_at, t.created_at, t.id`, teamID, meetingID)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row pgx.Row) (ActionItem, error) {
		var item ActionItem
		err := row.Scan(&item.TaskID, &item.Title, &item.DueAt, &item.Assignee.UserID)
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
