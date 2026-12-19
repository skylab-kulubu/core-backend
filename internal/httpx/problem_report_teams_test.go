package httpx_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/problemreport"
)

const teamReportPath = "/problem-reports"

func reportCursor(row problemreport.Report) string {
	raw := fmt.Sprintf("%s.%d.%s", row.Status, row.CreatedAt.UnixMicro(), row.ID)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func getReportJSON(t *testing.T, app *fiber.App, token, path string, status int) []byte {
	t.Helper()
	req := httptest.NewRequest("GET", "/v1"+path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != status {
		t.Fatalf("GET %s as %q: status %d, want %d", path, token, resp.StatusCode, status)
	}
	route, _, _ := strings.Cut(path, "?")
	if strings.HasPrefix(route, teamReportPath+"/") && route != teamReportPath+"/me" {
		route = teamReportPath + "/{id}"
	}
	body := documentedResponse(t, "GET", route, resp)
	if (status != 404 || strings.Contains(string(body), "problem_report_not_found")) && resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("GET %s answered without no-store", path)
	}
	return body
}

// Successful projections are supplied at the service boundary. The real
// TeamService and its directory are exercised below without a database.
type teamReportResults struct {
	*problemreport.TeamService
	person string
	query  problemreport.TeamQuery
	page   problemreport.TeamPage
	detail problemreport.TeamDetail
	err    error
}

func (s *teamReportResults) List(_ context.Context, p authz.Principal, q problemreport.TeamQuery) (problemreport.TeamPage, error) {
	s.person, s.query = p.ID, q
	return s.page, s.err
}

func (s *teamReportResults) Detail(_ context.Context, p authz.Principal, id uuid.UUID) (problemreport.TeamDetail, error) {
	s.person = p.ID
	if id != s.detail.ID {
		return problemreport.TeamDetail{}, problemreport.ErrNotFound
	}
	return s.detail, s.err
}

func TestTeamProblemReportRoutes(t *testing.T) {
	d, s := reportDeps(t)
	results := &teamReportResults{page: problemreport.TeamPage{
		Items:      []problemreport.TeamSummary{{ID: s.row.ID, App: "skyapp", Status: "open", Kind: "bug", Preview: "Etkinlikler", CreatedAt: s.row.CreatedAt}},
		NextCursor: "next",
	}, detail: problemreport.TeamDetail{Report: s.row, Reporter: &problemreport.Reporter{ID: s.member, DisplayName: "Ada A"}}}
	d.ProblemReportTeams = results
	app := httpx.New(d)
	path := teamReportPath + "/" + s.row.ID.String()
	disabled := d
	disabled.ProblemReports = nil
	off := httpx.New(disabled)
	for _, route := range []string{teamReportPath, path} {
		getReportJSON(t, off, "admin", route, 404)
		getReportJSON(t, app, "", route, 401)
		getReportJSON(t, app, "forms", route, 403)
	}
	getReportJSON(t, app, "member", teamReportPath+"/me", 200)
	if results.person != "" || s.reporter != s.member {
		t.Fatal("disabled, denied or /me request reached team reads")
	}
	cursor := reportCursor(s.row)
	body := getReportJSON(t, app, "admin", teamReportPath+"?app=skyapp&status=open&limit=100&cursor="+cursor, 200)
	want := problemreport.TeamQuery{App: "skyapp", Status: "open", Limit: 100, Cursor: cursor}
	if results.person != s.admin.String() || results.query != want || !strings.Contains(string(body), `"nextCursor":"next"`) || strings.Contains(string(body), "reporter") {
		t.Fatalf("wrong list %s or query %+v", body, results.query)
	}
	body = getReportJSON(t, app, "admin", path, 200)
	var detail struct{ Reporter map[string]any }
	if err := json.Unmarshal(body, &detail); err != nil || len(detail.Reporter) != 2 || detail.Reporter["id"] != s.member.String() || detail.Reporter["displayName"] != "Ada A" {
		t.Fatalf("unexpected reporter %s", body)
	}
	results.detail.Reporter = nil
	body = getReportJSON(t, app, "member", path, 200)
	if results.person != s.member.String() || strings.Contains(string(body), `"reporter"`) {
		t.Fatalf("own detail %s", body)
	}
	body = getReportJSON(t, app, "admin", teamReportPath+"/"+uuid.NewString(), 404)
	if !strings.Contains(string(body), `"code":"problem_report_not_found"`) {
		t.Fatalf("missing detail returned %s", body)
	}
	for _, tc := range []struct {
		err    error
		status int
	}{
		{problemreport.ErrUnavailable, 503}, {problemreport.ErrForbidden, 403},
	} {
		results.err = tc.err
		getReportJSON(t, app, "admin", path, tc.status)
		getReportJSON(t, app, "admin", teamReportPath, tc.status)
	}
}

// The same token still claims ADMIN after the directory narrows access.
// A nil store fails the test if an invalid or denied list reaches storage.
func TestTeamProblemReportCapabilities(t *testing.T) {
	personal, s := reportDeps(t)
	dir := identity.NewMemory()
	dir.PutUser(identity.Person{ID: s.admin, Email: "admin@example.test"})
	const owner = "/UYELER/ARGE/MOBILAB"
	groups := map[string]identity.Group{}
	for _, path := range []string{"/ADMIN", "/YK", "/DK", "/UYELER", "/UYELER/ARGE", owner, owner + "/LIDERLER", owner + "/KOORDINATORLER"} {
		group := identity.Group{ID: uuid.NewString(), Name: path[strings.LastIndex(path, "/")+1:], Path: path}
		groups[path] = group
		dir.PutGroup(group)
	}
	d := memoryDepsOver(dir, identity.Options{})
	d.ProblemReports, d.ParseToken = personal.ProblemReports, personal.ParseToken
	d.AccountAccessGate = personal.AccountAccessGate
	policy := authz.DefaultPolicy()
	teams := identity.NewTeamDelegation(policy, dir, dir, identity.TeamDelegationOptions{})
	apps, err := identity.LoadProblemReportApps(dir)
	if err != nil {
		t.Fatal(err)
	}
	d.ProblemReportTeams = problemreport.NewTeamService(nil, problemreport.NewAuthorizer(apps, d.Identity, teams, policy))
	app := httpx.New(d)
	can := func(a *fiber.App) map[string]bool {
		body := getReportJSON(t, a, "admin", "/users/me/capabilities", 200)
		var out struct{ Can map[string]bool }
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatal(err)
		}
		return out.Can
	}
	off := d
	off.ProblemReports = nil
	baseline := can(httpx.New(off))
	const read, manage = "problemReport.read", "problemReport.manage"
	if _, ok := baseline[read]; ok {
		t.Fatal("read key present while off")
	}
	if _, ok := baseline[manage]; ok {
		t.Fatal("manage key present while off")
	}
	check := func(a *fiber.App, wantRead, wantManage bool) {
		t.Helper()
		got := can(a)
		r, hasRead := got[read]
		m, hasManage := got[manage]
		if !hasRead || !hasManage || r != wantRead || m != wantManage {
			t.Fatalf("report permissions %+v, want %v/%v", got, wantRead, wantManage)
		}
		delete(got, read)
		delete(got, manage)
		if !maps.Equal(got, baseline) {
			t.Fatal("unrelated capabilities changed")
		}
	}
	check(app, false, false)
	for _, path := range []string{"/ADMIN", "/YK", "/DK", owner + "/LIDERLER", owner + "/KOORDINATORLER"} {
		if err := dir.AddMember(t.Context(), groups[path].ID, s.admin); err != nil {
			t.Fatal(err)
		}
		check(app, true, path != "/DK")
		if err := dir.RemoveMember(t.Context(), groups[path].ID, s.admin); err != nil {
			t.Fatal(err)
		}
	}
	team := groups[owner]
	if err := dir.AddMember(t.Context(), team.ID, s.admin); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"leaders", "members", "leaders"} {
		team.Attributes = map[string]string{identity.TeamAttrProblemReportAccess: scope}
		dir.PutGroup(team)
		check(app, scope == "members", scope == "members")
	}
	getReportJSON(t, app, "admin", teamReportPath, 403)
	getReportJSON(t, app, "admin", teamReportPath+"?limit=1&cursor="+reportCursor(s.row), 403)
	for _, query := range []string{
		"?limit=0", "?limit=-1", "?limit=101", "?limit=invalid", "?limit=", "?limit=1&limit=2",
		"?app=skyapp&app=other", "?status=unknown", "?cursor=invalid", "/bad-id", "/" + uuid.Nil.String(),
	} {
		body := getReportJSON(t, app, "admin", teamReportPath+query, 400)
		if !strings.Contains(string(body), `"code":"problem_report_invalid"`) {
			t.Fatalf("invalid %s returned %s", query, body)
		}
	}
	body := getReportJSON(t, app, "admin", teamReportPath+"?app=unknown", 400)
	if !strings.Contains(string(body), `"code":"problem_report_app_unknown"`) {
		t.Fatalf("unknown app returned %s", body)
	}
	unavailable := d
	unavailable.ProblemReportTeams = problemreport.NewTeamService(nil, problemreport.NewAuthorizer(apps, nil, teams, policy))
	down := httpx.New(unavailable)
	check(down, false, false)
	getReportJSON(t, down, "admin", teamReportPath, 503)
	if err := dir.DisableUser(t.Context(), s.admin); err != nil {
		t.Fatal(err)
	}
	check(app, false, false)
	getReportJSON(t, app, "admin", teamReportPath, 403)
}
