package httpx_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

const weblab = "/UYELER/ARGE/WEBLAB"

type statusAnswer struct {
	SeasonID *string `json:"seasonId"`
	Status   string  `json:"status"`
	Note     string  `json:"note"`
	Author   *struct {
		UserID    uuid.UUID `json:"userId"`
		FirstName string    `json:"firstName"`
	} `json:"author"`
	WrittenAt time.Time `json:"writtenAt"`
}

// The Team's Leaders, ADMIN and YK write how the Team stands; DK reads it
// and writes nothing; a member, a Sub-team's Leader, another Team and a
// service account reach neither.
func TestWorkspaceStatusUpdates(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	path := e.ws(airlab) + "/status-updates"
	const body = `{"status":"at_risk","note":"Vize haftası"}`
	const no = fiber.StatusForbidden
	for _, c := range []struct {
		as          string
		write, read int
	}{
		{"leader", fiber.StatusCreated, fiber.StatusOK}, {"yk", fiber.StatusCreated, fiber.StatusOK}, {"admin", fiber.StatusCreated, fiber.StatusOK},
		{"dk", no, fiber.StatusOK}, {"member", no, no}, {"cvLeader", no, no}, {"webLeader", no, no}, {"outsider", no, no}, {"service", no, no},
	} {
		for method, want := range map[string]int{fiber.MethodPost: c.write, fiber.MethodGet: c.read} {
			send := ""
			if method == fiber.MethodPost {
				send = body
			}
			code := ""
			if want == no {
				code = "workspace_forbidden"
			}
			wantStatus(t, c.as+" "+method, e.send(c.as, method, path, send), want, code)
		}
	}
	for what, c := range map[string]struct {
		body, code string
		status     int
	}{
		"no status":        {`{"note":"x"}`, "field_required", 400},
		"another status":   {`{"status":"done"}`, "field_invalid", 400},
		"a long note":      {`{"status":"on_track","note":"` + strings.Repeat("ş", 2001) + `"}`, "field_too_long", 400},
		"an unknown field": {`{"status":"on_track","score":3}`, "invalid_body", 400},
		"no JSON":          {`x`, "invalid_body", 400},
		"a large body":     {`{"status":"on_track","note":"` + strings.Repeat("x", 17<<10) + `"}`, "body_too_large", 413},
	} {
		wantStatus(t, what, e.send("leader", fiber.MethodPost, path, c.body), c.status, c.code)
	}
	// A note of 2 000 characters is taken, however many bytes they are.
	e.now = e.now.Add(time.Hour)
	wantStatus(t, "the longest note", e.send("leader", fiber.MethodPost, path, `{"status":"on_track","note":"`+strings.Repeat("ş", 2000)+`"}`), fiber.StatusCreated, "")
	for _, closed := range []string{airlab + "/CV", weblab, "/UYELER/ARGE"} {
		wantStatus(t, closed, e.send("admin", fiber.MethodGet, e.ws(closed)+"/status-updates", ""), fiber.StatusNotFound, "workspace_not_found")
		wantStatus(t, closed, e.send("admin", fiber.MethodPost, e.ws(closed)+"/status-updates", body), fiber.StatusNotFound, "workspace_not_found")
	}

	e.now = e.now.Add(time.Hour)
	got := e.send("leader", fiber.MethodPost, path, `{"status":"off_track","note":"  Lider değişti\r\nplan yok  "}`)
	wantStatus(t, "the last one", got, fiber.StatusCreated, "")
	if u := decode[statusAnswer](t, got); u.SeasonID == nil || *u.SeasonID != reportSeason || u.Status != "off_track" || u.Note != "Lider değişti\nplan yok" ||
		u.Author == nil || u.Author.UserID != e.people["leader"] || u.Author.FirstName != "leader" || !u.WrittenAt.Equal(e.now) {
		t.Errorf("written %s", got.body)
	}
	list := decode[[]statusAnswer](t, e.send("dk", fiber.MethodGet, path, ""))
	if len(list) != 5 || list[0].Status != "off_track" || list[1].Status != "on_track" || !list[1].WrittenAt.After(list[2].WrittenAt) {
		t.Errorf("the list %+v", list)
	}
	// Who wrote it is nobody once their account is being erased.
	if _, err := e.pool.Exec(context.Background(), `UPDATE users SET account_state = 'deletion_pending', deletion_requested_at = now(), updated_at = now() WHERE id = $1`, e.people["leader"]); err != nil {
		t.Fatal(err)
	}
	list = decode[[]statusAnswer](t, e.send("dk", fiber.MethodGet, path, ""))
	named := 0
	for _, u := range list {
		if u.Author != nil && u.Author.UserID == e.people["leader"] {
			t.Errorf("still names who is being erased: %+v", u)
		}
		if u.Author != nil {
			named++
		}
	}
	// The other two wrote theirs in the same instant as the leader's first, in any order.
	if len(list) != 5 || list[0].Author != nil || list[0].Note == "" || named != 2 {
		t.Errorf("after the erasure began %+v", list)
	}
}

