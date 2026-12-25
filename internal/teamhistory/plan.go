// Package teamhistory imports a Team's past work from another tool's
// MariaDB dump into its workspace (docs/team-history-import.md): meetings
// and attendance, tasks and who did them, courses and progress, lesson
// notes. Nothing here prints or keeps a person's name, address or row: an
// error and a count name tables, columns and numbers alone.
package teamhistory

import (
	"cmp"
	"errors"
	"fmt"
	"html"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// namespace makes the imported records' ids: the same Team and source row
// always give the same id, so a second run finds what the first wrote.
var namespace = uuid.NewSHA1(uuid.NameSpaceURL, []byte("https://yildizskylab.com/ns/team-history-import"))

// Options say how the source is read.
type Options struct {
	// Team is the top Team's Group.
	Team uuid.UUID
	// SubTeams are the Team's Sub-teams by the source's code of them, as
	// Code writes it.
	SubTeams map[string]uuid.UUID
	// Season is the source's own season whose meetings and tasks are
	// imported ("2025-2026").
	Season string
	// Seasons are core's, archived ones among them.
	Seasons []season.Season
	// MeetingLength is every meeting's: the source keeps no end.
	MeetingLength time.Duration
	// DateTimeZone is the zone of the source's DATETIME columns.
	DateTimeZone *time.Location
	// TimestampZone is the zone of its TIMESTAMP columns; nil takes UTC,
	// and the source must say itself that it is (Plan.ZoneProblem).
	TimestampZone *time.Location
	// UnescapeHTML turns the source's HTML entities into characters.
	UnescapeHTML bool
	Now          time.Time
}

// Plan is what of a source is to be imported, its people as the source
// numbers them. It is made without the database, so Undo finds the same
// ids again.
type Plan struct {
	team uuid.UUID
	// people are the source's people and their addresses.
	people    map[int64]sourcePerson
	zone      error
	courses   []course
	notes     []note
	meetings  []meeting
	tasks     []task
	Counts    *Counts
	Refusals  *Counts
	startHour [24]int
}

type sourcePerson struct{ name, address string }

type course struct {
	id             uuid.UUID
	title, summary string
	at             time.Time
	modules        []module
}

type module struct {
	id             uuid.UUID
	position       int
	title, summary string
	startsOn       *string
	progress       []progress
}

type progress struct {
	id     uuid.UUID
	person int64
	at     time.Time
}

type note struct {
	id          uuid.UUID
	season      *uuid.UUID
	title, text string
	tags        []string
	at          time.Time
}

type meeting struct {
	id           uuid.UUID
	season       *uuid.UUID
	scope        *uuid.UUID
	title        string
	starts, ends time.Time
	attendance   []attendance
}

type attendance struct {
	id     uuid.UUID
	person int64
	status workspace.AttendanceStatus
	at     time.Time
}

type task struct {
	id                 uuid.UUID
	season             *uuid.UUID
	module             *uuid.UUID
	title, description string
	due, at            time.Time
	assignments        []assignment
}

type assignment struct {
	id, submission uuid.UUID
	person         int64
	at             time.Time
	// submitted is when a done task was: nil for one not done.
	submitted *time.Time
	late      bool
}

// Count is one line of a run's answer.
type Count struct {
	Name string
	N    int
}

// Counts are a run's counts in the order they were first named.
type Counts struct{ list []Count }

// Add adds n to name's count.
func (c *Counts) Add(name string, n int) {
	for i := range c.list {
		if c.list[i].Name == name {
			c.list[i].N += n
			return
		}
	}
	c.list = append(c.list, Count{name, n})
}

// All are the counts.
func (c *Counts) All() []Count { return c.list }

// Get is name's count.
func (c *Counts) Get(name string) int {
	for _, one := range c.list {
		if one.Name == name {
			return one.N
		}
	}
	return 0
}

// Any reports whether one of the counts is above 0.
func (c *Counts) Any() bool {
	return slices.ContainsFunc(c.list, func(one Count) bool { return one.N > 0 })
}

var seasonName = regexp.MustCompile(`^\d{4}-\d{4}$`)

// Code is how a Sub-team's code is compared: its letters and digits, lower
// case.
func Code(raw string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, raw)
}

