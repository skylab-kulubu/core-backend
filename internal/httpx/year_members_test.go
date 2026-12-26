package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/dashboard"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/membership"
	"github.com/skylab-kulubu/core-backend/internal/membershipterm"
	"github.com/skylab-kulubu/core-backend/internal/openapi"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
	"github.com/skylab-kulubu/core-backend/internal/testjson"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Who has not paid for the year is for the Team's own Leaders, YK, DK and
// ADMIN. The tests read raw answers for the key "yearMember": null under it
// would tell, too.

const yearMemberKey = "yearMember"

// hasYearMember is whether the key itself is in body, unlike the dashboard's
// "yearMembers"; a CSV file writes its headers without quotes, and in Turkish.
func hasYearMember(body []byte) bool {
	rest := bytes.ReplaceAll(body, []byte(yearMemberKey+"s"), nil)
	return bytes.Contains(rest, []byte(yearMemberKey)) || bytes.Contains(bytes.ToLower(rest), []byte("yıl üye"))
}

// markedYear answers a year whose members are paid; everyone is when paid is
// nil, so that any list built with the marks shows them.
type markedYear struct {
	paid   map[uuid.UUID]bool
	noYear bool
	err    error
	asked  int
}

func (y *markedYear) MembersToday(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]bool, bool, error) {
	y.asked++
	if y.err != nil || y.noYear {
		return nil, false, y.err
	}
	if y.paid != nil {
		return y.paid, true, nil
	}
	out := map[uuid.UUID]bool{}
	for _, id := range ids {
		out[id] = true
	}
	return out, true, nil
}

// yearEnv is the delegation realm with a person to look for, "Zeliha", a
// member of WEBLAB.
type yearEnv struct {
	*delegationEnv
	mode authz.RoleMode
	year *markedYear
}

func newYearEnv(t *testing.T, mode authz.RoleMode) *yearEnv {
	t.Helper()
	e := &yearEnv{delegationEnv: newDelegationEnv(t, delegationSetup{on: true, mode: mode}), mode: mode, year: &markedYear{}}
	e.withBoards()
	zeliha := e.person("Zeliha", "/UYELER/ARGE/WEBLAB")
	registered := time.Now().Add(-time.Hour)
	e.dir.PutUser(identity.Person{ID: zeliha, Email: "zeliha@example.test", FirstName: "Zeliha", LastName: "Kişi", Username: "u-Zeliha", CreatedAt: &registered})
	e.dir.PutGroup(identity.Group{ID: e.ids["/UYELER/ARGE/WEBLAB"], Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB",
		Attributes: map[string]string{"public_listing": "true"}})
	e.app = e.serve(true)
	return e
}

func (e *yearEnv) serve(on bool) *fiber.App {
	policy := authz.DefaultPolicy()
	policy.TeamDelegation, policy.AppAssignments, policy.ClubMembership, policy.RoleMode = true, true, on, e.mode
	az := authz.NewAuthorizer(policy)
	delegation := identity.NewTeamDelegation(policy, e.dir, e.dir, identity.TeamDelegationOptions{})
	options := identity.Options{TeamCodes: e.codes, TeamAudit: e.audit, AppAudit: e.audit, AdminGroups: e.dir, AppAssignments: true, Delegation: delegation}
	if on {
		options.YearMembers = e.year
	}
	deps := memoryDepsDecidedBy(e.dir, options, az)
	deps.Identity = identity.NewServiceWithOptions(e.dir, e.users, az, options)
	deps.ParseToken = e.keys.Parse()
	deps.ManagedTeams = delegation
	// The routes over people memoryDeps leaves out.
	members := identity.NewClubMembers(e.dir, e.users, authz.DefaultPrivilegedRoots())
	events, tickets := event.NewMemoryStore(), ticket.NewMemoryStore()
	deps.ClubMembers = members
	deps.AppAssignments = true
	ends := time.Now().AddDate(0, 6, 0)
	term := membershipterm.Term{ID: uuid.New(), UserID: e.people["webLeader"], GroupID: uuid.MustParse(e.ids["/UYELER/ARGE/WEBLAB/LIDERLER"]),
		GroupPath: "/UYELER/ARGE/WEBLAB/LIDERLER", EndsAt: &ends, Source: membershipterm.SourceRoute, StartedAt: time.Now()}
	terms, err := membershipterm.NewService(membershipterm.Config{Mode: membershipterm.ModeApply,
		Store: sampleTermStore{term: term}, Directory: e.dir, Seasons: season.NewMemoryStore(),
		Rosters: teammail.DirectoryRosters{Directory: e.dir}, Audit: e.audit, Authz: az})
	if err != nil {
		e.t.Fatal(err)
	}
	terms.UseMemberships(unusedMemberships{})
	deps.ManagementTerms = terms
	deps.Users = user.NewService(e.users)
	deps.Events = event.NewService(events, az)
	deps.Tickets = ticket.NewService(tickets, events, az, e.users, e.dir)
	deps.Competitions = competition.NewService(competition.NewMemoryStore(events, tickets, e.users), events, az, competition.WithStaffPeople(members))
	return httpx.New(deps)
}

