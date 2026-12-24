package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// teamHistoryRows is an invented Team's past: a member, a Leader, a
// Sub-team's member, somebody invited who has not accepted, and somebody
// with no account.
const teamHistoryRows = `
INSERT INTO users (id, name, email, password, about) VALUES
(1, 'Ayşe Örnek', 'uye@example.test', 'gizli-parola', 'gizli-not'), (2, 'Lider Örnek', 'lider@example.test', NULL, NULL),
(3, 'Cem Örnek', 'cv@example.test', NULL, NULL), (4, 'Davetli Örnek', 'davetli@example.test', NULL, NULL), (5, 'Yok Örnek', 'yok@example.test', NULL, NULL);
INSERT INTO squads (id, code) VALUES (1, 'cv');
INSERT INTO active_sessions (id, session_name, created_at, season, squad_id) VALUES
(10, 'Gizli toplantı', '2025-10-14 15:00:00', '2025-2026', NULL), (11, 'Alt ekip', '2025-10-21 15:00:00', '2025-2026', 1), (12, 'Yeni sezon', '2026-10-06 15:00:00', '2026-2027', NULL);
INSERT INTO attendance (id, student_id, session_id, meeting_date, status, notes, created_at) VALUES
(1, 1, 10, '2025-10-14', 'present', 'gizli-not', '2025-10-14 15:05:00'), (2, 2, 10, '2025-10-14', 'excused', NULL, NULL), (3, 3, 10, '2025-10-14', '', NULL, NULL),
(4, 4, 10, '2025-10-14', 'present', NULL, NULL), (5, 5, 10, '2025-10-14', 'present', NULL, NULL), (6, 3, 11, '2025-10-21', 'present', NULL, NULL);
INSERT INTO courses (id, title, description, created_at) VALUES (1, 'Temeller', 'Giriş', '2025-09-10 10:00:00');
INSERT INTO course_modules (id, course_id, title, subtitle, duration, start_date, sort_order) VALUES (5, 1, 'Birinci', 'Alt', '2 saat', '2025-09-15', 1), (6, 1, 'İkinci', NULL, NULL, NULL, 2);
INSERT INTO user_progress (id, user_id, module_id, is_completed, completed_at) VALUES (1, 1, 5, 1, '2025-10-01 10:00:00'), (2, 1, 6, 1, '2025-10-02 10:00:00'), (3, 4, 5, 1, '2025-10-01 10:00:00');
INSERT INTO tasks (id, title, description, status, due_date, assigned_to, created_at, module_id, completed_at, season, file_path) VALUES
(1, 'Rapor', 'Yaz', 'done', '2025-11-02', 1, '2025-10-20 10:00:00', 5, '2025-11-01 20:00:00', '2025-2026', '["gizli.pdf"]'),
(2, 'Rapor', 'Yaz', 'todo', '2025-11-02', 3, '2025-10-20 10:00:00', 5, NULL, '2025-2026', NULL),
(3, 'Rapor', 'Yaz', 'done', '2025-11-02', 4, '2025-10-20 10:00:00', 5, '2025-11-01 20:00:00', '2025-2026', NULL),
(4, 'Yalnız davetlinin', '', 'done', '2025-11-09', 4, '2025-10-20 10:00:00', NULL, '2025-11-01 20:00:00', '2025-2026', NULL);
INSERT INTO kaggle_courses (id, course_name, created_at) VALUES (1, 'Pandas', '2025-10-01 10:00:00');
INSERT INTO kaggle_lessons (id, course_id, title, description, key_concepts, sort_order) VALUES (1, 1, 'Seri', 'Giriş', '["Dizin"]', 1), (2, 1, 'Tablo', 'Devam', '["Satır"]', 2);
`

type teamHistoryEnv struct {
	t      *testing.T
	pool   *pgxpool.Pool
	dir    *identity.Memory
	deps   teamHistoryImportDeps
	store  *workspace.PostgresStore
	svc    *workspace.Service
	source string
	groups map[string]string
	people map[string]uuid.UUID
}