type alertAnswer struct {
	Code      string     `json:"code"`
	Value     *float64   `json:"value"`
	Threshold *float64   `json:"threshold"`
	Since     *time.Time `json:"since"`
}

type clubAttendance struct {
	trendAnswer
	Weeks []struct {
		Week     string `json:"week"`
		Meetings int    `json:"meetings"`
		tallyAnswer
	} `json:"weeks"`
}

func (a clubAttendance) weeks() string {
	var out []string
	for _, w := range a.Weeks {
		out = append(out, fmt.Sprintf("%s:%d:%s", w.Week, w.Meetings, share(w.Rate)))
	}
	return strings.Join(out, " ")
}

type membersAnswer struct {
	Total  int `json:"total"`
	Active int `json:"active"`
}

type clubAnswer struct {
	Period struct {
		SeasonID *string   `json:"seasonId"`
		AsOf     time.Time `json:"asOf"`
		NoSeason bool      `json:"noSeason"`
	} `json:"period"`
	Areas []struct {
		ID   string `json:"id"`
		Code string `json:"code"`
	} `json:"areas"`
	Club struct {
		Teams struct {
			Total            int `json:"total"`
			Active           int `json:"active"`
			PreviouslyActive int `json:"previouslyActive"`
			Alerted          int `json:"alerted"`
		} `json:"teams"`
		Members    membersAnswer   `json:"members"`
		Meetings   int             `json:"meetings"`
		Attendance clubAttendance  `json:"attendance"`
		Tasks      taskTallyAnswer `json:"tasks"`
	} `json:"club"`
	Teams []struct {
		Team struct {
			Code string `json:"code"`
		} `json:"team"`
		Area struct {
			Code string `json:"code"`
		} `json:"area"`
		Members       membersAnswer   `json:"members"`
		Meetings      int             `json:"meetings"`
		Attendance    clubAttendance  `json:"attendance"`
		Tasks         taskTallyAnswer `json:"tasks"`
		LastMeetingAt *time.Time      `json:"lastMeetingAt"`
		Status        *statusAnswer   `json:"status"`
		Alerts        []alertAnswer   `json:"alerts"`
	} `json:"teams"`
}

