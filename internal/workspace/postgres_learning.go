package workspace

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The courses', modules' and resources' store (migration 20261223150000).

const courseColumns = `co.id, co.team_group_id, co.title, co.summary,
	COALESCE((SELECT array_agg(sc.group_id::text ORDER BY sc.group_id) FROM team_course_scope sc WHERE sc.course_id = co.id), '{}'),
	co.created_by, co.created_at, co.updated_at, co.archived_at`

func utcOf(times ...**time.Time) {
	for _, at := range times {
		if *at != nil {
			u := (*at).UTC()
			*at = &u
		}
	}
}

func scanCourse(row pgx.Row) (Course, error) {
	var co Course
	err := row.Scan(&co.ID, &co.TeamGroupID, &co.Title, &co.Summary, &co.Scope, &co.CreatedBy, &co.CreatedAt, &co.UpdatedAt, &co.ArchivedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Course{}, ErrNotFound
	}
	co.CreatedAt, co.UpdatedAt = co.CreatedAt.UTC(), co.UpdatedAt.UTC()
	utcOf(&co.ArchivedAt)
	return co, err
}

// lockLibrary keeps two requests from passing a Team's limit together: the
// count and the write are under one transaction lock.
func lockLibrary(ctx context.Context, tx pgx.Tx, team uuid.UUID) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('team_learning:' || $1::text, 0))`, team)
	return err
}

func courseRoom(ctx context.Context, tx pgx.Tx, team uuid.UUID) error {
	if err := lockLibrary(ctx, tx, team); err != nil {
		return err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM team_courses WHERE team_group_id = $1 AND archived_at IS NULL`, team).Scan(&n); err != nil {
		return err
	}
	if n >= MaxCourses {
		return tooMany(CodeTooManyCourses, "a Team has at most 100 courses; archive one", MaxCourses)
	}
	return nil
}

// CreateCourse writes a new course with its scope.
func (s *PostgresStore) CreateCourse(ctx context.Context, co Course) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := courseRoom(ctx, tx, co.TeamGroupID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO team_courses (id, team_group_id, title, summary, created_by, created_at, updated_by, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $5, $6)`, co.ID, co.TeamGroupID, co.Title, co.Summary, co.CreatedBy, co.CreatedAt); err != nil {
		return err
	}
	if err := writeScope(ctx, tx, "team_course_scope", "course_id", co.ID, co.Scope); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// decidedOn reports whether a record's scope and archive are still what the
// caller's right was decided on.
func decidedOn(was, scope []string, wasArchived, archived *time.Time) bool {
	return slices.Equal(was, scope) && (wasArchived == nil) == (archived == nil) && (archived == nil || archived.Equal(*wasArchived))
}

// lockedCourse locks the course and reads it as it is then: errConflict when
// it is no longer was in what the caller's right was decided on.
func lockedCourse(ctx context.Context, tx pgx.Tx, was Course) (Course, error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM team_courses WHERE id = $1 FOR NO KEY UPDATE`, was.ID); err != nil {
		return Course{}, err
	}
	co, err := scanCourse(tx.QueryRow(ctx, `SELECT `+courseColumns+` FROM team_courses co WHERE co.id = $1`, was.ID))
	if err == nil && !decidedOn(was.Scope, co.Scope, was.ArchivedAt, co.ArchivedAt) {
		err = errConflict
	}
	return co, err
}