func newTeamHistoryEnv(t *testing.T) *teamHistoryEnv {
	t.Helper()
	ctx := context.Background()
	schema, err := os.ReadFile("../../internal/teamhistory/testdata/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	e := &teamHistoryEnv{t: t, pool: testpostgres.Start(t), dir: identity.NewMemory(), source: string(schema) + teamHistoryRows,
		groups: map[string]string{}, people: map[string]uuid.UUID{}}
	if err := migrate.Apply(ctx, e.pool); err != nil {
		t.Fatal(err)
	}
	e.exec(`INSERT INTO seasons (id, name, start_date, end_date, active) VALUES
		(gen_random_uuid(), '2025-2026', '2025-09-01', '2026-06-30', false), (gen_random_uuid(), '2026-2027', '2026-09-01', '2027-06-30', true)`)
	for _, path := range []string{"/UYELER", "/UYELER/ARGE", "/UYELER/ARGE/TESTLAB", "/UYELER/ARGE/TESTLAB/LIDERLER", "/UYELER/ARGE/TESTLAB/CV"} {
		id := uuid.NewString()
		e.groups[path] = id
		e.dir.PutGroup(identity.Group{ID: id, Name: path[strings.LastIndex(path, "/")+1:], Path: path})
	}
	for name, path := range map[string]string{"uye": "/UYELER/ARGE/TESTLAB", "lider": "/UYELER/ARGE/TESTLAB/LIDERLER", "cv": "/UYELER/ARGE/TESTLAB/CV", "davetli": ""} {
		id := uuid.New()
		e.people[name] = id
		e.dir.PutUser(identity.Person{ID: id, Email: name + "@example.test", FirstName: name, LastName: "Örnek", Enabled: true})
		e.exec(`INSERT INTO users (id, email) VALUES ($1, $2)`, id, name+"@example.test")
		if path != "" {
			e.join(name, path)
		}
	}
	policy := authz.DefaultPolicy()
	policy.TeamDelegation, policy.TeamWorkspace = true, true
	delegation := identity.NewTeamDelegation(policy, e.dir, e.dir, identity.TeamDelegationOptions{})
	now := func() time.Time { return time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC) }
	e.deps = teamHistoryImportDeps{Pool: e.pool, Directory: delegation, Now: now,
		Addresses: func(context.Context) (map[string]commpref.VerifiedAddress, error) {
			out := map[string]commpref.VerifiedAddress{}
			for name, id := range e.people {
				out[name+"@example.test"] = commpref.VerifiedAddress{Holders: []uuid.UUID{id}, Enabled: true}
			}
			return out, nil
		}}
	e.store = workspace.NewPostgresStore(e.pool)
	e.store.NotifyWork(workspace.NoticeStreams{Meetings: true, Minutes: true, Dues: true, Polls: true, Notices: true})
	if e.svc, err = workspace.NewService(workspace.Options{Config: workspace.Config{Mode: workspace.ModeOn, Notices: true}, Store: e.store,
		Dir: delegation, Authz: authz.NewAuthorizer(policy), Seasons: season.NewPostgresStore(e.pool), Now: now}); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *teamHistoryEnv) join(name, path string) {
	e.t.Helper()
	if err := e.dir.AddMember(context.Background(), e.groups[path], e.people[name]); err != nil {
		e.t.Fatal(err)
	}
}

func (e *teamHistoryEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *teamHistoryEnv) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// run runs the command and holds whatever it printed to counts alone.
func (e *teamHistoryEnv) run(code int, args ...string) string {
	e.t.Helper()
	var out bytes.Buffer
	options, ok := parseTeamHistoryImportFlags(append([]string{"-source", "-", "-team", "testlab", "-season", "2025-2026"}, args...), &out)
	if !ok {
		e.t.Fatal(out.String())
	}
	if got := teamHistoryImport(context.Background(), options, strings.NewReader(e.source), &out, e.deps); got != code {
		e.t.Fatalf("%v: exit %d, want %d\n%s", args, got, code, out.String())
	}
	low := strings.ToLower(out.String())
	for _, private := range []string{"@", "örnek", "gizli", "rapor", "alt ekip", "temeller", "pandas"} {
		if strings.Contains(low, private) {
			e.t.Fatalf("%v printed %q:\n%s", args, private, out.String())
		}
	}
	for _, id := range e.people {
		if strings.Contains(low, id.String()) {
			e.t.Fatalf("%v printed an account:\n%s", args, out.String())
		}
	}
	return out.String()
}