// planner reads the source's cells; its first error stops the plan.
type planner struct {
	Options
	tables map[string]*table
	plan   *Plan
	err    error
}

// NewPlan reads the source and plans the import. What the plan leaves out
// is counted; what must be settled before anything is written is in its
// Refusals.
func NewPlan(source string, o Options) (*Plan, error) {
	if !seasonName.MatchString(o.Season) {
		return nil, errors.New("the source's season is written 2025-2026")
	}
	tables, zones, err := readDump(source)
	if err != nil {
		return nil, err
	}
	p := &planner{Options: o, tables: tables, plan: &Plan{team: o.Team, people: map[int64]sourcePerson{}, Counts: &Counts{}, Refusals: &Counts{}}}
	p.plan.zone = p.zoneProblem(zones)
	p.people()
	modules := p.learning()
	p.lessons()
	p.meetings()
	p.tasks(modules)
	if p.err != nil {
		return nil, p.err
	}
	return p.plan, nil
}

// ZoneProblem says why the source's times cannot be read: it holds
// TIMESTAMP values and does not say that they are UTC. nil when it does, or
// when Options.TimestampZone says what they are.
func (p *Plan) ZoneProblem() error { return p.zone }

var offset = regexp.MustCompile(`^[+-]\d\d:\d\d$`)

func (p *planner) zoneProblem(zones []string) error {
	timestamps := false
	for _, t := range p.tables {
		for _, kind := range t.types {
			timestamps = timestamps || kind == "timestamp"
		}
	}
	switch {
	case !timestamps || p.TimestampZone != nil || len(zones) == 1 && zones[0] == "+00:00":
		return nil
	case len(zones) == 0:
		return errors.New("the source does not say which zone its TIMESTAMP columns are in (no SET time_zone); say it with -timestamp-zone")
	case len(zones) == 1 && offset.MatchString(zones[0]):
		return fmt.Errorf("the source's TIMESTAMP columns are in %s, not in UTC (its SET time_zone); say the zone with -timestamp-zone", zones[0])
	}
	return errors.New("the source's TIMESTAMP columns are in another zone than UTC (its SET time_zone); say the zone with -timestamp-zone")
}

// Span is when the first and the last meeting start; false without one.
func (p *Plan) Span() (first, last time.Time, ok bool) {
	for i, m := range p.meetings {
		if i == 0 || m.starts.Before(first) {
			first = m.starts
		}
		if i == 0 || m.starts.After(last) {
			last = m.starts
		}
	}
	return first, last, len(p.meetings) > 0
}

// StartHours are how many meetings start in each hour of Istanbul's day:
// whether the source's times were read in the right zone shows there.
func (p *Plan) StartHours() [24]int { return p.startHour }

func (p *planner) id(kind string, parts ...any) uuid.UUID {
	return uuid.NewSHA1(namespace, []byte(p.Team.String()+":"+kind+":"+strings.Trim(fmt.Sprintln(parts...), "\n")))
}

func (p *planner) fail(name string, row int, column string) {
	if p.err == nil {
		p.err = fmt.Errorf("the source's table %s has an unreadable %s at row %d", name, column, row+1)
	}
}

// number is a whole number; false for NULL.
func (p *planner) number(name string, row int, column string) (int64, bool) {
	c := p.tables[name].rows[row][column]
	if c.null || c.text == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(c.text), 10, 64)
	if err != nil {
		p.fail(name, row, column)
	}
	return n, err == nil
}

// key is a number that must be there.
func (p *planner) key(name string, row int, column string) int64 {
	n, ok := p.number(name, row, column)
	if !ok {
		p.fail(name, row, column)
	}
	return n
}

func (p *planner) text(name string, row int, column string, multiline bool) string {
	return clean(p.unescaped(p.tables[name].rows[row][column].text), multiline)
}