// callers are the tokens of everyone the tests ask as. "granted" records the
// memberships; "groups" manages Groups by a role alone, and "groupsLeader" and
// "groupsMobLeader" while they lead WEBLAB and MOBILAB.
func (e *yearEnv) callers() map[string]string {
	e.t.Helper()
	out := map[string]string{"nobody": ""}
	for _, name := range []string{"yk", "dk", "admin"} {
		out[name] = e.boardToken(name, e.mode)
	}
	for _, name := range []string{"webLeader", "webCoord", "frontLeader", "mobLeader", "member", "frontMember", "outsider", "Zeliha"} {
		out[name] = e.token(name)
	}
	withRole := func(name, role string) string {
		mine, err := e.dir.GroupsForUser(context.Background(), e.people[name])
		if err != nil {
			e.t.Fatal(err)
		}
		return e.keys.Token(e.t, jwt.MapClaims{"sub": e.people[name].String(), "azp": "admin", "email": name + "@example.test",
			"groups": identity.GroupPaths(mine), "resource_access": map[string]any{"core": map[string]any{"roles": []string{role}}}})
	}
	out["granted"] = withRole("member", authz.RoleMembershipRecord)
	out["groups"] = withRole("newcomer", authz.RoleGroupsManage)
	out["groupsLeader"] = withRole("webLeader", authz.RoleGroupsManage)
	out["groupsMobLeader"] = withRole("mobLeader", authz.RoleGroupsManage)
	out["service"] = e.keys.Token(e.t, jwt.MapClaims{"sub": uuid.NewString(), "azp": "some-service", "client_id": "some-service",
		"resource_access": map[string]any{"core": map[string]any{"roles": append(authz.PermissionRoles(), "members:read", "users:read")}}})
	return out
}

func (e *yearEnv) roster(token, path string) rawResponse {
	e.t.Helper()
	return e.send(token, fiber.MethodGet, e.group(path)+"/members", "")
}

// marks are the values under yearMember in a roster, by person; ok is false
// unless every person has one or none has.
func marks(t *testing.T, body []byte) (out map[string]any, people int, ok bool) {
	t.Helper()
	var members []map[string]any
	if err := json.Unmarshal(body, &members); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	out = map[string]any{}
	for _, m := range members {
		if v, has := m[yearMemberKey]; has {
			out[m["id"].(string)] = v
		}
	}
	return out, len(members), len(out) == 0 || len(out) == len(members)
}

