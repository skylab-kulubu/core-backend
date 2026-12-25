package workspace

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// AttendanceStatus is a person's status at a meeting (ADR 0096).
type AttendanceStatus string

const (
	AttendancePresent AttendanceStatus = "present"
	AttendanceLate    AttendanceStatus = "late"
	AttendanceExcused AttendanceStatus = "excused"
	AttendanceAbsent  AttendanceStatus = "absent"
	// AttendancePending is a person expected while the attendance is not
	// closed, with no row yet: never stored.
	AttendancePending AttendanceStatus = "pending"
)

// ValidStatus reports whether st is one a manager may write.
func ValidStatus(st AttendanceStatus) bool {
	switch st {
	case AttendancePresent, AttendanceLate, AttendanceExcused, AttendanceAbsent:
		return true
	}
	return false
}

// How a row was written.
const (
	SourceCode   = "code"
	SourceQR     = "qr"
	SourceManual = "manual"
	SourceNotice = "notice"
	SourceClose  = "close"
)

// AttendanceRow is one person's row of a meeting; UserID nil once the
// person is erased or the row was made anonymous.
type AttendanceRow struct {
	UserID   *uuid.UUID       `json:"userId"`
	Status   AttendanceStatus `json:"status"`
	Source   string           `json:"source"`
	MarkedBy *uuid.UUID       `json:"markedBy,omitempty"`
	MarkedAt time.Time        `json:"markedAt"`
	// removed: the retention sweep took the person off; false without a
	// person is an erased account.
	removed bool
}

// Notice is a member's absence notice.
type Notice struct {
	Note string    `json:"note"`
	At   time.Time `json:"at"`
}

// OpenMeeting opens a scheduled meeting's attendance with its code secret.
func (s *PostgresStore) OpenMeeting(ctx context.Context, teamID, id uuid.UUID, secret []byte, by uuid.UUID, now time.Time) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE team_meetings SET status = 'open', opened_at = $3, opened_by = $4, code_secret = $5, updated_at = $3, updated_by = $4
		WHERE id = $1 AND team_group_id = $2 AND status = 'scheduled' AND archived_at IS NULL`, id, teamID, now, by, secret)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errConflict
	}
	return nil
}

// CloseMeeting closes an open meeting's attendance: every person of
// expected without a row gets one, Excused when they sent an absence
// notice and excuse is on, Absent otherwise; then the meeting is closed.
// by is nil for the job's close. errConflict when it is not open.
func (s *PostgresStore) CloseMeeting(ctx context.Context, id uuid.UUID, expected []uuid.UUID, excuse bool, by *uuid.UUID, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var status string
	if err := tx.QueryRow(ctx, `SELECT status FROM team_meetings WHERE id = $1 AND archived_at IS NULL FOR UPDATE`, id).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errConflict
		}
		return err
	}
	if status != string(StatusOpen) {
		return errConflict
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO team_meeting_attendance (id, meeting_id, user_id, status, source, marked_by, marked_at)
		SELECT gen_random_uuid(), $1, e.uid,
			CASE WHEN $3 AND n.user_id IS NOT NULL THEN 'excused' ELSE 'absent' END,
			CASE WHEN $3 AND n.user_id IS NOT NULL THEN 'notice' ELSE 'close' END,
			NULL, $4
		FROM (SELECT DISTINCT unnest($2::uuid[]) AS uid) e
		LEFT JOIN team_absence_notices n ON n.meeting_id = $1 AND n.user_id = e.uid
		WHERE NOT EXISTS (SELECT 1 FROM team_meeting_attendance a WHERE a.meeting_id = $1 AND a.user_id = e.uid)
		  AND `+eraseFreeSQL("e.uid")+``,
		id, expected, excuse, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE team_meetings SET status = 'closed', closed_at = $2, closed_by = $3, updated_at = $2, updated_by = COALESCE($3, updated_by)
		WHERE id = $1`, id, now, by); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DueToClose are the open meetings whose attendance has stood two hours
// past their end (or past their opening, if later).
func (s *PostgresStore) DueToClose(ctx context.Context, now time.Time) ([]Meeting, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+meetingColumns+` FROM team_meetings m
		WHERE m.status = 'open' AND m.archived_at IS NULL AND greatest(m.ends_at, m.opened_at) + interval '2 hours' < $1
		ORDER BY m.ends_at LIMIT 200`, now)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanMeeting)
}

// CloseStale closes, with the rows they have and nobody else expected, the
// open attendances whose end (or opening, if later) is before before, and
// answers their ids. No batch limit: the regular close's never holds them.
func (s *PostgresStore) CloseStale(ctx context.Context, before, now time.Time) ([]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE team_meetings SET status = 'closed', closed_at = $2, closed_by = NULL, updated_at = $2
		WHERE status = 'open' AND archived_at IS NULL AND greatest(ends_at, opened_at) < $1
		RETURNING id`, before, now)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row pgx.Row) (uuid.UUID, error) {
		var id uuid.UUID
		return id, row.Scan(&id)
	})
}

