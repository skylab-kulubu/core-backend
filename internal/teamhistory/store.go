package teamhistory

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// The refusals of a write.
var (
	// ErrNobody: not one person of the source is somebody of the Team, so
	// the source or the Team is most likely the wrong one.
	ErrNobody = errors.New("nobody of the source is in the Team")
	// ErrFull: the Team's courses or resources would pass their limit.
	ErrFull = errors.New("the Team's courses or resources would pass their limit")
	// ErrAddedBy: the account the notes are to name is not active, or not
	// in the Team.
	ErrAddedBy = errors.New("the account to name on the notes is no active account in the Team")
)

// Match finds the account of each person of the source: the one enabled
// account their address is proven to be of (commpref.VerifiedAddress), if it
// is in the Team now. Everybody else is counted and left out; somebody
// invited who has not accepted is not in the Team. leftOut are the source's
// numbers of people not to import.
func (p *Plan) Match(addresses map[string]commpref.VerifiedAddress, team map[uuid.UUID]identity.Person, leftOut map[int64]bool, counts *Counts) map[int64]uuid.UUID {
	for _, name := range []string{"people_without_an_account", "people_with_an_address_of_two_accounts", "people_with_a_disabled_account", "people_not_in_the_team", "people_left_out", "people_named_otherwise"} {
		counts.Add(name, 0)
	}
	out := map[int64]uuid.UUID{}
	for person, of := range p.people {
		found := addresses[identity.NormalizeAddress(of.address)]
		owner, ok := found.Owner()
		account, inTeam := team[owner]
		switch {
		case leftOut[person]:
			counts.Add("people_left_out", 1)
		case len(found.Holders) == 0:
			counts.Add("people_without_an_account", 1)
		case len(found.Holders) > 1:
			counts.Add("people_with_an_address_of_two_accounts", 1)
		case !ok:
			counts.Add("people_with_a_disabled_account", 1)
		case !inTeam:
			counts.Add("people_not_in_the_team", 1)
		default:
			out[person] = owner
			counts.Add("people_named_otherwise", boolIndex(!sameName(of.name, accountName(account))))
		}
	}
	return out
}

func accountName(p identity.Person) string { return clean(p.FirstName+" "+p.LastName, false) }

var plainLetters = strings.NewReplacer("ç", "c", "ğ", "g", "ı", "i", "i\u0307", "i", "ö", "o", "ş", "s", "ü", "u", "â", "a", "î", "i", "û", "u")

// sameName reports whether two names have a word in common, whatever their
// case and Turkish letters.
func sameName(a, b string) bool {
	words := func(name string) []string { return strings.Fields(plainLetters.Replace(strings.ToLower(name))) }
	other := words(b)
	return slices.ContainsFunc(words(a), func(word string) bool { return slices.Contains(other, word) })
}

// Matches lists who matched whom for the one who runs the import: a line a
// person with the source's number, name and address of them and the
// account's name, those named otherwise first. It is personal data: never
// printed, only written where the caller's own eyes read it.
func (p *Plan) Matches(accounts map[int64]uuid.UUID, team map[uuid.UUID]identity.Person) string {
	type line struct {
		same   bool
		person int64
	}
	lines := make([]line, 0, len(accounts))
	for person, id := range accounts {
		lines = append(lines, line{sameName(p.people[person].name, accountName(team[id])), person})
	}
	slices.SortFunc(lines, func(a, b line) int {
		return cmp.Or(cmp.Compare(boolIndex(a.same), boolIndex(b.same)), cmp.Compare(a.person, b.person))
	})
	var b strings.Builder
	b.WriteString("name\tsource id\tsource name\tsource address\taccount name\n")
	for _, l := range lines {
		of := p.people[l.person]
		fmt.Fprintf(&b, "%s\t%d\t%s\t%s\t%s\n", [2]string{"DIFFERS", "same"}[boolIndex(l.same)], l.person, of.name, clean(of.address, false), accountName(team[accounts[l.person]]))
	}
	return b.String()
}