// A Team's list says who is a Year member to the boards and to the Leaders of
// that Team or of one above it. Everyone else who may read the list gets it
// without the key.
func TestRosterYearMember(t *testing.T) {
	t.Parallel()
	const web, front = "/UYELER/ARGE/WEBLAB", "/UYELER/ARGE/WEBLAB/FRONT"
	for _, mode := range []authz.RoleMode{authz.RoleModeGroups, authz.RoleModeBoth, authz.RoleModeRoles} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			e := newYearEnv(t, mode)
			e.year.paid = map[uuid.UUID]bool{e.people["Zeliha"]: true, e.people["frontMember"]: true}
			sees := map[string][]string{
				"yk": {web, front}, "dk": {web, front}, "admin": {web, front},
				"webLeader": {web, front}, "webCoord": {web, front}, "groupsLeader": {web, front}, "frontLeader": {front},
			}
			for who, token := range e.callers() {
				for _, path := range []string{web, front} {
					got := e.roster(token, path)
					if !slices.Contains(sees[who], path) {
						if hasYearMember(got.body) {
							t.Errorf("%s reads %s with the key: %s", who, path, got.body)
						}
						// Managing Groups by the role reads the list.
						if want := (who == "groups" || who == "groupsMobLeader") && mode != authz.RoleModeGroups; (got.status == fiber.StatusOK) != want {
							t.Errorf("%s reads %s: %d", who, path, got.status)
						}
						continue
					}
					if got.status != fiber.StatusOK {
						t.Fatalf("%s reads %s: %d %s", who, path, got.status, got.body)
					}
					values, people, whole := marks(t, got.body)
					if !whole || len(values) != people || people == 0 {
						t.Fatalf("%s reads %s: %s", who, path, got.body)
					}
					for id, v := range values {
						if want := e.year.paid[uuid.MustParse(id)]; v != want {
							t.Errorf("%s reads %s: %s is %v", who, path, id, v)
						}
					}
				}
			}
		})
	}
}

// Without a year today, when the memberships cannot be read, and while they
// are off, nobody's list has the key, and the list is the one of before.
func TestRosterWithoutAYear(t *testing.T) {
	t.Parallel()
	e := newYearEnv(t, authz.RoleModeBoth)
	off := *e.delegationEnv
	off.app = e.serve(false)
	for name, set := range map[string]func(){
		"no year":    func() { *e.year = markedYear{noYear: true} },
		"unreadable": func() { *e.year = markedYear{err: errors.New("postgres is down")} },
	} {
		set()
		for _, who := range []string{"yk", "dk", "admin", "webLeader"} {
			token := e.callers()[who]
			got, before := e.roster(token, "/UYELER/ARGE/WEBLAB"), off.send(token, fiber.MethodGet, e.group("/UYELER/ARGE/WEBLAB")+"/members", "")
			if got.status != fiber.StatusOK || hasYearMember(got.body) || !slices.Equal(rosterEntries(t, got.body), rosterEntries(t, before.body)) {
				t.Errorf("%s: %s: %d %s, before %s", name, who, got.status, got.body, before.body)
			}
		}
		if e.year.asked == 0 {
			t.Errorf("%s: the year was not asked for", name)
		}
	}
}

// rosterEntries are a roster's people as sent, in an order of their own.
func rosterEntries(t *testing.T, body []byte) []string {
	t.Helper()
	var entries []json.RawMessage
	if err := json.Unmarshal(body, &entries); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	out := make([]string, len(entries))
	for i, entry := range entries {
		out[i] = string(entry)
	}
	slices.Sort(out)
	return out
}

// A roster asks once, whatever its length.
func TestRosterYearMemberAsksOnce(t *testing.T) {
	t.Parallel()
	e := newYearEnv(t, authz.RoleModeGroups)
	for range 200 {
		e.person("k"+uuid.NewString()[:8], "/UYELER/ARGE/WEBLAB/FRONT")
	}
	for _, who := range []string{"yk", "webLeader"} {
		e.year.asked = 0
		got := e.roster(e.callers()[who], "/UYELER/ARGE/WEBLAB")
		if _, people, whole := marks(t, got.body); people < 200 || !whole || e.year.asked != 1 {
			t.Errorf("%s: %d people, asked %d times", who, people, e.year.asked)
		}
	}
}

// yearMemberOperations are the only operations whose answer names the key.
var yearMemberOperations = []string{
	"GET /groups/{groupId}/members",
	// Who records the memberships looks the payer up here.
	"GET /memberships/people",
	// SkyNotify, a service, asks it of a mail's recipients.
	"POST /audiences/recipients/resolve",
}