// CheckInCandidates are the Teams' open meetings and those closed since
// since: the meetings a code may name.
func (s *PostgresStore) CheckInCandidates(ctx context.Context, teams []uuid.UUID, since time.Time) ([]Meeting, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+meetingColumns+` FROM team_meetings m
		WHERE m.team_group_id = ANY($1::uuid[]) AND m.archived_at IS NULL
		  AND (m.status = 'open' OR m.status = 'closed' AND m.closed_at >= $2)
		ORDER BY m.starts_at`, teams, since)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanMeeting)
}

const rowColumns = `user_id, status, source, marked_by, marked_at, person_removed_at IS NOT NULL`

func scanRow(row pgx.Row) (AttendanceRow, error) {
	var r AttendanceRow
	err := row.Scan(&r.UserID, &r.Status, &r.Source, &r.MarkedBy, &r.MarkedAt, &r.removed)
	if errors.Is(err, pgx.ErrNoRows) {
		return AttendanceRow{}, ErrNotFound
	}
	return r, err
}

// Rows are a meeting's attendance rows.
func (s *PostgresStore) Rows(ctx context.Context, meetingID uuid.UUID) ([]AttendanceRow, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+rowColumns+` FROM team_meeting_attendance WHERE meeting_id = $1 ORDER BY marked_at, id`, meetingID)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanRow)
}

// CheckIn writes the person's own row of an open meeting; a row already
// there (a manager's, an earlier check-in) stays and is answered, with
// false. errConflict when the meeting is not open, errErased when the
// person's account is being erased or is erased.
func (s *PostgresStore) CheckIn(ctx context.Context, meetingID, userID uuid.UUID, status AttendanceStatus, source string, now time.Time) (AttendanceRow, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return AttendanceRow{}, false, err
	}
	defer tx.Rollback(ctx)
	var current string
	if err := tx.QueryRow(ctx, `SELECT status FROM team_meetings WHERE id = $1 AND archived_at IS NULL FOR SHARE`, meetingID).Scan(&current); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AttendanceRow{}, false, errConflict
		}
		return AttendanceRow{}, false, err
	}
	if current != string(StatusOpen) {
		return AttendanceRow{}, false, errConflict
	}
	if err := eraseFree(ctx, tx, userID); err != nil {
		return AttendanceRow{}, false, err
	}
	row, err := scanRow(tx.QueryRow(ctx, `
		INSERT INTO team_meeting_attendance (id, meeting_id, user_id, status, source, marked_by, marked_at)
		VALUES ($1, $2, $3, $4, $5, $3, $6)
		ON CONFLICT (meeting_id, user_id) WHERE user_id IS NOT NULL DO NOTHING
		RETURNING `+rowColumns, uuid.New(), meetingID, userID, status, source, now))
	made := err == nil
	if errors.Is(err, ErrNotFound) {
		row, err = scanRow(tx.QueryRow(ctx, `SELECT `+rowColumns+` FROM team_meeting_attendance WHERE meeting_id = $1 AND user_id = $2`, meetingID, userID))
	}
	if err != nil {
		return AttendanceRow{}, false, err
	}
	return row, made, tx.Commit(ctx)
}