// unescaped counts a text with HTML entities, and turns them into
// characters when asked to.
func (p *planner) unescaped(text string) string {
	plain := html.UnescapeString(text)
	if plain == text {
		return text
	}
	p.plan.Counts.Add("texts_with_html_entities", 1)
	if p.UnescapeHTML {
		return plain
	}
	return text
}

func (p *planner) title(name string, row int, column string) string {
	title, cut := shorten(p.text(name, row, column, false), workspace.MaxTitle)
	if cut {
		p.plan.Counts.Add("titles_shortened", 1)
	}
	if title == "" {
		p.plan.Counts.Add("titles_empty", 1)
		return "Başlıksız"
	}
	return title
}

func (p *planner) long(name string, row int, column string, max int) string {
	text, cut := shorten(p.text(name, row, column, true), max)
	if cut {
		p.plan.Counts.Add("texts_shortened", 1)
	}
	return text
}

// at reads a time; dayOnly says that the column, or the value, has a day
// alone. false for NULL and MariaDB's zero date.
func (p *planner) at(name string, row int, column string) (at time.Time, dayOnly, ok bool) {
	c := p.tables[name].rows[row][column]
	raw := strings.TrimSpace(c.text)
	if c.null || raw == "" || strings.HasPrefix(raw, "0000-00-00") {
		return time.Time{}, false, false
	}
	var zone *time.Location
	layout := "2006-01-02 15:04:05"
	switch p.tables[name].types[column] {
	case "date":
		zone, layout = workspace.Istanbul, time.DateOnly
	case "datetime":
		zone = p.DateTimeZone
	case "timestamp":
		zone = time.UTC
		if p.TimestampZone != nil {
			zone = p.TimestampZone
		}
	default:
		p.fail(name, row, column)
		return time.Time{}, false, false
	}
	at, err := time.ParseInLocation(layout, raw, zone)
	if err != nil {
		p.fail(name, row, column)
		return time.Time{}, false, false
	}
	return at.UTC(), layout == time.DateOnly || p.tables[name].types[column] == "datetime" && strings.HasSuffix(raw, " 00:00:00"), true
}

// season is core's Season whose days hold at's day.
func (p *planner) season(at time.Time) *uuid.UUID {
	day := at.In(workspace.Istanbul).Format(time.DateOnly)
	for _, s := range p.Seasons {
		if s.StartDate != nil && s.StartDate.In(workspace.Istanbul).Format(time.DateOnly) <= day &&
			(s.EndDate == nil || day <= s.EndDate.In(workspace.Istanbul).Format(time.DateOnly)) {
			id := s.ID
			return &id
		}
	}
	return nil
}

func (p *planner) each(name string, read func(row int)) {
	for row := range p.tables[name].rows {
		if p.err != nil {
			return
		}
		read(row)
	}
}

func (p *planner) people() {
	p.each("users", func(row int) {
		cells := p.tables["users"].rows[row]
		p.plan.people[p.key("users", row, "id")] = sourcePerson{clean(cells["name"].text+" "+cells["surname"].text, false), cells["email"].text}
	})
	p.plan.Counts.Add("people_in_source", len(p.plan.people))
}

// person is the person a row is about; false when the source no longer has
// them.
func (p *planner) person(name string, row int, column string) (int64, bool) {
	id, ok := p.number(name, row, column)
	if ok {
		_, ok = p.plan.people[id]
	}
	return id, ok
}

