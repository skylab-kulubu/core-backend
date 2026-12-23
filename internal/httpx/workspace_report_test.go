package httpx_test

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// reportSeason is the env's Season: 2026-09-01 to 2027-06-30.
const reportSeason = "00000000-0000-0000-0000-00000000005e"

// reportSeed is a Team's history as the database would hold it at
// workspaceNow (2026-12-01 09:00Z): the last four weeks start on 11-03, the
// four before on 10-06.
type reportSeed struct {
	*workspaceEnv
	meetings map[string]uuid.UUID
	tasks    map[string]uuid.UUID
}

func (s *reportSeed) exec(sql string, args ...any) {
	s.t.Helper()
	if _, err := s.pool.Exec(context.Background(), sql, args...); err != nil {
		s.t.Fatal(err)
	}
}

func (s *reportSeed) scope(sub string) []string {
	if sub == "" {
		return nil
	}
	return []string{s.ids[airlab+"/"+sub]}
}

// who is the person of a row: "" is an anonymous one.
func (s *reportSeed) who(name string) *uuid.UUID {
	s.t.Helper()
	name, _, _ = strings.Cut(name, "#")
	if name == "" {
		return nil
	}
	id, ok := s.people[name]
	if !ok {
		s.t.Fatalf("no person %q", name)
	}
	return &id
}

func (s *reportSeed) meeting(name, sub, day, status string, season any, rows map[string]string) {
	s.t.Helper()
	id := uuid.New()
	s.meetings[name] = id
	s.exec(`INSERT INTO team_meetings (id, team_group_id, season_id, title, starts_at, ends_at, status, opened_at, code_secret, closed_at)
		VALUES ($1, $2, $3, $4, $5::timestamptz, $5::timestamptz + interval '1 hour', $6::text,
			CASE WHEN $6 IN ('open', 'closed') THEN $5::timestamptz END, CASE WHEN $6 IN ('open', 'closed') THEN '\x00'::bytea END,
			CASE WHEN $6 = 'closed' THEN $5::timestamptz + interval '1 hour' END)`,
		id, s.ids[airlab], season, strings.TrimRight(name, "0123456789"), day+"T15:00:00Z", status)
	for _, g := range s.scope(sub) {
		s.exec(`INSERT INTO team_meeting_scope (meeting_id, group_id) VALUES ($1, $2)`, id, g)
	}
	for who, st := range rows {
		s.exec(`INSERT INTO team_meeting_attendance (id, meeting_id, user_id, status, source, marked_at)
			VALUES (gen_random_uuid(), $1, $2, $3, 'close', $4)`, id, s.who(who), st, day+"T17:00:00Z")
	}
}

type seededAssignment struct {
	status    string
	submitted string // a day; "" for none
	late      bool
	out       bool
	score     any
}

func (s *reportSeed) task(name, sub, day, status string, archived bool, rows map[string]seededAssignment) {
	s.t.Helper()
	id := uuid.New()
	s.tasks[name] = id
	s.exec(`INSERT INTO team_tasks (id, team_group_id, season_id, title, due_at, submission_type, max_score, status, published_at, created_at, updated_at, archived_at)
		VALUES ($1, $2, $3, $4, $5, 'text', 10, $6, CASE WHEN $6 = 'published' THEN now() END, now(), now(), CASE WHEN $7 THEN now() END)`,
		id, s.ids[airlab], reportSeason, name, day+"T20:59:00Z", status, archived)
	for _, g := range s.scope(sub) {
		s.exec(`INSERT INTO team_task_scope (task_id, group_id) VALUES ($1, $2)`, id, g)
	}
	for who, a := range rows {
		assignment := uuid.New()
		var at any
		if a.submitted != "" {
			at = a.submitted + "T12:00:00Z"
		}
		s.exec(`INSERT INTO team_task_assignments (id, task_id, user_id, status, out_of_scope, submitted_at, late, score, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now(), now())`, assignment, id, s.who(who), a.status, a.out, at, a.late, a.score)
		if at != nil {
			s.exec(`INSERT INTO team_task_submissions (id, assignment_id, version, kind, body, late, submitted_at)
				VALUES (gen_random_uuid(), $1, 1, 'text', 'x', $2, $3)`, assignment, a.late, at)
		}
	}
}