// Mark writes a manager's status for the person, and its change in the
// history, while the meeting is open or closed (errConflict otherwise). A
// row of the same status is no change. errErased when the person's account
// is being erased or is erased: nothing is written that names them.
func (s *PostgresStore) Mark(ctx context.Context, meetingID, userID uuid.UUID, status AttendanceStatus, by uuid.UUID, basis string, now time.Time) (AttendanceRow, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return AttendanceRow{}, err
	}
	defer tx.Rollback(ctx)
	var current string
	if err := tx.QueryRow(ctx, `SELECT status FROM team_meetings WHERE id = $1 AND archived_at IS NULL FOR SHARE`, meetingID).Scan(&current); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AttendanceRow{}, errConflict
		}
		return AttendanceRow{}, err
	}
	if current != string(StatusOpen) && current != string(StatusClosed) {
		return AttendanceRow{}, errConflict
	}
	if err := eraseFree(ctx, tx, userID); err != nil {
		return AttendanceRow{}, err
	}
	var old *string
	err = tx.QueryRow(ctx, `SELECT status FROM team_meeting_attendance WHERE meeting_id = $1 AND user_id = $2 FOR UPDATE`, meetingID, userID).Scan(&old)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return AttendanceRow{}, err
	}
	if old != nil && *old == string(status) {
		row, err := scanRow(tx.QueryRow(ctx, `SELECT `+rowColumns+` FROM team_meeting_attendance WHERE meeting_id = $1 AND user_id = $2`, meetingID, userID))
		if err != nil {
			return AttendanceRow{}, err
		}
		return row, tx.Commit(ctx)
	}
	row, err := scanRow(tx.QueryRow(ctx, `
		INSERT INTO team_meeting_attendance (id, meeting_id, user_id, status, source, marked_by, marked_at)
		VALUES ($1, $2, $3, $4, 'manual', $5, $6)
		ON CONFLICT (meeting_id, user_id) WHERE user_id IS NOT NULL
		DO UPDATE SET status = EXCLUDED.status, source = 'manual', marked_by = EXCLUDED.marked_by, marked_at = EXCLUDED.marked_at
		RETURNING `+rowColumns, uuid.New(), meetingID, userID, status, by, now))
	if err != nil {
		return AttendanceRow{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO team_meeting_attendance_changes (id, meeting_id, user_id, old_status, new_status, changed_by, basis, changed_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, uuid.New(), meetingID, userID, old, status, by, basis, now); err != nil {
		return AttendanceRow{}, err
	}
	return row, tx.Commit(ctx)
}

// Change is one manager's change of an attendance row.
type Change struct {
	UserID    *uuid.UUID        `json:"userId"`
	OldStatus *AttendanceStatus `json:"oldStatus"`
	NewStatus AttendanceStatus  `json:"newStatus"`
	ChangedBy *uuid.UUID        `json:"changedBy"`
	Basis     string            `json:"basis"`
	ChangedAt time.Time         `json:"changedAt"`
}

// Changes are a meeting's changes, oldest first.
func (s *PostgresStore) Changes(ctx context.Context, meetingID uuid.UUID) ([]Change, error) {
	rows, err := s.pool.Query(ctx, `SELECT user_id, old_status, new_status, changed_by, basis, changed_at
		FROM team_meeting_attendance_changes WHERE meeting_id = $1 ORDER BY changed_at, id`, meetingID)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row pgx.Row) (Change, error) {
		var c Change
		err := row.Scan(&c.UserID, &c.OldStatus, &c.NewStatus, &c.ChangedBy, &c.Basis, &c.ChangedAt)
		return c, err
	})
}

// PutNotice writes the person's absence notice of a meeting not yet
// closed (errConflict otherwise).
func (s *PostgresStore) PutNotice(ctx context.Context, meetingID, userID uuid.UUID, note string, now time.Time) (Notice, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Notice{}, err
	}
	defer tx.Rollback(ctx)
	var current string
	if err := tx.QueryRow(ctx, `SELECT status FROM team_meetings WHERE id = $1 AND archived_at IS NULL FOR SHARE`, meetingID).Scan(&current); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Notice{}, errConflict
		}
		return Notice{}, err
	}
	if current != string(StatusScheduled) && current != string(StatusOpen) {
		return Notice{}, errConflict
	}
	var n Notice
	if err := tx.QueryRow(ctx, `
		INSERT INTO team_absence_notices (meeting_id, user_id, note, created_at, updated_at) VALUES ($1, $2, $3, $4, $4)
		ON CONFLICT (meeting_id, user_id) DO UPDATE SET note = EXCLUDED.note, updated_at = EXCLUDED.updated_at
		RETURNING note, updated_at`, meetingID, userID, note, now).Scan(&n.Note, &n.At); err != nil {
		return Notice{}, err
	}
	return n, tx.Commit(ctx)
}