// learning plans the courses with their modules and who completed them, and
// answers the modules by the source's id.
func (p *planner) learning() map[int64]uuid.UUID {
	n := p.plan.Counts
	at := map[int64]int{}
	p.each("courses", func(row int) {
		id := p.key("courses", row, "id")
		created, _, ok := p.at("courses", row, "created_at")
		if !ok {
			created = p.Now
		}
		at[id] = len(p.plan.courses)
		p.plan.courses = append(p.plan.courses, course{id: p.id("course", id), title: p.title("courses", row, "title"),
			summary: p.long("courses", row, "description", workspace.MaxSummary), at: created})
	})
	type place struct{ course, module int }
	places := map[int64]place{}
	rows := make([]int, len(p.tables["course_modules"].rows))
	for i := range rows {
		rows[i] = i
	}
	slices.SortStableFunc(rows, func(a, b int) int {
		orderA, _ := p.number("course_modules", a, "sort_order")
		orderB, _ := p.number("course_modules", b, "sort_order")
		return cmp.Or(cmp.Compare(orderA, orderB), cmp.Compare(p.key("course_modules", a, "id"), p.key("course_modules", b, "id")))
	})
	modules := map[int64]uuid.UUID{}
	for _, row := range rows {
		if p.err != nil {
			return nil
		}
		id := p.key("course_modules", row, "id")
		of, ok := at[p.key("course_modules", row, "course_id")]
		if !ok {
			n.Add("modules_without_course", 1)
			continue
		}
		c := &p.plan.courses[of]
		summary := p.text("course_modules", row, "subtitle", true)
		if duration := p.text("course_modules", row, "duration", false); duration != "" {
			summary = strings.TrimSpace(summary + "\n\nSüre: " + duration)
		}
		summary, _ = shorten(summary, workspace.MaxSummary)
		m := module{id: p.id("module", id), position: len(c.modules) + 1, title: p.title("course_modules", row, "title"), summary: summary}
		if starts, _, ok := p.at("course_modules", row, "start_date"); ok {
			day := starts.In(workspace.Istanbul).Format(time.DateOnly)
			m.startsOn = &day
		}
		modules[id], places[id] = m.id, place{of, len(c.modules)}
		c.modules = append(c.modules, m)
	}
	for _, c := range p.plan.courses {
		if len(c.modules) > workspace.MaxCourseModules {
			p.plan.Refusals.Add("courses_with_too_many_modules", 1)
		}
	}
	n.Add("courses_in_source", len(p.plan.courses))
	n.Add("modules_in_source", len(modules))
	p.each("user_progress", func(row int) {
		done, _ := p.number("user_progress", row, "is_completed")
		if done == 0 {
			n.Add("progress_not_completed", 1)
			return
		}
		id, _ := p.number("user_progress", row, "module_id")
		where, ok := places[id]
		person, known := p.person("user_progress", row, "user_id")
		if !ok || !known {
			n.Add("progress_of_nothing_known", 1)
			return
		}
		c := &p.plan.courses[where.course]
		completed, _, ok := p.at("user_progress", row, "completed_at")
		if !ok {
			completed = c.at
			n.Add("progress_without_a_time", 1)
		}
		n.Add("progress_in_source", 1)
		m := &c.modules[where.module]
		m.progress = append(m.progress, progress{id: p.id("progress", p.key("user_progress", row, "id")), person: person, at: completed})
	})
	return modules
}