func (a clubAnswer) lines() string {
	var out []string
	for _, r := range a.Teams {
		line := fmt.Sprintf("%s/%s %d/%d %d | %s | %s |", r.Area.Code, r.Team.Code, r.Members.Active, r.Members.Total, r.Meetings, r.Attendance.trendAnswer, r.Tasks)
		if r.LastMeetingAt != nil {
			line += " " + r.LastMeetingAt.Format(time.RFC3339)
		}
		if r.Status != nil {
			line += " " + r.Status.Status
		}
		for _, alert := range r.Alerts {
			line += " !" + alert.Code
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

const seededTeamAlerts = " !low_attendance !attendance_drop !low_on_time !no_status"

// The club's overview over the report's seed: AIRLAB's line has its own
// report's numbers and alerts, WEBLAB has no record yet.
func TestClubOverview(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "on")
	s := seedReport(t, e)
	ask := func(as, query string) clubAnswer {
		t.Helper()
		got := e.send(as, fiber.MethodGet, "/v1/club/workspaces"+query, "")
		wantStatus(t, as+query, got, fiber.StatusOK, "")
		return decode[clubAnswer](t, got)
	}
	const (
		airlabLine = "ARGE/AIRLAB 5/6 4 | 8/2/1/6 625; 4/1/1/4 556; 4/1/0/2 714; -159 | 3/1/2/2/1/1 500 | 2026-11-24T15:00:00Z"
		weblabLine = "ARGE/WEBLAB 0/2 0 | 0/0/0/0 -; 0/0/0/0 -; 0/0/0/0 -; - | 0/0/0/0/0/0 - |"
	)
	a := ask("dk", "")
	wantEqual(t, "the Teams", a.lines(), airlabLine+seededTeamAlerts+"\n"+weblabLine+" !no_recent_meeting !no_status")
	if a.Period.SeasonID == nil || *a.Period.SeasonID != reportSeason || a.Period.NoSeason || !a.Period.AsOf.Equal(workspaceNow) {
		t.Errorf("period %+v", a.Period)
	}
	if len(a.Areas) != 1 || a.Areas[0].ID != e.ids["/UYELER/ARGE"] || a.Areas[0].Code != "ARGE" {
		t.Errorf("areas %+v", a.Areas)
	}
	wantEqual(t, "the club", fmt.Sprintf("%+v %+v %d %s | %s", a.Club.Teams, a.Club.Members, a.Club.Meetings, a.Club.Attendance.trendAnswer, a.Club.Tasks),
		"{Total:2 Active:1 PreviouslyActive:0 Alerted:2} {Total:8 Active:5} 4 8/2/1/6 625; 4/1/1/4 556; 4/1/0/2 714; -159 | 3/1/2/2/1/1 500")
	wantEqual(t, "the weeks", a.Teams[0].Attendance.weeks(), "2026-09-14:0:- 2026-09-21:0:- 2026-09-28:0:- 2026-10-05:0:- 2026-10-12:1:714 2026-10-19:0:- "+
		"2026-10-26:0:- 2026-11-02:0:- 2026-11-09:1:667 2026-11-16:1:500 2026-11-23:1:500 2026-11-30:0:-")
	if n := len(a.Teams[1].Attendance.Weeks); n != 12 {
		t.Errorf("WEBLAB has %d weeks", n)
	}
	// Two weeks back only: the meetings before still count in the rate.
	short := ask("yk", "?weeks=2")
	wantEqual(t, "two weeks", short.Teams[0].Attendance.weeks()+" "+share(short.Teams[0].Attendance.Rate), "2026-11-23:1:500 2026-11-30:0:- 625")
	wantEqual(t, "two weeks of the club", short.Club.Attendance.weeks(), "2026-11-23:1:500 2026-11-30:0:-")

	// The Team's report says the same alerts; a Sub-team's says none.
	type reportAlerts struct {
		Alerts []alertAnswer `json:"alerts"`
	}
	codes := func(query string) string {
		var out string
		for _, alert := range decode[reportAlerts](t, e.send("leader", fiber.MethodGet, e.ws(airlab)+"/report"+query, "")).Alerts {
			out += " !" + alert.Code
		}
		return out
	}
	wantEqual(t, "the report's alerts", codes(""), seededTeamAlerts)
	wantEqual(t, "a past period's alerts", codes("?to=2026-10-20T00:00:00Z"), seededTeamAlerts)
	if got := string(e.send("leader", fiber.MethodGet, e.ws(airlab)+"/report?scope="+e.ids[airlab+"/CV"], "").body); !strings.Contains(got, `"alerts":null`) {
		t.Errorf("a Sub-team's alerts %s", got)
	}

	// A status, a meeting at the pace of the window before and a Leader
	// whose term is over change WEBLAB's alerts. A person of both Teams
	// counts once in the club, and in each Team by what they did there.
	wantStatus(t, "WEBLAB's status", e.send("webLeader", fiber.MethodPost, e.ws(weblab)+"/status-updates", `{"status":"on_track","note":"=2+3"}`), fiber.StatusCreated, "")
	meeting := uuid.New()
	s.exec(`INSERT INTO team_meetings (id, team_group_id, season_id, title, starts_at, ends_at, status, opened_at, code_secret, closed_at)
		VALUES ($1, $2, $3, 'Web', '2026-11-05T15:00:00Z', '2026-11-05T16:00:00Z', 'closed', '2026-11-05T15:00:00Z', '\x00'::bytea, '2026-11-05T16:00:00Z')`,
		meeting, e.ids[weblab], reportSeason)
	s.exec(`INSERT INTO team_meeting_attendance (id, meeting_id, user_id, status, source, marked_at) VALUES
		(gen_random_uuid(), $1, $2, 'present', 'close', '2026-11-05T16:00:00Z'), (gen_random_uuid(), $1, $3, 'present', 'close', '2026-11-05T16:00:00Z')`,
		meeting, e.people["webLeader"], e.people["member"])
	if err := e.dir.AddMember(context.Background(), e.ids[weblab], e.people["member"]); err != nil {
		t.Fatal(err)
	}
	s.exec(`INSERT INTO management_membership_terms (id, user_id, group_id, group_path, scope, ends_at, source, started_at, updated_at)
		VALUES (gen_random_uuid(), $1, $2, $3, 'leader', '2026-11-30T21:00:00Z', 'route', '2026-09-01', now())`, e.people["webLeader"], e.ids[weblab+"/LIDERLER"], weblab+"/LIDERLER")
	e.delegation.ForgetAll()
	b := ask("admin", "")
	wantEqual(t, "WEBLAB's line", strings.Split(b.lines(), "\n")[1],
		"ARGE/WEBLAB 2/3 1 | 2/0/0/0 1000; 2/0/0/0 1000; 0/0/0/0 -; - | 0/0/0/0/0/0 - | 2026-11-05T15:00:00Z on_track !no_recent_meeting !no_leader")
	if alerts := b.Teams[1].Alerts; *alerts[0].Value != 25 || *alerts[0].Threshold != 21 || alerts[1].Value != nil || alerts[1].Threshold != nil ||
		alerts[1].Since == nil || alerts[1].Since.Format(time.RFC3339) != "2026-11-30T21:00:00Z" {
		t.Errorf("WEBLAB's alerts %+v", alerts)
	}
	wantEqual(t, "the club then", fmt.Sprintf("%+v %+v %s", b.Club.Teams, b.Club.Members, b.Club.Attendance.tallyAnswer),
		"{Total:2 Active:1 PreviouslyActive:1 Alerted:2} {Total:8 Active:6} 10/2/1/6 667")

	// Another Season's records are its own; how the Teams stand is now's.
	old := uuid.New()
	s.exec(`INSERT INTO seasons (id, name, start_date, end_date) VALUES ($1, '2025-2026', '2025-09-01', '2026-06-30')`, old)
	c := ask("dk", "?season="+old.String())
	if c.Teams[0].Meetings != 0 || c.Teams[0].LastMeetingAt == nil || len(c.Teams[0].Alerts) != 4 || c.Period.AsOf.Format(time.RFC3339) != "2026-06-30T21:00:00Z" {
		t.Errorf("another Season %+v", c)
	}
	// One that ended on a Sunday closes with that Sunday's week.
	s.exec(`UPDATE seasons SET end_date = '2026-06-28' WHERE id = $1`, old)
	wantEqual(t, "a Season ended on a Sunday", ask("dk", "?weeks=2&season="+old.String()).Club.Attendance.weeks(), "2026-06-15:0:- 2026-06-22:0:-")
	s.exec(`UPDATE seasons SET archived_at = now()`)
	if c := ask("dk", ""); !c.Period.NoSeason || c.Club.Meetings != 0 || len(c.Teams[0].Alerts) != 4 {
		t.Errorf("without a Season %+v", c)
	}
}

// A Team's report has the club's rates beside its own once five Teams,
// its own among them, have a record: neither their names nor how many they are, and no narrower
// than a Season.
func TestReportClubAverage(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "on")
	s := seedReport(t, e)
	average := func(as, query string) string {
		t.Helper()
		got := e.send(as, fiber.MethodGet, e.ws(airlab)+"/report"+query, "")
		wantStatus(t, as+query, got, fiber.StatusOK, "")
		return string(decode[struct {
			ClubAverage json.RawMessage `json:"clubAverage"`
		}](t, got).ClubAverage)
	}
	wantEqual(t, "with two Teams", average("leader", ""), "null")

	codes := []string{"GEZI", "MUZIK", "RESIM", "TIYATRO"}
	for _, path := range []string{"/UYELER/SOSYAL", "/UYELER/SOSYAL/GEZI", "/UYELER/SOSYAL/MUZIK", "/UYELER/SOSYAL/RESIM", "/UYELER/SOSYAL/TIYATRO"} {
		g := identity.Group{ID: uuid.NewString(), Name: path[strings.LastIndex(path, "/")+1:], Path: path}
		e.ids[path] = g.ID
		e.dir.PutGroup(g)
	}
	e.delegation.ForgetAll()
	wantEqual(t, "with no record of the others", average("leader", ""), "null")
	meets := func(code string) {
		id := uuid.New()
		s.exec(`INSERT INTO team_meetings (id, team_group_id, season_id, title, starts_at, ends_at, status, opened_at, code_secret, closed_at)
			VALUES ($1, $2, $3, 'Toplantı', '2026-10-05T15:00:00Z', '2026-10-05T16:00:00Z', 'closed', '2026-10-05T15:00:00Z', '\x00'::bytea, '2026-10-05T16:00:00Z')`,
			id, e.ids["/UYELER/SOSYAL/"+code], reportSeason)
		s.exec(`INSERT INTO team_meeting_attendance (id, meeting_id, status, source, marked_at) VALUES
			(gen_random_uuid(), $1, 'present', 'close', '2026-10-05T16:00:00Z'), (gen_random_uuid(), $1, 'absent', 'close', '2026-10-05T16:00:00Z')`, id)
	}
	submits := func(code string) {
		id := uuid.New()
		s.exec(`INSERT INTO team_tasks (id, team_group_id, season_id, title, due_at, submission_type, status, published_at, created_at, updated_at)
			VALUES ($1, $2, $3, 'Görev', '2026-10-09T20:59:00Z', 'text', 'published', now(), now(), now())`, id, e.ids["/UYELER/SOSYAL/"+code], reportSeason)
		s.exec(`INSERT INTO team_task_assignments (id, task_id, status, submitted_at, created_at, updated_at)
			VALUES (gen_random_uuid(), $1, 'submitted', '2026-10-08T12:00:00Z', now(), now())`, id)
	}
	for _, code := range codes[:3] {
		meets(code)
		submits(code)
	}
	wantEqual(t, "with four Teams' records", average("leader", ""), "null")
	// 10 of 16 of AIRLAB and 1 of 2 of each other.
	meets(codes[3])
	wantEqual(t, "with a fifth's meeting", average("leader", ""), `{"attendance":0.58,"onTime":null}`)
	// 3 of 6 and 1 of 1 of each other.
	submits(codes[3])
	const both = `{"attendance":0.58,"onTime":0.7}`
	wantEqual(t, "with a fifth's task too", average("leader", ""), both)
	wantEqual(t, "the Season by its id, to DK", average("dk", "?season="+reportSeason), both)
	wantEqual(t, "a part of the Season", average("leader", "?season="+reportSeason+"&from=2026-10-01T00:00:00Z"), "null")
	wantEqual(t, "a Sub-team", average("leader", "?scope="+e.ids[airlab+"/CV"]), "null")

	body := string(e.send("leader", fiber.MethodGet, e.ws(airlab)+"/report", "").body)
	for _, path := range []string{"/UYELER/SOSYAL/GEZI", "/UYELER/SOSYAL/MUZIK", "/UYELER/SOSYAL/RESIM", "/UYELER/SOSYAL/TIYATRO", weblab} {
		if strings.Contains(body, e.ids[path]) || strings.Contains(body, path) {
			t.Errorf("a Leader's report names %s", path)
		}
	}
}

// clubUnread is a directory whose club cannot be read; before runs first.
type clubUnread struct {
	workspace.Directory
	before func()
}

func (d clubUnread) WorkspaceClub(context.Context) (identity.WorkspaceClub, error) {
	d.before()
	return identity.WorkspaceClub{}, errors.New("GET /UYELER/ARGE/WEBLAB: refused")
}

// The Team's own numbers do not fail with the other Teams'; the log says so
// without what was read. A request that is over is still an error.
func TestReportWithoutClubAverage(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "on")
	seedReport(t, e)
	dk := authz.Principal{ID: e.people["dk"].String(), Groups: []string{"/UYELER/DK"}}
	report := func(ctx context.Context, before func()) (workspace.Report, []string, error) {
		t.Helper()
		var lines []string
		svc, err := workspace.NewService(workspace.Options{
			Config: e.svc.Config(), Store: e.store, Dir: clubUnread{Directory: e.delegation, before: before}, Authz: e.az,
			Seasons: season.NewPostgresStore(e.pool), Now: func() time.Time { return e.now },
			Logf: func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) },
		})
		if err != nil {
			t.Fatal(err)
		}
		out, err := svc.Report(ctx, dk, e.ids[airlab], workspace.ReportQuery{})
		return out, lines, err
	}
	got, lines, err := report(context.Background(), func() {})
	if err != nil || got.ClubAverage != nil || len(got.Meetings) == 0 || got.Alerts == nil {
		t.Errorf("the club unread: %v %+v", err, got)
	}
	wantEqual(t, "the log", strings.Join(lines, "\n"), "team workspace: report without the club's average: directory not read")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, _, err := report(ctx, cancel); err == nil {
		t.Error("a caller gone has a report")
	}
}

