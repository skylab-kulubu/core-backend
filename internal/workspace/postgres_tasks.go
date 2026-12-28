package workspace

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The tasks' store (migration 20261202120000).

const taskColumns = `t.id, t.team_group_id, t.season_id, t.module_id, t.title, t.description, t.due_at, t.close_at, t.submission_type,
	t.max_score, t.leaders_included, t.status, t.published_at,
	COALESCE((SELECT array_agg(sc.group_id::text ORDER BY sc.group_id) FROM team_task_scope sc WHERE sc.task_id = t.id), '{}'),
	COALESCE((SELECT array_agg(tp.user_id::text ORDER BY tp.user_id) FROM team_task_people tp WHERE tp.task_id = t.id), '{}'),
	t.created_by, t.created_at, t.updated_at, t.archived_at,
	(SELECT sm.id FROM team_meetings sm WHERE sm.id = t.source_meeting_id),
	(SELECT sm.title FROM team_meetings sm WHERE sm.id = t.source_meeting_id),
	(SELECT sm.starts_at FROM team_meetings sm WHERE sm.id = t.source_meeting_id)`

func scanTask(row pgx.Row) (Task, error) {
	var t Task
	var people []string
	var meetingID *uuid.UUID
	var meetingTitle *string
	var meetingStart *time.Time
	err := row.Scan(&t.ID, &t.TeamGroupID, &t.SeasonID, &t.ModuleID, &t.Title, &t.Description, &t.DueAt, &t.CloseAt, &t.SubmissionType,
		&t.MaxScore, &t.LeadersIncluded, &t.Status, &t.PublishedAt, &t.Scope, &people,
		&t.CreatedBy, &t.CreatedAt, &t.UpdatedAt, &t.ArchivedAt, &meetingID, &meetingTitle, &meetingStart)
	if errors.Is(err, pgx.ErrNoRows) {
		return Task{}, ErrNotFound
	}
	if err != nil {
		return Task{}, err
	}
	if meetingID != nil && meetingTitle != nil && meetingStart != nil {
		t.SourceMeeting = &TaskMeeting{ID: *meetingID, Title: *meetingTitle, StartsAt: meetingStart.UTC()}
	}
	t.People = make([]uuid.UUID, 0, len(people))
	for _, id := range people {
		t.People = append(t.People, uuid.MustParse(id))
	}
	t.DueAt, t.CreatedAt, t.UpdatedAt = t.DueAt.UTC(), t.CreatedAt.UTC(), t.UpdatedAt.UTC()
	for _, at := range []**time.Time{&t.CloseAt, &t.PublishedAt, &t.ArchivedAt} {
		if *at != nil {
			u := (*at).UTC()
			*at = &u
		}
	}
	return t, nil
}

func writePeople(ctx context.Context, tx pgx.Tx, id uuid.UUID, people []uuid.UUID) error {
	if _, err := tx.Exec(ctx, `DELETE FROM team_task_people WHERE task_id = $1`, id); err != nil {
		return err
	}
	if len(people) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO team_task_people (task_id, user_id) SELECT $1, unnest($2::uuid[]) ON CONFLICT DO NOTHING`, id, people)
	return err
}

// CreateTask writes a new draft with its scope and people.
func (s *PostgresStore) CreateTask(ctx context.Context, t Task) (Task, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback(ctx)
	if err := insertTask(ctx, tx, t); err != nil {
		return Task{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Task{}, err
	}
	return s.GetTask(ctx, t.TeamGroupID, t.ID)
}

// insertTask writes t in its status with its scope, people and source
// meeting.
func insertTask(ctx context.Context, tx pgx.Tx, t Task) error {
	var source *uuid.UUID
	if t.SourceMeeting != nil {
		source = &t.SourceMeeting.ID
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO team_tasks (id, team_group_id, season_id, title, description, due_at, close_at, submission_type, max_score,
			leaders_included, status, published_at, source_meeting_id, created_by, created_at, updated_by, updated_at, module_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $14, $15, $16)`,
		t.ID, t.TeamGroupID, t.SeasonID, t.Title, t.Description, t.DueAt, t.CloseAt, t.SubmissionType, t.MaxScore,
		t.LeadersIncluded, t.Status, t.PublishedAt, source, t.CreatedBy, t.CreatedAt, t.ModuleID); err != nil {
		return err
	}
	if err := writeScope(ctx, tx, "team_task_scope", "task_id", t.ID, t.Scope); err != nil {
		return err
	}
	return writePeople(ctx, tx, t.ID, t.People)
}