// UpdateCourse writes what in has over the course as it is once locked, so a
// field in leaves out keeps what somebody else wrote meanwhile; in.Scope is
// the scope's group ids. errConflict as lockedCourse.
func (s *PostgresStore) UpdateCourse(ctx context.Context, was Course, in CourseInput, by uuid.UUID, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if in.Archived != nil && !*in.Archived && was.ArchivedAt != nil {
		if err := courseRoom(ctx, tx, was.TeamGroupID); err != nil {
			return err
		}
	}
	co, err := lockedCourse(ctx, tx, was)
	if err != nil {
		return err
	}
	if co, err = in.applyTo(co); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE team_courses SET title = $2, summary = $3, updated_by = $4, updated_at = $5,
			archived_at = CASE WHEN $6::boolean IS NULL THEN archived_at WHEN $6 THEN COALESCE(archived_at, $5) END,
			archived_by = CASE WHEN $6::boolean IS NULL THEN archived_by WHEN $6 THEN COALESCE(archived_by, $4) END
		WHERE id = $1`, co.ID, co.Title, co.Summary, by, now, in.Archived); err != nil {
		return err
	}
	if in.Scope != nil {
		if err := writeScope(ctx, tx, "team_course_scope", "course_id", co.ID, *in.Scope); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// GetCourse reads one course of the Team, archived or not.
func (s *PostgresStore) GetCourse(ctx context.Context, teamID, id uuid.UUID) (Course, error) {
	return scanCourse(s.pool.QueryRow(ctx, `SELECT `+courseColumns+` FROM team_courses co WHERE co.id = $1 AND co.team_group_id = $2`, id, teamID))
}

// ListCourses lists the Team's courses, the archived ones too when archived,
// oldest first.
func (s *PostgresStore) ListCourses(ctx context.Context, teamID uuid.UUID, archived bool) ([]Course, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+courseColumns+` FROM team_courses co
		WHERE co.team_group_id = $1 AND ($2 OR co.archived_at IS NULL) ORDER BY co.created_at, co.id LIMIT 1000`, teamID, archived)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanCourse)
}

const moduleColumns = `mo.id, mo.course_id, mo.position, mo.title, mo.summary, to_char(mo.starts_on, 'YYYY-MM-DD'), mo.completion,
	mo.created_at, mo.updated_at, mo.archived_at`

func scanModule(row pgx.Row) (Module, error) {
	var m Module
	err := row.Scan(&m.ID, &m.CourseID, &m.Position, &m.Title, &m.Summary, &m.StartsOn, &m.Completion, &m.CreatedAt, &m.UpdatedAt, &m.ArchivedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Module{}, ErrNotFound
	}
	m.CreatedAt, m.UpdatedAt = m.CreatedAt.UTC(), m.UpdatedAt.UTC()
	utcOf(&m.ArchivedAt)
	return m, err
}

// Modules are the courses' modules in order, each course's archived ones
// last when archived.
func (s *PostgresStore) Modules(ctx context.Context, courses []uuid.UUID, archived bool) ([]Module, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+moduleColumns+` FROM team_course_modules mo
		WHERE mo.course_id = ANY($1::uuid[]) AND ($2 OR mo.archived_at IS NULL)
		ORDER BY mo.course_id, mo.archived_at IS NOT NULL, mo.position, mo.created_at, mo.id`, courses, archived)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanModule)
}

// GetModule reads one module; its course says whose it is.
func (s *PostgresStore) GetModule(ctx context.Context, id uuid.UUID) (Module, error) {
	return scanModule(s.pool.QueryRow(ctx, `SELECT `+moduleColumns+` FROM team_course_modules mo WHERE mo.id = $1`, id))
}

// moduleRoom locks the course, so its modules' order has one writer, and
// refuses one module more than its limit.
func moduleRoom(ctx context.Context, tx pgx.Tx, course uuid.UUID, more bool) error {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM team_courses WHERE id = $1 FOR NO KEY UPDATE`, course); err != nil || !more {
		return err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM team_course_modules WHERE course_id = $1 AND archived_at IS NULL`, course).Scan(&n); err != nil {
		return err
	}
	if n >= MaxCourseModules {
		return tooMany(CodeTooManyModules, "a course has at most 100 modules; archive one", MaxCourseModules)
	}
	return nil
}

// orderModules numbers the course's modules 1, 2, … again; moved goes to
// position to (past the end: the end) when it is among them.
func orderModules(ctx context.Context, tx pgx.Tx, course uuid.UUID, moved *uuid.UUID, to int) error {
	rows, err := tx.Query(ctx, `SELECT id FROM team_course_modules WHERE course_id = $1 AND archived_at IS NULL
		ORDER BY position, created_at, id`, course)
	if err != nil {
		return err
	}
	order, err := collect(rows, func(row pgx.Row) (uuid.UUID, error) {
		var id uuid.UUID
		return id, row.Scan(&id)
	})
	if err != nil {
		return err
	}
	if moved != nil {
		if at := slices.Index(order, *moved); at >= 0 {
			order = slices.Delete(order, at, at+1)
			order = slices.Insert(order, min(to-1, len(order)), *moved)
		}
	}
	_, err = tx.Exec(ctx, `UPDATE team_course_modules mo SET position = o.n
		FROM unnest($1::uuid[]) WITH ORDINALITY AS o(id, n) WHERE mo.id = o.id AND mo.position <> o.n`, order)
	return err
}

// CreateModule writes a new module at its position.
func (s *PostgresStore) CreateModule(ctx context.Context, m Module, by uuid.UUID) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := moduleRoom(ctx, tx, m.CourseID, true); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO team_course_modules (id, course_id, position, title, summary, starts_on, completion,
			created_by, created_at, updated_by, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6::text::date, $7, $8, $9, $8, $9)`,
		m.ID, m.CourseID, m.Position, m.Title, m.Summary, m.StartsOn, m.Completion, by, m.CreatedAt); err != nil {
		return err
	}
	if err := orderModules(ctx, tx, m.CourseID, &m.ID, m.Position); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// UpdateModule writes what in has over the module as it is once locked, its