// Every other route's documented answer, however deep, is without the key;
// that the answers are the documented ones is the sample tests' to check.
func TestOnlyTheseOperationsAnswerYearMember(t *testing.T) {
	t.Parallel()
	doc := map[string]any{}
	if err := json.Unmarshal(openapi.Document(""), &doc); err != nil {
		t.Fatal(err)
	}
	var names func(node any, seen map[string]bool) bool
	names = func(node any, seen map[string]bool) bool {
		switch n := node.(type) {
		case []any:
			return slices.ContainsFunc(n, func(v any) bool { return names(v, seen) })
		case map[string]any:
			if ref, ok := n["$ref"].(string); ok && !seen[ref] {
				seen[ref] = true
				var at any = doc
				for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
					at = at.(map[string]any)[part]
				}
				if at == nil {
					t.Fatalf("%s names nothing", ref)
				}
				if names(at, seen) {
					return true
				}
			}
			if properties, ok := n["properties"].(map[string]any); ok {
				if _, has := properties[yearMemberKey]; has {
					return true
				}
			}
			for _, v := range n {
				if names(v, seen) {
					return true
				}
			}
		}
		return false
	}
	var got []string
	for path, item := range doc["paths"].(map[string]any) {
		for method, op := range item.(map[string]any) {
			if op, ok := op.(map[string]any); ok && names(op["responses"], map[string]bool{}) {
				got = append(got, strings.ToUpper(method)+" "+path)
			}
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, yearMemberOperations) {
		t.Errorf("yearMember is in the answers of %v, want %v", got, yearMemberOperations)
	}
}

// yearSweep asks every GET route of app as every caller, its parameters
// filled in, and the reads that are POSTs. No answer has the key but one
// mayHave names. It returns the routes that named one of the people looked
// for.
type yearSweep struct {
	app     *fiber.App
	callers map[string]string
	// ids are a route's parameters, by the segment before each; query what is
	// put after some routes.
	ids, query map[string]string
	posts      map[string]string // route: body
	people     []string
	mayHave    func(who, route string) bool
}

func (s yearSweep) run(t *testing.T) map[string]bool {
	t.Helper()
	routes := map[string]string{} // route: method
	for _, r := range s.app.GetRoutes(true) {
		if r.Method == fiber.MethodGet {
			routes[r.Path] = fiber.MethodGet
		}
	}
	for route := range s.posts {
		routes[route] = fiber.MethodPost
	}
	named := map[string]bool{}
	for _, route := range slices.Sorted(maps.Keys(routes)) {
		target := s.fill(route)
		for who, token := range s.callers {
			req := httptest.NewRequest(routes[route], target, strings.NewReader(s.posts[route]))
			if s.posts[route] != "" {
				req.Header.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSON)
			}
			if token != "" {
				req.Header.Set(fiber.HeaderAuthorization, "Bearer "+token)
			}
			resp, err := s.app.Test(req, slowRequest)
			if err != nil {
				t.Fatalf("%s as %s: %v", target, who, err)
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode == fiber.StatusOK && slices.ContainsFunc(s.people, func(name string) bool { return bytes.Contains(body, []byte(name)) }) {
				named[route] = true
			}
			if hasYearMember(body) && !s.mayHave(who, route) {
				t.Errorf("%s %s as %s has the key: %s", routes[route], target, who, body)
			}
		}
	}
	return named
}

func (s yearSweep) fill(route string) string {
	segments := strings.Split(route, "/")
	for i, segment := range segments {
		if !strings.HasPrefix(segment, ":") {
			continue
		}
		if id, ok := s.ids[segments[i-1]]; ok {
			segments[i] = id
		} else {
			segments[i] = uuid.NewString()
		}
	}
	return strings.Join(segments, "/") + s.query[route]
}

func (s yearSweep) want(t *testing.T, routes ...string) {
	t.Helper()
	named := s.run(t)
	for _, route := range routes {
		if !named[route] {
			t.Errorf("%s named nobody: the sweep proves nothing of it", route)
		}
	}
	if t.Failed() {
		t.Logf("the routes that named the person: %q", slices.Sorted(maps.Keys(named)))
	}
}

