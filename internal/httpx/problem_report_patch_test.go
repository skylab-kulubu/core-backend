package httpx_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/handlers"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/problemreport"
)

const reportRevision = `"updatedAt":"2026-12-19T20:50:00.123456Z"`

func patchReport(t *testing.T, app *fiber.App, token, id, media, body string, want int) []byte {
	t.Helper()
	req := httptest.NewRequest("PATCH", "/v1/problem-reports/"+id, strings.NewReader(body))
	req.Header.Set("Content-Type", media)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		t.Fatalf("PATCH report as %q answered %d, want %d", token, resp.StatusCode, want)
	}
	response := documentedResponse(t, "PATCH", "/problem-reports/{id}", resp)
	if (want != 404 || strings.Contains(string(response), "problem_report_not_found")) && resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("missing no-store for %d", want)
	}
	return response
}

func TestProblemReportPatchSchema(t *testing.T) {
	doc := openAPIDocument(t)
	schema := resolveSchema(doc, map[string]any{"$ref": "#/components/schemas/ProblemReportPatch"})
	if schema["minProperties"] != float64(2) || schema["additionalProperties"] != false {
		t.Fatalf("the patch must require a known change alongside updatedAt: %v", schema)
	}
	body := map[string]any{"updatedAt": "2026-12-19T20:50:00.123456Z", "status": "closed"}
	if failures := matchSchema(doc, schema, body, "body"); len(failures) != 0 {
		t.Fatalf("status-only patch requires an answer: %v", failures)
	}
	delete(body, "updatedAt")
	if failures := matchSchema(doc, schema, body, "body"); len(failures) == 0 {
		t.Fatal("document accepts PATCH without updatedAt")
	}
}

func TestProblemReportPatchValidationHTTP(t *testing.T) {
	d, s := reportDeps(t)
	// The real service validates the request before reading a record.
	// Any valid update would reach the missing store and answer 503.
	d.ProblemReportTeams = problemreport.NewTeamService(nil, nil)
	app := httpx.New(d)
	id := s.row.ID.String()
	const valid = `{` + reportRevision + `,"status":"closed"}`
	off := d
	off.ProblemReports = nil
	patchReport(t, httpx.New(off), "member", id, "application/json", valid, 404)
	patchReport(t, app, "", id, "application/json", valid, 401)
	patchReport(t, app, "forms", id, "application/json", valid, 403)
	patchReport(t, app, "admin", id, "application/json", valid, 503)
	patchReport(t, app, "admin", "bad-id", "application/json", valid, 400)
	patchReport(t, app, "admin", uuid.Nil.String(), "application/json", valid, 400)
	patchReport(t, app, "admin", id, "application/x-www-form-urlencoded", valid, 400)
	for _, tc := range []struct{ body, field string }{
		{`{"answer":"yanıt"}`, "updatedAt"},
		{`{"updatedAt":"bad","answer":"yanıt"}`, "body"},
		{`{` + reportRevision + `}`, "body"},
		{`{` + reportRevision + `,"answer":" \n "}`, "answer"},
		{`{` + reportRevision + `,"status":"invalid"}`, "status"},
		{`{` + reportRevision + `,"answer":null,"status":"closed"}`, "body"},
		{`{` + reportRevision + `,"status":null,"answer":"yanıt"}`, "body"},
		{`{"updatedAt":null,"answer":"yanıt"}`, "body"},
		{`{` + reportRevision + `,"answer":"private","reporterId":"private"}`, "body"},
		{`{` + reportRevision + `,"answer":"private","\u0061nswer":"b"}`, "body"},
		{`{` + reportRevision + `,"Answer":"private"}`, "body"},
		{`{` + reportRevision + `,` + reportRevision + `,"status":"open"}`, "body"},
		{valid + "{}", "body"},
	} {
		body := patchReport(t, app, "admin", id, "application/json", tc.body, 400)
		var p struct {
			Code   string
			Fields []string
		}
		if err := json.Unmarshal(body, &p); err != nil || p.Code != "problem_report_invalid" || len(p.Fields) != 1 || p.Fields[0] != tc.field || strings.Contains(string(body), "private") {
			t.Fatalf("invalid request answered %s, want field %s", body, tc.field)
		}
	}
	body := patchReport(t, app, "admin", id, "application/json", strings.Repeat(" ", handlers.LargeBody+1), 413)
	var p struct {
		Code string
		Max  int
	}
	if err := json.Unmarshal(body, &p); err != nil || p.Code != "body_too_large" || p.Max != handlers.LargeBody {
		t.Fatalf("body limit %s", body)
	}
}