// UpdateTask writes a task's fields (its scope and people too while a
// draft), if it is still in the status it was read in and not archived:
// errConflict otherwise.
func (s *PostgresStore) UpdateTask(ctx context.Context, t Task, from TaskStatus, by uuid.UUID, now time.Time) (Task, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback(ctx)
	var was *uuid.UUID
	err = tx.QueryRow(ctx, `SELECT module_id FROM team_tasks WHERE id = $1 FOR NO KEY UPDATE`, t.ID).Scan(&was)
	if errors.Is(err, pgx.ErrNoRows) {
		return Task{}, errConflict
	}
	if err != nil {
		return Task{}, err
	}
	var before map[uuid.UUID]time.Time
	if from == TaskPublished {
		if before, err = s.duesBefore(ctx, tx, `a.task_id = $1`, t.ID); err != nil {
			return Task{}, err
		}
	}
	tag, err := tx.Exec(ctx, `
		UPDATE team_tasks SET season_id = $4, title = $5, description = $6, due_at = $7, close_at = $8, submission_type = $9,
			max_score = $10, leaders_included = $11, updated_by = $12, updated_at = $13, module_id = $14
		WHERE id = $1 AND team_group_id = $2 AND status = $3 AND archived_at IS NULL`,
		t.ID, t.TeamGroupID, from, t.SeasonID, t.Title, t.Description, t.DueAt, t.CloseAt, t.SubmissionType,
		t.MaxScore, t.LeadersIncluded, by, now, t.ModuleID)
	if err != nil {
		return Task{}, err
	}
	if tag.RowsAffected() == 0 {
		return Task{}, errConflict
	}
	if from == TaskDraft {
		if err := writeScope(ctx, tx, "team_task_scope", "task_id", t.ID, t.Scope); err != nil {
			return Task{}, err
		}
		if err := writePeople(ctx, tx, t.ID, t.People); err != nil {
			return Task{}, err
		}
	}
	if was == nil && t.ModuleID != nil || was != nil && (t.ModuleID == nil || *was != *t.ModuleID) {
		if err := syncModules(ctx, tx, &t.ID, was, t.ModuleID); err != nil {
			return Task{}, err
		}
	}
	if err := queueDueMoves(ctx, tx, before); err != nil {
		return Task{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Task{}, err
	}
	return s.GetTask(ctx, t.TeamGroupID, t.ID)
}

// GetTask reads one task of the Team, archived or not.
func (s *PostgresStore) GetTask(ctx context.Context, teamID, id uuid.UUID) (Task, error) {
	return scanTask(s.pool.QueryRow(ctx, `SELECT `+taskColumns+` FROM team_tasks t WHERE t.id = $1 AND t.team_group_id = $2`, id, teamID))
}

// TaskFilter narrows ListTasks.
type TaskFilter struct {
	Teams    []uuid.UUID
	Statuses []TaskStatus
	SeasonID *uuid.UUID
	// DueFrom keeps the tasks due at it or later.
	DueFrom  *time.Time
	Archived bool
	Limit    int
}

// ListTasks lists the Teams' tasks by due, at most Limit.
func (s *PostgresStore) ListTasks(ctx context.Context, f TaskFilter) ([]Task, error) {
	statuses := make([]string, 0, len(f.Statuses))
	for _, st := range f.Statuses {
		statuses = append(statuses, string(st))
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.pool.Query(ctx, `SELECT `+taskColumns+` FROM team_tasks t
		WHERE t.team_group_id = ANY($1::uuid[])
		  AND (cardinality($2::text[]) = 0 OR t.status = ANY($2::text[]))
		  AND ($3::uuid IS NULL OR t.season_id = $3)
		  AND ($4::timestamptz IS NULL OR t.due_at >= $4)
		  AND ($5 OR t.archived_at IS NULL)
		ORDER BY t.due_at, t.id LIMIT $6`,
		f.Teams, statuses, f.SeasonID, f.DueFrom, f.Archived, limit)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanTask)
}

// PublishTask publishes a draft and opens the assignments of expected:
// errConflict when it is no draft (or archived) any more.
func (s *PostgresStore) PublishTask(ctx context.Context, teamID, id uuid.UUID, expected []uuid.UUID, by uuid.UUID, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE team_tasks SET status = 'published', published_at = $3, updated_by = $4, updated_at = $3
		WHERE id = $1 AND team_group_id = $2 AND status = 'draft' AND archived_at IS NULL`, id, teamID, now, by)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errConflict
	}
	if err := s.openAssignments(ctx, tx, id, expected, by, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// eraseFreeSQL is true while the account the column names is neither
// being erased nor erased: from anonymize_core until Keycloak's identity is
// deleted the person is still in their Groups, and a record that names
// them must not come back (account erasure, ADR 0096).
func eraseFreeSQL(column string) string {
	return `NOT EXISTS (SELECT 1 FROM account_deletion_requests dr WHERE dr.subject_id = ` + column + `)
		AND NOT EXISTS (SELECT 1 FROM users du WHERE du.id = ` + column + ` AND du.account_state <> 'active')`
}

// openAssignments opens the assignments of the people who have none and
// queues each its notice; none for by, who made them (uuid.Nil: nobody).
func (s *PostgresStore) openAssignments(ctx context.Context, tx pgx.Tx, taskID uuid.UUID, people []uuid.UUID, by uuid.UUID, now time.Time) error {
	if len(people) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `
		INSERT INTO team_task_assignments (id, task_id, user_id, created_at, updated_at)
		SELECT gen_random_uuid(), $1, p.uid, $3, $3 FROM (SELECT DISTINCT unnest($2::uuid[]) AS uid) p
		WHERE `+eraseFreeSQL("p.uid")+`
		ON CONFLICT (task_id, user_id) WHERE user_id IS NOT NULL DO NOTHING
		RETURNING id, user_id`, taskID, people, now)
	if err != nil {
		return err
	}
	var opened []uuid.UUID
	var id, person uuid.UUID
	if _, err := pgx.ForEachRow(rows, []any{&id, &person}, func() error {
		if person != by {
			opened = append(opened, id)
		}
		return nil
	}); err != nil {
		return err
	}
	return s.queueAssigned(ctx, tx, opened)
}

// SetTaskArchived archives a task or takes the archive back: errConflict
// when it already is (or is not).
func (s *PostgresStore) SetTaskArchived(ctx context.Context, teamID, id uuid.UUID, archived bool, by uuid.UUID, now time.Time) error {
	var tag interface{ RowsAffected() int64 }
	var err error
	if archived {
		tag, err = s.pool.Exec(ctx, `UPDATE team_tasks SET archived_at = $3, archived_by = $4, updated_by = $4, updated_at = $3
			WHERE id = $1 AND team_group_id = $2 AND archived_at IS NULL`, id, teamID, now, by)
	} else {
		tag, err = s.pool.Exec(ctx, `UPDATE team_tasks SET archived_at = NULL, archived_by = NULL, updated_by = $3, updated_at = $4
			WHERE id = $1 AND team_group_id = $2 AND archived_at IS NOT NULL`, id, teamID, by, now)
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errConflict
	}
	return nil
}

// TasksToSync are the published tasks, not archived, whose due is still
// ahead: the job keeps their assignments in step with their scope.
func (s *PostgresStore) TasksToSync(ctx context.Context, now time.Time) ([]Task, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+taskColumns+` FROM team_tasks t
		WHERE t.status = 'published' AND t.archived_at IS NULL AND t.due_at > $1 ORDER BY t.due_at LIMIT 1000`, now)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanTask)
}

// SyncAssignments opens the assignments of the people of expected who have
// none and marks every named assignment in or out of the scope: who left
// keeps theirs, out of the scope. It answers how many it opened.
func (s *PostgresStore) SyncAssignments(ctx context.Context, taskID uuid.UUID, expected []uuid.UUID, now time.Time) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var status string
	if err := tx.QueryRow(ctx, `SELECT status FROM team_tasks WHERE id = $1 AND archived_at IS NULL AND due_at > $2 FOR SHARE`, taskID, now).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, nil
		}
		return 0, err
	}
	if status != string(TaskPublished) {
		return 0, nil
	}
	var before int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM team_task_assignments WHERE task_id = $1`, taskID).Scan(&before); err != nil {
		return 0, err
	}
	if err := s.openAssignments(ctx, tx, taskID, expected, uuid.Nil, now); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE team_task_assignments SET out_of_scope = NOT (user_id = ANY($2::uuid[])), updated_at = $3
		WHERE task_id = $1 AND user_id IS NOT NULL AND out_of_scope IS DISTINCT FROM NOT (user_id = ANY($2::uuid[]))`,
		taskID, expected, now); err != nil {
		return 0, err
	}
	var after int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM team_task_assignments WHERE task_id = $1`, taskID).Scan(&after); err != nil {
		return 0, err
	}
	return after - before, tx.Commit(ctx)
}