// Every list of people but a Team's own, read as everyone, with everyone a
// Year member: search, the directory, an Event's Tickets, door and
// check-ins, a Competition, an application's people, the terms, the dashboard.
// The team workspace's are in TestWorkspaceAnswersNoYearMember, an Event's
// download in TestEventDownloadHasNoYearMember. Invitations,
// access requests and reviews, and a form's respondents are not mounted here:
// TestOnlyTheseOperationsAnswerYearMember is what holds them.
func TestNoOtherAnswerHasYearMember(t *testing.T) {
	t.Parallel()
	e := newYearEnv(t, authz.RoleModeBoth)
	callers := e.callers()
	yk, zeliha := callers["yk"], e.people["Zeliha"].String()
	do := func(token, method, path, body string) map[string]any {
		t.Helper()
		got := sendJSON(t, e.app, token, method, path, body)
		if got.status >= 300 {
			t.Fatalf("%s %s: %d %v", method, path, got.status, got.body)
		}
		return got.body
	}
	id := func(v map[string]any) string { return v["id"].(string) }
	event := id(do(yk, fiber.MethodPost, "/v1/events", `{"name":"Hack","location":"YTÜ","ownerTeam":"WEBLAB"}`))
	events := "/v1/events/" + event
	day := id(do(yk, fiber.MethodPost, "/v1/event-days", `{"eventId":"`+event+`","name":"1. gün"}`))
	session := id(do(yk, fiber.MethodPost, "/v1/sessions", `{"eventDayId":"`+day+`","title":"Açılış","speakerName":"Ada","sessionType":"PRESENTATION"}`))
	do(callers["Zeliha"], fiber.MethodPost, events+"/applications/me", "")
	ticket := id(do(callers["Zeliha"], fiber.MethodGet, "/v1/tickets/user/"+zeliha+"/event/"+event, ""))
	do(yk, fiber.MethodPost, "/v1/sessions/"+session+"/check-in/resolve", `{"query":"zeliha@example.test"}`)
	competition := id(do(yk, fiber.MethodPost, events+"/competitions", `{"name":"Yarışma"}`))
	wantStatus(t, "entrant", e.send(yk, fiber.MethodPost, "/v1/competitions/"+competition+"/entrants", `{"ticketIds":["`+ticket+`"]}`), fiber.StatusCreated, "")

	allowed := []string{"yk", "dk", "admin", "webLeader", "webCoord", "groupsLeader"}
	s := yearSweep{app: e.app, callers: callers, people: []string{"Zeliha", "zeliha@", "webLeader", `"userId":"` + e.people["webLeader"].String()},
		ids: map[string]string{
			"events": event, "event": event, "event-days": day, "sessions": session, "tickets": ticket, "competitions": competition,
			"groups": e.ids["/UYELER/ARGE/WEBLAB"], "teams": "WEBLAB", "team": "WEBLAB", "users": zeliha, "user": zeliha, "member-check": zeliha,
			"apps": "forms",
		},
		query: map[string]string{
			"/v1/groups/:groupId/member-candidates": "?q=zeliha@example.test",
			"/v1/events/:eventId/assignable-users":  "?q=zeliha",
			"/v1/events/:eventId/door-attendees":    "?q=zeliha",
			"/v1/competitions/:id/staff-candidates": "?q=zeliha",
			"/v1/competitions/:id/leaderboard.csv":  "?withEmail=true",
			"/v1/members":                           "?q=zeliha",
			"/v1/tickets":                           "?userId=" + zeliha,
			"/v1/apps/:clientId/targets":            "?type=user&q=zeliha",
		},
		posts: map[string]string{
			"/v1/tickets/search":  `{"userId":"` + zeliha + `"}`,
			"/v1/members/resolve": `{"subs":["` + zeliha + `"]}`,
		},
		mayHave: func(who, route string) bool {
			// The API reference documents the field.
			return route == "/v1/openapi.json" ||
				route == "/v1/groups/:groupId/members" && slices.Contains(allowed, who)
		},
	}
	s.want(t,
		"/v1/groups/:groupId/members", "/v1/groups/:groupId/member-candidates",
		"/v1/users", "/v1/users/directory", "/v1/users/me", "/v1/users/:id",
		"/v1/teams/:team/members", "/v1/teams/:team/leaders", "/v1/groups/:groupId/leaders", "/v1/members", "/v1/members/resolve",
		"/v1/events/:eventId/tickets", "/v1/events/:eventId/assignable-users", "/v1/events/:eventId/door-attendees",
		"/v1/tickets", "/v1/tickets/me", "/v1/tickets/:id", "/v1/tickets/search", "/v1/sessions/:sessionId/check-ins",
		"/v1/competitions/:id/entrants", "/v1/competitions/:id/entrant-candidates", "/v1/competitions/:id/staff-candidates", "/v1/competitions/:id/leaderboard",
		"/v1/apps/:clientId/targets", "/v1/management-memberships", "/v1/dashboard/summary",
	)
}

