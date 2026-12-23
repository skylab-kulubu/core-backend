package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/teamcode"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/transit"
	"github.com/skylab-kulubu/core-backend/internal/transit/transittest"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// workspaceGroups is a realm with AIRLAB (Sub-teams CV and NLP, each with
// its Leaders), WEBLAB and the Privileged roots.
var workspaceGroups = []identity.Group{
	{Name: "UYELER", Path: "/UYELER"},
	{Name: "ARGE", Path: "/UYELER/ARGE"},
	{Name: "AIRLAB", Path: "/UYELER/ARGE/AIRLAB"},
	{Name: "LIDERLER", Path: "/UYELER/ARGE/AIRLAB/LIDERLER"},
	{Name: "CV", Path: "/UYELER/ARGE/AIRLAB/CV"},
	{Name: "LIDERLER", Path: "/UYELER/ARGE/AIRLAB/CV/LIDERLER"},
	{Name: "NLP", Path: "/UYELER/ARGE/AIRLAB/NLP"},
	{Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB"},
	{Name: "LIDERLER", Path: "/UYELER/ARGE/WEBLAB/LIDERLER"},
	{Name: "YK", Path: "/UYELER/YK"},
	{Name: "DK", Path: "/UYELER/DK"},
	{Name: "ADMIN", Path: "/ADMIN"},
}

// workspaceNow is a Tuesday morning in Istanbul (12:00 local).
var workspaceNow = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

type workspaceEnv struct {
	t          *testing.T
	app        *fiber.App
	keys       *testauth.Bundle
	dir        *identity.Memory
	ids        map[string]string
	people     map[string]uuid.UUID
	svc        *workspace.Service
	store      *workspace.PostgresStore
	now        time.Time
	pool       *pgxpool.Pool
	delegation *identity.TeamDelegation
	az         authz.Authorizer
	// mediaStore and media are core's Media on the env's database, private
	// Media on: a task's submission files.
	mediaStore *media.PostgresStore
	media      media.Service
	// audit is the Team audit record.
	audit *teamaudit.Memory
	// notices is TEAM_NOTICES.
	notices string
}

// newWorkspaceEnv is a workspace with its notices on.
func newWorkspaceEnv(t *testing.T, mode string) *workspaceEnv {
	t.Helper()
	return newWorkspaceEnvNotices(t, mode, "on")
}

// newWorkspaceEnvNotices is a workspace with TEAM_NOTICES notices.
func newWorkspaceEnvNotices(t *testing.T, mode, notices string) *workspaceEnv {
	t.Helper()
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO seasons (id, name, start_date, end_date, active)
		VALUES ('00000000-0000-0000-0000-00000000005e', '2026-2027', '2026-09-01', '2027-06-30', true)`); err != nil {
		t.Fatal(err)
	}
	e := &workspaceEnv{t: t, keys: testauth.New(t), dir: identity.NewMemory(), ids: map[string]string{}, people: map[string]uuid.UUID{}, now: workspaceNow, pool: pool, notices: notices, audit: teamaudit.NewMemory()}
	for _, g := range workspaceGroups {
		g.ID = uuid.NewString()
		e.ids[g.Path] = g.ID
		e.dir.PutGroup(g)
	}
	users := user.NewMemoryStore()
	// The same people in core's database: their names on lists, and the
	// active accounts a read link names.
	postgresUsers := user.NewPostgresStore(pool)
	for name, path := range map[string]string{
		"leader":    "/UYELER/ARGE/AIRLAB/LIDERLER",
		"member":    "/UYELER/ARGE/AIRLAB",
		"cvLeader":  "/UYELER/ARGE/AIRLAB/CV/LIDERLER",
		"cvMember":  "/UYELER/ARGE/AIRLAB/CV",
		"nlpMember": "/UYELER/ARGE/AIRLAB/NLP",
		"webLeader": "/UYELER/ARGE/WEBLAB/LIDERLER",
		"outsider":  "/UYELER/ARGE/WEBLAB",
		"yk":        "/UYELER/YK",
		"dk":        "/UYELER/DK",
		"admin":     "/ADMIN",
	} {
		id := uuid.New()
		e.people[name] = id
		e.dir.PutUser(identity.Person{ID: id, Email: strings.ToLower(name) + "@example.test", FirstName: name, LastName: "K", Username: "u-" + name})
		if _, _, err := users.Upsert(ctx, user.User{ID: id, Email: strings.ToLower(name) + "@example.test", FirstName: name, LastName: "K", Username: "u-" + name}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := postgresUsers.Upsert(ctx, user.User{ID: id, Email: strings.ToLower(name) + "@example.test", FirstName: name, LastName: "K", Username: "u-" + name}); err != nil {
			t.Fatal(err)
		}
		if err := e.dir.AddMember(ctx, e.ids[path], id); err != nil {
			t.Fatal(err)
		}
	}
	// YK maps core's roles: the protection canary delegated writes check
	// (the Team settings).
	if err := e.dir.SetGroupClientRoles(ctx, e.ids["/UYELER/YK"], []identity.ClientRole{{ClientID: "core", Role: authz.RoleGroupsManage}}); err != nil {
		t.Fatal(err)
	}
	// DK is also a member of NLP: their own work stays theirs.
	if err := e.dir.AddMember(ctx, e.ids["/UYELER/ARGE/AIRLAB/NLP"], e.people["dk"]); err != nil {
		t.Fatal(err)
	}
	policy := authz.DefaultPolicy()
	policy.TeamDelegation = true
	policy.TeamWorkspace = mode == "pilot" || mode == "on"
	az := authz.NewAuthorizer(policy)
	delegation := identity.NewTeamDelegation(policy, e.dir, e.dir, identity.TeamDelegationOptions{})
	e.delegation, e.az = delegation, az
	bao := transittest.NewServer(t)
	e.mediaStore = media.NewPostgresStore(pool)
	e.media = media.NewServiceWithOptions(e.mediaStore, media.NewMemoryBlob(), az, "", media.ServiceOptions{
		Scans: idleScans{},
		Private: &media.PrivateMedia{
			Storage: media.NewPrivateStorage(media.NewMemoryBlob(), transit.New(bao.Config())),
			LinkKey: bytes.Repeat([]byte{7}, 32), LinkOrigin: "https://api.example.test",
			AccessLog: e.mediaStore, Now: func() time.Time { return e.now },
		},
	})
	pilot := ""
	if mode == "pilot" {
		pilot = "airlab"
	}
	e.svc = e.service(mode, pilot)
	options := identity.Options{TeamCodes: teamcode.NewMemoryLedger(), TeamAudit: e.audit, Delegation: delegation,
		TeamWorkspace: e.svc.Config().Opens}
	deps := memoryDepsDecidedBy(e.dir, options, az)
	deps.Users = user.NewService(users)
	deps.Identity = identity.NewServiceWithOptions(identity.AuditedDirectory(e.dir, options.TeamAudit, nil), users, az, options)
	deps.ParseToken = e.keys.Parse()
	deps.ManagedTeams = delegation
	deps.Workspace = e.svc
	deps.Media = e.media
	e.app = httpx.New(deps)
	return e
}

// service is a workspace service on the env's database, directory and
// clock with the switch mode and its pilot Teams: as another core with
// another TEAM_WORKSPACE would run.
func (e *workspaceEnv) service(mode, pilot string) *workspace.Service {
	e.t.Helper()
	config, err := workspace.ConfigFromEnv(func(name string) string {
		switch name {
		case workspace.ModeEnv:
			return mode
		case workspace.PilotTeamsEnv:
			return pilot
		case workspace.NoticesEnv:
			return e.notices
		}
		return ""
	})
	if err != nil {
		e.t.Fatal(err)
	}
	e.store = workspace.NewPostgresStore(e.pool)
	svc, err := workspace.NewService(workspace.Options{
		Config: config, Store: e.store, Dir: e.delegation, Authz: e.az,
		Seasons: season.NewPostgresStore(e.pool), Now: func() time.Time { return e.now },
		Files: &workspace.SubmissionFiles{Store: e.mediaStore, Linker: media.NewLinker(e.mediaStore), Links: e.media},
		Audit: e.audit,
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return svc
}

func (e *workspaceEnv) token(name string) string {
	e.t.Helper()
	if name == "service" {
		return e.keys.Token(e.t, jwt.MapClaims{"sub": uuid.NewString(), "azp": "some-service", "client_id": "some-service"})
	}
	mine, err := e.dir.GroupsForUser(context.Background(), e.people[name])
	if err != nil {
		e.t.Fatal(err)
	}
	return e.keys.Token(e.t, jwt.MapClaims{
		"sub": e.people[name].String(), "email": name + "@example.test", "given_name": name, "family_name": "K", "groups": identity.GroupPaths(mine),
	})
}

func (e *workspaceEnv) send(as, method, path, body string) rawResponse {
	e.t.Helper()
	d := &delegationEnv{t: e.t, app: e.app}
	return d.send(e.token(as), method, path, body)
}

func (e *workspaceEnv) ws(path string) string { return "/v1/workspaces/" + e.ids[path] }

const airlab = "/UYELER/ARGE/AIRLAB"

func decode[T any](t *testing.T, r rawResponse) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(r.body, &out); err != nil {
		t.Fatalf("%s: %v", r.body, err)
	}
	return out
}

type meetingAnswer struct {
	ID       string          `json:"id"`
	SeriesID *string         `json:"seriesId"`
	SeasonID *string         `json:"seasonId"`
	Title    string          `json:"title"`
	StartsAt time.Time       `json:"startsAt"`
	EndsAt   time.Time       `json:"endsAt"`
	Status   string          `json:"status"`
	Detached bool            `json:"detached"`
	Scope    []string        `json:"scope"`
	Late     int             `json:"lateAfterMinutes"`
	Can      map[string]bool `json:"can"`
}

// Who may do what (ADR 0096): the Team's Leaders and Privileged
// writers manage every record, a Sub-team's Leader only theirs; members
// read their scope's records; DK reads all and writes nothing; an
// outsider and a service account reach nothing.
func TestWorkspaceAuthorizationMatrix(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	series := `{"title":"Haftalık toplantı","weekday":2,"startTime":"18:00","durationMinutes":90,"location":"B-201"}`
	for _, c := range []struct {
		as     string
		status int
	}{
		{"leader", fiber.StatusCreated}, {"yk", fiber.StatusCreated}, {"admin", fiber.StatusCreated},
		{"cvLeader", fiber.StatusForbidden}, {"member", fiber.StatusForbidden}, {"dk", fiber.StatusForbidden},
		{"outsider", fiber.StatusForbidden}, {"webLeader", fiber.StatusForbidden}, {"service", fiber.StatusForbidden},
	} {
		wantStatus(t, c.as+" opens a whole-Team series", e.send(c.as, fiber.MethodPost, e.ws(airlab)+"/meeting-series", series), c.status, "")
	}

	cv := e.ids[airlab+"/CV"]
	oneOff := `{"title":"CV okuma","startsAt":"2026-12-03T15:00:00Z","durationMinutes":60,"scope":["` + cv + `"]}`
	for _, c := range []struct {
		as     string
		status int
	}{
		{"cvLeader", fiber.StatusCreated}, {"leader", fiber.StatusCreated}, {"yk", fiber.StatusCreated},
		{"cvMember", fiber.StatusForbidden}, {"dk", fiber.StatusForbidden}, {"nlpMember", fiber.StatusForbidden},
	} {
		wantStatus(t, c.as+" opens a CV meeting", e.send(c.as, fiber.MethodPost, e.ws(airlab)+"/meetings", oneOff), c.status, "")
	}
	created := e.send("cvLeader", fiber.MethodPost, e.ws(airlab)+"/meetings", oneOff)
	wantStatus(t, "cv meeting", created, fiber.StatusCreated, "")
	m := decode[meetingAnswer](t, created)
	if m.SeasonID == nil || *m.SeasonID != "00000000-0000-0000-0000-00000000005e" || m.Late != workspace.DefaultLateAfter || len(m.Scope) != 1 || m.Scope[0] != cv {
		t.Fatalf("created %s", created.body)
	}
	meeting := e.ws(airlab) + "/meetings/" + m.ID
	for _, c := range []struct {
		as     string
		status int
	}{
		{"cvMember", fiber.StatusOK}, {"cvLeader", fiber.StatusOK}, {"leader", fiber.StatusOK}, {"yk", fiber.StatusOK},
		{"dk", fiber.StatusOK}, {"nlpMember", fiber.StatusNotFound}, {"member", fiber.StatusNotFound}, {"outsider", fiber.StatusForbidden},
	} {
		wantStatus(t, c.as+" reads the CV meeting", e.send(c.as, fiber.MethodGet, meeting, ""), c.status, "")
	}
	for _, c := range []struct {
		as     string
		status int
	}{
		{"cvMember", fiber.StatusForbidden}, {"dk", fiber.StatusForbidden}, {"nlpMember", fiber.StatusNotFound},
		{"cvLeader", fiber.StatusOK}, {"leader", fiber.StatusOK},
	} {
		wantStatus(t, c.as+" edits the CV meeting", e.send(c.as, fiber.MethodPatch, meeting, `{"agenda":"1. Makale\n2. Demo"}`), c.status, "")
	}
	// A Sub-team's Leader does not widen their meeting to the whole Team.
	wantStatus(t, "cvLeader widens the scope", e.send("cvLeader", fiber.MethodPatch, meeting, `{"scope":[]}`), fiber.StatusForbidden, "")
	wantStatus(t, "another Team as scope", e.send("leader", fiber.MethodPatch, meeting, `{"scope":["`+e.ids["/UYELER/ARGE/WEBLAB"]+`"]}`),
		fiber.StatusBadRequest, workspace.CodeScopeInvalid)
	wantStatus(t, "a Leader group as scope", e.send("leader", fiber.MethodPatch, meeting, `{"scope":["`+e.ids[airlab+"/CV/LIDERLER"]+`"]}`),
		fiber.StatusBadRequest, workspace.CodeScopeInvalid)

	// The list: each reads what their scope lets them.
	count := func(as string) int {
		got := e.send(as, fiber.MethodGet, e.ws(airlab)+"/meetings?scope="+cv, "")
		wantStatus(t, as+" lists", got, fiber.StatusOK, "")
		return len(decode[[]meetingAnswer](t, got))
	}
	if n := count("cvMember"); n != 4 {
		t.Errorf("cvMember lists %d CV meetings, want 4", n)
	}
	if n := count("nlpMember"); n != 0 {
		t.Errorf("nlpMember lists %d CV meetings", n)
	}
	if n := count("dk"); n != 4 {
		t.Errorf("dk lists %d CV meetings", n)
	}
	wantStatus(t, "outsider lists", e.send("outsider", fiber.MethodGet, e.ws(airlab)+"/meetings", ""), fiber.StatusForbidden, "")
	wantStatus(t, "service lists", e.send("service", fiber.MethodGet, e.ws(airlab)+"/meetings", ""), fiber.StatusForbidden, "")

	// Cancel and restore: managers only.
	wantStatus(t, "dk cancels", e.send("dk", fiber.MethodPost, meeting+"/cancel", ""), fiber.StatusForbidden, "")
	wantStatus(t, "cvMember cancels", e.send("cvMember", fiber.MethodPost, meeting+"/cancel", ""), fiber.StatusForbidden, "")
	got := e.send("cvLeader", fiber.MethodPost, meeting+"/cancel", "")
	wantStatus(t, "cvLeader cancels", got, fiber.StatusOK, "")
	if a := decode[meetingAnswer](t, got); a.Status != "cancelled" {
		t.Errorf("cancelled %s", got.body)
	}
	wantStatus(t, "cancel again", e.send("cvLeader", fiber.MethodPost, meeting+"/cancel", ""), fiber.StatusConflict, workspace.CodeMeetingNotScheduled)
	wantStatus(t, "edit a cancelled one", e.send("cvLeader", fiber.MethodPatch, meeting, `{"title":"X"}`), fiber.StatusConflict, workspace.CodeMeetingNotEditable)
	wantStatus(t, "restore", e.send("leader", fiber.MethodPost, meeting+"/restore", ""), fiber.StatusOK, "")
	wantStatus(t, "restore again", e.send("leader", fiber.MethodPost, meeting+"/restore", ""), fiber.StatusConflict, workspace.CodeMeetingNotCancelled)

	// The summary: role, what they manage, the Sub-teams for the scope picker.
	type summary struct {
		Role     string          `json:"role"`
		Can      map[string]bool `json:"can"`
		SubTeams []struct {
			Code      string `json:"code"`
			CanManage bool   `json:"canManage"`
		} `json:"subTeams"`
		Settings workspace.Settings `json:"settings"`
	}
	for _, c := range []struct {
		as, role       string
		manage, cvCode bool
	}{
		{"leader", workspace.RoleLeader, true, true}, {"cvLeader", workspace.RoleSubTeamLeader, false, true},
		{"member", workspace.RoleMember, false, false}, {"yk", workspace.RolePrivileged, true, true},
		{"dk", workspace.RoleMember, false, false},
	} {
		got := e.send(c.as, fiber.MethodGet, e.ws(airlab), "")
		wantStatus(t, c.as+" summary", got, fiber.StatusOK, "")
		s := decode[summary](t, got)
		if s.Role != c.role || s.Can["manage"] != c.manage || len(s.SubTeams) != 2 || s.Settings.LateAfterMinutes != 10 || !s.Settings.AbsenceNoticeExcused {
			t.Errorf("%s summary %s", c.as, got.body)
			continue
		}
		for _, sub := range s.SubTeams {
			if sub.Code == "CV" && sub.CanManage != c.cvCode || sub.Code == "NLP" && sub.CanManage != c.manage {
				t.Errorf("%s summary sub-team %+v", c.as, sub)
			}
		}
	}
	wantStatus(t, "outsider summary", e.send("outsider", fiber.MethodGet, e.ws(airlab), ""), fiber.StatusForbidden, "")
	// The pilot opens AIRLAB alone: WEBLAB's own Leader finds no workspace.
	wantStatus(t, "WEBLAB is not in the pilot", e.send("webLeader", fiber.MethodGet, e.ws("/UYELER/ARGE/WEBLAB"), ""), fiber.StatusNotFound, "")
	// A Sub-team or an area is no workspace.
	wantStatus(t, "a Sub-team", e.send("leader", fiber.MethodGet, e.ws(airlab+"/CV"), ""), fiber.StatusNotFound, "")
	wantStatus(t, "an area", e.send("yk", fiber.MethodGet, e.ws("/UYELER/ARGE"), ""), fiber.StatusNotFound, "")
}

// A series makes its meetings of the next eight weeks in Istanbul time,
// each in its Season; a change reaches only the meetings to come that
// nobody changed on their own; an archive stops it.
func TestWorkspaceSeries(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "on")
	got := e.send("leader", fiber.MethodPost, e.ws(airlab)+"/meeting-series",
		`{"title":"Haftalık","weekday":2,"startTime":"18:00","durationMinutes":90,"location":"B-201","startsOn":"2026-12-01"}`)
	wantStatus(t, "series", got, fiber.StatusCreated, "")
	series := decode[struct {
		ID string `json:"id"`
	}](t, got)
	list := func(as string) []meetingAnswer {
		t.Helper()
		got := e.send(as, fiber.MethodGet, e.ws(airlab)+"/meetings?series="+series.ID, "")
		wantStatus(t, "list", got, fiber.StatusOK, "")
		return decode[[]meetingAnswer](t, got)
	}
	meetings := list("member")
	// Tuesdays from 1 December to 26 January.
	if len(meetings) != 9 {
		t.Fatalf("%d meetings, want 9", len(meetings))
	}
	first := meetings[0]
	if !first.StartsAt.Equal(time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)) || !first.EndsAt.Equal(time.Date(2026, 12, 1, 16, 30, 0, 0, time.UTC)) ||
		first.SeasonID == nil || first.Status != "scheduled" || first.Can["manage"] {
		t.Fatalf("first meeting %+v", first)
	}
	// The job runs again: nothing twice.
	e.svc.RunOnce(context.Background())
	if n := len(list("member")); n != 9 {
		t.Fatalf("after the job %d meetings", n)
	}
	// One day cancelled, another moved on its own.
	wantStatus(t, "cancel a day", e.send("leader", fiber.MethodPost, e.ws(airlab)+"/meetings/"+meetings[2].ID+"/cancel", ""), fiber.StatusOK, "")
	moved := e.send("leader", fiber.MethodPatch, e.ws(airlab)+"/meetings/"+meetings[3].ID, `{"startsAt":"2026-12-23T16:00:00Z"}`)
	wantStatus(t, "move a day", moved, fiber.StatusOK, "")
	if m := decode[meetingAnswer](t, moved); !m.Detached || !m.EndsAt.Equal(time.Date(2026, 12, 23, 17, 30, 0, 0, time.UTC)) {
		t.Fatalf("moved %s", moved.body)
	}
	// A member cannot come on 29 December; then the series takes a new
	// title, place and time on the same weekday. Its days to come change
	// in place: each keeps its id and its absence notice.
	dec29 := e.ws(airlab) + "/meetings/" + meetings[4].ID
	wantStatus(t, "notice", e.send("member", fiber.MethodPut, dec29+"/absence-notice", `{"note":"Sınav"}`), fiber.StatusOK, "")
	e.svc.RunOnce(context.Background())
	wantStatus(t, "retitle the series", e.send("leader", fiber.MethodPatch, e.ws(airlab)+"/meeting-series/"+series.ID,
		`{"title":"Haftalık toplantı","startTime":"18:30","location":"B-202","leadersIncluded":false}`), fiber.StatusOK, "")
	retitled := list("leader")
	if len(retitled) != len(meetings) {
		t.Fatalf("after the retitle %d meetings, were %d", len(retitled), len(meetings))
	}
	for i, m := range retitled {
		if m.ID != meetings[i].ID {
			t.Fatalf("meeting %d is %s, was %s: a day of the series was made again", i, m.ID, meetings[i].ID)
		}
	}
	type withNotice struct {
		meetingAnswer
		Location        string `json:"location"`
		LeadersIncluded bool   `json:"leadersIncluded"`
		Mine            *struct {
			Notice *struct {
				Note string `json:"note"`
			} `json:"notice"`
		} `json:"mine"`
	}
	got = e.send("member", fiber.MethodGet, dec29, "")
	wantStatus(t, "29 December", got, fiber.StatusOK, "")
	if m := decode[withNotice](t, got); m.Title != "Haftalık toplantı" || m.Location != "B-202" || m.LeadersIncluded ||
		!m.StartsAt.Equal(time.Date(2026, 12, 29, 15, 30, 0, 0, time.UTC)) || !m.EndsAt.Equal(time.Date(2026, 12, 29, 17, 0, 0, 0, time.UTC)) ||
		m.Mine == nil || m.Mine.Notice == nil || m.Mine.Notice.Note != "Sınav" {
		t.Fatalf("29 December after the retitle %s", got.body)
	}
	// The moved and the cancelled day are their own: the series' change
	// does not reach them.
	if m := decode[withNotice](t, e.send("leader", fiber.MethodGet, e.ws(airlab)+"/meetings/"+meetings[3].ID, "")); m.Title != "Haftalık" || m.Location != "B-201" {
		t.Fatalf("the moved day %+v", m)
	}
	if m := decode[withNotice](t, e.send("leader", fiber.MethodGet, e.ws(airlab)+"/meetings/"+meetings[2].ID, "")); m.Title != "Haftalık" || m.Status != "cancelled" {
		t.Fatalf("the cancelled day %+v", m)
	}
	// A week later the series moves to Wednesday 19:00.
	e.now = e.now.Add(7 * 24 * time.Hour)
	wantStatus(t, "member changes the series", e.send("member", fiber.MethodPatch, e.ws(airlab)+"/meeting-series/"+series.ID, `{"weekday":3}`), fiber.StatusForbidden, "")
	wantStatus(t, "change the series", e.send("leader", fiber.MethodPatch, e.ws(airlab)+"/meeting-series/"+series.ID,
		`{"weekday":3,"startTime":"19:00"}`), fiber.StatusOK, "")
	after := list("leader")
	var tuesdays, wednesdays, cancelled int
	for _, m := range after {
		local := m.StartsAt.In(workspace.Istanbul)
		switch {
		case m.Status == "cancelled":
			cancelled++
		case local.Weekday() == time.Tuesday && local.Hour() == 18:
			tuesdays++
		case local.Weekday() == time.Wednesday && local.Hour() == 19:
			wednesdays++
		}
	}
	// 1 December was held and stays; today's (8 December, not begun yet)
	// is to come, so it follows the series; the cancelled 15 December stays
	// cancelled and the moved one stays where it was moved (a Wednesday);
	// from 9 December the Wednesdays follow.
	if tuesdays != 1 || cancelled != 1 || wednesdays != 9 {
		t.Fatalf("after the change: %d Tuesdays, %d cancelled, %d Wednesdays (%d meetings)", tuesdays, cancelled, wednesdays, len(after))
	}
	// 29 December is no day of the series any more: it went, with its
	// notice.
	wantStatus(t, "29 December after the move", e.send("member", fiber.MethodGet, dec29, ""), fiber.StatusNotFound, "")
	// Archived: its meetings to come go with it.
	wantStatus(t, "dk archives", e.send("dk", fiber.MethodDelete, e.ws(airlab)+"/meeting-series/"+series.ID, ""), fiber.StatusForbidden, "")
	wantStatus(t, "archive", e.send("leader", fiber.MethodDelete, e.ws(airlab)+"/meeting-series/"+series.ID, ""), fiber.StatusNoContent, "")
	left := list("leader")
	for _, m := range left {
		if m.StartsAt.After(e.now) && m.Status == "scheduled" && !m.Detached {
			t.Errorf("a meeting to come of the archived series stays: %+v", m)
		}
	}
	e.svc.RunOnce(context.Background())
	if n := len(list("leader")); n != len(left) {
		t.Errorf("the job made meetings for an archived series: %d, was %d", n, len(left))
	}
	wantStatus(t, "bad weekday", e.send("leader", fiber.MethodPost, e.ws(airlab)+"/meeting-series", `{"title":"X","weekday":8,"startTime":"18:00","durationMinutes":60}`), fiber.StatusBadRequest, "workspace_invalid")
	wantStatus(t, "unknown field", e.send("leader", fiber.MethodPost, e.ws(airlab)+"/meeting-series", `{"title":"X","weekday":2,"startTime":"18:00","durationMinutes":60,"x":1}`), fiber.StatusBadRequest, "invalid_body")
}

// A refused filter names its parameter, a refused field its name.
func TestWorkspaceRefusalsSayWhatToFix(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	for query, param := range map[string]string{
		"/meetings?from=dun": "from", "/meetings?to=x": "to", "/meetings?season=x": "season", "/meetings?series=x": "series",
		"/meetings?status=gone": "status", "/meetings?scope=x": "scope",
		"/tasks?status=gone": "status", "/tasks?season=x": "season", "/tasks?scope=x": "scope",
	} {
		got := e.send("leader", fiber.MethodGet, e.ws(airlab)+query, "")
		wantStatus(t, query, got, fiber.StatusBadRequest, "invalid_query")
		if named := got.problem()["param"]; named != param {
			t.Errorf("%s: param %v, want %s", query, named, param)
		}
	}
	for _, c := range []struct{ name, route, body, field string }{
		{"a meeting without a start", "/meetings", `{"title":"X","durationMinutes":60}`, "startsAt"},
		{"a meeting without an end", "/meetings", `{"title":"X","startsAt":"2026-12-20T15:00:00Z"}`, "endsAt"},
		{"a task without a title", "/tasks", `{"dueAt":"2026-12-20T09:00:00Z","submissionType":"text"}`, "title"},
		{"a task of no kind", "/tasks", `{"title":"X","dueAt":"2026-12-20T09:00:00Z"}`, "submissionType"},
		{"a task closing before its due", "/tasks", `{"title":"X","dueAt":"2026-12-20T09:00:00Z","closeAt":"2026-12-19T09:00:00Z","submissionType":"text"}`, "closeAt"},
	} {
		got := e.send("leader", fiber.MethodPost, e.ws(airlab)+c.route, c.body)
		wantStatus(t, c.name, got, fiber.StatusBadRequest, "workspace_invalid")
		if named := got.problem()["field"]; named != c.field {
			t.Errorf("%s: field %v, want %s", c.name, named, c.field)
		}
	}
}

// "İşlerim" and the capabilities: each person's workspaces with
// their role, the meetings of their scopes; the switch off hides all.
func TestWorkspaceMyWorkAndCapabilities(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	cv := e.ids[airlab+"/CV"]
	wantStatus(t, "whole", e.send("leader", fiber.MethodPost, e.ws(airlab)+"/meetings", `{"title":"Genel","startsAt":"2026-12-02T15:00:00Z","durationMinutes":60}`), fiber.StatusCreated, "")
	wantStatus(t, "cv", e.send("cvLeader", fiber.MethodPost, e.ws(airlab)+"/meetings", `{"title":"CV","startsAt":"2026-12-02T17:00:00Z","durationMinutes":60,"scope":["`+cv+`"]}`), fiber.StatusCreated, "")
	wantStatus(t, "later", e.send("leader", fiber.MethodPost, e.ws(airlab)+"/meetings", `{"title":"Sonra","startsAt":"2027-02-02T15:00:00Z","durationMinutes":60}`), fiber.StatusCreated, "")
	type work struct {
		Teams []struct {
			Code string `json:"code"`
			Role string `json:"role"`
		} `json:"teams"`
		Meetings []struct {
			Title string `json:"title"`
			Team  struct {
				Code string `json:"code"`
			} `json:"team"`
		} `json:"meetings"`
	}
	for _, c := range []struct {
		as, role string
		titles   string
	}{
		{"cvMember", workspace.RoleMember, "Genel,CV"},
		{"nlpMember", workspace.RoleMember, "Genel"},
		{"cvLeader", workspace.RoleSubTeamLeader, "Genel,CV"},
		{"leader", workspace.RoleLeader, "Genel,CV"},
		{"outsider", "", ""},
		{"yk", "", ""},
	} {
		got := e.send(c.as, fiber.MethodGet, "/v1/users/me/work", "")
		wantStatus(t, c.as+" work", got, fiber.StatusOK, "")
		w := decode[work](t, got)
		var titles []string
		for _, m := range w.Meetings {
			titles = append(titles, m.Title)
		}
		role := ""
		if len(w.Teams) == 1 && w.Teams[0].Code == "AIRLAB" {
			role = w.Teams[0].Role
		} else if len(w.Teams) > 1 {
			role = "many"
		}
		if role != c.role || strings.Join(titles, ",") != c.titles {
			t.Errorf("%s work %s", c.as, got.body)
		}
	}
	type caps struct {
		Workspace workspace.Capabilities `json:"workspace"`
		Features  struct {
			ClubOverview bool `json:"clubOverview"`
		} `json:"features"`
	}
	for _, c := range []struct {
		as   string
		club bool
		n    int
	}{{"member", false, 1}, {"yk", true, 0}, {"dk", true, 1}, {"outsider", false, 0}} {
		got := e.send(c.as, fiber.MethodGet, "/v1/users/me/capabilities", "")
		wantStatus(t, c.as+" capabilities", got, fiber.StatusOK, "")
		answer := decode[caps](t, got)
		w := answer.Workspace
		if w.Mode != workspace.ModePilot || w.ClubOverview != c.club || len(w.Teams) != c.n {
			t.Errorf("%s capabilities workspace %+v", c.as, w)
		}
		// Whether core serves the overview is the same for everyone.
		if !answer.Features.ClubOverview {
			t.Errorf("%s capabilities features %s", c.as, got.body)
		}
	}

	off := newWorkspaceEnv(t, "")
	wantStatus(t, "off work", off.send("member", fiber.MethodGet, "/v1/users/me/work", ""), fiber.StatusNotFound, "")
	wantStatus(t, "off workspace", off.send("leader", fiber.MethodGet, off.ws(airlab), ""), fiber.StatusNotFound, "")
	wantStatus(t, "off create", off.send("yk", fiber.MethodPost, off.ws(airlab)+"/meetings", `{"title":"X","startsAt":"2026-12-02T15:00:00Z","durationMinutes":60}`), fiber.StatusNotFound, "")
	wantStatus(t, "off check-in", off.checkIn("member", "123456"), fiber.StatusNotFound, "")
	got := off.send("member", fiber.MethodGet, "/v1/users/me/capabilities", "")
	if c := decode[caps](t, got); c.Workspace.Mode != workspace.ModeOff || len(c.Workspace.Teams) != 0 || c.Workspace.ClubOverview || c.Features.ClubOverview {
		t.Errorf("off capabilities %s", got.body)
	}
}

// Production's Java-era realm roles (Keycloak drift alarm of 2026-12-03):
// USER on /UYELER and a Team's own name on it. With them the Team's Leader
// keeps the workspace (a whole-Team series, the summary's leader role) and
// a Sub-team's Leader theirs; a realm role that still protects (ADMIN on the
// area) takes the Leader's writes back to Privileged, never to nobody.
func TestWorkspaceJavaEraRealmRolesKeepLeaders(t *testing.T) {
	t.Parallel()
	series := `{"title":"Haftalık toplantı","weekday":2,"startTime":"18:00","durationMinutes":90,"location":"B-201"}`
	type summary struct {
		Role string          `json:"role"`
		Can  map[string]bool `json:"can"`
	}
	for _, tc := range []struct {
		name    string
		roles   map[string]string // Group path → realm role
		leaders bool
	}{
		{"USER on /UYELER, AIRLAB on AIRLAB", map[string]string{"/UYELER": "USER", airlab: "AIRLAB"}, true},
		{"ADMIN on the area", map[string]string{"/UYELER": "USER", "/UYELER/ARGE": "ADMIN"}, false},
	} {
		e := newWorkspaceEnv(t, "on")
		for path, role := range tc.roles {
			if err := e.dir.SetGroupClientRoles(context.Background(), e.ids[path], []identity.ClientRole{{Role: role}}); err != nil {
				t.Fatal(err)
			}
		}
		cv := e.ids[airlab+"/CV"]
		oneOff := `{"title":"CV okuma","startsAt":"2026-12-03T15:00:00Z","durationMinutes":60,"scope":["` + cv + `"]}`
		want, role := fiber.StatusForbidden, workspace.RoleMember
		if tc.leaders {
			want, role = fiber.StatusCreated, workspace.RoleLeader
		}
		wantStatus(t, tc.name+": leader opens a whole-Team series", e.send("leader", fiber.MethodPost, e.ws(airlab)+"/meeting-series", series), want, "")
		wantStatus(t, tc.name+": cvLeader opens a CV meeting", e.send("cvLeader", fiber.MethodPost, e.ws(airlab)+"/meetings", oneOff), want, "")
		got := e.send("leader", fiber.MethodGet, e.ws(airlab), "")
		wantStatus(t, tc.name+": summary", got, fiber.StatusOK, "")
		if s := decode[summary](t, got); s.Role != role || s.Can["manage"] != tc.leaders {
			t.Errorf("%s: summary %s", tc.name, got.body)
		}
		// Privileged keeps writing either way.
		wantStatus(t, tc.name+": yk opens a series", e.send("yk", fiber.MethodPost, e.ws(airlab)+"/meeting-series", series), fiber.StatusCreated, "")
	}
}