// DeleteNotice takes the person's notice back while the meeting is not
// closed; ErrNotFound when there was none.
func (s *PostgresStore) DeleteNotice(ctx context.Context, meetingID, userID uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM team_absence_notices n USING team_meetings m
		WHERE n.meeting_id = $1 AND n.user_id = $2 AND m.id = n.meeting_id AND m.status IN ('scheduled', 'open')`, meetingID, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Notices are a meeting's absence notices by person.
func (s *PostgresStore) Notices(ctx context.Context, meetingID uuid.UUID) (map[uuid.UUID]Notice, error) {
	rows, err := s.pool.Query(ctx, `SELECT user_id, note, updated_at FROM team_absence_notices WHERE meeting_id = $1`, meetingID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]Notice{}
	for rows.Next() {
		var id uuid.UUID
		var n Notice
		if err := rows.Scan(&id, &n.Note, &n.At); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// Mine is the person's row and notice of each of meetings.
func (s *PostgresStore) Mine(ctx context.Context, userID uuid.UUID, meetings []uuid.UUID) (map[uuid.UUID]AttendanceRow, map[uuid.UUID]Notice, error) {
	rowsOut, noticesOut := map[uuid.UUID]AttendanceRow{}, map[uuid.UUID]Notice{}
	if len(meetings) == 0 {
		return rowsOut, noticesOut, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT meeting_id, `+rowColumns+` FROM team_meeting_attendance WHERE user_id = $1 AND meeting_id = ANY($2::uuid[])`, userID, meetings)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var id uuid.UUID
		var r AttendanceRow
		if err := rows.Scan(&id, &r.UserID, &r.Status, &r.Source, &r.MarkedBy, &r.MarkedAt, &r.removed); err != nil {
			rows.Close()
			return nil, nil, err
		}
		rowsOut[id] = r
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	notices, err := s.pool.Query(ctx, `SELECT meeting_id, note, updated_at FROM team_absence_notices WHERE user_id = $1 AND meeting_id = ANY($2::uuid[])`, userID, meetings)
	if err != nil {
		return nil, nil, err
	}
	defer notices.Close()
	for notices.Next() {
		var id uuid.UUID
		var n Notice
		if err := notices.Scan(&id, &n.Note, &n.At); err != nil {
			return nil, nil, err
		}
		noticesOut[id] = n
	}
	return rowsOut, noticesOut, notices.Err()
}

// Rate is a person's attendance in one Team and Season (ADR 0096):
// (Present + Late) / (Present + Late + Absent); Excused is left out; nil
// with nothing to divide.
type Rate struct {
	TeamID   uuid.UUID  `json:"teamId"`
	SeasonID *uuid.UUID `json:"seasonId"`
	Present  int        `json:"present"`
	Late     int        `json:"late"`
	Excused  int        `json:"excused"`
	Absent   int        `json:"absent"`
	Rate     *float64   `json:"rate"`
	// Current: SeasonID is the Season of now (the one today falls in, else
	// the one active Season), as a meeting held now would take.
	Current bool `json:"current"`
}