// An area narrows the Teams, never the club they are compared with; a
// filter that is none is refused.
func TestClubOverviewFilters(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "on")
	seedReport(t, e)
	for _, path := range []string{"/UYELER/SOSYAL", "/UYELER/SOSYAL/GEZI"} {
		g := identity.Group{ID: uuid.NewString(), Name: path[strings.LastIndex(path, "/")+1:], Path: path}
		e.ids[path] = g.ID
		e.dir.PutGroup(g)
	}
	got := e.send("dk", fiber.MethodGet, "/v1/club/workspaces?area="+e.ids["/UYELER/SOSYAL"], "")
	wantStatus(t, "an area", got, fiber.StatusOK, "")
	a := decode[clubAnswer](t, got)
	wantEqual(t, "an area", a.lines(), "SOSYAL/GEZI 0/0 0 | 0/0/0/0 -; 0/0/0/0 -; 0/0/0/0 -; - | 0/0/0/0/0/0 - | !no_recent_meeting !no_leader !no_status")
	if a.Club.Teams.Total != 3 || a.Club.Meetings != 4 || len(a.Areas) != 2 {
		t.Errorf("the club beside an area %+v %+v", a.Club.Teams, a.Areas)
	}
	for query, code := range map[string]string{
		"season=x": "invalid_query", "weeks=0": "invalid_query", "weeks=54": "invalid_query", "weeks=x": "invalid_query", "area=ARGE": "invalid_query",
		"area=" + uuid.NewString(): "area_invalid", "area=" + e.ids[airlab]: "area_invalid", "area=" + e.ids["/UYELER/YK"]: "area_invalid",
	} {
		for _, path := range []string{"/v1/club/workspaces?", "/v1/club/workspaces.csv?"} {
			wantStatus(t, path+query, e.send("dk", fiber.MethodGet, path+query, ""), fiber.StatusBadRequest, code)
		}
	}
}