// begin starts a run's transaction: one that can only read unless apply. An
// applied run holds the Team's import and its learning library.
func begin(ctx context.Context, pool *pgxpool.Pool, team uuid.UUID, apply bool) (pgx.Tx, error) {
	mode := pgx.TxOptions{AccessMode: pgx.ReadOnly}
	if apply {
		mode.AccessMode = pgx.ReadWrite
	}
	tx, err := pool.BeginTx(ctx, mode)
	if err != nil || !apply {
		return tx, err
	}
	for _, sql := range []string{`SET LOCAL lock_timeout = '10s'`, `SET LOCAL statement_timeout = '2min'`} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return nil, errors.Join(err, tx.Rollback(ctx))
		}
	}
	// The second is the workspace's own (lockLibrary): its limits and this
	// run's count see one another.
	for _, lock := range []string{"team_history_import:", "team_learning:"} {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0))`, lock+team.String()); err != nil {
			return nil, errors.Join(err, tx.Rollback(ctx))
		}
	}
	return tx, nil
}

func idsOf(ctx context.Context, tx pgx.Tx, sql string, args ...any) (map[uuid.UUID]bool, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	out := make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, err
}

func list(ids map[uuid.UUID]bool) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	slices.SortFunc(out, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	return out
}

// pair is a person in a meeting, a task or a module.
type pair struct{ of, person uuid.UUID }

func pairsOf(ctx context.Context, tx pgx.Tx, sql string, args ...any) (map[pair]bool, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	out := map[pair]bool{}
	var of, person uuid.UUID
	_, err = pgx.ForEachRow(rows, []any{&of, &person}, func() error {
		out[pair{of, person}] = true
		return nil
	})
	return out, err
}

// ids are the plan's, by kind.
type ids struct {
	courses, modules, progress, notes, meetings, attendance, tasks, assignments, submissions []uuid.UUID
}

// ids are never nil: a nil list is NULL to PostgreSQL, and nothing compares
// with NULL.
func (p *Plan) ids() ids {
	none := func() []uuid.UUID { return []uuid.UUID{} }
	out := ids{none(), none(), none(), none(), none(), none(), none(), none(), none()}
	for _, c := range p.courses {
		out.courses = append(out.courses, c.id)
		for _, m := range c.modules {
			out.modules = append(out.modules, m.id)
			for _, one := range m.progress {
				out.progress = append(out.progress, one.id)
			}
		}
	}
	for _, n := range p.notes {
		out.notes = append(out.notes, n.id)
	}
	for _, m := range p.meetings {
		out.meetings = append(out.meetings, m.id)
		for _, a := range m.attendance {
			out.attendance = append(out.attendance, a.id)
		}
	}
	for _, t := range p.tasks {
		out.tasks = append(out.tasks, t.id)
		for _, a := range t.assignments {
			out.assignments = append(out.assignments, a.id)
			out.submissions = append(out.submissions, a.submission)
		}
	}
	return out
}

// stored are the plan's records the database already has.
type stored struct {
	ids        map[uuid.UUID]bool
	attendance map[pair]bool
	assigned   map[pair]bool
	completed  map[pair]bool
	courses    int
	notes      int
}

func (p *Plan) stored(ctx context.Context, tx pgx.Tx) (stored, error) {
	all := p.ids()
	out := stored{}
	var err error
	if out.ids, err = idsOf(ctx, tx, `
		SELECT id FROM team_courses WHERE id = ANY($1::uuid[]) UNION ALL
		SELECT id FROM team_course_modules WHERE id = ANY($2::uuid[]) UNION ALL
		SELECT id FROM team_module_progress WHERE id = ANY($3::uuid[]) UNION ALL
		SELECT id FROM team_resources WHERE id = ANY($4::uuid[]) UNION ALL
		SELECT id FROM team_meetings WHERE id = ANY($5::uuid[]) UNION ALL
		SELECT id FROM team_meeting_attendance WHERE id = ANY($6::uuid[]) UNION ALL
		SELECT id FROM team_tasks WHERE id = ANY($7::uuid[]) UNION ALL
		SELECT id FROM team_task_assignments WHERE id = ANY($8::uuid[])`,
		all.courses, all.modules, all.progress, all.notes, all.meetings, all.attendance, all.tasks, all.assignments); err != nil {
		return out, err
	}
	if out.attendance, err = pairsOf(ctx, tx, `SELECT meeting_id, user_id FROM team_meeting_attendance WHERE meeting_id = ANY($1::uuid[]) AND user_id IS NOT NULL`, all.meetings); err != nil {
		return out, err
	}
	if out.assigned, err = pairsOf(ctx, tx, `SELECT task_id, user_id FROM team_task_assignments WHERE task_id = ANY($1::uuid[]) AND user_id IS NOT NULL`, all.tasks); err != nil {
		return out, err
	}
	if out.completed, err = pairsOf(ctx, tx, `SELECT module_id, user_id FROM team_module_progress WHERE module_id = ANY($1::uuid[]) AND user_id IS NOT NULL`, all.modules); err != nil {
		return out, err
	}
	err = tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM team_courses WHERE team_group_id = $1 AND archived_at IS NULL),
		(SELECT count(*) FROM team_resources WHERE team_group_id = $1 AND archived_at IS NULL)`, p.team).Scan(&out.courses, &out.notes)
	return out, err
}