// EnsureAssignment opens the person's assignment of a published task not
// archived whose due is still ahead, if they have none.
func (s *PostgresStore) EnsureAssignment(ctx context.Context, taskID, userID uuid.UUID, now time.Time) error {
	// Every read of a task asks: one statement for who has theirs.
	var missing bool
	if err := s.pool.QueryRow(ctx, `
		SELECT NOT EXISTS (SELECT 1 FROM team_task_assignments a WHERE a.task_id = $1 AND a.user_id = $2)`, taskID, userID).Scan(&missing); err != nil || !missing {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var open bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM team_tasks t
		WHERE t.id = $1 AND t.status = 'published' AND t.archived_at IS NULL AND t.due_at > $2)`, taskID, now).Scan(&open); err != nil || !open {
		return err
	}
	if err := s.openAssignments(ctx, tx, taskID, []uuid.UUID{userID}, uuid.Nil, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const assignmentColumns = `a.id, a.task_id, a.user_id, a.status, a.due_at, a.out_of_scope, a.submitted_at, a.late,
	(SELECT count(*) FROM team_task_submissions s WHERE s.assignment_id = a.id), a.score, a.reviewed_by, a.reviewed_at,
	a.created_at, a.updated_at, a.person_removed_at IS NOT NULL`

func scanAssignment(row pgx.Row) (Assignment, error) {
	var a Assignment
	err := row.Scan(&a.ID, &a.TaskID, &a.UserID, &a.Status, &a.extendedTo, &a.OutOfScope, &a.SubmittedAt, &a.Late,
		&a.Versions, &a.Score, &a.ReviewedBy, &a.ReviewedAt, &a.CreatedAt, &a.UpdatedAt, &a.removed)
	if errors.Is(err, pgx.ErrNoRows) {
		return Assignment{}, ErrNotFound
	}
	if err != nil {
		return Assignment{}, err
	}
	a.CreatedAt, a.UpdatedAt = a.CreatedAt.UTC(), a.UpdatedAt.UTC()
	for _, at := range []**time.Time{&a.extendedTo, &a.SubmittedAt, &a.ReviewedAt} {
		if *at != nil {
			u := (*at).UTC()
			*at = &u
		}
	}
	return a, nil
}

// Assignments are the assignments of the tasks, named ones first by
// person, then those without one.
func (s *PostgresStore) Assignments(ctx context.Context, tasks []uuid.UUID) ([]Assignment, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+assignmentColumns+` FROM team_task_assignments a
		WHERE a.task_id = ANY($1::uuid[]) ORDER BY a.task_id, a.user_id NULLS LAST, a.id`, tasks)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanAssignment)
}

// Assignment is the person's assignment of the task: ErrNotFound for none.
func (s *PostgresStore) Assignment(ctx context.Context, taskID, userID uuid.UUID) (Assignment, error) {
	return scanAssignment(s.pool.QueryRow(ctx, `SELECT `+assignmentColumns+` FROM team_task_assignments a
		WHERE a.task_id = $1 AND a.user_id = $2`, taskID, userID))
}

// MyAssignments are the person's assignments of the tasks.
func (s *PostgresStore) MyAssignments(ctx context.Context, userID uuid.UUID, tasks []uuid.UUID) (map[uuid.UUID]Assignment, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+assignmentColumns+` FROM team_task_assignments a
		WHERE a.user_id = $1 AND a.task_id = ANY($2::uuid[])`, userID, tasks)
	if err != nil {
		return nil, err
	}
	all, err := collect(rows, scanAssignment)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]Assignment, len(all))
	for _, a := range all {
		out[a.TaskID] = a
	}
	return out, nil
}

// Submissions are an assignment's versions, newest first, with their files
// as their Media say.
func (s *PostgresStore) Submissions(ctx context.Context, assignmentID uuid.UUID) ([]Submission, error) {
	rows, err := s.pool.Query(ctx, `SELECT s.id, s.version, s.kind, s.links, s.body, s.late, s.submitted_at, s.content_removed_at IS NOT NULL
		FROM team_task_submissions s WHERE s.assignment_id = $1 ORDER BY s.version DESC`, assignmentID)
	if err != nil {
		return nil, err
	}
	out, err := collect(rows, func(row pgx.Row) (Submission, error) {
		var sub Submission
		err := row.Scan(&sub.ID, &sub.Version, &sub.Kind, &sub.Links, &sub.Text, &sub.Late, &sub.SubmittedAt, &sub.ContentRemoved)
		sub.SubmittedAt = sub.SubmittedAt.UTC()
		sub.Files = []SubmissionFile{}
		if sub.Links == nil {
			sub.Links = []string{}
		}
		return sub, err
	})
	if err != nil || len(out) == 0 {
		return out, err
	}
	ids := make([]uuid.UUID, 0, len(out))
	index := map[uuid.UUID]int{}
	for i, sub := range out {
		ids = append(ids, sub.ID)
		index[sub.ID] = i
	}
	files, err := s.pool.Query(ctx, `SELECT f.submission_id, f.media_id, m.file_name, m.file_type, m.file_size, m.status
		FROM team_task_submission_files f JOIN media m ON m.id = f.media_id
		WHERE f.submission_id = ANY($1::uuid[]) ORDER BY f.submission_id, f.position`, ids)
	if err != nil {
		return nil, err
	}
	defer files.Close()
	for files.Next() {
		var submission uuid.UUID
		var f SubmissionFile
		var status string
		if err := files.Scan(&submission, &f.MediaID, &f.Name, &f.Type, &f.Size, &status); err != nil {
			return nil, err
		}
		f.Scan = scanOf(status)
		i := index[submission]
		out[i].Files = append(out[i].Files, f)
	}
	return out, files.Err()
}

// FileOfAssignment reports whether the Media is a file of one of the
// assignment's submissions.
func (s *PostgresStore) FileOfAssignment(ctx context.Context, assignmentID, mediaID uuid.UUID) (bool, error) {
	var found bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM team_task_submission_files f JOIN team_task_submissions s ON s.id = f.submission_id
		WHERE s.assignment_id = $1 AND f.media_id = $2)`, assignmentID, mediaID).Scan(&found)
	return found, err
}

