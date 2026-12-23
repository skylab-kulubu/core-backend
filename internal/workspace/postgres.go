package workspace

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresStore keeps the workspace's records (migration 20261201120000).
type PostgresStore struct {
	pool *pgxpool.Pool
	// notifyTasks: new assignments and reviews queue their notices.
	notifyTasks atomic.Bool
	// streams are the other notices that are on (NotifyWork).
	streams atomic.Pointer[NoticeStreams]
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore { return &PostgresStore{pool: pool} }

const seriesColumns = `s.id, s.team_group_id, s.title, s.weekday, to_char(s.start_time, 'HH24:MI'), s.duration_minutes,
	s.location, s.online_url, to_char(s.starts_on, 'YYYY-MM-DD'), to_char(s.ends_on, 'YYYY-MM-DD'), s.leaders_included,
	COALESCE((SELECT array_agg(sc.group_id::text ORDER BY sc.group_id) FROM team_meeting_series_scope sc WHERE sc.series_id = s.id), '{}'),
	s.created_by, s.created_at, s.updated_at, s.archived_at`

func scanSeries(row pgx.Row) (Series, error) {
	var s Series
	err := row.Scan(&s.ID, &s.TeamGroupID, &s.Title, &s.Weekday, &s.StartTime, &s.DurationMinutes,
		&s.Location, &s.OnlineURL, &s.StartsOn, &s.EndsOn, &s.LeadersIncluded, &s.Scope,
		&s.CreatedBy, &s.CreatedAt, &s.UpdatedAt, &s.ArchivedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Series{}, ErrNotFound
	}
	return s, err
}

const meetingColumns = `m.id, m.team_group_id, m.series_id, to_char(m.occurrence_date, 'YYYY-MM-DD'), m.season_id, m.title,
	m.starts_at, m.ends_at, m.location, m.online_url, m.agenda, m.status, m.late_after_minutes, m.leaders_included, m.detached,
	COALESCE((SELECT array_agg(sc.group_id::text ORDER BY sc.group_id) FROM team_meeting_scope sc WHERE sc.meeting_id = m.id), '{}'),
	m.created_by, m.created_at, m.updated_at, m.cancelled_at, m.archived_at, m.opened_at, m.closed_at, m.code_secret,
	(SELECT mn.published_at FROM team_meeting_minutes mn WHERE mn.meeting_id = m.id)`

func scanMeeting(row pgx.Row) (Meeting, error) {
	var m Meeting
	err := row.Scan(&m.ID, &m.TeamGroupID, &m.SeriesID, &m.OccurrenceDate, &m.SeasonID, &m.Title,
		&m.StartsAt, &m.EndsAt, &m.Location, &m.OnlineURL, &m.Agenda, &m.Status, &m.LateAfterMinutes, &m.LeadersIncluded, &m.Detached,
		&m.Scope, &m.CreatedBy, &m.CreatedAt, &m.UpdatedAt, &m.CancelledAt, &m.ArchivedAt, &m.OpenedAt, &m.ClosedAt, &m.codeSecret,
		&m.MinutesPublishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Meeting{}, ErrNotFound
	}
	m.StartsAt, m.EndsAt, m.CreatedAt, m.UpdatedAt = m.StartsAt.UTC(), m.EndsAt.UTC(), m.CreatedAt.UTC(), m.UpdatedAt.UTC()
	for _, t := range []**time.Time{&m.CancelledAt, &m.ArchivedAt, &m.OpenedAt, &m.ClosedAt, &m.MinutesPublishedAt} {
		if *t != nil {
			u := (*t).UTC()
			*t = &u
		}
	}
	return m, err
}

func collect[T any](rows pgx.Rows, scan func(pgx.Row) (T, error)) ([]T, error) {
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func writeScope(ctx context.Context, tx pgx.Tx, table, column string, id uuid.UUID, scope []string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE `+column+` = $1`, id); err != nil {
		return err
	}
	if len(scope) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO `+table+` (`+column+`, group_id) SELECT $1, unnest($2::uuid[]) ON CONFLICT DO NOTHING`, id, scope)
	return err
}

// CreateSeries writes a new series with its scope.
func (s *PostgresStore) CreateSeries(ctx context.Context, in Series) (Series, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Series{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		INSERT INTO team_meeting_series (id, team_group_id, title, weekday, start_time, duration_minutes, location, online_url,
			starts_on, ends_on, leaders_included, created_by, created_at, updated_by, updated_at)
		VALUES ($1, $2, $3, $4, $5::time, $6, $7, $8, $9::date, $10::date, $11, $12, $13, $12, $13)`,
		in.ID, in.TeamGroupID, in.Title, in.Weekday, in.StartTime, in.DurationMinutes, in.Location, in.OnlineURL,
		in.StartsOn, in.EndsOn, in.LeadersIncluded, in.CreatedBy, in.CreatedAt); err != nil {
		return Series{}, err
	}
	if err := writeScope(ctx, tx, "team_meeting_series_scope", "series_id", in.ID, in.Scope); err != nil {
		return Series{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Series{}, err
	}
	return s.GetSeries(ctx, in.TeamGroupID, in.ID)
}

// UpdateSeries writes the series' fields and scope, and brings its
// meetings to come that are still as the series made them (scheduled, not
// begun, not changed on their own) to planned, the meetings of the new
// fields (Service.plan): a day planned keeps its meeting, its id and what
// hangs on it (the absence notices), which takes the new title, place,
// link, time, Season, Leaders and scope; a day no longer planned is taken
// away (a new weekday, an end moved earlier); a day planned with no
// meeting yet is made. One taken away that its people have heard of
// (heardOf) is archived instead, so that its notice can name it, and comes
// back if its day is planned again. Meetings that began, ended or were
// changed on their own stay.
func (s *PostgresStore) UpdateSeries(ctx context.Context, in Series, planned []Meeting, by uuid.UUID, now time.Time) (Series, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Series{}, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE team_meeting_series SET title = $3, weekday = $4, start_time = $5::time, duration_minutes = $6, location = $7,
			online_url = $8, starts_on = $9::date, ends_on = $10::date, leaders_included = $11, updated_by = $12, updated_at = $13
		WHERE id = $1 AND team_group_id = $2 AND archived_at IS NULL`,
		in.ID, in.TeamGroupID, in.Title, in.Weekday, in.StartTime, in.DurationMinutes, in.Location, in.OnlineURL,
		in.StartsOn, in.EndsOn, in.LeadersIncluded, by, now)
	if err != nil {
		return Series{}, err
	}
	if tag.RowsAffected() == 0 {
		return Series{}, ErrNotFound
	}
	if err := writeScope(ctx, tx, "team_meeting_series_scope", "series_id", in.ID, in.Scope); err != nil {
		return Series{}, err
	}
	before, err := s.meetingsBefore(ctx, tx, `m.series_id = $1 AND m.status = 'scheduled' AND NOT m.detached
		AND (m.starts_at > $2 OR m.archived_at IS NOT NULL)`, in.ID, now)
	if err != nil {
		return Series{}, err
	}
	kept, err := heardOf(ctx, tx, before, now)
	if err != nil {
		return Series{}, err
	}
	days := make([]string, 0, len(planned))
	for _, m := range planned {
		if m.OccurrenceDate != nil {
			days = append(days, *m.OccurrenceDate)
		}
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM team_meetings
		WHERE series_id = $1 AND status = 'scheduled' AND NOT detached AND archived_at IS NULL AND starts_at > $2
		  AND NOT (occurrence_date = ANY($3::text[]::date[])) AND NOT (id = ANY($4::uuid[]))`, in.ID, now, days, kept); err != nil {
		return Series{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE team_meetings SET archived_at = $2, archived_by = $4, updated_at = $2, updated_by = $4
		WHERE id = ANY($5::uuid[]) AND series_id = $1 AND archived_at IS NULL AND NOT (occurrence_date = ANY($3::text[]::date[]))`,
		in.ID, now, days, by, kept); err != nil {
		return Series{}, err
	}
	for _, m := range planned {
		var id uuid.UUID
		err := tx.QueryRow(ctx, `
			UPDATE team_meetings SET season_id = $3, title = $4, starts_at = $5, ends_at = $6, location = $7, online_url = $8,
				leaders_included = $9, updated_by = $10, updated_at = $11, archived_at = NULL, archived_by = NULL
			WHERE series_id = $1 AND occurrence_date = $2::date AND status = 'scheduled' AND NOT detached
			  AND (starts_at > $11 OR archived_at IS NOT NULL)
			RETURNING id`,
			in.ID, m.OccurrenceDate, m.SeasonID, m.Title, m.StartsAt, m.EndsAt, m.Location, m.OnlineURL, m.LeadersIncluded, by, now).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			id, err = insertOccurrence(ctx, tx, in.ID, m)
			if errors.Is(err, pgx.ErrNoRows) {
				// The day has its meeting already: held, begun, or
				// changed on its own.
				continue
			}
		}
		if err != nil {
			return Series{}, err
		}
		if err := writeScope(ctx, tx, "team_meeting_scope", "meeting_id", id, in.Scope); err != nil {
			return Series{}, err
		}
	}
	if err := queueMeetingChanges(ctx, tx, before, now); err != nil {
		return Series{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Series{}, err
	}
	return s.GetSeries(ctx, in.TeamGroupID, in.ID)
}

// insertOccurrence makes m, a day of the series seriesID, unless the day
// has its meeting already (pgx.ErrNoRows then).
func insertOccurrence(ctx context.Context, tx pgx.Tx, seriesID uuid.UUID, m Meeting) (uuid.UUID, error) {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO team_meetings (id, team_group_id, series_id, occurrence_date, season_id, title, starts_at, ends_at,
			location, online_url, late_after_minutes, leaders_included, created_by, created_at, updated_by, updated_at)
		VALUES ($1, $2, $3, $4::date, $5, $6, $7, $8, $9, $10, $11, $12, NULL, $13, NULL, $13)
		ON CONFLICT (series_id, occurrence_date) WHERE series_id IS NOT NULL DO NOTHING
		RETURNING id`,
		m.ID, m.TeamGroupID, seriesID, m.OccurrenceDate, m.SeasonID, m.Title, m.StartsAt, m.EndsAt,
		m.Location, m.OnlineURL, m.LateAfterMinutes, m.LeadersIncluded, m.CreatedAt).Scan(&id)
	return id, err
}

// ArchiveSeries archives the series and its meetings to come that are
// still as it made them: none is made any more. What was held stays.
func (s *PostgresStore) ArchiveSeries(ctx context.Context, teamID, id, by uuid.UUID, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE team_meeting_series SET archived_at = $3, archived_by = $4, updated_at = $3, updated_by = $4
		WHERE id = $1 AND team_group_id = $2 AND archived_at IS NULL`, id, teamID, now, by)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	before, err := s.meetingsBefore(ctx, tx, `m.series_id = $1 AND m.status = 'scheduled' AND NOT m.detached AND m.archived_at IS NULL AND m.starts_at > $2`, id, now)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE team_meetings SET archived_at = $2, archived_by = $3, updated_at = $2, updated_by = $3
		WHERE series_id = $1 AND status = 'scheduled' AND NOT detached AND archived_at IS NULL AND starts_at > $2`, id, now, by); err != nil {
		return err
	}
	if err := queueMeetingChanges(ctx, tx, before, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// GetSeries reads one series of the Team, archived or not.
func (s *PostgresStore) GetSeries(ctx context.Context, teamID, id uuid.UUID) (Series, error) {
	return scanSeries(s.pool.QueryRow(ctx, `SELECT `+seriesColumns+` FROM team_meeting_series s WHERE s.id = $1 AND s.team_group_id = $2`, id, teamID))
}

// ListSeries lists the Team's series, the archived too when asked.
func (s *PostgresStore) ListSeries(ctx context.Context, teamID uuid.UUID, archived bool) ([]Series, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+seriesColumns+` FROM team_meeting_series s
		WHERE s.team_group_id = $1 AND ($2 OR s.archived_at IS NULL) ORDER BY s.weekday, s.start_time, s.created_at`, teamID, archived)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanSeries)
}

// ActiveSeries are every Team's series that are not archived: the series
// job's work.
func (s *PostgresStore) ActiveSeries(ctx context.Context) ([]Series, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+seriesColumns+` FROM team_meeting_series s WHERE s.archived_at IS NULL ORDER BY s.created_at`)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanSeries)
}

// Materialize inserts the meetings of series for days, each with the
// series' scope; a day that already has its meeting (one cancelled or
// moved on its own included) is left as it is. It answers how many it
// made. A series archived or changed since it was read (its updated_at)
// makes nothing: the meetings were planned from fields it no longer has,
// and its edit brought its days to the new ones itself.
func (s *PostgresStore) Materialize(ctx context.Context, series Series, meetings []Meeting) (int, error) {
	if len(meetings) == 0 {
		return 0, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	// The series is read under a share lock: an edit or an archive that
	// committed meanwhile is seen, and one that waits sees these rows.
	var archived, changed bool
	if err := tx.QueryRow(ctx, `SELECT archived_at IS NOT NULL, updated_at <> $2 FROM team_meeting_series WHERE id = $1 FOR SHARE`,
		series.ID, series.UpdatedAt).Scan(&archived, &changed); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, nil
		}
		return 0, err
	}
	if archived || changed {
		return 0, nil
	}
	made := 0
	for _, m := range meetings {
		id, err := insertOccurrence(ctx, tx, series.ID, m)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if err := writeScope(ctx, tx, "team_meeting_scope", "meeting_id", id, series.Scope); err != nil {
			return 0, err
		}
		made++
	}
	return made, tx.Commit(ctx)
}

// CreateMeeting writes a meeting on its own with its scope.
func (s *PostgresStore) CreateMeeting(ctx context.Context, m Meeting) (Meeting, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Meeting{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		INSERT INTO team_meetings (id, team_group_id, season_id, title, starts_at, ends_at, location, online_url, agenda,
			late_after_minutes, leaders_included, created_by, created_at, updated_by, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $12, $13)`,
		m.ID, m.TeamGroupID, m.SeasonID, m.Title, m.StartsAt, m.EndsAt, m.Location, m.OnlineURL, m.Agenda,
		m.LateAfterMinutes, m.LeadersIncluded, m.CreatedBy, m.CreatedAt); err != nil {
		return Meeting{}, err
	}
	if err := writeScope(ctx, tx, "team_meeting_scope", "meeting_id", m.ID, m.Scope); err != nil {
		return Meeting{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Meeting{}, err
	}
	return s.GetMeeting(ctx, m.TeamGroupID, m.ID)
}