func seedReport(t *testing.T, e *workspaceEnv) *reportSeed {
	t.Helper()
	s := &reportSeed{workspaceEnv: e, meetings: map[string]uuid.UUID{}, tasks: map[string]uuid.UUID{}}
	// outsider left the Team: they are in WEBLAB now.
	s.meeting("Haftalık1", "", "2026-10-13", "closed", reportSeason, map[string]string{
		"leader": "present", "member": "present", "cvLeader": "present", "cvMember": "absent", "nlpMember": "present", "outsider": "late", "": "absent",
	})
	s.meeting("Haftalık2", "", "2026-11-10", "closed", reportSeason, map[string]string{
		"leader": "present", "member": "late", "cvMember": "absent", "nlpMember": "excused",
	})
	s.meeting("Makale", "CV", "2026-11-17", "closed", reportSeason, map[string]string{
		"cvLeader": "present", "cvMember": "absent", "outsider": "absent", "": "present",
	})
	s.meeting("Derlem", "NLP", "2026-11-24", "closed", reportSeason, map[string]string{"nlpMember": "absent", "dk": "present"})
	// None of these counts: scheduled, archived, cancelled, of no Season.
	s.meeting("Gelecek", "", "2026-12-08", "scheduled", reportSeason, nil)
	s.meeting("Arşiv", "", "2026-11-25", "closed", reportSeason, map[string]string{"cvMember": "present"})
	s.exec(`UPDATE team_meetings SET archived_at = now() WHERE id = $1`, s.meetings["Arşiv"])
	s.meeting("İptal", "", "2026-11-26", "closed", reportSeason, map[string]string{"member": "absent", "cvMember": "present"})
	s.exec(`UPDATE team_meetings SET status = 'cancelled', cancelled_at = now(), closed_at = NULL WHERE id = $1`, s.meetings["İptal"])
	s.meeting("Yaz", "", "2026-08-04", "closed", nil, map[string]string{"leader": "present", "member": "absent"})

	s.task("Eski görev", "", "2026-10-20", "published", true, map[string]seededAssignment{
		"member": {status: "accepted", submitted: "2026-10-19", score: 8},
	})
	s.task("Hafta 3 ödevi", "", "2026-11-20", "published", false, map[string]seededAssignment{
		"member": {status: "accepted", submitted: "2026-11-19", score: 9}, "cvMember": {status: "assigned"},
		"nlpMember": {status: "returned", submitted: "2026-11-21", late: true}, "": {status: "submitted", submitted: "2026-11-18"},
		"outsider": {status: "assigned", out: true},
	})
	s.task("5.1.10", "CV", "2026-11-27", "published", false, map[string]seededAssignment{
		"cvMember": {status: "assigned"}, "cvLeader": {status: "excused"},
	})
	s.task("Açık görev", "", "2026-12-10", "published", false, map[string]seededAssignment{
		"member": {status: "assigned"}, "cvMember": {status: "assigned"},
	})
	s.task("Taslak", "", "2026-11-30", "draft", false, nil)
	return s
}

type tallyAnswer struct {
	Present int      `json:"present"`
	Late    int      `json:"late"`
	Excused int      `json:"excused"`
	Absent  int      `json:"absent"`
	Rate    *float64 `json:"rate"`
}

func (a tallyAnswer) String() string {
	return fmt.Sprintf("%d/%d/%d/%d %s", a.Present, a.Late, a.Excused, a.Absent, share(a.Rate))
}

type trendAnswer struct {
	tallyAnswer
	Recent   tallyAnswer `json:"recent"`
	Previous tallyAnswer `json:"previous"`
	Change   *float64    `json:"change"`
}

func (a trendAnswer) String() string {
	return fmt.Sprintf("%s; %s; %s; %s", a.tallyAnswer, a.Recent, a.Previous, share(a.Change))
}

type taskTallyAnswer struct {
	OnTime     int      `json:"onTime"`
	Late       int      `json:"late"`
	Missing    int      `json:"missing"`
	Pending    int      `json:"pending"`
	Excused    int      `json:"excused"`
	OutOfScope int      `json:"outOfScope"`
	Rate       *float64 `json:"rate"`
}