// ADMIN, YK and DK read the club; a Leader, a member and a service account
// do not. The pilot's overview has the pilot's Teams alone; with the
// workspace off there is no route.
func TestClubOverviewAuthorization(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	for as, want := range map[string]int{"admin": 200, "yk": 200, "dk": 200, "leader": 403, "cvLeader": 403, "member": 403, "outsider": 403, "service": 403} {
		code := ""
		if want == fiber.StatusForbidden {
			code = "workspace_forbidden"
		}
		for _, path := range []string{"/v1/club/workspaces", "/v1/club/workspaces.csv"} {
			wantStatus(t, as+" "+path, e.send(as, fiber.MethodGet, path, ""), want, code)
		}
	}
	if a := decode[clubAnswer](t, e.send("dk", fiber.MethodGet, "/v1/club/workspaces", "")); len(a.Teams) != 1 || a.Teams[0].Team.Code != "AIRLAB" || a.Club.Teams.Total != 1 {
		t.Errorf("the pilot's club %+v", a)
	}
	// Keycloak that cannot be read is no empty club.
	if err := e.dir.DeleteGroup(context.Background(), e.ids["/UYELER"]); err != nil {
		t.Fatal(err)
	}
	e.delegation.ForgetAll()
	wantStatus(t, "without the members' tree", e.send("admin", fiber.MethodGet, "/v1/club/workspaces", ""), fiber.StatusServiceUnavailable, "directory_unavailable")

	off := newWorkspaceEnv(t, "")
	for _, path := range []string{"/v1/club/workspaces", "/v1/club/workspaces.csv", off.ws(airlab) + "/status-updates"} {
		wantStatus(t, "off "+path, off.send("admin", fiber.MethodGet, path, ""), fiber.StatusNotFound, "")
	}
}