// lessons plans each lesson as a note, a long one in parts.
func (p *planner) lessons() {
	n := p.plan.Counts
	type course struct {
		name string
		at   time.Time
	}
	courses := map[int64]course{}
	p.each("kaggle_courses", func(row int) {
		at, _, ok := p.at("kaggle_courses", row, "created_at")
		if !ok {
			at = p.Now
		}
		courses[p.key("kaggle_courses", row, "id")] = course{p.text("kaggle_courses", row, "course_name", false), at}
	})
	type lesson struct {
		row               int
		course, order, id int64
	}
	var lessons []lesson
	p.each("kaggle_lessons", func(row int) {
		l := lesson{row: row, id: p.key("kaggle_lessons", row, "id")}
		l.course, _ = p.number("kaggle_lessons", row, "course_id")
		l.order, _ = p.number("kaggle_lessons", row, "sort_order")
		lessons = append(lessons, l)
	})
	slices.SortFunc(lessons, func(a, b lesson) int {
		return cmp.Or(cmp.Compare(a.course, b.course), cmp.Compare(a.order, b.order), cmp.Compare(a.id, b.id))
	})
	n.Add("lessons_in_source", len(lessons))
	for i, l := range lessons {
		if p.err != nil {
			return
		}
		of := courses[l.course]
		if of.at.IsZero() {
			of.at = p.Now
		}
		blocks := []string{p.text("kaggle_lessons", l.row, "description", true)}
		for _, s := range lessonSections {
			body := p.unescaped(markdown(p.tables["kaggle_lessons"].rows[l.row][s.column].text, s.column))
			if body = clean(body, true); body != "" {
				blocks = append(blocks, "## "+s.heading+"\n\n"+body)
			}
		}
		text := strings.TrimSpace(strings.Join(blocks, "\n\n"))
		if text == "" {
			n.Add("lessons_empty", 1)
			continue
		}
		tag, _ := shorten(strings.TrimPrefix(of.name, "#"), workspace.MaxResourceTag)
		tags := []string{}
		if tag != "" {
			tags = append(tags, tag)
		}
		title := p.title("kaggle_lessons", l.row, "title")
		parts := split(text, workspace.MaxResourceNote)
		for part, body := range parts {
			name := title
			if len(parts) > 1 {
				suffix := fmt.Sprintf(" (%d/%d)", part+1, len(parts))
				name, _ = shorten(title, workspace.MaxTitle-len(suffix))
				name += suffix
			}
			// The list shows the newest first: a second between the notes
			// keeps the lessons' own order.
			at := of.at.Add(-time.Duration(i)*time.Second - time.Duration(part)*time.Millisecond)
			p.plan.notes = append(p.plan.notes, note{id: p.id("note", l.id, part), season: p.season(at), title: name, text: body, tags: tags, at: at})
		}
	}
	n.Add("notes_planned", len(p.plan.notes))
}

var attendanceStatus = map[string]workspace.AttendanceStatus{
	"":        workspace.AttendanceAbsent,
	"present": workspace.AttendancePresent,
	"excused": workspace.AttendanceExcused,
}

func (p *planner) meetings() {
	n, refused := p.plan.Counts, p.plan.Refusals
	squads := map[int64]string{}
	p.each("squads", func(row int) {
		squads[p.key("squads", row, "id")] = Code(p.tables["squads"].rows[row]["code"].text)
	})
	at, left := map[int64]int{}, map[int64]bool{}
	p.each("active_sessions", func(row int) {
		id := p.key("active_sessions", row, "id")
		n.Add("meetings_in_source", 1)
		if p.tables["active_sessions"].rows[row]["season"].text != p.Season {
			n.Add("meetings_of_another_season", 1)
			left[id] = true
			return
		}
		starts, _, ok := p.at("active_sessions", row, "created_at")
		if !ok {
			p.fail("active_sessions", row, "created_at")
			return
		}
		m := meeting{id: p.id("meeting", id), title: p.title("active_sessions", row, "session_name"),
			starts: starts, ends: starts.Add(p.MeetingLength), season: p.season(starts)}
		if m.ends.After(p.Now) {
			n.Add("meetings_not_over", 1)
			left[id] = true
			return
		}
		if m.season == nil {
			refused.Add("meetings_in_no_core_season", 1)
		}
		if squad, ok := p.number("active_sessions", row, "squad_id"); ok {
			group, found := p.SubTeams[squads[squad]]
			if !found {
				refused.Add("meetings_of_an_unmapped_sub_team", 1)
			}
			m.scope = &group
			n.Add("meetings_of_a_sub_team", 1)
		}
		p.plan.startHour[starts.In(workspace.Istanbul).Hour()]++
		at[id] = len(p.plan.meetings)
		p.plan.meetings = append(p.plan.meetings, m)
	})
	n.Add("meetings_planned", len(p.plan.meetings))
	p.each("attendance", func(row int) {
		n.Add("attendance_in_source", 1)
		session, _ := p.number("attendance", row, "session_id")
		if left[session] {
			n.Add("attendance_of_a_meeting_left_out", 1)
			return
		}
		of, ok := at[session]
		person, known := p.person("attendance", row, "student_id")
		if !ok || !known {
			n.Add("attendance_of_nothing_known", 1)
			return
		}
		status, ok := attendanceStatus[p.tables["attendance"].rows[row]["status"].text]
		if !ok {
			refused.Add("attendance_with_an_unknown_status", 1)
			return
		}
		m := &p.plan.meetings[of]
		if day, _, ok := p.at("attendance", row, "meeting_date"); ok &&
			day.In(workspace.Istanbul).Format(time.DateOnly) != m.starts.In(workspace.Istanbul).Format(time.DateOnly) {
			n.Add("attendance_on_another_day", 1)
		}
		marked, _, ok := p.at("attendance", row, "created_at")
		if !ok {
			marked = m.starts
		}
		m.attendance = append(m.attendance, attendance{id: p.id("attendance", p.key("attendance", row, "id")), person: person, status: status, at: marked})
	})
}