func (a taskTallyAnswer) String() string {
	return fmt.Sprintf("%d/%d/%d/%d/%d/%d %s", a.OnTime, a.Late, a.Missing, a.Pending, a.Excused, a.OutOfScope, share(a.Rate))
}

// share is a rate in thousandths, "-" for null.
func share(rate *float64) string {
	if rate == nil {
		return "-"
	}
	return fmt.Sprint(math.Round(*rate * 1000))
}

type reportAnswer struct {
	Scope  *struct{ ID string } `json:"scope"`
	Period struct {
		SeasonID *string   `json:"seasonId"`
		AsOf     time.Time `json:"asOf"`
		NoSeason bool      `json:"noSeason"`
	} `json:"period"`
	Members struct {
		Total       int       `json:"total"`
		Active      int       `json:"active"`
		ActiveSince time.Time `json:"activeSince"`
	} `json:"members"`
	Attendance struct {
		trendAnswer
		Weeks []struct {
			Week     string `json:"week"`
			Meetings int    `json:"meetings"`
			tallyAnswer
		} `json:"weeks"`
	} `json:"attendance"`
	Tasks struct {
		taskTallyAnswer
		Open  int `json:"open"`
		Items []struct {
			Title    string `json:"title"`
			Archived bool   `json:"archived"`
			taskTallyAnswer
		} `json:"items"`
	} `json:"tasks"`
	Meetings []struct {
		ID    uuid.UUID `json:"id"`
		Title string    `json:"title"`
		tallyAnswer
	} `json:"meetings"`
	People []struct {
		UserID     uuid.UUID            `json:"userId"`
		FirstName  string               `json:"firstName"`
		Former     bool                 `json:"former"`
		Active     bool                 `json:"active"`
		Attendance trendAnswer          `json:"attendance"`
		Meetings   map[uuid.UUID]string `json:"meetings"`
		Tasks      taskTallyAnswer      `json:"tasks"`
		Attention  []struct {
			Reason string `json:"reason"`
			Count  int    `json:"count"`
		} `json:"attention"`
	} `json:"people"`
}

func wantEqual(t *testing.T, what string, got, want any) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%s:\n got %v\nwant %v", what, got, want)
	}
}

func (a reportAnswer) lines() (people, meetings, tasks []string) {
	names := map[uuid.UUID]string{}
	for _, m := range a.Meetings {
		names[m.ID] = m.Title
		meetings = append(meetings, m.Title+" "+m.tallyAnswer.String())
	}
	for _, p := range a.People {
		line := fmt.Sprintf("%s former=%v active=%v %s | %s |", p.FirstName, p.Former, p.Active, p.Attendance.tallyAnswer, p.Tasks)
		for _, m := range a.Meetings {
			if st, ok := p.Meetings[m.ID]; ok {
				line += " " + m.Title + ":" + st
			}
		}
		for _, r := range p.Attention {
			line += fmt.Sprintf(" !%s=%d", r.Reason, r.Count)
		}
		people = append(people, line)
	}
	for _, item := range a.Tasks.Items {
		tasks = append(tasks, fmt.Sprintf("%s archived=%v %s", item.Title, item.Archived, item.taskTallyAnswer))
	}
	return people, meetings, tasks
}

