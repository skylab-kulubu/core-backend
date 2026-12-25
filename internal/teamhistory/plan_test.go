package teamhistory

import (
	_ "embed"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

//go:embed testdata/schema.sql
var fakeSchema string

func fakeDump(rows string) string { return fakeSchema + rows }

var (
	testTeam   = uuid.MustParse("00000000-0000-0000-0000-0000000000a1")
	testCV     = uuid.MustParse("00000000-0000-0000-0000-0000000000a2")
	testSeason = uuid.MustParse("00000000-0000-0000-0000-0000000000b1")
	testNow    = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
)

func testOptions() Options {
	from, to := time.Date(2025, 9, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC)
	return Options{Team: testTeam, SubTeams: map[string]uuid.UUID{"cv": testCV}, Season: "2025-2026", MeetingLength: time.Hour,
		Seasons: []season.Season{{ID: testSeason, StartDate: &from, EndDate: &to}}, DateTimeZone: workspace.Istanbul, Now: testNow}
}

func mustPlan(t *testing.T, rows string, change func(*Options)) *Plan {
	t.Helper()
	o := testOptions()
	if change != nil {
		change(&o)
	}
	p, err := NewPlan(fakeDump(rows), o)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

const (
	fakePeople   = "INSERT INTO `users` (`id`, `email`) VALUES (1, 'bir@example.test'), (2, 'iki@example.test'), (3, 'uc@example.test');\nINSERT INTO `squads` (`id`, `code`) VALUES (1, 'c-v'), (2, 'yok');\n"
	fakeMeetings = "INSERT INTO `active_sessions` (`id`, `session_name`, `created_at`, `season`, `squad_id`) VALUES (10, 'Haftalık', '2025-10-14 15:00:00', '2025-2026', NULL), (11, 'Alt ekip', '2025-10-21 21:30:00', '2025-2026', 1), (12, 'Yeni', '2026-10-01 15:00:00', '2026-2027', NULL);\n"
)

func TestPlanMeetings(t *testing.T) {
	t.Parallel()
	p := mustPlan(t, fakePeople+fakeMeetings+"INSERT INTO `attendance` (`id`, `student_id`, `session_id`, `meeting_date`, `status`, `created_at`) VALUES "+
		"(1, 1, 10, '2025-10-14', 'present', '2025-10-14 15:05:00'), (2, 2, 10, '2025-10-14', 'excused', NULL), (3, 3, 10, '2025-10-13', '', NULL), (4, 9, 10, '2025-10-14', 'present', NULL), (5, 1, 12, '2026-10-01', 'present', NULL), (6, 1, 99, NULL, 'present', NULL);\n", nil)
	if len(p.meetings) != 2 || p.Refusals.Any() {
		t.Fatalf("meetings %+v, refusals %+v", p.meetings, p.Refusals.All())
	}
	m, sub := p.meetings[0], p.meetings[1]
	if m.starts != time.Date(2025, 10, 14, 15, 0, 0, 0, time.UTC) || m.ends.Sub(m.starts) != time.Hour || *m.season != testSeason || m.scope != nil {
		t.Fatalf("meeting: %+v", m)
	}
	if sub.scope == nil || *sub.scope != testCV {
		t.Fatalf("the Sub-team's meeting has scope %v", sub.scope)
	}
	var statuses []workspace.AttendanceStatus
	for _, a := range m.attendance {
		statuses = append(statuses, a.status)
	}
	if !slices.Equal(statuses, []workspace.AttendanceStatus{"present", "excused", "absent"}) || m.attendance[1].at != m.starts {
		t.Fatalf("attendance: %+v", m.attendance)
	}
	for name, want := range map[string]int{"meetings_in_source": 3, "meetings_of_another_season": 1, "attendance_on_another_day": 1,
		"attendance_of_nothing_known": 2, "attendance_of_a_meeting_left_out": 1} {
		if got := p.Counts.Get(name); got != want {
			t.Errorf("%s: %d, want %d", name, got, want)
		}
	}
	// 15:00 and 21:30 UTC are 18:00 and, the next day, 00:30 in Istanbul.
	if hours := p.StartHours(); hours[18] != 1 || hours[0] != 1 {
		t.Errorf("start hours: %v", hours)
	}
}

// TIMESTAMP values are UTC only when the source says so; otherwise somebody
// must say what they are.
func TestPlanZones(t *testing.T) {
	t.Parallel()
	const said = "SET time_zone = \"+00:00\";"
	for name, c := range map[string]struct {
		set  string
		zone *time.Location
		hour int
		ok   bool
	}{
		"UTC":               {said, nil, 18, true},
		"UTC, by mysqldump": {"/*!40103 SET TIME_ZONE='+00:00' */;", nil, 18, true},
		"another zone":      {"SET time_zone = '+03:00';", nil, 18, false},
		"two zones":         {said + " SET SESSION time_zone='SYSTEM';", nil, 18, false},
		"not said":          {"-- SET time_zone = '+00:00';", nil, 18, false},
		"restored after":    {said + " /*!40103 SET TIME_ZONE=@OLD_TIME_ZONE */;", nil, 18, true},
		"said by a flag":    {"SET time_zone = '+03:00';", workspace.Istanbul, 15, true},
	} {
		o := testOptions()
		o.TimestampZone = c.zone
		p, err := NewPlan(strings.Replace(fakeDump(fakePeople+fakeMeetings), said, c.set, 1), o)
		if err != nil {
			t.Fatal(err)
		}
		first, last, ok := p.Span()
		if got := p.ZoneProblem(); (got == nil) != c.ok || !ok || first.In(workspace.Istanbul).Hour() != c.hour || !last.After(first) {
			t.Errorf("%s: %v, the first at %v", name, got, first.In(workspace.Istanbul))
		}
	}
}

func TestPlanRefuses(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		rows   string
		change func(*Options)
	}{
		"meetings_in_no_core_season":        {fakePeople + fakeMeetings, func(o *Options) { o.Seasons = nil }},
		"meetings_of_an_unmapped_sub_team":  {fakePeople + fakeMeetings, func(o *Options) { o.SubTeams = nil }},
		"attendance_with_an_unknown_status": {fakePeople + fakeMeetings + "INSERT INTO attendance (id, student_id, session_id, status) VALUES (1, 1, 10, 'late');", nil},
		"task_rows_with_an_unknown_status":  {fakePeople + "INSERT INTO tasks (id, title, status, due_date, assigned_to, season) VALUES (1, 'A', 'review', '2025-11-01', 1, '2025-2026');", nil},
	} {
		if p := mustPlan(t, c.rows, c.change); p.Refusals.Get(name) == 0 {
			t.Errorf("%s: %+v", name, p.Refusals.All())
		}
	}
	_, err := NewPlan(fakeDump(fakePeople+"INSERT INTO active_sessions (id, session_name, created_at, season) VALUES (1, 'gizli', 'gizli', '2025-2026');"), testOptions())
	if err == nil || strings.Contains(err.Error(), "gizli") {
		t.Errorf("an unreadable time: %v", err)
	}
}

const fakeTasks = "INSERT INTO `tasks` (`id`, `title`, `status`, `due_date`, `assigned_to`, `created_at`, `module_id`, `completed_at`, `season`, `file_path`) VALUES " +
	"(1, 'Rapor', 'done', '2025-11-02', 1, '2025-10-20 10:00:00', 5, '2025-11-02 20:00:00', '2025-2026', '[\"a.pdf\"]'), " +
	"(2, 'Rapor', 'done', '2025-11-02', 2, '2025-10-19 10:00:00', 5, '2025-11-03 00:30:00', '2025-2026', NULL), " +
	"(3, 'Rapor', 'todo', '2025-11-02', 3, '2025-10-20 10:00:00', NULL, NULL, '2025-2026', NULL), " +
	"(4, 'Rapor', 'done', '2025-12-02', 1, '2025-10-20 10:00:00', NULL, NULL, '2025-2026', NULL), " +
	"(5, 'Eski', 'done', '2025-01-02', 1, '2025-01-01 10:00:00', NULL, NULL, '2024-2025', NULL), " +
	"(6, 'Tarihsiz', 'todo', NULL, 1, '2025-10-20 10:00:00', NULL, NULL, '2025-2026', NULL), " +
	"(7, 'İleride', 'todo', '2026-12-20', 1, '2025-10-20 10:00:00', NULL, NULL, '2025-2026', NULL);\n"

const fakeCourses = "INSERT INTO `courses` (`id`, `title`, `description`, `created_at`) VALUES (1, 'Python &amp; Veri', 'Giriş', '2025-09-10 10:00:00');\n" +
	"INSERT INTO `course_modules` (`id`, `course_id`, `title`, `subtitle`, `duration`, `start_date`, `sort_order`) VALUES (6, 1, 'İkinci', NULL, '', NULL, 2), (5, 1, 'Birinci', 'Alt', '2 saat', '2025-09-15', 1);\n" +
	"INSERT INTO `user_progress` (`id`, `user_id`, `module_id`, `is_completed`, `completed_at`) VALUES (1, 1, 5, 1, '2025-10-01 10:00:00'), (2, 2, 5, 0, NULL), (3, 2, 6, 1, NULL);\n"

func TestPlanTasksAndLearning(t *testing.T) {
	t.Parallel()
	p := mustPlan(t, fakePeople+fakeTasks+fakeCourses, nil)
	if len(p.tasks) != 2 || len(p.courses) != 1 || len(p.courses[0].modules) != 2 {
		t.Fatalf("tasks %+v, courses %+v", p.tasks, p.courses)
	}
	c := p.courses[0]
	first := c.modules[0]
	if c.title != "Python &amp; Veri" || first.title != "Birinci" || first.position != 1 || first.summary != "Alt\n\nSüre: 2 saat" || *first.startsOn != "2025-09-15" {
		t.Fatalf("course: %+v", c)
	}
	if got := c.modules[1].progress; len(got) != 1 || got[0].at != c.at || p.Counts.Get("progress_without_a_time") != 1 {
		t.Fatalf("progress without a time: %+v", got)
	}
	r := p.tasks[0]
	if r.due != time.Date(2025, 11, 2, 20, 59, 0, 0, time.UTC) || r.module == nil || *r.module != first.id || len(r.assignments) != 3 || r.at.Day() != 19 {
		t.Fatalf("task: %+v", r)
	}
	on, late, open := r.assignments[0], r.assignments[1], r.assignments[2]
	if on.submitted == nil || on.late || late.submitted == nil || !late.late || open.submitted != nil {
		t.Fatalf("assignments: %+v", r.assignments)
	}
	if done := p.tasks[1].assignments[0]; done.submitted == nil || !done.submitted.Equal(p.tasks[1].due) || done.late {
		t.Fatalf("done without a time: %+v", done)
	}
	for name, want := range map[string]int{"task_rows_of_another_season": 1, "task_rows_without_a_due": 1, "task_rows_due_ahead": 1,
		"task_rows_done_without_a_time": 1, "task_rows_whose_files_stay_out": 1, "texts_with_html_entities": 1} {
		if got := p.Counts.Get(name); got != want {
			t.Errorf("%s: %d, want %d", name, got, want)
		}
	}
	// The same source read in another way gives the same records.
	again := mustPlan(t, fakePeople+fakeTasks+fakeCourses, func(o *Options) {
		o.DateTimeZone, o.UnescapeHTML, o.Now = time.UTC, true, testNow.AddDate(0, 0, 1)
	})
	if again.tasks[0].id != r.id || again.courses[0].id != c.id || again.courses[0].title != "Python & Veri" {
		t.Fatalf("another reading, other ids: %+v", again.tasks[0])
	}
}

func TestPlanNotes(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("satır\\n", 3000)
	p := mustPlan(t, "INSERT INTO kaggle_courses (id, course_name, created_at) VALUES (1, 'Pandas', '2025-10-01 10:00:00');\n"+
		"INSERT INTO kaggle_lessons (id, course_id, title, description, key_concepts, exercises, sort_order) VALUES "+
		"(2, 1, 'Uzun', '"+long+"', NULL, NULL, 2), (1, 1, 'Kısa', 'Giriş', '[\"Seri\"]', '[{\"question\": \"Soru\", \"solution\": \"x\"}]', 1), (3, 1, 'Boş', '', '[]', NULL, 3);\n", nil)
	if len(p.notes) != 3 || p.Counts.Get("lessons_empty") != 1 {
		t.Fatalf("%d notes: %+v", len(p.notes), p.Counts.All())
	}
	short := p.notes[0]
	if short.title != "Kısa" || short.tags[0] != "Pandas" || short.season == nil ||
		short.text != "Giriş\n\n## Temel kavramlar\n\n- Seri\n\n## Alıştırmalar\n\n**Soru**\n\n```\nx\n```" {
		t.Fatalf("note: %+v", short)
	}
	if p.notes[1].title != "Uzun (1/2)" || p.notes[2].title != "Uzun (2/2)" || !p.notes[1].at.Before(short.at) || !p.notes[2].at.Before(p.notes[1].at) {
		t.Fatalf("parts: %q %q", p.notes[1].title, p.notes[2].title)
	}
}

// Only an address proven to be one enabled account's, of somebody in the
// Team now, matches.
func TestMatch(t *testing.T) {
	t.Parallel()
	in, invited, off, twice, other := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	p := mustPlan(t, "INSERT INTO users (id, name, surname, email) VALUES (1, 'IŞIL', 'Çınar', ' Bir@Example.test '), (2, 'D', 'D', 'davetli@example.test'), (3, 'K', 'K', 'kapali@example.test'), "+
		"(4, 'O', 'O', 'ortak@example.test'), (5, 'Y', 'Y', 'yok@example.test'), (6, 'B', 'B', ''), (7, 'Ayşe', 'Örnek', 'baska@example.test'), (8, 'Ayşe', 'Örnek', 'baska@example.test');", nil)
	counts := &Counts{}
	team := map[uuid.UUID]identity.Person{in: {FirstName: "Işıl", LastName: "Cinar"}, off: {}, twice: {}, other: {FirstName: "Mehmet", LastName: "Deneme"}}
	got := p.Match(map[string]commpref.VerifiedAddress{
		"bir@example.test":     {Holders: []uuid.UUID{in}, Enabled: true},
		"davetli@example.test": {Holders: []uuid.UUID{invited}, Enabled: true},
		"kapali@example.test":  {Holders: []uuid.UUID{off}},
		"ortak@example.test":   {Holders: []uuid.UUID{in, twice}, Enabled: true},
		"baska@example.test":   {Holders: []uuid.UUID{other}, Enabled: true},
	}, team, map[int64]bool{8: true}, counts)
	if len(got) != 2 || got[1] != in || got[7] != other {
		t.Fatalf("matched %v", got)
	}
	for name, want := range map[string]int{"people_without_an_account": 2, "people_with_an_address_of_two_accounts": 1, "people_with_a_disabled_account": 1,
		"people_not_in_the_team": 1, "people_left_out": 1, "people_named_otherwise": 1} {
		if counts.Get(name) != want {
			t.Errorf("%s: %d, want %d", name, counts.Get(name), want)
		}
	}
	// Who is named otherwise is listed first.
	lines := strings.Split(p.Matches(got, team), "\n")
	if len(lines) != 4 || lines[1] != "DIFFERS\t7\tAyşe Örnek\tbaska@example.test\tMehmet Deneme" || !strings.HasPrefix(lines[2], "same\t1\t") {
		t.Fatalf("matches: %q", lines)
	}
}