// place when in has one, and its archive; a module that completes by task
// from now on completes for who had one accepted. errConflict when the
// course's scope or either's archive changed since course and was were read.
func (s *PostgresStore) UpdateModule(ctx context.Context, course Course, was Module, in ModuleInput, by uuid.UUID, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := moduleRoom(ctx, tx, course.ID, was.ArchivedAt != nil && in.Archived != nil && !*in.Archived); err != nil {
		return err
	}
	if _, err := lockedCourse(ctx, tx, course); err != nil {
		return err
	}
	m, err := scanModule(tx.QueryRow(ctx, `SELECT `+moduleColumns+` FROM team_course_modules mo WHERE mo.id = $1 FOR NO KEY UPDATE`, was.ID))
	if err != nil {
		return err
	}
	if !decidedOn(nil, nil, was.ArchivedAt, m.ArchivedAt) {
		return errConflict
	}
	if m, err = in.applyTo(m); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE team_course_modules SET title = $2, summary = $3, starts_on = $4::text::date, completion = $5,
			updated_by = $6, updated_at = $7,
			archived_at = CASE WHEN $8::boolean IS NULL THEN archived_at WHEN $8 THEN COALESCE(archived_at, $7) END,
			archived_by = CASE WHEN $8::boolean IS NULL THEN archived_by WHEN $8 THEN COALESCE(archived_by, $6) END
		WHERE id = $1`, m.ID, m.Title, m.Summary, m.StartsOn, m.Completion, by, now, in.Archived); err != nil {
		return err
	}
	var id *uuid.UUID
	if in.Position != nil {
		id = &m.ID
	}
	if err := orderModules(ctx, tx, m.CourseID, id, m.Position); err != nil {
		return err
	}
	if err := syncModules(ctx, tx, nil, &m.ID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ModulesDone are the modules' completions, by module; with person, theirs
// alone.
func (s *PostgresStore) ModulesDone(ctx context.Context, modules []uuid.UUID, person *uuid.UUID) (map[uuid.UUID][]ModuleDone, error) {
	out := map[uuid.UUID][]ModuleDone{}
	if len(modules) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT module_id, user_id, completed_at, source FROM team_module_progress
		WHERE module_id = ANY($1::uuid[]) AND ($2::uuid IS NULL OR user_id = $2) ORDER BY module_id, completed_at, id`, modules, person)
	if err != nil {
		return nil, err
	}
	all, err := collect(rows, func(row pgx.Row) (ModuleDone, error) {
		var d ModuleDone
		err := row.Scan(&d.moduleID, &d.userID, &d.CompletedAt, &d.Source)
		d.CompletedAt = d.CompletedAt.UTC()
		return d, err
	})
	if err != nil {
		return nil, err
	}
	for _, d := range all {
		out[d.moduleID] = append(out[d.moduleID], d)
	}
	return out, nil
}