// Everything the team workspace answers, SkyApp's reads too, and the files it
// makes, with everyone a Year member: attendance, tasks and submissions,
// minutes, polls, notices, the report, a person's card and the club's page.
func TestWorkspaceAnswersNoYearMember(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "on")
	seed := seedReport(t, e)
	policy := authz.DefaultPolicy()
	policy.TeamDelegation, policy.TeamWorkspace, policy.ClubMembership = true, true, true
	az := authz.NewAuthorizer(policy)
	year := &markedYear{}
	users := user.NewPostgresStore(e.pool)
	deps := memoryDepsDecidedBy(e.dir, identity.Options{}, az)
	deps.Users = user.NewService(users)
	deps.Identity = identity.NewServiceWithOptions(e.dir, users, az, identity.Options{
		TeamAudit: e.audit, Delegation: e.delegation, TeamWorkspace: e.svc.Config().Opens, YearMembers: year})
	deps.ParseToken = e.keys.Parse()
	deps.ManagedTeams = e.delegation
	deps.Workspace = e.svc
	deps.Media = e.media
	e.app = httpx.New(deps)

	ws := e.ws(airlab)
	made := func(as, path, body string) string {
		t.Helper()
		got := e.send(as, fiber.MethodPost, path, body)
		wantStatus(t, "POST "+path, got, fiber.StatusCreated, "")
		return decode[struct{ ID string }](t, got).ID
	}
	made("leader", ws+"/status-updates", `{"status":"on_track","note":"Yolunda"}`)
	made("leader", ws+"/notices", `{"body":"Toplantı çevrim içi"}`)
	poll := made("leader", ws+"/polls", `{"title":"Proje","kind":"ideas","closesAt":"2026-12-08T18:00:00Z","options":[{"title":"Drone"}]}`)
	course := e.course(`{"title":"Giriş","summary":"On hafta"}`).ID
	resource := e.resource("leader", `{"kind":"link","title":"Notlar","url":"https://example.org/notlar"}`)
	member := e.people["member"].String()

	callers := map[string]string{"nobody": ""}
	for _, name := range []string{"yk", "dk", "admin", "leader", "cvLeader", "member", "cvMember", "nlpMember", "webLeader", "outsider", "service"} {
		callers[name] = e.token(name)
	}
	s := yearSweep{app: e.app, callers: callers, people: []string{`"firstName":"member"`, `"member";"K"`},
		ids: map[string]string{
			"workspaces": e.ids[airlab], "groups": e.ids[airlab], "meetings": seed.meetings["Haftalık1"].String(), "tasks": seed.tasks["Hafta 3 ödevi"].String(),
			"assignments": member, "members": member, "users": member, "polls": poll, "courses": course, "resources": resource, "exports": "attendance.csv",
		},
		mayHave: func(who, route string) bool {
			return route == "/v1/openapi.json" ||
				route == "/v1/groups/:groupId/members" && slices.Contains([]string{"yk", "dk", "admin", "leader"}, who)
		},
	}
	s.want(t,
		"/v1/groups/:groupId/members",
		"/v1/workspaces/:groupId/meetings/:meetingId/attendance", "/v1/workspaces/:groupId/tasks/:taskId/assignments",
		"/v1/workspaces/:groupId/tasks/:taskId/assignments/:userId", "/v1/workspaces/:groupId/members/:userId/progress",
		"/v1/workspaces/:groupId/report", "/v1/workspaces/:groupId/exports/:file",
	)
	for _, who := range []string{"yk", "leader"} {
		if got := e.send(who, fiber.MethodGet, ws+"/exports/tasks.csv", ""); got.status != fiber.StatusOK || hasYearMember(got.body) || !bytes.Contains(got.body, []byte(`"member";"K"`)) {
			t.Errorf("%s: tasks.csv: %d %s", who, got.status, got.body)
		}
	}
}