// The whole Team's report and a Sub-team's, over the seed's Season.
func TestWorkspaceReport(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	s := seedReport(t, e)
	got := e.send("leader", fiber.MethodGet, e.ws(airlab)+"/report", "")
	wantStatus(t, "the report", got, fiber.StatusOK, "")
	a := decode[reportAnswer](t, got)
	if a.Scope != nil || a.Period.SeasonID == nil || *a.Period.SeasonID != reportSeason || !a.Period.AsOf.Equal(workspaceNow) {
		t.Errorf("period %+v scope %v", a.Period, a.Scope)
	}
	// nlpMember is active by a submission alone; cvMember was only absent.
	wantEqual(t, "members", fmt.Sprintf("%d/%d since %s", a.Members.Active, a.Members.Total, a.Members.ActiveSince.Format(time.RFC3339)), "5/6 since 2026-11-03T09:00:00Z")
	// 10 of 16; the last four weeks 5 of 9, the four before 5 of 7.
	wantEqual(t, "attendance", a.Attendance.trendAnswer, "8/2/1/6 625; 4/1/1/4 556; 4/1/0/2 714; -159")
	var weeks []string
	for _, w := range a.Attendance.Weeks {
		weeks = append(weeks, fmt.Sprintf("%s %d %s", w.Week, w.Meetings, w.tallyAnswer))
	}
	wantEqual(t, "weeks", strings.Join(weeks, "\n"), strings.Join([]string{
		"2026-10-12 1 4/1/0/2 714", "2026-10-19 0 0/0/0/0 -", "2026-10-26 0 0/0/0/0 -", "2026-11-02 0 0/0/0/0 -",
		"2026-11-09 1 1/1/1/1 667", "2026-11-16 1 2/0/0/2 500", "2026-11-23 1 1/0/0/1 500",
	}, "\n"))
	people, meetings, tasks := a.lines()
	wantEqual(t, "meetings", strings.Join(meetings, "\n"), strings.Join([]string{
		"Haftalık 4/1/0/2 714", "Haftalık 1/1/1/1 667", "Makale 2/0/0/2 500", "Derlem 1/0/0/1 500",
	}, "\n"))
	wantEqual(t, "tasks", fmt.Sprintf("%s open %d", a.Tasks.taskTallyAnswer, a.Tasks.Open), "3/1/2/2/1/1 500 open 1")
	wantEqual(t, "each task", strings.Join(tasks, "\n"), strings.Join([]string{
		"Eski görev archived=true 1/0/0/0/0/0 1000", "Hafta 3 ödevi archived=false 2/1/1/0/0/1 500",
		"5.1.10 archived=false 0/0/1/0/1/0 0", "Açık görev archived=false 0/0/0/2/0/0 -",
	}, "\n"))
	wantEqual(t, "people", strings.Join(people, "\n"), strings.Join([]string{
		"cvLeader former=false active=true 2/0/0/0 1000 | 0/0/0/0/1/0 - | Haftalık:present Makale:present",
		"cvMember former=false active=false 0/0/0/3 0 | 0/0/2/1/0/0 0 | Haftalık:absent Haftalık:absent Makale:absent !absent_in_a_row=3 !missing_tasks=2",
		"dk former=false active=true 1/0/0/0 1000 | 0/0/0/0/0/0 - | Derlem:present",
		"leader former=false active=true 2/0/0/0 1000 | 0/0/0/0/0/0 - | Haftalık:present Haftalık:present",
		"member former=false active=true 1/1/0/0 1000 | 2/0/0/1/0/0 1000 | Haftalık:present Haftalık:late",
		"nlpMember former=false active=true 1/0/1/1 500 | 0/1/0/0/0/0 0 | Haftalık:present Haftalık:excused Derlem:absent",
		"outsider former=true active=false 0/1/0/1 500 | 0/0/0/0/0/1 - | Haftalık:late Makale:absent",
	}, "\n"))

	// CV's: its two people at every meeting that reaches them, and who
	// left or is anonymous only at CV's own; nobody of NLP.
	cv := e.ids[airlab+"/CV"]
	got = e.send("cvLeader", fiber.MethodGet, e.ws(airlab)+"/report?scope="+cv, "")
	wantStatus(t, "CV's report", got, fiber.StatusOK, "")
	b := decode[reportAnswer](t, got)
	people, meetings, tasks = b.lines()
	wantEqual(t, "CV", fmt.Sprintf("%d/%d %s | %s", b.Members.Active, b.Members.Total, b.Attendance.tallyAnswer, b.Tasks.taskTallyAnswer), "1/2 3/0/0/4 429 | 0/0/2/1/1/0 0")
	wantEqual(t, "CV's meetings", strings.Join(meetings, "\n"), "Haftalık 1/0/0/1 500\nHaftalık 0/0/0/1 0\nMakale 2/0/0/2 500")
	wantEqual(t, "CV's people", strings.Join(people, "\n"), strings.Join([]string{
		"cvLeader former=false active=true 2/0/0/0 1000 | 0/0/0/0/1/0 - | Haftalık:present Makale:present",
		"cvMember former=false active=false 0/0/0/3 0 | 0/0/2/1/0/0 0 | Haftalık:absent Haftalık:absent Makale:absent !absent_in_a_row=3 !missing_tasks=2",
		"outsider former=true active=false 0/0/0/1 0 | 0/0/0/0/0/0 - | Makale:absent",
	}, "\n"))
	if len(tasks) != 4 || strings.Contains(string(got.body), "nlpMember") || strings.Contains(string(got.body), "Derlem") {
		t.Errorf("CV's report shows %v: %s", tasks, got.body)
	}

	// The period: from and to by the meeting's start, whatever its Season;
	// the last four weeks are then counted back from to.
	ask := func(query string) reportAnswer {
		t.Helper()
		got := e.send("dk", fiber.MethodGet, e.ws(airlab)+"/report?"+query, "")
		wantStatus(t, query, got, fiber.StatusOK, "")
		return decode[reportAnswer](t, got)
	}
	c := ask("from=2026-08-01T00:00:00Z&to=2026-10-20T00:00:00Z")
	wantEqual(t, "a range", fmt.Sprintf("%v %s %s", c.Period.SeasonID, c.Period.AsOf.Format(time.RFC3339), c.Attendance.trendAnswer),
		"<nil> 2026-10-20T00:00:00Z 5/1/0/3 667; 4/1/0/2 714; 0/0/0/0 -; -")
	d := ask("season=" + reportSeason + "&from=2026-11-10T15:00:00Z&to=2026-11-24T15:00:00Z")
	wantEqual(t, "a Season's range", d.Attendance.tallyAnswer, "3/1/1/3 571")
	if n := len(ask("season=" + uuid.NewString()).Meetings); n != 0 {
		t.Errorf("another Season has %d meetings", n)
	}

	// An archived Season is read by its id, and as of its own end: Istanbul's
	// midnight after its last day.
	s.exec(`UPDATE seasons SET end_date = '2026-11-20', archived_at = now() WHERE id = $1`, reportSeason)
	old := ask("season=" + reportSeason)
	wantEqual(t, "an archived Season", fmt.Sprintf("%s %v %d", old.Period.AsOf.Format(time.RFC3339), old.Period.NoSeason, len(old.Meetings)), "2026-11-20T21:00:00Z false 4")
	// With no Season today, nothing is counted instead of every year, and
	// the answer says so; what is asked for is still read.
	none := ask("")
	if !none.Period.NoSeason || none.Period.SeasonID != nil || len(none.Meetings) != 0 || len(none.Tasks.Items) != 0 || len(none.People) != 6 || len(none.Attendance.Weeks) != 0 {
		t.Errorf("without a Season %+v", none)
	}
	if card := string(e.send("leader", fiber.MethodGet, e.ws(airlab)+"/members/"+e.people["member"].String()+"/progress", "").body); !strings.Contains(card, `"noSeason":true`) || !strings.Contains(card, `"meetings":[]`) || !strings.Contains(card, `"assignments":[]`) {
		t.Errorf("a card without a Season %s", card)
	}
	if ranged := ask("from=2026-08-01T00:00:00Z"); ranged.Period.NoSeason || len(ranged.Meetings) != 5 {
		t.Errorf("a range without a Season %+v", ranged.Period)
	}
	s.exec(`UPDATE seasons SET end_date = '2027-06-30', archived_at = NULL WHERE id = $1`, reportSeason)

	// Once the account is being erased the rows count without a name.
	s.exec(`UPDATE users SET account_state = 'deletion_pending', deletion_requested_at = now(), updated_at = now() WHERE id = $1`, e.people["outsider"])
	f := decode[reportAnswer](t, e.send("leader", fiber.MethodGet, e.ws(airlab)+"/report", ""))
	wantEqual(t, "after the erasure", f.Attendance.tallyAnswer, a.Attendance.tallyAnswer)
	if len(f.People) != 6 {
		t.Errorf("%d people after the erasure", len(f.People))
	}
	wantStatus(t, "an erased person's card", e.send("leader", fiber.MethodGet, e.ws(airlab)+"/members/"+e.people["outsider"].String()+"/progress", ""), fiber.StatusNotFound, "")
}