// Rates are the person's rates in the Teams, per Team and Season, from the
// closed meetings that are not archived.
func (s *PostgresStore) Rates(ctx context.Context, userID uuid.UUID, teams []uuid.UUID) ([]Rate, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT m.team_group_id, m.season_id,
			count(*) FILTER (WHERE a.status = 'present'), count(*) FILTER (WHERE a.status = 'late'),
			count(*) FILTER (WHERE a.status = 'excused'), count(*) FILTER (WHERE a.status = 'absent')
		FROM team_meeting_attendance a JOIN team_meetings m ON m.id = a.meeting_id
		WHERE a.user_id = $1 AND m.team_group_id = ANY($2::uuid[]) AND m.status = 'closed' AND m.archived_at IS NULL
		GROUP BY m.team_group_id, m.season_id
		ORDER BY m.team_group_id, m.season_id NULLS LAST`, userID, teams)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row pgx.Row) (Rate, error) {
		var r Rate
		if err := row.Scan(&r.TeamID, &r.SeasonID, &r.Present, &r.Late, &r.Excused, &r.Absent); err != nil {
			return Rate{}, err
		}
		r.Rate = rateOf(r.Present, r.Late, r.Absent)
		return r, nil
	})
}

func rateOf(present, late, absent int) *float64 {
	total := present + late + absent
	if total == 0 {
		return nil
	}
	rate := float64(present+late) / float64(total)
	return &rate
}

// Person is a name core holds for an account.
type Person struct {
	FirstName string
	LastName  string
	Erased    bool
}

// People are core's names of ids (an account that never signed in to core
// has none).
func (s *PostgresStore) People(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Person, error) {
	out := map[uuid.UUID]Person{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT id, first_name, last_name, account_state = 'anonymized' FROM users WHERE id = ANY($1::uuid[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var p Person
		if err := rows.Scan(&id, &p.FirstName, &p.LastName, &p.Erased); err != nil {
			return nil, err
		}
		out[id] = p
	}
	return out, rows.Err()
}

// ReserveAttempt takes one check-in attempt of the person: under a lock of
// theirs (a transaction advisory lock on their id), it counts their wrong
// codes since since and, below max, writes this attempt as one more and
// answers true. At max it writes nothing and answers false with the
// oldest. The attempt is counted before its code is looked at, so attempts
// sent at once never pass the limit together (a right guess among them
// included); an attempt that turns out right, or refused for another
// reason, takes its row back (ReleaseAttempt).
func (s *PostgresStore) ReserveAttempt(ctx context.Context, userID uuid.UUID, at, since time.Time, max int) (bool, time.Time, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, time.Time{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('team_checkin_failures/' || $1::text, 0))`, userID); err != nil {
		return false, time.Time{}, err
	}
	var n int
	var oldest *time.Time
	if err := tx.QueryRow(ctx, `SELECT count(*), min(failed_at) FROM team_checkin_failures WHERE user_id = $1 AND failed_at >= $2`,
		userID, since).Scan(&n, &oldest); err != nil {
		return false, time.Time{}, err
	}
	if n >= max {
		if oldest == nil {
			return false, at, nil
		}
		return false, *oldest, nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO team_checkin_failures (user_id, failed_at) VALUES ($1, $2)`, userID, at); err != nil {
		return false, time.Time{}, err
	}
	return true, time.Time{}, tx.Commit(ctx)
}

// ReleaseAttempt takes back one attempt ReserveAttempt wrote at at: the
// check-in was no wrong code.
func (s *PostgresStore) ReleaseAttempt(ctx context.Context, userID uuid.UUID, at time.Time) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM team_checkin_failures WHERE ctid IN (
		SELECT ctid FROM team_checkin_failures WHERE user_id = $1 AND failed_at = $2 LIMIT 1)`, userID, at)
	return err
}

// PruneFailures deletes the wrong codes counted before before.
func (s *PostgresStore) PruneFailures(ctx context.Context, before time.Time) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM team_checkin_failures WHERE failed_at < $1`, before)
	return err
}

// errErased refuses a row for a person whose account is being erased or is
// erased (eraseFreeSQL).
var errErased = errors.New("workspace: the account is being erased")

// eraseFree is nil while userID's account is neither being erased nor
// erased, else errErased.
func eraseFree(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error {
	var free bool
	if err := tx.QueryRow(ctx, `SELECT `+eraseFreeSQL("$1::uuid"), userID).Scan(&free); err != nil {
		return err
	}
	if !free {
		return errErased
	}
	return nil
}

// Erasing are those of ids whose account is being erased or is erased
// (eraseFreeSQL false): no attendance line waits for them.
func (s *PostgresStore) Erasing(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT e.uid FROM (SELECT DISTINCT unnest($1::uuid[]) AS uid) e
		WHERE NOT (`+eraseFreeSQL("e.uid")+`)`, ids)
	if err != nil {
		return nil, err
	}
	ids, err = collect(rows, func(row pgx.Row) (uuid.UUID, error) {
		var id uuid.UUID
		return id, row.Scan(&id)
	})
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}
