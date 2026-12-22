package workspace

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// RowsOf are the attendance rows of the meetings, by meeting; with person,
// theirs alone.
func (s *PostgresStore) RowsOf(ctx context.Context, meetings []uuid.UUID, person *uuid.UUID) (map[uuid.UUID][]AttendanceRow, error) {
	out := map[uuid.UUID][]AttendanceRow{}
	if len(meetings) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT meeting_id, user_id, status, source, marked_by, marked_at FROM team_meeting_attendance
		WHERE meeting_id = ANY($1::uuid[]) AND ($2::uuid IS NULL OR user_id = $2) ORDER BY meeting_id, marked_at, id`, meetings, person)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var r AttendanceRow
		if err := rows.Scan(&id, &r.UserID, &r.Status, &r.Source, &r.MarkedBy, &r.MarkedAt); err != nil {
			return nil, err
		}
		out[id] = append(out[id], r)
	}
	return out, rows.Err()
}

// ActiveSince are the people who came to a meeting of the Team (Present or
// Late) that starts at since or later, sent a version of a task of it since
// then, or marked a module of its courses completed themselves. A vote is not
// read: the report must not say who voted.
func (s *PostgresStore) ActiveSince(ctx context.Context, team uuid.UUID, since time.Time) (map[uuid.UUID]bool, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT a.user_id FROM team_meeting_attendance a JOIN team_meetings m ON m.id = a.meeting_id
		WHERE m.team_group_id = $1 AND m.starts_at >= $2 AND m.status IN ('open', 'closed') AND m.archived_at IS NULL
		  AND a.status IN ('present', 'late') AND a.user_id IS NOT NULL
		UNION
		SELECT a.user_id FROM team_task_submissions s JOIN team_task_assignments a ON a.id = s.assignment_id
			JOIN team_tasks t ON t.id = a.task_id
		WHERE t.team_group_id = $1 AND s.submitted_at >= $2 AND a.user_id IS NOT NULL
		UNION
		SELECT mp.user_id FROM team_module_progress mp JOIN team_course_modules mo ON mo.id = mp.module_id
			JOIN team_courses co ON co.id = mo.course_id
		WHERE co.team_group_id = $1 AND mp.completed_at >= $2 AND mp.source = 'manual' AND mp.user_id IS NOT NULL`, team, since)
	if err != nil {
		return nil, err
	}
	people, err := collect(rows, func(row pgx.Row) (uuid.UUID, error) {
		var id uuid.UUID
		return id, row.Scan(&id)
	})
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]bool, len(people))
	for _, id := range people {
		out[id] = true
	}
	return out, nil
}