// Who reads the report, a person's card and the files: the scope's
// managers, Privileged and its readers; a member only their own card.
func TestWorkspaceReportAuthorization(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "on")
	s := seedReport(t, e)
	cv, nlp := e.ids[airlab+"/CV"], e.ids[airlab+"/NLP"]
	const ok, no, gone = fiber.StatusOK, fiber.StatusForbidden, fiber.StatusNotFound
	for _, c := range []struct {
		as                  string
		team, cv, nlp       int
		member, cvMemberOne int
	}{
		{"leader", ok, ok, ok, ok, ok}, {"yk", ok, ok, ok, ok, ok}, {"admin", ok, ok, ok, ok, ok}, {"dk", ok, ok, ok, ok, ok},
		{"cvLeader", no, ok, no, gone, ok}, {"member", no, no, no, ok, gone}, {"cvMember", no, no, no, gone, ok},
		{"nlpMember", no, no, no, gone, gone}, {"webLeader", no, no, no, no, no}, {"outsider", no, no, no, no, no}, {"service", no, no, no, no, no},
	} {
		for path, want := range map[string]int{
			"/report": c.team, "/report?scope=" + e.ids[airlab]: c.team, "/report?scope=" + cv: c.cv, "/report?scope=" + nlp: c.nlp,
			"/exports/attendance.csv": c.team, "/exports/tasks.xlsx?scope=" + cv: c.cv, "/exports/tasks.csv?scope=" + nlp: c.nlp,
			"/members/" + e.people["member"].String() + "/progress":   c.member,
			"/members/" + e.people["cvMember"].String() + "/progress": c.cvMemberOne,
		} {
			wantStatus(t, c.as+" "+path, e.send(c.as, fiber.MethodGet, e.ws(airlab)+path, ""), want, "")
		}
	}

	// Another Team's Leader and records stay apart: AIRLAB's people have no
	// card in WEBLAB, and a Group id of the other Team is no scope.
	web := e.ws("/UYELER/ARGE/WEBLAB")
	wantStatus(t, "another Team's report", e.send("leader", fiber.MethodGet, web+"/report", ""), no, "")
	wantStatus(t, "AIRLAB's person in WEBLAB", e.send("webLeader", fiber.MethodGet, web+"/members/"+e.people["member"].String()+"/progress", ""), gone, "")
	wantStatus(t, "AIRLAB's Sub-team in WEBLAB", e.send("webLeader", fiber.MethodGet, web+"/report?scope="+cv, ""), fiber.StatusBadRequest, workspace.CodeScopeInvalid)
	if a := decode[reportAnswer](t, e.send("webLeader", fiber.MethodGet, web+"/report", "")); len(a.Meetings) != 0 || len(a.Tasks.Items) != 0 || len(a.People) != 2 {
		t.Errorf("WEBLAB's report %+v", a)
	}
	wantStatus(t, "a Sub-team's own", e.send("leader", fiber.MethodGet, e.ws(airlab+"/CV")+"/report", ""), gone, "")
	wantStatus(t, "nobody's card", e.send("leader", fiber.MethodGet, e.ws(airlab)+"/members/"+uuid.NewString()+"/progress", ""), gone, "")
	wantStatus(t, "a card of someone never in the Team", e.send("leader", fiber.MethodGet, e.ws(airlab)+"/members/"+e.people["yk"].String()+"/progress", ""), gone, "")
	wantStatus(t, "a file of another name", e.send("leader", fiber.MethodGet, e.ws(airlab)+"/exports/people.csv", ""), gone, "")
	for query, status := range map[string]int{
		"/report?season=x": 400, "/report?from=2026-11-01": 400, "/report?to=x": 400, "/report?scope=x": 400,
		"/report?from=2026-11-02T00:00:00Z&to=2026-11-01T00:00:00Z": 400, "/exports/tasks.csv?season=x": 400,
		"/members/" + e.people["member"].String() + "/progress?from=x": 400,
	} {
		wantStatus(t, query, e.send("leader", fiber.MethodGet, e.ws(airlab)+query, ""), status, "invalid_query")
	}
	wantStatus(t, "a card of no id", e.send("leader", fiber.MethodGet, e.ws(airlab)+"/members/x/progress", ""), fiber.StatusBadRequest, "invalid_id")

	// A person of two Sub-teams: CV's Leader sees none of NLP's records.
	s.exec(`INSERT INTO team_meeting_attendance (id, meeting_id, user_id, status, source, marked_at)
		VALUES (gen_random_uuid(), $1, $2, 'present', 'close', now())`, s.meetings["Derlem"], e.people["cvMember"])
	type card struct {
		Person struct {
			FirstName string `json:"firstName"`
			Former    bool   `json:"former"`
			Active    bool   `json:"active"`
		} `json:"person"`
		Attendance trendAnswer `json:"attendance"`
		Meetings   []struct {
			Title  string `json:"title"`
			Status string `json:"status"`
		} `json:"meetings"`
		Tasks       taskTallyAnswer `json:"tasks"`
		Assignments []struct {
			Title string `json:"title"`
			State string `json:"state"`
			Late  bool   `json:"late"`
			Score *int   `json:"score"`
		} `json:"assignments"`
	}
	read := func(as, who string) card {
		t.Helper()
		got := e.send(as, fiber.MethodGet, e.ws(airlab)+"/members/"+e.people[who].String()+"/progress", "")
		wantStatus(t, as+" reads "+who, got, fiber.StatusOK, "")
		if strings.Contains(string(got.body), "attention") {
			t.Errorf("%s's card says why they need attention: %s", who, got.body)
		}
		return decode[card](t, got)
	}
	wantEqual(t, "cvMember to CV's Leader", read("cvLeader", "cvMember").Meetings, "[{Haftalık absent} {Haftalık absent} {Makale absent}]")
	own := read("cvMember", "cvMember")
	wantEqual(t, "cvMember's own", own.Meetings, "[{Haftalık absent} {Haftalık absent} {Makale absent} {Derlem present}]")
	wantEqual(t, "cvMember's own counts", fmt.Sprintf("%v %s | %s", own.Person, own.Attendance, own.Tasks), "{cvMember false true} 1/0/0/3 250; 1/0/0/2 333; 0/0/0/1 0; 333 | 0/0/2/1/0/0 0")
	left := read("leader", "outsider")
	wantEqual(t, "who left", fmt.Sprintf("%v %s", left.Person, left.Attendance.tallyAnswer), "{outsider true false} 0/1/0/1 500")
	mine := read("member", "member")
	var assignments []string
	for _, a := range mine.Assignments {
		assignments = append(assignments, fmt.Sprintf("%s %s %v %v", a.Title, a.State, a.Late, a.Score != nil))
	}
	wantEqual(t, "member's assignments", strings.Join(assignments, "\n"), "Eski görev accepted false true\nHafta 3 ödevi accepted false true\nAçık görev assigned false false")
}