// errFileTaken: a file the submission names is linked elsewhere than the
// assignment's own submissions.
var errFileTaken = errors.New("workspace: the file is linked elsewhere")

// errAssignmentState: the assignment's status forbids the write (an
// excused or accepted one takes no submission; one without a submission
// no review).
type errAssignmentState struct{ status AssignmentStatus }

func (e errAssignmentState) Error() string { return "workspace: assignment is " + string(e.status) }

// Submit writes the person's next version with its files, under the
// assignment's lock: an excused or accepted assignment takes none, and a
// file linked anywhere but the assignment's own submissions is refused.
func (s *PostgresStore) Submit(ctx context.Context, assignmentID uuid.UUID, kind SubmissionType, in SubmissionInput, late bool, now time.Time) (Submission, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Submission{}, err
	}
	defer tx.Rollback(ctx)
	var status AssignmentStatus
	if err := tx.QueryRow(ctx, `SELECT status FROM team_task_assignments WHERE id = $1 FOR UPDATE`, assignmentID).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Submission{}, ErrNotFound
		}
		return Submission{}, err
	}
	if status == AssignmentExcused || status == AssignmentAccepted {
		return Submission{}, errAssignmentState{status: status}
	}
	if len(in.Files) > 0 {
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM media_attachments ma
			WHERE ma.media_id = ANY($2::uuid[])
			  AND NOT (ma.owner_service = 'core' AND ma.owner_type = 'team_task_submission' AND ma.role = 'team_submission'
			           AND ma.owner_id IN (SELECT s.id::text FROM team_task_submissions s WHERE s.assignment_id = $1))
		) OR EXISTS (
			SELECT 1 FROM team_task_submission_files f JOIN team_task_submissions s ON s.id = f.submission_id
			WHERE f.media_id = ANY($2::uuid[]) AND s.assignment_id <> $1
		)`, assignmentID, in.Files).Scan(&taken); err != nil {
			return Submission{}, err
		}
		if taken {
			return Submission{}, errFileTaken
		}
	}
	sub := Submission{ID: uuid.New(), Kind: kind, Links: in.Links, Text: in.Text, Late: late, SubmittedAt: now, Files: []SubmissionFile{}}
	if err := tx.QueryRow(ctx, `
		INSERT INTO team_task_submissions (id, assignment_id, version, kind, links, body, late, submitted_at)
		VALUES ($1, $2, (SELECT COALESCE(max(version), 0) + 1 FROM team_task_submissions WHERE assignment_id = $2), $3, $4, $5, $6, $7)
		RETURNING version`, sub.ID, assignmentID, kind, in.Links, in.Text, late, now).Scan(&sub.Version); err != nil {
		return Submission{}, err
	}
	for i, id := range in.Files {
		if _, err := tx.Exec(ctx, `INSERT INTO team_task_submission_files (submission_id, media_id, position) VALUES ($1, $2, $3)`,
			sub.ID, id, i); err != nil {
			return Submission{}, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE team_task_assignments SET status = 'submitted', submitted_at = $2, late = $3, updated_at = $2
		WHERE id = $1`, assignmentID, now, late); err != nil {
		return Submission{}, err
	}
	return sub, tx.Commit(ctx)
}