// An Event's applicants and their download, from the database: the file needs
// it.
func TestEventDownloadHasNoYearMember(t *testing.T) {
	t.Parallel()
	e := newMembershipEnv(t)
	policy := authz.DefaultPolicy()
	policy.TeamDelegation, policy.ClubMembership = true, true
	az := authz.NewAuthorizer(policy)
	events := event.NewPostgresStore(e.pool)
	deps := memoryDepsDecidedBy(e.dir, identity.Options{YearMembers: &markedYear{}}, az)
	deps.ParseToken = e.keys.Parse()
	tickets, users := ticket.NewPostgresStore(e.pool), user.NewPostgresStore(e.pool)
	deps.Events = event.NewService(events, az)
	deps.Tickets = ticket.NewService(tickets, events, az, users, e.dir, e.audit)
	// The download reads who attended from the certificates' service.
	deps.Certificates = certificate.NewService(certificate.NewPostgresStore(e.pool), tickets, events, users, az, nil, nil, "https://api.example.test")
	e.app = httpx.New(deps)
	created := e.send(e.as("yk", authz.RoleModeGroups), fiber.MethodPost, "/v1/events", `{"name":"Hack","location":"YTÜ","ownerTeam":"WEBLAB"}`)
	wantStatus(t, "the Event", created, fiber.StatusCreated, "")
	path := "/v1/events/" + decode[struct{ ID string }](t, created).ID
	wantStatus(t, "applying", e.send(e.token("member"), fiber.MethodPost, path+"/applications/me", ""), fiber.StatusCreated, "")
	for _, who := range []string{"yk", "dk", "webLeader"} {
		token := e.as(who, authz.RoleModeGroups)
		for what, got := range map[string]rawResponse{
			"applicants": e.send(token, fiber.MethodGet, path+"/tickets", ""),
			"download":   e.send(token, fiber.MethodPost, path+"/exports", `{"report":"attendees","format":"csv"}`),
		} {
			if got.status != fiber.StatusOK || hasYearMember(got.body) || !bytes.Contains(got.body, []byte("member@example.test")) {
				t.Errorf("%s: %s: %d %s", who, what, got.status, got.body)
			}
		}
	}
}

