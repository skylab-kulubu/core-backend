package workspace

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The reads of the club's overview and of the alerts: each takes every Team
// at once, so their number does not grow with the Teams.

// StatusUpdates are the Team's updates, newest first.
func (s *PostgresStore) StatusUpdates(ctx context.Context, team uuid.UUID, limit int) ([]StatusUpdate, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, team_group_id, season_id, status, note, written_by, written_at FROM team_status_updates
		WHERE team_group_id = $1 ORDER BY written_at DESC, id LIMIT $2`, team, limit)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanStatusUpdate)
}

// LastStatusUpdates are each of teams' newest update.
func (s *PostgresStore) LastStatusUpdates(ctx context.Context, teams []uuid.UUID) ([]StatusUpdate, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT ON (team_group_id) id, team_group_id, season_id, status, note, written_by, written_at
		FROM team_status_updates WHERE team_group_id = ANY($1::uuid[]) ORDER BY team_group_id, written_at DESC, id`, teams)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanStatusUpdate)
}

func scanStatusUpdate(row pgx.Row) (StatusUpdate, error) {
	var u StatusUpdate
	err := row.Scan(&u.ID, &u.teamID, &u.SeasonID, &u.Status, &u.Note, &u.writtenBy, &u.WrittenAt)
	u.WrittenAt = u.WrittenAt.UTC()
	return u, err
}

// AddStatusUpdate writes u.
func (s *PostgresStore) AddStatusUpdate(ctx context.Context, u StatusUpdate) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO team_status_updates (id, team_group_id, season_id, status, note, written_by, written_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, u.ID, u.teamID, u.SeasonID, u.Status, u.Note, u.writtenBy, u.WrittenAt)
	return err
}

// heldMeetings is when a Team last held a meeting, and whether it held one
// in the window before.
type heldMeetings struct {
	last   time.Time
	before bool
}

// LastHeld are the Teams that held a meeting by now: its attendance was
// opened, and it is neither cancelled nor archived. The window before is
// after from, up to to.
func (s *PostgresStore) LastHeld(ctx context.Context, teams []uuid.UUID, now, from, to time.Time) (map[uuid.UUID]heldMeetings, error) {
	rows, err := s.pool.Query(ctx, `SELECT team_group_id, max(starts_at), bool_or(starts_at > $3 AND starts_at <= $4) FROM team_meetings
		WHERE team_group_id = ANY($1::uuid[]) AND status IN ('open', 'closed') AND archived_at IS NULL AND starts_at <= $2
		GROUP BY team_group_id`, teams, now, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]heldMeetings{}
	for rows.Next() {
		var team uuid.UUID
		var h heldMeetings
		if err := rows.Scan(&team, &h.last, &h.before); err != nil {
			return nil, err
		}
		h.last = h.last.UTC()
		out[team] = h
	}
	return out, rows.Err()
}

// teamMeetingCount is a meeting's counts with its Team and Season.
type teamMeetingCount struct {
	meetingCount
	team   uuid.UUID
	season *uuid.UUID
}

// MeetingCounts are the Teams' closed meetings that are not archived, of
// season or started at since or later, by start, with their attendance rows
// counted by status: the meetings a report of the whole Team counts.
func (s *PostgresStore) MeetingCounts(ctx context.Context, teams []uuid.UUID, since time.Time, season *uuid.UUID) ([]teamMeetingCount, error) {
	rows, err := s.pool.Query(ctx, `SELECT m.id, m.team_group_id, m.season_id, m.starts_at, a.status, count(a.id)
		FROM team_meetings m LEFT JOIN team_meeting_attendance a ON a.meeting_id = m.id
		WHERE m.team_group_id = ANY($1::uuid[]) AND m.status = 'closed' AND m.archived_at IS NULL
		  AND (m.starts_at >= $2 OR m.season_id = $3)
		GROUP BY m.id, a.status ORDER BY m.starts_at, m.id`, teams, since, season)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []teamMeetingCount{}
	var last uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		var m teamMeetingCount
		var status *AttendanceStatus
		var n int
		if err := rows.Scan(&id, &m.team, &m.season, &m.startsAt, &status, &n); err != nil {
			return nil, err
		}
		if len(out) == 0 || id != last {
			m.startsAt, m.rows, last = m.startsAt.UTC(), map[AttendanceStatus]int{}, id
			out = append(out, m)
		}
		if status != nil {
			out[len(out)-1].rows[*status] = n
		}
	}
	return out, rows.Err()
}

// assignmentCount is n assignments alike in all that a TaskTally counts by.
type assignmentCount struct {
	team       uuid.UUID
	task       Task
	assignment Assignment
	n          int
}

// AssignmentCounts are the assignments of the Teams' published tasks,
// archived ones too, of season or due at since or later (the person's own
// due counts), counted by what decides their state.
func (s *PostgresStore) AssignmentCounts(ctx context.Context, teams []uuid.UUID, since time.Time, season *uuid.UUID) ([]assignmentCount, error) {
	rows, err := s.pool.Query(ctx, `SELECT t.team_group_id, t.season_id, t.due_at, a.status, a.due_at, a.late, a.out_of_scope, count(*)
		FROM team_tasks t JOIN team_task_assignments a ON a.task_id = t.id
		WHERE t.team_group_id = ANY($1::uuid[]) AND t.status = 'published'
		  AND (t.due_at >= $2 OR a.due_at >= $2 OR t.season_id = $3)
		GROUP BY t.team_group_id, t.season_id, t.due_at, a.status, a.due_at, a.late, a.out_of_scope`, teams, since, season)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row pgx.Row) (assignmentCount, error) {
		var c assignmentCount
		err := row.Scan(&c.team, &c.task.SeasonID, &c.task.DueAt, &c.assignment.Status, &c.assignment.extendedTo, &c.assignment.Late,
			&c.assignment.OutOfScope, &c.n)
		return c, err
	})
}

// leaderTerm names a person's membership of a Leader group.
type leaderTerm struct {
	group  string
	person uuid.UUID
}

// EndedLeaderTerms are the terms of the members of groups that are over by
// now, though the person is still in the Group
// (docs/management-membership-terms.md), with their ends.
func (s *PostgresStore) EndedLeaderTerms(ctx context.Context, groups []uuid.UUID, now time.Time) (map[leaderTerm]time.Time, error) {
	rows, err := s.pool.Query(ctx, `SELECT group_id::text, user_id, ends_at FROM management_membership_terms
		WHERE group_id = ANY($1::uuid[]) AND ended_at IS NULL AND ends_at <= $2`, groups, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[leaderTerm]time.Time{}
	for rows.Next() {
		var t leaderTerm
		var end time.Time
		if err := rows.Scan(&t.group, &t.person, &end); err != nil {
			return nil, err
		}
		out[t] = end.UTC()
	}
	return out, rows.Err()
}