// Write imports the plan's records that are not there yet, of the people in
// accounts alone, in one transaction: all of it or nothing. Without apply
// it reads, in a transaction that can only read, and counts what it would
// write. addedBy is who the notes name as having added them; nil is nobody.
//
// It writes the past: no record passes a path that tells anybody, and no
// meeting is ahead and no task due, so no reminder finds one later either.
func (p *Plan) Write(ctx context.Context, pool *pgxpool.Pool, accounts map[int64]uuid.UUID, addedBy *uuid.UUID, apply bool, counts *Counts) error {
	tx, err := begin(ctx, pool, p.team, apply)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	named := map[uuid.UUID]bool{}
	for _, id := range accounts {
		named[id] = true
	}
	if addedBy != nil {
		named[*addedBy] = true
	}
	if apply {
		// Against an account's erasure: what asks for it waits for this
		// run, or is seen by it.
		if err := subjectlock.LockMany(ctx, tx, list(named)...); err != nil {
			return err
		}
	}
	active, err := idsOf(ctx, tx, `SELECT u.id FROM users u WHERE u.id = ANY($1::uuid[]) AND u.account_state = 'active'
		AND NOT EXISTS (SELECT 1 FROM account_deletion_requests dr WHERE dr.subject_id = u.id)`, list(named))
	if err != nil {
		return err
	}
	if addedBy != nil && !active[*addedBy] {
		return ErrAddedBy
	}
	who, people := map[int64]uuid.UUID{}, map[uuid.UUID]bool{}
	counts.Add("people_with_an_inactive_account", 0)
	for person, id := range accounts {
		if !active[id] {
			counts.Add("people_with_an_inactive_account", 1)
			continue
		}
		who[person], people[id] = id, true
	}
	counts.Add("people_matched", len(who))
	counts.Add("people_of_one_account", len(who)-len(people))
	if len(who) == 0 {
		return ErrNobody
	}
	old, err := p.stored(ctx, tx)
	if err != nil {
		return err
	}
	for _, kind := range []string{"courses", "modules", "progress", "notes", "meetings", "attendance", "tasks", "assignments"} {
		counts.Add(kind+"_new", 0)
		counts.Add(kind+"_there", 0)
	}
	w := &writer{batch: &pgx.Batch{}, old: old, who: who, counts: counts, addedBy: addedBy, team: p.team, before: p.before(old)}
	for _, c := range p.courses {
		w.course(c)
	}
	for _, n := range p.notes {
		w.note(n)
	}
	for _, m := range p.meetings {
		if err := w.meeting(m); err != nil {
			return err
		}
	}
	for _, t := range p.tasks {
		w.task(t)
	}
	if courses, notes := counts.Get("courses_new"), counts.Get("notes_new"); courses > 0 && old.courses+courses > workspace.MaxCourses ||
		notes > 0 && old.notes+notes > workspace.MaxResources {
		return ErrFull
	}
	if !apply {
		return nil
	}
	if err := tx.SendBatch(ctx, w.batch).Close(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// before are the source's people an earlier run wrote something of.
func (p *Plan) before(old stored) map[int64]bool {
	out := map[int64]bool{}
	for _, c := range p.courses {
		for _, m := range c.modules {
			for _, one := range m.progress {
				out[one.person] = out[one.person] || old.ids[one.id]
			}
		}
	}
	for _, m := range p.meetings {
		for _, a := range m.attendance {
			out[a.person] = out[a.person] || old.ids[a.id]
		}
	}
	for _, t := range p.tasks {
		for _, a := range t.assignments {
			out[a.person] = out[a.person] || old.ids[a.id]
		}
	}
	return out
}

// writer queues the inserts of what is new.
type writer struct {
	before  map[int64]bool
	batch   *pgx.Batch
	old     stored
	who     map[int64]uuid.UUID
	counts  *Counts
	addedBy *uuid.UUID
	team    uuid.UUID
}

// isNew counts a record as new or there.
func (w *writer) isNew(kind string, id uuid.UUID) bool {
	fresh := !w.old.ids[id]
	w.counts.Add(kind+"_new", boolIndex(fresh))
	w.counts.Add(kind+"_there", boolIndex(!fresh))
	return fresh
}

// account is who a row of a person is written for: false, and counted, for
// one left out, one already there, and a second row of the same person in
// the same record (the first stays; of an assignment, the one that is
// done).
func (w *writer) account(kind string, id, of uuid.UUID, person int64, taken map[pair]bool) (uuid.UUID, bool) {
	who, ok := w.who[person]
	at := pair{of, who}
	switch {
	case !ok:
		w.counts.Add(kind+"_of_people_left_out", 1)
		return who, false
	case w.old.ids[id]:
		w.counts.Add(kind+"_there", 1)
		return who, false
	case taken[at]:
		w.counts.Add(kind+"_of_somebody_there", 1)
		return who, false
	}
	taken[at] = true
	w.counts.Add(kind+"_new", 1)
	return who, true
}

func (w *writer) course(c course) {
	if w.isNew("courses", c.id) {
		w.batch.Queue(`INSERT INTO team_courses (id, team_group_id, title, summary, created_at, updated_at) VALUES ($1, $2, $3, $4, $5, $5)`,
			c.id, w.team, c.title, c.summary, c.at)
	}
	for _, m := range c.modules {
		fresh := w.isNew("modules", m.id)
		if fresh {
			w.batch.Queue(`INSERT INTO team_course_modules (id, course_id, position, title, summary, starts_on, completion, created_at, updated_at)
				VALUES ($1, $2, $3, $4, $5, $6::text::date, 'manual', $7, $7)`, m.id, c.id, m.position, m.title, m.summary, m.startsOn, c.at)
		}
		for _, one := range m.progress {
			who, matched := w.who[one.person]
			// An earlier run wrote all of a person at once: what is missing
			// of a module it wrote too they took back since.
			if !fresh && w.before[one.person] && matched && !w.old.ids[one.id] && !w.old.completed[pair{m.id, who}] {
				w.counts.Add("progress_taken_back", 1)
				continue
			}
			if _, ok := w.account("progress", one.id, m.id, one.person, w.old.completed); ok {
				w.batch.Queue(`INSERT INTO team_module_progress (id, module_id, user_id, completed_at, source) VALUES ($1, $2, $3, $4, 'import')`,
					one.id, m.id, who, one.at)
			}
		}
	}
}

func (w *writer) note(n note) {
	if w.isNew("notes", n.id) {
		w.batch.Queue(`INSERT INTO team_resources (id, team_group_id, season_id, kind, title, note, tags, created_by, created_at, updated_by, updated_at)
			VALUES ($1, $2, $3, 'note', $4, $5, $6, $7, $8, $7, $8)`, n.id, w.team, n.season, n.title, n.text, n.tags, w.addedBy, n.at)
	}
}

// meeting queues a closed meeting. Its code secret never makes a code: the
// attendance is closed.
func (w *writer) meeting(m meeting) error {
	if w.isNew("meetings", m.id) {
		secret := make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			return err
		}
		w.batch.Queue(`INSERT INTO team_meetings (id, team_group_id, season_id, title, starts_at, ends_at, status, late_after_minutes, leaders_included,
				opened_at, closed_at, code_secret, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, 'closed', $7, true, $5, $6, $8, $5, $5)`,
			m.id, w.team, m.season, m.title, m.starts, m.ends, workspace.DefaultLateAfter, secret)
		if m.scope != nil {
			w.batch.Queue(`INSERT INTO team_meeting_scope (meeting_id, group_id) VALUES ($1, $2)`, m.id, *m.scope)
		}
	}
	for _, a := range m.attendance {
		if who, ok := w.account("attendance", a.id, m.id, a.person, w.old.attendance); ok {
			w.counts.Add("attendance_new_"+string(a.status), 1)
			w.batch.Queue(`INSERT INTO team_meeting_attendance (id, meeting_id, user_id, status, source, marked_at) VALUES ($1, $2, $3, $4, 'import', $5)`,
				a.id, m.id, who, a.status, a.at)
		}
	}
	return nil
}

// task queues a published task for the people it names; one of nobody
// matched is not written.
func (w *writer) task(t task) {
	if !slices.ContainsFunc(t.assignments, func(a assignment) bool { return w.who[a.person] != uuid.Nil }) {
		w.counts.Add("tasks_of_people_left_out", 1)
	} else if w.isNew("tasks", t.id) {
		w.batch.Queue(`INSERT INTO team_tasks (id, team_group_id, season_id, title, description, due_at, submission_type, status, published_at, module_id, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, 'none', 'published', $7, $8, $7, $7)`,
			t.id, w.team, t.season, t.title, t.description, t.due, t.at, t.module)
	}
	for _, a := range t.assignments {
		who, ok := w.account("assignments", a.id, t.id, a.person, w.old.assigned)
		if !ok {
			continue
		}
		w.batch.Queue(`INSERT INTO team_task_people (task_id, user_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, t.id, who)
		if a.submitted == nil {
			w.counts.Add("assignments_new_missing", 1)
			w.batch.Queue(`INSERT INTO team_task_assignments (id, task_id, user_id, created_at, updated_at) VALUES ($1, $2, $3, $4, $4)`, a.id, t.id, who, a.at)
			continue
		}
		w.counts.Add("assignments_new_submitted", 1)
		w.batch.Queue(`INSERT INTO team_task_assignments (id, task_id, user_id, status, submitted_at, late, created_at, updated_at)
			VALUES ($1, $2, $3, 'submitted', $4, $5, $6, $4)`, a.id, t.id, who, *a.submitted, a.late, a.at)
		w.batch.Queue(`INSERT INTO team_task_submissions (id, assignment_id, version, kind, late, submitted_at) VALUES ($1, $2, 1, 'none', $3, $4)`,
			a.submission, a.id, a.late, *a.submitted)
	}
}

// What of an import is in use: changed or archived since, or with anything
// the import did not write.
const (
	usedMeetings = `SELECT m.id FROM team_meetings m WHERE m.id = ANY($1::uuid[]) AND (m.updated_at <> m.created_at OR m.archived_at IS NOT NULL
		OR EXISTS (SELECT 1 FROM team_meeting_attendance a WHERE a.meeting_id = m.id AND (a.source <> 'import' OR a.id <> ALL($2::uuid[])))
		OR EXISTS (SELECT 1 FROM team_meeting_attendance_changes c WHERE c.meeting_id = m.id)
		OR EXISTS (SELECT 1 FROM team_absence_notices n WHERE n.meeting_id = m.id)
		OR EXISTS (SELECT 1 FROM team_meeting_minutes mi WHERE mi.meeting_id = m.id)
		OR EXISTS (SELECT 1 FROM team_tasks t WHERE t.source_meeting_id = m.id))`
	usedTasks = `SELECT t.id FROM team_tasks t WHERE t.id = ANY($1::uuid[]) AND (t.updated_at <> t.created_at OR t.archived_at IS NOT NULL
		OR EXISTS (SELECT 1 FROM team_task_assignments a WHERE a.task_id = t.id AND (a.id <> ALL($2::uuid[])
			OR a.status NOT IN ('assigned', 'submitted') OR a.reviewed_at IS NOT NULL OR a.due_at IS NOT NULL
			OR EXISTS (SELECT 1 FROM team_task_comments c WHERE c.assignment_id = a.id)
			OR EXISTS (SELECT 1 FROM team_task_submissions s WHERE s.assignment_id = a.id AND s.id <> ALL($3::uuid[])))))`
	usedNotes = `SELECT r.id FROM team_resources r WHERE r.id = ANY($1::uuid[]) AND (r.updated_at <> r.created_at OR r.archived_at IS NOT NULL)`
	// $4 are the tasks and the notes that go with this undo.
	usedCourses = `SELECT c.id FROM team_courses c WHERE c.id = ANY($1::uuid[]) AND (c.updated_at <> c.created_at OR c.archived_at IS NOT NULL
		OR EXISTS (SELECT 1 FROM team_course_modules m WHERE m.course_id = c.id AND (m.id <> ALL($2::uuid[])
			OR m.updated_at <> m.created_at OR m.archived_at IS NOT NULL
			OR EXISTS (SELECT 1 FROM team_module_progress p WHERE p.module_id = m.id AND (p.source <> 'import' OR p.id <> ALL($3::uuid[])))
			OR EXISTS (SELECT 1 FROM team_tasks t WHERE t.module_id = m.id AND t.id <> ALL($4::uuid[]))
			OR EXISTS (SELECT 1 FROM team_resources r WHERE r.module_id = m.id AND r.id <> ALL($4::uuid[])))))`
)

// Undo deletes what Write wrote of this source, in one transaction: a
// meeting, a task, a note or a course goes with all its rows, unless people
// used it since; that one stays whole and is counted. Without apply it only
// counts.
func (p *Plan) Undo(ctx context.Context, pool *pgxpool.Pool, apply bool, counts *Counts) error {
	tx, err := begin(ctx, pool, p.team, apply)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	all := p.ids()
	gone := []uuid.UUID{}
	for _, kind := range []struct {
		name, table string
		ids         []uuid.UUID
		used        string
		args        func() []any
		// rows counts what goes with the record.
		rows, count string
	}{
		{"meetings", "team_meetings", all.meetings, usedMeetings, func() []any { return []any{all.attendance} },
			"attendance", `SELECT count(*) FROM team_meeting_attendance WHERE meeting_id = ANY($1::uuid[])`},
		{"tasks", "team_tasks", all.tasks, usedTasks, func() []any { return []any{all.assignments, all.submissions} },
			"assignments", `SELECT count(*) FROM team_task_assignments WHERE task_id = ANY($1::uuid[])`},
		{"notes", "team_resources", all.notes, usedNotes, func() []any { return nil }, "", ""},
		{"courses", "team_courses", all.courses, usedCourses, func() []any { return []any{all.modules, all.progress, gone} },
			"progress", `SELECT count(*) FROM team_module_progress p JOIN team_course_modules m ON m.id = p.module_id WHERE m.course_id = ANY($1::uuid[])`},
	} {
		find := `SELECT id FROM ` + kind.table + ` WHERE id = ANY($1::uuid[]) AND team_group_id = $2 ORDER BY id`
		if apply {
			// Held, so nobody adds to one between the look and the delete:
			// a row under it takes its key's lock.
			find += ` FOR UPDATE`
		}
		there, err := idsOf(ctx, tx, find, kind.ids, p.team)
		if err != nil {
			return err
		}
		used, err := idsOf(ctx, tx, kind.used, append([]any{list(there)}, kind.args()...)...)
		if err != nil {
			return err
		}
		for id := range used {
			delete(there, id)
		}
		going := list(there)
		gone = append(gone, going...)
		counts.Add(kind.name+"_removed", len(going))
		counts.Add(kind.name+"_kept_in_use", len(used))
		if kind.count != "" {
			var n int
			if err := tx.QueryRow(ctx, kind.count, going).Scan(&n); err != nil {
				return err
			}
			counts.Add(kind.rows+"_removed", n)
		}
		if !apply {
			continue
		}
		if _, err := tx.Exec(ctx, `DELETE FROM `+kind.table+` WHERE id = ANY($1::uuid[])`, going); err != nil {
			return err
		}
	}
	if !apply {
		return nil
	}
	return tx.Commit(ctx)
}