// The marks and the numbers as the club has them: a payment, its
// cancellation, one without an account, one that waits for its account, and
// the day after the year.
func TestRosterReadsTheMemberships(t *testing.T) {
	t.Parallel()
	const web = "/UYELER/ARGE/WEBLAB"
	e := newMembershipEnv(t)
	policy := authz.DefaultPolicy()
	policy.TeamDelegation, policy.ClubMembership = true, true
	az := authz.NewAuthorizer(policy)
	delegation := identity.NewTeamDelegation(policy, e.dir, e.dir, identity.TeamDelegationOptions{})
	queries := &queryCount{}
	config := e.pool.Config()
	config.ConnConfig.Tracer = queries
	counted, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(counted.Close)
	years := membership.Members{Store: membership.NewPostgresStore(counted, func() time.Time { return e.now }), Addresses: e.directory}
	deps := memoryDepsDecidedBy(e.dir, identity.Options{TeamAudit: e.audit, Delegation: delegation, YearMembers: years}, az)
	deps.ParseToken = e.keys.Parse()
	deps.ManagedTeams = delegation
	team := &inTeams{}
	deps.Dashboard, err = dashboard.NewService(dashboard.Options{Events: event.NewMemoryStore(), Store: dashboard.NewPostgresStore(e.pool), Authz: az,
		Directory: e.dir, Now: func() time.Time { return e.now }, ClubMembership: years, TeamMembers: team})
	if err != nil {
		t.Fatal(err)
	}
	app, recording := httpx.New(deps), e.app
	yk := e.as("yk", authz.RoleModeGroups)
	// readTeam puts everyone on WEBLAB's list in team.
	readTeam := func() {
		t.Helper()
		e.app, team.people = app, nil
		got := e.send(yk, fiber.MethodGet, e.group(web)+"/members", "")
		for _, m := range decode[[]identity.GroupMember](t, got) {
			team.people = append(team.people, m.ID)
		}
		if len(team.people) < 5 {
			t.Fatalf("WEBLAB: %d %s", got.status, got.body)
		}
	}
	readTeam()
	record := func(who string) string {
		t.Helper()
		e.app = recording
		return e.recorded(yk, "", e.payment(e.thisYear, who), fiber.StatusCreated).Membership.ID
	}
	// want reads WEBLAB's list and the dashboard: who paid, of all the
	// people, and the year's members; nil is no year.
	want := func(when string, count int, paid ...string) {
		t.Helper()
		e.app = app
		for _, who := range []string{"yk", "webLeader"} {
			got := e.send(e.as(who, authz.RoleModeGroups), fiber.MethodGet, e.group(web)+"/members", "")
			values, people, whole := marks(t, got.body)
			if got.status != fiber.StatusOK || !whole || people != len(team.people) || (len(values) > 0) != (count >= 0) {
				t.Fatalf("%s: %s: %d %s", when, who, got.status, got.body)
			}
			for id, v := range values {
				if (v == true) != slices.ContainsFunc(paid, func(name string) bool { return e.people[name].String() == id }) {
					t.Errorf("%s: %s: %s is %v", when, who, id, v)
				}
			}
			if bytes.Contains(got.body, []byte("urus")) || testjson.HasNumber(t, got.body, 2000) {
				t.Errorf("%s: %s sees the money: %s", when, who, got.body)
			}
		}
		var summary struct {
			Members struct{ YearMembers *dashboard.YearMembers }
		}
		got := e.send(yk, fiber.MethodGet, "/v1/dashboard/summary", "")
		got.decode(t, &summary)
		switch year := summary.Members.YearMembers; {
		case count < 0:
			if year != nil {
				t.Errorf("%s: %s", when, got.body)
			}
		case year == nil || year.SeasonID != e.thisYear || year.Label != "2026–2027" || year.Count != count || year.TeamNotMembers == nil || *year.TeamNotMembers != len(team.people)-len(paid):
			t.Errorf("%s: %s", when, got.body)
		}
	}

	want("just opened", 0)
	record("member")
	cancelled := record("frontMember")
	record("outsider") // in no Team
	want("three paid", 3, "member", "frontMember")
	e.app = recording
	wantStatus(t, "cancel", e.send(yk, fiber.MethodPost, "/v1/memberships/"+cancelled+"/cancel", ""), fiber.StatusOK, "")
	want("one cancelled", 2, "member")
	record("hesapsiz")
	want("one without an account", 3, "member")

	// That address turns out to be a Team member's, whom the next pass links:
	// the list, the number and the people search say so already, alike.
	searched := func() bool {
		t.Helper()
		e.app = recording
		got := e.send(yk, fiber.MethodGet, "/v1/memberships/people?q=frontMember", "")
		for _, person := range decode[[]struct {
			ID         uuid.UUID
			YearMember bool
		}](t, got) {
			if person.ID == e.people["frontMember"] {
				return person.YearMember
			}
		}
		t.Fatalf("frontMember is not found: %d %s", got.status, got.body)
		return false
	}
	if searched() {
		t.Error("the search has a cancelled payment for a membership")
	}
	e.directory.owners["hesapsiz@posta.test"] = e.people["frontMember"]
	want("paid and not linked yet", 3, "member", "frontMember")
	if !searched() {
		t.Error("the search does not know the payment that waits")
	}
	e.directory.err = errors.New("no directory")
	want("the addresses cannot be read", 3, "member")
	if searched() {
		t.Error("the search knows more than the list")
	}
	e.directory.err = nil

	// As many queries for 200 people as for these.
	reads := func() int64 {
		e.app = app
		before := queries.n.Load()
		e.send(yk, fiber.MethodGet, e.group(web)+"/members", "")
		return queries.n.Load() - before
	}
	few := reads()
	for range 200 {
		e.person("k"+uuid.NewString()[:8], web)
	}
	if many := reads(); many != few || few == 0 {
		t.Errorf("%d queries for the Team, %d with 200 more", few, many)
	}
	readTeam()
	want("many more", 3, "member", "frontMember")

	e.at("2028-10-01T00:00:00+03:00")
	want("after the last year", -1)
}

// inTeams are who is in a Team.
type inTeams struct{ people []uuid.UUID }

func (p *inTeams) TeamMembers(context.Context) ([]uuid.UUID, error) { return p.people, nil }