func (e *teamHistoryEnv) has(out string, lines ...string) {
	e.t.Helper()
	for _, line := range lines {
		if !strings.Contains("\n"+out, "\n"+line+"\n") {
			e.t.Errorf("no line %q in\n%s", line, out)
		}
	}
}

// rows are how many records of each kind the workspace has.
func (e *teamHistoryEnv) rows() [8]int {
	e.t.Helper()
	var out [8]int
	for i, table := range []string{"team_meetings", "team_meeting_attendance", "team_tasks", "team_task_assignments", "team_task_submissions",
		"team_courses", "team_module_progress", "team_resources"} {
		out[i] = e.count(`SELECT count(*) FROM ` + table)
	}
	return out
}

func (e *teamHistoryEnv) as(name string) authz.Principal {
	return authz.Principal{ID: e.people[name].String()}
}

var teamHistoryImported = [8]int{2, 4, 1, 2, 1, 1, 2, 2}

// The dry run writes nothing and counts what -apply then writes; the
// workspace shows it to the people it is of.
func TestTeamHistoryImport(t *testing.T) {
	t.Parallel()
	e := newTeamHistoryEnv(t)
	ctx := context.Background()
	lines := []string{
		"people_in_source: 5", "people_without_an_account: 1", "people_not_in_the_team: 1", "people_matched: 3",
		"meetings_of_another_season: 1", "meeting_start_hours: 18=2", "meeting_first: 2025-10-14 18:00", "meeting_last: 2025-10-21 18:00", "meetings_new: 2", "attendance_new: 4", "attendance_of_people_left_out: 2",
		"attendance_new_present: 2", "attendance_new_excused: 1", "attendance_new_absent: 1",
		"tasks_new: 1", "tasks_of_people_left_out: 1", "assignments_new: 2", "assignments_new_submitted: 1", "assignments_new_missing: 1",
		"task_rows_whose_files_stay_out: 1", "courses_new: 1", "modules_new: 2", "progress_new: 2", "notes_new: 2",
	}
	e.has(e.run(0), append(lines, "result: dry run")...)
	if got := e.rows(); got != [8]int{} {
		t.Fatalf("the dry run wrote %v", got)
	}
	e.has(e.run(0, "-apply"), append(lines, "result: applied")...)
	if got := e.rows(); got != teamHistoryImported {
		t.Fatalf("wrote %v, want %v", got, teamHistoryImported)
	}

	team := e.groups["/UYELER/ARGE/TESTLAB"]
	meetings, err := e.svc.ListMeetings(ctx, e.as("uye"), team, workspace.MeetingQuery{})
	if err != nil {
		t.Fatal(err)
	}
	var mine *workspace.MyAttendance
	for _, m := range meetings {
		if m.Title == "Gizli toplantı" {
			mine = m.Mine
			if m.Status != workspace.StatusClosed || m.SeasonID == nil || len(m.Scope) != 0 || m.DurationMinutes != 60 {
				t.Errorf("meeting: %+v", m)
			}
		}
	}
	if mine == nil || mine.Status != workspace.AttendancePresent || mine.Source != "import" {
		t.Errorf("the member's attendance: %+v", mine)
	}
	if n := e.count(`SELECT count(*) FROM team_meeting_scope WHERE group_id = $1`, e.groups["/UYELER/ARGE/TESTLAB/CV"]); n != 1 {
		t.Errorf("%d meetings of the Sub-team, want 1", n)
	}
	for name, state := range map[string]string{"uye": workspace.StateSubmitted, "cv": workspace.StateMissing} {
		tasks, err := e.svc.ListTasks(ctx, e.as(name), team, workspace.TaskQuery{})
		if err != nil {
			t.Fatal(err)
		}
		if len(tasks) != 1 || tasks[0].Mine == nil || tasks[0].Mine.State != state || tasks[0].Counts["total"] != 2 {
			t.Errorf("%s's tasks: %+v", name, tasks)
		}
	}
	courses, err := e.svc.ListCourses(ctx, e.as("uye"), team, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(courses) != 1 || len(courses[0].Modules) != 2 || courses[0].Completed != 2 || courses[0].Modules[0].Title != "Birinci" {
		t.Errorf("courses: %+v", courses)
	}
	notes, err := e.svc.ListResources(ctx, e.as("uye"), team, workspace.ResourceQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 2 || notes[0].Title != "Seri" || notes[0].Tags[0] != "Pandas" || !notes[0].AddedBy.Erased {
		t.Errorf("notes: %+v", notes)
	}
}

// Nobody is told: not by the import, and not by a job that finds what it
// wrote.
func TestTeamHistoryImportTellsNobody(t *testing.T) {
	t.Parallel()
	e := newTeamHistoryEnv(t)
	quiet := func(when string) {
		t.Helper()
		for _, table := range []string{"mail_outbox", "news_mail_outbox", "team_work_notices", "core_event_outbox"} {
			if n := e.count(`SELECT count(*) FROM ` + table); n != 0 {
				t.Errorf("%s: %d rows in %s", when, n, table)
			}
		}
	}
	e.run(0, "-apply")
	quiet("the import")
	before := e.rows()
	e.svc.RunOnce(context.Background())
	if err := workspace.NewNoticeJob(e.svc).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	quiet("the jobs after it")
	if got := e.rows(); got != before {
		t.Errorf("the jobs changed the records: %v, were %v", got, before)
	}
	e.run(0, "-undo", "-apply")
	quiet("the undo")
}

// A second run writes nothing twice; it adds who accepted meanwhile, and
// leaves what people did since.
func TestTeamHistoryImportAgain(t *testing.T) {
	t.Parallel()
	e := newTeamHistoryEnv(t)
	e.run(0, "-apply")
	e.has(e.run(0, "-apply"), "meetings_new: 0", "meetings_there: 2", "attendance_new: 0", "attendance_there: 4", "tasks_new: 0", "assignments_new: 0",
		"courses_new: 0", "progress_new: 0", "notes_new: 0")
	if got := e.rows(); got != teamHistoryImported {
		t.Fatalf("the second run left %v, want %v", got, teamHistoryImported)
	}

	// Completions taken back stay so, the last one of a person too; the
	// Leader's word on attendance as well.
	e.exec(`DELETE FROM team_module_progress`)
	e.exec(`UPDATE team_meeting_attendance SET status = 'late', source = 'manual' WHERE user_id = $1`, e.people["uye"])
	e.join("davetli", "/UYELER/ARGE/TESTLAB")
	e.deps.Directory.(*identity.TeamDelegation).ForgetAll()
	e.has(e.run(0, "-apply"), "people_matched: 4", "attendance_new: 1", "tasks_new: 1", "assignments_new: 2", "progress_new: 1", "progress_taken_back: 2")
	if got, want := e.rows(), [8]int{2, 5, 2, 4, 3, 1, 1, 2}; got != want {
		t.Fatalf("after one more accepted: %v, want %v", got, want)
	}
	if n := e.count(`SELECT count(*) FROM team_meeting_attendance WHERE user_id = $1 AND status = 'late'`, e.people["uye"]); n != 1 {
		t.Error("the Leader's change was written over")
	}
}

// Two rows of one person in one task are one assignment: the one that is
// done, whichever comes first.
func TestTeamHistoryImportKeepsTheDoneOfTwoRows(t *testing.T) {
	t.Parallel()
	e := newTeamHistoryEnv(t)
	e.source += `INSERT INTO tasks (id, title, description, status, due_date, assigned_to, created_at, completed_at, season) VALUES
		(8, 'Rapor', '', 'done', '2025-11-02', 3, '2025-10-21 10:00:00', '2025-11-01 21:00:00', '2025-2026');`
	for range 2 {
		e.has(e.run(0, "-apply"), "assignments_of_somebody_there: 1")
		if n := e.count(`SELECT count(*) FROM team_task_assignments WHERE user_id = $1 AND status = 'submitted'`, e.people["cv"]); n != 1 || e.rows()[3] != 2 {
			t.Fatalf("%d done, %v", n, e.rows())
		}
	}
}

// The list of who matched is a new file only its owner reads; nothing of it
// is printed, and somebody left out gets no record.
func TestTeamHistoryImportMatches(t *testing.T) {
	t.Parallel()
	e := newTeamHistoryEnv(t)
	name := filepath.Join(t.TempDir(), "matches.tsv")
	e.has(e.run(0, "-matches", name), "people_matched: 3", "people_named_otherwise: 0", "result: dry run")
	info, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	list, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 || !strings.Contains(string(list), "uye@example.test") || strings.Contains(string(list), "davetli") {
		t.Errorf("mode %v, %q", info.Mode(), list)
	}
	e.run(2, "-apply", "-matches", name)
	e.has(e.run(0, "-apply", "-leave-out", "1"), "people_left_out: 1", "people_matched: 2")
	if n := e.count(`SELECT count(*) FROM team_meeting_attendance WHERE user_id = $1`, e.people["uye"]); n != 0 {
		t.Errorf("%d records of somebody left out", n)
	}
}

// Somebody being erased, or whose account is not active, gets no record
// back.
func TestTeamHistoryImportLeavesErasedPeopleOut(t *testing.T) {
	t.Parallel()
	e := newTeamHistoryEnv(t)
	e.exec(`INSERT INTO account_deletion_requests (id, subject_id) VALUES (gen_random_uuid(), $1)`, e.people["uye"])
	e.has(e.run(0, "-apply"), "people_with_an_inactive_account: 1", "people_matched: 2")
	if n := e.count(`SELECT (SELECT count(*) FROM team_meeting_attendance WHERE user_id = $1) + (SELECT count(*) FROM team_task_assignments WHERE user_id = $1)
		+ (SELECT count(*) FROM team_module_progress WHERE user_id = $1) + (SELECT count(*) FROM team_task_people WHERE user_id = $1)`, e.people["uye"]); n != 0 {
		t.Errorf("%d records of a person being erased", n)
	}
}

// Refused before anything is written: the wrong Team or source, a Sub-team
// or a Season core does not have, and a source nobody of the Team is in.
func TestTeamHistoryImportRefuses(t *testing.T) {
	t.Parallel()
	e := newTeamHistoryEnv(t)
	e.has(e.run(2, "-apply", "-expect-sha256", strings.Repeat("0", 64)), "result: refused, nothing written")
	e.run(2, "-apply", "-team", "BASKALAB")
	e.run(2, "-apply", "-sub-team", "cv=YOK")
	utc := e.source
	e.source = strings.Replace(utc, "SET time_zone", "-- SET time_zone", 1)
	e.has(e.run(2, "-apply"), "meeting_first: 2025-10-14 18:00",
		"refused: the source does not say which zone its TIMESTAMP columns are in (no SET time_zone); say it with -timestamp-zone")
	e.has(e.run(0, "-timestamp-zone", "UTC"), "result: dry run")
	e.source = utc
	e.run(2, "-apply", "-added-by", e.people["davetli"].String())
	e.source = strings.Replace(e.source, "VALUES (1, 'cv')", "VALUES (1, 'goru')", 1)
	e.has(e.run(2, "-apply"), "meetings_of_an_unmapped_sub_team: 1")
	e.run(0, "-sub-team", "goru=CV")
	e.exec(`UPDATE seasons SET start_date = '2025-11-01' WHERE name = '2025-2026'`)
	e.has(e.run(2, "-apply", "-sub-team", "goru=CV"), "meetings_in_no_core_season: 2")
	e.exec(`UPDATE seasons SET start_date = '2025-09-01' WHERE name = '2025-2026'`)
	e.source = strings.ReplaceAll(e.source, "@example.test", "@baska.test")
	e.run(2, "-apply", "-sub-team", "goru=CV")
	if got := e.rows(); got != [8]int{} {
		t.Fatalf("a refused run wrote %v", got)
	}
}

// A run that fails on its way leaves nothing, and the next one starts
// clean.
func TestTeamHistoryImportStoppedHalfway(t *testing.T) {
	t.Parallel()
	e := newTeamHistoryEnv(t)
	e.exec(`ALTER TABLE team_task_submissions ADD CONSTRAINT stop_here CHECK (kind <> 'none')`)
	e.has(e.run(1, "-apply"), "error: core: SQLSTATE 23514 (stop_here)", "result: stopped")
	if got := e.rows(); got != [8]int{} {
		t.Fatalf("a stopped run left %v", got)
	}
	e.exec(`ALTER TABLE team_task_submissions DROP CONSTRAINT stop_here`)
	e.run(0, "-apply")
	if got := e.rows(); got != teamHistoryImported {
		t.Fatalf("the next run wrote %v, want %v", got, teamHistoryImported)
	}
}

// The undo takes back what the import wrote and nothing else; without
// -apply it only counts.
func TestTeamHistoryImportUndo(t *testing.T) {
	t.Parallel()
	e := newTeamHistoryEnv(t)
	own := uuid.New()
	e.exec(`INSERT INTO team_courses (id, team_group_id, title) VALUES ($1, $2, 'Ekibin kendi eğitimi')`, own, e.groups["/UYELER/ARGE/TESTLAB"])
	e.run(0, "-apply", "-added-by", e.people["lider"].String())
	if n := e.count(`SELECT count(*) FROM team_resources WHERE created_by = $1`, e.people["lider"]); n != 2 {
		t.Errorf("%d notes name who added them, want 2", n)
	}
	lines := []string{"meetings_removed: 2", "attendance_removed: 4", "tasks_removed: 1", "assignments_removed: 2", "notes_removed: 2", "courses_removed: 1", "progress_removed: 2",
		"meetings_kept_in_use: 0", "tasks_kept_in_use: 0", "notes_kept_in_use: 0", "courses_kept_in_use: 0"}
	before := e.rows()
	e.has(e.run(0, "-undo"), append(lines, "result: dry run")...)
	if got := e.rows(); got != before {
		t.Fatalf("the undo's dry run changed %v to %v", before, got)
	}
	e.has(e.run(0, "-undo", "-apply"), append(lines, "result: undone")...)
	if got := e.rows(); got != [8]int{5: 1} || e.count(`SELECT count(*) FROM team_courses WHERE id = $1`, own) != 1 {
		t.Fatalf("the undo left %v", got)
	}
	e.run(0, "-apply")
	if got, want := e.rows(), [8]int{2, 4, 1, 2, 1, 2, 2, 2}; got != want {
		t.Fatalf("imported again after the undo: %v, want %v", got, want)
	}
}

// What people used since stays whole.
func TestTeamHistoryImportUndoKeepsWhatIsUsed(t *testing.T) {
	t.Parallel()
	e := newTeamHistoryEnv(t)
	e.run(0, "-apply")
	e.exec(`UPDATE team_meeting_attendance SET source = 'manual' WHERE user_id = $1 AND status = 'present'`, e.people["uye"])
	e.exec(`UPDATE team_task_assignments SET status = 'accepted', reviewed_at = now() WHERE user_id = $1`, e.people["uye"])
	e.exec(`UPDATE team_resources SET title = 'Seri (yeni)', updated_at = now() WHERE title = 'Seri'`)
	// The task that stays belongs to a module, so its course stays too.
	e.has(e.run(0, "-undo", "-apply"), "meetings_removed: 1", "meetings_kept_in_use: 1", "tasks_removed: 0", "tasks_kept_in_use: 1",
		"notes_removed: 1", "notes_kept_in_use: 1", "courses_removed: 0", "courses_kept_in_use: 1")
	if got, want := e.rows(), [8]int{1, 3, 1, 2, 1, 1, 2, 1}; got != want {
		t.Fatalf("the undo left %v, want %v", got, want)
	}
}