// The file: a row per Team and the club's, a note that reads as a formula
// kept a text, each download a row of the Team audit record.
func TestClubOverviewCSV(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "on")
	seedReport(t, e)
	wantStatus(t, "a status", e.send("webLeader", fiber.MethodPost, e.ws(weblab)+"/status-updates", `{"status":"off_track","note":"=HYPERLINK(\"https://x.test\")"}`), fiber.StatusCreated, "")
	resp := workspaceSampleCall(t, e, "dk", fiber.MethodGet, "/v1/club/workspaces.csv?weeks=2", "")
	defer resp.Body.Close()
	if h := resp.Header; resp.StatusCode != fiber.StatusOK || h.Get("Content-Type") != "text/csv; charset=utf-8" || h.Get("Cache-Control") != "no-store" ||
		!strings.Contains(h.Get("Content-Disposition"), "kulup-ekipler-") {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	rows := e.audit.Rows()
	last := rows[len(rows)-1]
	if last.Action != teamaudit.ActionWorkspaceExport || last.Outcome != teamaudit.OutcomeOK || last.GroupID != e.ids["/UYELER"] || last.GroupPath != "/UYELER" ||
		last.Actor.Basis != teamaudit.BasisPrivileged || last.Actor.ID != e.people["dk"] || last.After == nil || last.After.Export == nil ||
		*last.After.Export != (teamaudit.ExportInfo{Report: "club", Format: "csv", Rows: 3}) {
		t.Fatalf("audit row %+v", last)
	}
	got := e.send("dk", fiber.MethodGet, "/v1/club/workspaces.csv?weeks=2", "")
	wantEqual(t, "the file", string(got.body), "\xef\xbb\xbf"+strings.Join([]string{
		`"Alan";"Ekip";"Üye";"Etkin üye";"Toplantı";"Devam oranı (%)";"Son dört hafta (%)";"Önceki dört hafta (%)";"Zamanında";"Geç";"Eksik";"Zamanında teslim (%)";"Son toplantı";"Durum";"Durum notu";"Durum tarihi";"Uyarılar";"23.11.2026 haftası (%)";"30.11.2026 haftası (%)"`,
		`"ARGE";"AIRLAB";"6";"5";"4";"63";"56";"71";"3";"1";"2";"50";"24.11.2026 18:00";"";"";"";"Devam düşük, Devam düştü, Zamanında teslim düşük, Ekip durumu güncel değil";"50";""`,
		`"ARGE";"WEBLAB";"2";"0";"0";"";"";"";"0";"0";"0";"";"";"Yolunda değil";"'=HYPERLINK(""https://x.test"")";"01.12.2026 12:00";"Son toplantı eski";"";""`,
		`"";"Kulüp geneli";"8";"5";"4";"63";"56";"71";"3";"1";"2";"50";"";"";"";"";"";"50";""`, "",
	}, "\r\n"))
	before := len(e.audit.Rows())
	wantStatus(t, "a Leader downloads", e.send("leader", fiber.MethodGet, "/v1/club/workspaces.csv", ""), fiber.StatusForbidden, "workspace_forbidden")
	if n := len(e.audit.Rows()); n != before {
		t.Errorf("%d rows after a refusal, want %d", n, before)
	}
	e.audit.SetUnavailable(true)
	wantStatus(t, "without the audit record", e.send("dk", fiber.MethodGet, "/v1/club/workspaces.csv", ""), fiber.StatusServiceUnavailable, "audit_unavailable")
}