// Capture the inputs to the service, without reimplementing revision,
// transition or notification rules in a second store.
type reportPatchResult struct {
	*problemreport.TeamService
	person authz.Principal
	id     uuid.UUID
	in     problemreport.Patch
	detail problemreport.TeamDetail
	err    error
}

func (r *reportPatchResult) Patch(_ context.Context, person authz.Principal, id uuid.UUID, in problemreport.Patch) (problemreport.TeamDetail, error) {
	r.person, r.id, r.in = person, id, in
	return r.detail, r.err
}

func TestProblemReportPatchHTTP(t *testing.T) {
	d, s := reportDeps(t)
	parse := d.ParseToken
	dk := uuid.New()
	d.ParseToken = func(token string) (authn.Identity, error) {
		if token == "dk" {
			return authn.Identity{ID: dk, Groups: []string{"/DK"}}, nil
		}
		return parse(token)
	}
	actor := &reportPatchResult{detail: problemreport.TeamDetail{Report: s.row, Reporter: &problemreport.Reporter{ID: s.member, DisplayName: "Ada A"}}}
	d.ProblemReportTeams = actor
	app := httpx.New(d)
	id := s.row.ID.String()
	const closeBody = `{` + reportRevision + `,"status":"closed"}`
	patch := func(token, body string, status int) []byte {
		t.Helper()
		return patchReport(t, app, token, id, "application/json; charset=utf-8", body, status)
	}
	actor.err = problemreport.ErrForbidden
	patch("dk", closeBody, 403)
	if actor.person.ID != dk.String() || len(actor.person.Groups) != 1 || actor.person.Groups[0] != "/DK" {
		t.Fatal("DK principal changed")
	}
	actor.err = problemreport.ErrChanged
	if b := patch("admin", closeBody, 409); !strings.Contains(string(b), `"code":"problem_report_changed"`) || strings.Contains(string(b), "reporter") {
		t.Fatalf("conflict %s", b)
	}
	actor.err = &problemreport.InvalidError{Fields: []string{"status"}}
	patch("admin", `{`+reportRevision+`,"answer":"Yeni yanıt"}`, 400)
	actor.err = problemreport.ErrNotFound
	patch("admin", closeBody, 404)
	actor.err = nil
	actor.detail.Status = "closed"
	patch("admin", closeBody, 200)
	if actor.in.Answer != nil || actor.in.Status == nil || *actor.in.Status != "closed" {
		t.Fatal("status-only patch lost field presence")
	}
	answer := "İlk satır\nİkinci satır"
	actor.detail.Answer = &answer
	actor.detail.Status = "open"
	at := time.Date(2026, 12, 19, 20, 50, 0, 123456000, time.UTC)
	actor.detail.UpdatedAt = at.Add(time.Microsecond)
	body := patch("admin", `{`+reportRevision+`,"status":"open","answer":"  İlk satır\nİkinci satır  "}`, 200)
	if actor.id != s.row.ID || actor.person.ID != s.admin.String() || !actor.in.UpdatedAt.Equal(at) || actor.in.Status == nil || *actor.in.Status != "open" || actor.in.Answer == nil || *actor.in.Answer != "  "+answer+"  " {
		t.Fatal("reopen, original answer text or exact revision did not reach the service")
	}
	want, err := json.Marshal(actor.detail)
	if err != nil || string(want) != string(body) {
		t.Fatalf("incomplete current detail %s", body)
	}
	actor.detail.Reporter = nil
	body = patch("admin", `{"updatedAt":"2026-12-19T20:50:00.123457Z","answer":"  İlk satır\nİkinci satır  "}`, 200)
	if actor.in.Status != nil || !actor.in.UpdatedAt.Equal(actor.detail.UpdatedAt) || strings.Contains(string(body), `"reporter"`) {
		t.Fatalf("answer-only patch %s", body)
	}
}