// The files: the report's rows, a title that reads as a date left a text,
// no e-mail, each download a row of the Team audit record.
func TestWorkspaceReportExports(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	seedReport(t, e)
	cv := e.ids[airlab+"/CV"]
	resp := workspaceSampleCall(t, e, "cvLeader", fiber.MethodGet, e.ws(airlab)+"/exports/attendance.csv?scope="+cv, "")
	defer resp.Body.Close()
	if h := resp.Header; resp.StatusCode != fiber.StatusOK || h.Get("Content-Type") != "text/csv; charset=utf-8" || h.Get("Cache-Control") != "no-store" ||
		h.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(h.Get("Content-Disposition"), "-yoklama-") {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	rows := e.audit.Rows()
	last := rows[len(rows)-1]
	if last.Action != teamaudit.ActionWorkspaceExport || last.Outcome != teamaudit.OutcomeOK || last.GroupID != cv || last.Actor.Basis != teamaudit.BasisLeader ||
		last.Actor.ViaGroupID != cv || last.Actor.ID != e.people["cvLeader"] || last.After == nil || last.After.Export == nil ||
		*last.After.Export != (teamaudit.ExportInfo{Report: "attendance", Format: "csv", Rows: 3}) {
		t.Fatalf("audit row %+v", last)
	}
	body := string(e.send("cvLeader", fiber.MethodGet, e.ws(airlab)+"/exports/attendance.csv?scope="+cv, "").body)
	wantEqual(t, "attendance.csv", body, "\xef\xbb\xbf"+strings.Join([]string{
		`"Ad";"Soyad";"Üyelik";"13.10.2026 Haftalık";"10.11.2026 Haftalık";"17.11.2026 Makale";"Var";"Geç";"Mazeretli";"Yok";"Devam oranı (%)"`,
		`"cvLeader";"K";"Üye";"Var";"";"Var";"2";"0";"0";"0";"100"`,
		`"cvMember";"K";"Üye";"Yok";"Yok";"Yok";"0";"0";"0";"3";"0"`,
		`"outsider";"K";"Eski üye";"";"";"Yok";"0";"0";"0";"1";"0"`, "",
	}, "\r\n"))
	got := e.send("dk", fiber.MethodGet, e.ws(airlab)+"/exports/tasks.csv", "")
	wantStatus(t, "tasks.csv", got, fiber.StatusOK, "")
	wantEqual(t, "tasks.csv", string(got.body), "\xef\xbb\xbf"+strings.Join([]string{
		`"Görev";"Son tarih";"Ad";"Soyad";"Üyelik";"Durum";"Teslim zamanı";"Geç";"Puan";"En yüksek puan"`,
		`"Eski görev";"20.10.2026 23:59";"member";"K";"Üye";"Kabul edildi";"19.10.2026 15:00";"Hayır";"8";"10"`,
		`"Hafta 3 ödevi";"20.11.2026 23:59";"cvMember";"K";"Üye";"Eksik";"";"";"";"10"`,
		`"Hafta 3 ödevi";"20.11.2026 23:59";"member";"K";"Üye";"Kabul edildi";"19.11.2026 15:00";"Hayır";"9";"10"`,
		`"Hafta 3 ödevi";"20.11.2026 23:59";"nlpMember";"K";"Üye";"Düzeltme istendi";"21.11.2026 15:00";"Evet";"";"10"`,
		`"Hafta 3 ödevi";"20.11.2026 23:59";"outsider";"K";"Eski üye";"Kapsam dışı";"";"";"";"10"`,
		`"'5.1.10";"27.11.2026 23:59";"cvLeader";"K";"Üye";"Muaf";"";"";"";"10"`,
		`"'5.1.10";"27.11.2026 23:59";"cvMember";"K";"Üye";"Eksik";"";"";"";"10"`,
		`"Açık görev";"10.12.2026 23:59";"cvMember";"K";"Üye";"Atandı";"";"";"";"10"`,
		`"Açık görev";"10.12.2026 23:59";"member";"K";"Üye";"Atandı";"";"";"";"10"`, "",
	}, "\r\n"))
	rows = e.audit.Rows()
	if last := rows[len(rows)-1]; last.Actor.Basis != teamaudit.BasisPrivileged || last.GroupID != e.ids[airlab] || last.After.Export.Rows != 9 {
		t.Errorf("audit row %+v", last)
	}
	// A refused download writes no row; one whose row cannot be opened is
	// not given.
	before := len(rows)
	wantStatus(t, "member downloads", e.send("member", fiber.MethodGet, e.ws(airlab)+"/exports/tasks.csv", ""), fiber.StatusForbidden, "")
	if n := len(e.audit.Rows()); n != before {
		t.Errorf("%d rows after a refusal, want %d", n, before)
	}
	e.audit.SetUnavailable(true)
	wantStatus(t, "without the audit record", e.send("leader", fiber.MethodGet, e.ws(airlab)+"/exports/tasks.csv", ""), fiber.StatusServiceUnavailable, "audit_unavailable")
}

// Off, or for a Team the pilot does not name, the routes are 404.
func TestWorkspaceReportSwitch(t *testing.T) {
	t.Parallel()
	for mode, path := range map[string]string{"": airlab, "pilot": "/UYELER/ARGE/WEBLAB"} {
		e := newWorkspaceEnv(t, mode)
		for _, route := range []string{"/report", "/exports/attendance.csv", "/members/" + e.people["outsider"].String() + "/progress"} {
			wantStatus(t, mode+" "+route, e.send("admin", fiber.MethodGet, e.ws(path)+route, ""), fiber.StatusNotFound, "")
		}
	}
}