// CompleteModule writes the person's own completion of a module, or takes
// it back. A module that completes by task takes neither; a completion an
// accepted task gave stays the task's.
func (s *PostgresStore) CompleteModule(ctx context.Context, module, person uuid.UUID, done bool, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var completion ModuleCompletion
	var source *ProgressSource
	err = tx.QueryRow(ctx, `SELECT mo.completion FROM team_course_modules mo WHERE mo.id = $1 FOR SHARE`, module).Scan(&completion)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `SELECT (SELECT source FROM team_module_progress WHERE module_id = $1 AND user_id = $2)`, module, person).Scan(&source); err != nil {
		return err
	}
	byTask := source != nil && *source == ProgressTask
	if completion == CompletionTask || byTask && !done {
		return problem(http.StatusConflict, CodeModuleByTask, "the module completes once its task is accepted")
	}
	if done {
		_, err = tx.Exec(ctx, `INSERT INTO team_module_progress (id, module_id, user_id, completed_at, source)
			SELECT gen_random_uuid(), $1, p.uid, $3, 'manual' FROM (SELECT $2::uuid AS uid) p WHERE `+eraseFreeSQL("p.uid")+`
			ON CONFLICT (module_id, user_id) WHERE user_id IS NOT NULL DO NOTHING`, module, person, now)
	} else {
		_, err = tx.Exec(ctx, `DELETE FROM team_module_progress WHERE module_id = $1 AND user_id = $2 AND source <> 'task'`, module, person)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// taskModule is the module of an assignment's task, the task held against a
// change of it until the transaction ends, so an acceptance and a task's
// move to another module see one another.
func taskModule(ctx context.Context, tx pgx.Tx, assignmentID uuid.UUID) (task uuid.UUID, module *uuid.UUID, err error) {
	err = tx.QueryRow(ctx, `SELECT t.id, t.module_id FROM team_tasks t
		WHERE t.id = (SELECT a.task_id FROM team_task_assignments a WHERE a.id = $1) FOR SHARE`, assignmentID).Scan(&task, &module)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return task, module, err
}

// syncModules brings the modules' completions in step with their tasks'
// accepted assignments, after task changed (its review, an excuse, its
// module). A module that completes by task completes for who has one
// accepted; one is enough. A completion a task gave goes, however the module
// completes by now, from who has an assignment of task and no accepted one
// of the module's any more; what an anonymous assignment gave stays. Without
// task (how the module completes changed) none goes.
func syncModules(ctx context.Context, tx pgx.Tx, task *uuid.UUID, modules ...*uuid.UUID) error {
	var held []uuid.UUID
	for _, id := range modules {
		if id != nil && !slices.Contains(held, *id) {
			held = append(held, *id)
		}
	}
	if len(held) == 0 {
		return nil
	}
	// Locked whatever completes them: how is read off the locked rows, so a
	// change of it that commits meanwhile is seen here or sees this one.
	rows, err := tx.Query(ctx, `SELECT id, completion FROM team_course_modules WHERE id = ANY($1::uuid[]) ORDER BY id FOR NO KEY UPDATE`, held)
	if err != nil {
		return err
	}
	locked, err := collect(rows, func(row pgx.Row) (Module, error) {
		var m Module
		return m, row.Scan(&m.ID, &m.Completion)
	})
	if err != nil {
		return err
	}
	if task != nil {
		if _, err := tx.Exec(ctx, `DELETE FROM team_module_progress mp
			WHERE mp.module_id = ANY($1::uuid[]) AND mp.source = 'task'
			  AND EXISTS (SELECT 1 FROM team_task_assignments a WHERE a.task_id = $2 AND a.user_id = mp.user_id)
			  AND NOT EXISTS (SELECT 1 FROM team_task_assignments a JOIN team_tasks t ON t.id = a.task_id
				WHERE t.module_id = mp.module_id AND a.user_id = mp.user_id AND a.status = 'accepted')`, held, *task); err != nil {
			return err
		}
	}
	var byTask []uuid.UUID
	for _, m := range locked {
		if m.Completion == CompletionTask {
			byTask = append(byTask, m.ID)
		}
	}
	if len(byTask) == 0 {
		return nil
	}
	// A completion that already lost its person (two Seasons later) is not
	// written again for them.
	_, err = tx.Exec(ctx, `INSERT INTO team_module_progress (id, module_id, user_id, completed_at, source)
		SELECT gen_random_uuid(), d.module_id, d.user_id, d.at, 'task' FROM (
			SELECT t.module_id, a.user_id, min(COALESCE(a.reviewed_at, a.updated_at)) AS at
			FROM team_task_assignments a JOIN team_tasks t ON t.id = a.task_id
			WHERE t.module_id = ANY($1::uuid[]) AND a.status = 'accepted' AND a.user_id IS NOT NULL
			GROUP BY t.module_id, a.user_id) d
		WHERE `+eraseFreeSQL("d.user_id")+`
		  AND NOT EXISTS (SELECT 1 FROM team_module_progress old WHERE old.module_id = d.module_id AND old.user_id IS NULL
			AND old.source = 'task' AND old.completed_at = d.at)
		ON CONFLICT (module_id, user_id) WHERE user_id IS NOT NULL DO NOTHING`, byTask)
	return err
}

const resourceColumns = `r.id, r.team_group_id, r.season_id, r.module_id, r.kind, r.title, r.url, r.note, r.tags,
	COALESCE((SELECT array_agg(sc.group_id::text ORDER BY sc.group_id) FROM team_resource_scope sc WHERE sc.resource_id = r.id), '{}'),
	r.created_by, r.created_at, r.updated_at, r.archived_at, r.archived_by, r.file_removed_at IS NOT NULL,
	m.id, m.file_name, m.file_type, m.file_size, m.status`

const resourceTables = ` FROM team_resources r LEFT JOIN media m ON m.id = r.media_id `

func scanResource(row pgx.Row) (Resource, error) {
	var r Resource
	var mediaID *uuid.UUID
	var name, kind, status *string
	var size *int64
	err := row.Scan(&r.ID, &r.TeamGroupID, &r.SeasonID, &r.ModuleID, &r.Kind, &r.Title, &r.URL, &r.note, &r.Tags, &r.Scope,
		&r.AddedBy.UserID, &r.CreatedAt, &r.UpdatedAt, &r.ArchivedAt, &r.archivedBy, &r.FileRemoved, &mediaID, &name, &kind, &size, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return Resource{}, ErrNotFound
	}
	if err != nil {
		return Resource{}, err
	}
	if r.Kind == ResourceNote {
		note := r.note
		r.Note, r.Excerpt = &note, beginning(note)
	}
	if mediaID != nil {
		r.File = &SubmissionFile{MediaID: *mediaID, Name: *name, Type: *kind, Size: *size, Scan: scanOf(*status)}
	}
	r.CreatedAt, r.UpdatedAt = r.CreatedAt.UTC(), r.UpdatedAt.UTC()
	utcOf(&r.ArchivedAt)
	return r, nil
}

// scanOf is a Media's scan state from its status.
func scanOf(status string) string {
	switch status {
	case "scanning":
		return ScanPending
	case "rejected":
		return ScanRejected
	}
	return ScanClean
}

// resourceRoom refuses one resource more than the Team's limit, or, with
// own above 0, than the person's.
func resourceRoom(ctx context.Context, tx pgx.Tx, team, by uuid.UUID, own int) error {
	if err := lockLibrary(ctx, tx, team); err != nil {
		return err
	}
	var all, mine int
	if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE created_by = $2) FROM team_resources
		WHERE team_group_id = $1 AND archived_at IS NULL`, team, by).Scan(&all, &mine); err != nil {
		return err
	}
	switch {
	case all >= MaxResources:
		return tooMany(CodeTooManyResources, "a Team has at most 500 resources; archive one", MaxResources)
	case own > 0 && mine >= own:
		return tooMany(CodeTooManyOwnResources, "you added as many resources as one person may; archive one", own)
	}
	return nil
}

// CreateResource writes a new resource; mediaID is its file. errFileTaken
// when the file is linked somewhere already. own bounds what the person
// added (0: not at all).
func (s *PostgresStore) CreateResource(ctx context.Context, r Resource, mediaID *uuid.UUID, own int, by uuid.UUID) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := resourceRoom(ctx, tx, r.TeamGroupID, by, own); err != nil {
		return err
	}
	if mediaID != nil {
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM media_attachments WHERE media_id = $1)`, *mediaID).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return errFileTaken
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO team_resources (id, team_group_id, season_id, module_id, kind, title, url, note, tags, media_id,
			created_by, created_at, updated_by, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $11, $12)`,
		r.ID, r.TeamGroupID, r.SeasonID, r.ModuleID, r.Kind, r.Title, r.URL, r.note, r.Tags, mediaID, by, r.CreatedAt); err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.ConstraintName == "team_resources_media_key" {
			return errFileTaken
		}
		return err
	}
	if err := writeScope(ctx, tx, "team_resource_scope", "resource_id", r.ID, r.Scope); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// UpdateResource writes what in has over the resource as it is once locked,
// as UpdateCourse; never its kind or file. own bounds what the person added
// when they take an archive back (0: not at all).
func (s *PostgresStore) UpdateResource(ctx context.Context, was Resource, in ResourceInput, own int, by uuid.UUID, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if in.Archived != nil && !*in.Archived && was.ArchivedAt != nil {
		if err := resourceRoom(ctx, tx, was.TeamGroupID, by, own); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM team_resources WHERE id = $1 FOR NO KEY UPDATE`, was.ID); err != nil {
		return err
	}
	r, err := scanResource(tx.QueryRow(ctx, `SELECT `+resourceColumns+resourceTables+`WHERE r.id = $1`, was.ID))
	if err != nil {
		return err
	}
	if !decidedOn(was.Scope, r.Scope, was.ArchivedAt, r.ArchivedAt) {
		return errConflict
	}
	// Texts an account erasure cleared are checked once they are written
	// again, not when the resource is archived or moved.
	if in.Title != nil || in.URL != nil || in.Note != nil || in.Tags != nil {
		if r, err = in.applyTo(r); err != nil {
			return err
		}
	}
	if in.ModuleID.Set {
		r.ModuleID = in.ModuleID.Value
	}
	if _, err := tx.Exec(ctx, `UPDATE team_resources SET module_id = $2, title = $3, url = $4, note = $5, tags = $6, updated_by = $7, updated_at = $8,
			archived_at = CASE WHEN $9::boolean IS NULL THEN archived_at WHEN $9 THEN COALESCE(archived_at, $8) END,
			archived_by = CASE WHEN $9::boolean IS NULL THEN archived_by WHEN $9 THEN COALESCE(archived_by, $7) END
		WHERE id = $1`, r.ID, r.ModuleID, r.Title, r.URL, r.note, r.Tags, by, now, in.Archived); err != nil {
		return err
	}
	if in.Scope != nil {
		if err := writeScope(ctx, tx, "team_resource_scope", "resource_id", r.ID, *in.Scope); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// GetResource reads one resource of the Team, archived or not.
func (s *PostgresStore) GetResource(ctx context.Context, teamID, id uuid.UUID) (Resource, error) {
	return scanResource(s.pool.QueryRow(ctx, `SELECT `+resourceColumns+resourceTables+`WHERE r.id = $1 AND r.team_group_id = $2`, id, teamID))
}

// ListResources lists the Team's resources q asks for, the newest first.
func (s *PostgresStore) ListResources(ctx context.Context, teamID uuid.UUID, q ResourceQuery) ([]Resource, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+resourceColumns+resourceTables+`
		WHERE r.team_group_id = $1 AND ($2 OR r.archived_at IS NULL)
		  AND ($3 = '' OR strpos(core_name_fold(concat_ws(E'\n', r.title, r.url, r.note, array_to_string(r.tags, E'\n'))), core_name_fold($3)) > 0)
		  AND ($4 = '' OR EXISTS (SELECT 1 FROM unnest(r.tags) tag WHERE core_name_fold(tag) = core_name_fold($4)))
		  AND ($5::uuid IS NULL OR r.module_id = $5)
		  AND ($6 = '' OR r.kind = $6)
		ORDER BY r.created_at DESC, r.id LIMIT 2000`, teamID, q.Archived, q.Text, q.Tag, q.ModuleID, string(q.Kind))
	if err != nil {
		return nil, err
	}
	return collect(rows, scanResource)
}