// errSubmissionChanged: the review names a version that is not the
// assignment's last any more.
var errSubmissionChanged = errors.New("workspace: a newer version came meanwhile")

// Review writes a review of an assignment's last version (version; a
// submitted, returned or accepted assignment): its status, score and
// reviewer, the person's own due when extension is set (a return's), and
// the review in its conversation. The person's notice is queued with it; a
// reviewer never reviews their own (taskAccess.reviewer).
func (s *PostgresStore) Review(ctx context.Context, assignmentID uuid.UUID, version int, decision string, score *int, comment string,
	extension *time.Time, by uuid.UUID, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	task, module, err := taskModule(ctx, tx, assignmentID)
	if err != nil {
		return err
	}
	var status AssignmentStatus
	if err := tx.QueryRow(ctx, `SELECT status FROM team_task_assignments WHERE id = $1 FOR UPDATE`, assignmentID).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if status != AssignmentSubmitted && status != AssignmentReturned && status != AssignmentAccepted {
		return errAssignmentState{status: status}
	}
	var last int
	if err := tx.QueryRow(ctx, `SELECT COALESCE(max(version), 0) FROM team_task_submissions WHERE assignment_id = $1`, assignmentID).Scan(&last); err != nil {
		return err
	}
	if last != version {
		return errSubmissionChanged
	}
	if extension != nil {
		if _, err := tx.Exec(ctx, `UPDATE team_task_assignments SET due_at = $2 WHERE id = $1`, assignmentID, *extension); err != nil {
			return err
		}
	}
	next := AssignmentAccepted
	if decision == DecisionReturn {
		next = AssignmentReturned
	}
	if _, err := tx.Exec(ctx, `UPDATE team_task_assignments SET status = $2, score = $3, reviewed_by = $4, reviewed_at = $5,
		updated_by = $4, updated_at = $5 WHERE id = $1`, assignmentID, next, score, by, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO team_task_comments (id, assignment_id, author_id, body, decision, score, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, uuid.New(), assignmentID, by, comment, decision, score, now); err != nil {
		return err
	}
	if err := s.queueReviewed(ctx, tx, assignmentID); err != nil {
		return err
	}
	if next == AssignmentReturned && s.notifyTasks.Load() {
		if err := dropDueMove(ctx, tx, assignmentID); err != nil {
			return err
		}
	}
	if err := syncModules(ctx, tx, &task, module); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// UpdateAssignment sets the person's own due (when set) and excuses them
// or takes the excuse back (to submitted when they have a submission, else
// assigned).
func (s *PostgresStore) UpdateAssignment(ctx context.Context, assignmentID uuid.UUID, due Nullable[time.Time], excused *bool, by uuid.UUID, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	task, module, err := taskModule(ctx, tx, assignmentID)
	if err != nil {
		return err
	}
	var before map[uuid.UUID]time.Time
	if due.Set {
		if before, err = s.duesBefore(ctx, tx, `a.id = $1`, assignmentID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE team_task_assignments SET due_at = $2, updated_by = $3, updated_at = $4 WHERE id = $1`,
			assignmentID, due.Value, by, now); err != nil {
			return err
		}
	}
	if excused != nil {
		if _, err := tx.Exec(ctx, `UPDATE team_task_assignments SET status = CASE
				WHEN $2 THEN 'excused'
				WHEN status <> 'excused' THEN status
				WHEN submitted_at IS NOT NULL THEN 'submitted'
				ELSE 'assigned' END,
			score = CASE WHEN $2 THEN NULL ELSE score END,
			reviewed_by = CASE WHEN $2 THEN NULL ELSE reviewed_by END,
			reviewed_at = CASE WHEN $2 THEN NULL ELSE reviewed_at END, updated_by = $3, updated_at = $4
			WHERE id = $1`, assignmentID, *excused, by, now); err != nil {
			return err
		}
		if err := syncModules(ctx, tx, &task, module); err != nil {
			return err
		}
	}
	if err := queueDueMoves(ctx, tx, before); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ExtendMissing moves the due of the task's people who have not submitted
// (assigned, in the scope) to due, only forward: a person whose own due is
// later already keeps it. It answers how many moved.
func (s *PostgresStore) ExtendMissing(ctx context.Context, taskID uuid.UUID, due time.Time, by uuid.UUID, now time.Time) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	before, err := s.duesBefore(ctx, tx, `a.task_id = $1`, taskID)
	if err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `UPDATE team_task_assignments a SET due_at = $2, updated_by = $3, updated_at = $4
		FROM team_tasks t
		WHERE t.id = a.task_id AND a.task_id = $1 AND a.status = 'assigned' AND NOT a.out_of_scope AND a.user_id IS NOT NULL
		  AND GREATEST(COALESCE(a.due_at, t.due_at), t.due_at) < $2`, taskID, due, by, now)
	if err != nil {
		return 0, err
	}
	if err := queueDueMoves(ctx, tx, before); err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), tx.Commit(ctx)
}

// Comments are an assignment's conversation, oldest first.
func (s *PostgresStore) Comments(ctx context.Context, assignmentID uuid.UUID) ([]Comment, error) {
	rows, err := s.pool.Query(ctx, `SELECT c.id, c.author_id, c.body, c.decision, c.score, c.created_at
		FROM team_task_comments c WHERE c.assignment_id = $1 ORDER BY c.created_at, c.id`, assignmentID)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row pgx.Row) (Comment, error) {
		var c Comment
		err := row.Scan(&c.ID, &c.AuthorID, &c.Body, &c.Decision, &c.Score, &c.CreatedAt)
		c.CreatedAt = c.CreatedAt.UTC()
		return c, err
	})
}

// AddComment writes an entry of an assignment's conversation.
func (s *PostgresStore) AddComment(ctx context.Context, assignmentID, author uuid.UUID, body string, now time.Time) (Comment, error) {
	c := Comment{ID: uuid.New(), AuthorID: &author, Body: body, CreatedAt: now}
	_, err := s.pool.Exec(ctx, `INSERT INTO team_task_comments (id, assignment_id, author_id, body, created_at) VALUES ($1, $2, $3, $4, $5)`,
		c.ID, assignmentID, author, body, now)
	return c, err
}