// queryCount counts the statements a pool sends.
type queryCount struct{ n atomic.Int64 }

func (q *queryCount) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	q.n.Add(1)
	return ctx
}

func (q *queryCount) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The overview sends as many statements for one Team as for twenty more:
// one read each, whatever the Teams.
func TestClubOverviewQueriesDoNotGrowWithTeams(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "on")
	seedReport(t, e)
	count := &queryCount{}
	config := e.pool.Config()
	config.ConnConfig.Tracer = count
	traced, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(traced.Close)
	counted := *e
	counted.pool = traced
	dk := authz.Principal{ID: e.people["dk"].String(), Groups: []string{"/UYELER/DK"}}
	read := func(mode, pilot string, teams int) int64 {
		t.Helper()
		svc := counted.service(mode, pilot)
		count.n.Store(0)
		got, err := svc.ClubOverview(context.Background(), dk, workspace.ClubQuery{})
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Teams) != teams {
			t.Fatalf("%d Teams, want %d", len(got.Teams), teams)
		}
		return count.n.Load()
	}
	wantStatus(t, "a status", e.send("leader", fiber.MethodPost, e.ws(airlab)+"/status-updates", `{"status":"on_track"}`), fiber.StatusCreated, "")
	one := read("pilot", "airlab", 1)
	for i := range 20 {
		name := fmt.Sprintf("EKIP%d", i)
		g := identity.Group{ID: uuid.NewString(), Name: name, Path: "/UYELER/ARGE/" + name}
		e.dir.PutGroup(g)
		if err := e.dir.AddMember(context.Background(), g.ID, e.people["member"]); err != nil {
			t.Fatal(err)
		}
	}
	e.delegation.ForgetAll()
	if many := read("on", "", 22); one == 0 || many != one {
		t.Errorf("%d statements for 22 Teams, %d for one", many, one)
	}
}