// tasks plans the source's one row per person and task as one task of the
// people it names: the rows of one title and due are one task.
func (p *planner) tasks(modules map[int64]uuid.UUID) {
	n, refused := p.plan.Counts, p.plan.Refusals
	// The source's own text of the due: read in another zone, or its title
	// written out, it is the same task still.
	type key struct{ title, due string }
	at := map[key]int{}
	p.each("tasks", func(row int) {
		cells := p.tables["tasks"].rows[row]
		n.Add("task_rows_in_source", 1)
		if cells["season"].text != p.Season {
			n.Add("task_rows_of_another_season", 1)
			return
		}
		person, known := p.person("tasks", row, "assigned_to")
		if !known {
			n.Add("task_rows_of_nobody_known", 1)
			return
		}
		due, dayOnly, ok := p.at("tasks", row, "due_date")
		if !ok {
			n.Add("task_rows_without_a_due", 1)
			return
		}
		if dayOnly {
			day := due.In(p.DateTimeZone)
			if p.tables["tasks"].types["due_date"] == "date" {
				day = due.In(workspace.Istanbul)
			}
			due = time.Date(day.Year(), day.Month(), day.Day(), 23, 59, 0, 0, workspace.Istanbul).UTC()
		}
		if !due.Before(p.Now) {
			n.Add("task_rows_due_ahead", 1)
			return
		}
		status := cells["status"].text
		if status != "done" && status != "todo" && status != "inprogress" {
			refused.Add("task_rows_with_an_unknown_status", 1)
			return
		}
		if cells["file_path"].text != "" {
			n.Add("task_rows_whose_files_stay_out", 1)
		}
		created, _, ok := p.at("tasks", row, "created_at")
		if !ok || created.After(due) {
			created = due
		}
		k := key{clean(cells["title"].text, false), strings.TrimSpace(cells["due_date"].text)}
		of, ok := at[k]
		if !ok {
			of, at[k] = len(p.plan.tasks), len(p.plan.tasks)
			t := task{id: p.id("task", p.Season, k.due, k.title), season: p.season(due), title: p.title("tasks", row, "title"),
				description: p.long("tasks", row, "description", workspace.MaxDescription), due: due, at: created}
			if t.season == nil {
				refused.Add("tasks_in_no_core_season", 1)
			}
			p.plan.tasks = append(p.plan.tasks, t)
		}
		t := &p.plan.tasks[of]
		if created.Before(t.at) {
			t.at = created
		}
		if t.module == nil {
			if id, ok := p.number("tasks", row, "module_id"); ok {
				if module, ok := modules[id]; ok {
					t.module = &module
				}
			}
		}
		id := p.key("tasks", row, "id")
		a := assignment{id: p.id("assignment", id), submission: p.id("submission", id), person: person, at: created}
		if status == "done" {
			done, _, ok := p.at("tasks", row, "completed_at")
			if !ok {
				done = due
				n.Add("task_rows_done_without_a_time", 1)
			}
			a.submitted, a.late = &done, done.After(due)
		}
		t.assignments = append(t.assignments, a)
	})
	// Of two rows of one person the first is written: the one that is done.
	for _, t := range p.plan.tasks {
		slices.SortStableFunc(t.assignments, func(a, b assignment) int {
			return cmp.Compare(boolIndex(b.submitted != nil), boolIndex(a.submitted != nil))
		})
	}
	n.Add("tasks_planned", len(p.plan.tasks))
}