// UpdateMeeting writes a meeting's fields, scope and state, if it is still
// in the state it was read in (from): ErrConflict otherwise.
func (s *PostgresStore) UpdateMeeting(ctx context.Context, m Meeting, from Status, by uuid.UUID, now time.Time) (Meeting, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Meeting{}, err
	}
	defer tx.Rollback(ctx)
	before, err := s.meetingsBefore(ctx, tx, `m.id = $1`, m.ID)
	if err != nil {
		return Meeting{}, err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE team_meetings SET season_id = $4, title = $5, starts_at = $6, ends_at = $7, location = $8, online_url = $9, agenda = $10,
			late_after_minutes = $11, leaders_included = $12, detached = $13, status = $14, cancelled_at = $15, cancelled_by = $16,
			updated_by = $17, updated_at = $18
		WHERE id = $1 AND team_group_id = $2 AND status = $3 AND archived_at IS NULL`,
		m.ID, m.TeamGroupID, from, m.SeasonID, m.Title, m.StartsAt, m.EndsAt, m.Location, m.OnlineURL, m.Agenda,
		m.LateAfterMinutes, m.LeadersIncluded, m.Detached, m.Status, m.CancelledAt, cancelledBy(m, by), by, now)
	if err != nil {
		return Meeting{}, err
	}
	if tag.RowsAffected() == 0 {
		return Meeting{}, errConflict
	}
	if err := writeScope(ctx, tx, "team_meeting_scope", "meeting_id", m.ID, m.Scope); err != nil {
		return Meeting{}, err
	}
	if err := queueMeetingChanges(ctx, tx, before, now); err != nil {
		return Meeting{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Meeting{}, err
	}
	return s.GetMeeting(ctx, m.TeamGroupID, m.ID)
}

// errConflict: the meeting changed state between the read and the write.
var errConflict = errors.New("workspace: meeting changed meanwhile")

func cancelledBy(m Meeting, by uuid.UUID) *uuid.UUID {
	if m.CancelledAt == nil {
		return nil
	}
	return &by
}

// GetMeeting reads one meeting of the Team, archived or not.
func (s *PostgresStore) GetMeeting(ctx context.Context, teamID, id uuid.UUID) (Meeting, error) {
	return scanMeeting(s.pool.QueryRow(ctx, `SELECT `+meetingColumns+` FROM team_meetings m WHERE m.id = $1 AND m.team_group_id = $2`, id, teamID))
}

// MeetingFilter narrows ListMeetings.
type MeetingFilter struct {
	Teams    []uuid.UUID
	From, To *time.Time
	Statuses []Status
	SeasonID *uuid.UUID
	SeriesID *uuid.UUID
	Archived bool
	Limit    int
}

// ListMeetings lists the Teams' meetings by start, at most Limit.
func (s *PostgresStore) ListMeetings(ctx context.Context, f MeetingFilter) ([]Meeting, error) {
	statuses := make([]string, 0, len(f.Statuses))
	for _, st := range f.Statuses {
		statuses = append(statuses, string(st))
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.pool.Query(ctx, `SELECT `+meetingColumns+` FROM team_meetings m
		WHERE m.team_group_id = ANY($1::uuid[])
		  AND ($2::timestamptz IS NULL OR m.ends_at > $2)
		  AND ($3::timestamptz IS NULL OR m.starts_at < $3)
		  AND (cardinality($4::text[]) = 0 OR m.status = ANY($4::text[]))
		  AND ($5::uuid IS NULL OR m.season_id = $5)
		  AND ($6::uuid IS NULL OR m.series_id = $6)
		  AND ($7 OR m.archived_at IS NULL)
		ORDER BY m.starts_at, m.id LIMIT $8`,
		f.Teams, f.From, f.To, statuses, f.SeasonID, f.SeriesID, f.Archived, limit)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanMeeting)
}
