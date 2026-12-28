package httpx_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/accessgate"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/handlers"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/problemreport"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

const reportBody = `{"app":"skyapp","kind":"bug","description":"Etkinlikler sekmesi boş kalıyor.","context":{"screen":"/calendar"},"mediaIds":[]}`

// Capture what reaches storage after the real bearer middleware and service.
type reportStore struct {
	member, admin, team, reporter, owner uuid.UUID
	input                                problemreport.Input
	key                                  []byte
	row                                  problemreport.Report
	err                                  error
}

func (s *reportStore) Create(_ context.Context, reporter, team uuid.UUID, in problemreport.Input, key []byte) (problemreport.Report, error) {
	s.reporter, s.owner, s.input, s.key = reporter, team, in, key
	return s.row, s.err
}

func (s *reportStore) Mine(_ context.Context, reporter uuid.UUID) ([]problemreport.Report, error) {
	s.reporter = reporter
	if reporter == s.member {
		return []problemreport.Report{s.row}, s.err
	}
	return nil, s.err
}

func reportDeps(t *testing.T) (httpx.Deps, *reportStore) {
	t.Helper()
	d := memoryDeps()
	d.AccountAccessGate = &httpAccessGate{decision: accessgate.Allowed}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := &reportStore{member: uuid.New(), admin: uuid.New(), team: uuid.New(), row: problemreport.Report{
		ID: uuid.New(), App: "skyapp", Kind: "bug", Description: "Etkinlikler sekmesi boş kalıyor.",
		Context: problemreport.DeviceContext{Screen: "/calendar"}, Status: "open", CreatedAt: now, UpdatedAt: now,
	}}
	dir := identity.NewMemory()
	dir.PutGroup(identity.Group{ID: s.team.String(), Name: "MOBILAB", Path: "/UYELER/ARGE/MOBILAB"})
	apps, err := identity.LoadProblemReportApps(dir)
	if err != nil {
		t.Fatal(err)
	}
	d.ProblemReports = problemreport.NewService(s, apps)
	d.ParseToken = func(token string) (authn.Identity, error) {
		switch token {
		case "member":
			return authn.Identity{ID: s.member, Profile: user.Profile{Email: "member@example.test", SkyNumber: "10000"}}, nil
		case "admin":
			return authn.Identity{ID: s.admin, Profile: user.Profile{Email: "admin@example.test"}, Groups: []string{"/ADMIN"}, Roles: []string{"ADMIN"}}, nil
		case "service", "forms":
			return authn.Identity{ID: uuid.New(), Client: token, ServiceAccount: true}, nil
		default:
			return authn.Identity{}, errors.New("invalid token")
		}
	}
	return d, s
}

func reportRequest(t *testing.T, app *fiber.App, method, token, body, contentType, key string, status int) *http.Response {
	t.Helper()
	path := "/v1/problem-reports"
	if method == "GET" {
		path += "/me"
	}
	req := httptest.NewRequest(method, path+"?reporterId=untrusted", strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != status {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("%s %s for %q: got %d, want %d, body %s", method, path, token, resp.StatusCode, status, b)
	}
	return resp
}

func TestPersonalProblemReports(t *testing.T) {
	d, s := reportDeps(t)
	app := httpx.New(d)
	post := func() []byte {
		resp := reportRequest(t, app, "POST", "member", reportBody, "application/json; charset=utf-8", "example", 201)
		if resp.Header.Get("Cache-Control") != "no-store" {
			t.Error("POST is cacheable")
		}
		return documentedResponse(t, "POST", "/problem-reports", resp)
	}
	mine := func(token string) []byte {
		resp := reportRequest(t, app, "GET", token, "", "", "", 200)
		if resp.Header.Get("Cache-Control") != "no-store" {
			t.Error("GET is cacheable")
		}
		return documentedResponse(t, "GET", "/problem-reports/me", resp)
	}
	body := post()
	digest := sha256.Sum256([]byte("example"))
	if s.reporter != s.member || s.owner != s.team || string(s.key) != string(digest[:]) || s.input.Context.Screen != "/calendar" {
		t.Fatal("wrong reporter, owner, request key or context reached store")
	}
	var receipt map[string]any
	if err := json.Unmarshal(body, &receipt); err != nil {
		t.Fatal(err)
	}
	answer, ok := receipt["answer"]
	if len(receipt) != 5 || receipt["id"] != s.row.ID.String() || receipt["status"] != "open" || receipt["kind"] != "bug" || receipt["createdAt"] != s.row.CreatedAt.Format(time.RFC3339) || !ok || answer != nil {
		t.Fatalf("unexpected receipt %s", body)
	}
	checkMine := func() {
		want, _ := json.Marshal([]problemreport.Report{s.row})
		got := mine("member")
		var rows []map[string]any
		if err := json.Unmarshal(got, &rows); err != nil || len(rows) != 1 || len(rows[0]) != 9 {
			t.Fatalf("unexpected personal fields %s", got)
		}
		if string(got) != string(want) || s.reporter != s.member {
			t.Fatalf("wrong personal list %s", got)
		}
	}
	checkMine()
	if got := mine("admin"); string(got) != "[]" || s.reporter != s.admin {
		t.Fatalf("admin saw %s", got)
	}
	reply := "Düzeltildi."
	s.row.Answer, s.row.Status = &reply, "closed"
	if err := json.Unmarshal(post(), &receipt); err != nil || receipt["answer"] != reply || receipt["status"] != "closed" {
		t.Fatalf("replay did not return the current receipt: %v, %v", receipt, err)
	}
	checkMine()
}

func TestPersonalProblemReportsAccess(t *testing.T) {
	d, s := reportDeps(t)
	app := httpx.New(d)
	off := d
	off.ProblemReports = nil
	disabled := httpx.New(off)
	d.AccountAccessGate = &httpAccessGate{decision: accessgate.Blocked}
	blocked := httpx.New(d)
	for _, method := range []string{"GET", "POST"} {
		for _, tc := range []struct {
			app    *fiber.App
			token  string
			status int
		}{
			{disabled, "member", 404}, {blocked, "member", 401},
			{app, "", 401}, {app, "invalid", 401},
			{app, "forms", 403}, {app, "service", 403},
		} {
			reportRequest(t, tc.app, method, tc.token, "", "application/json", "", tc.status)
		}
	}
	if s.reporter != uuid.Nil {
		t.Fatal("denied request reached storage")
	}
}

func TestPersonalProblemReportsInvalid(t *testing.T) {
	d, s := reportDeps(t)
	app := httpx.New(d)
	for _, tc := range []struct{ name, body, field string }{
		{"empty", "", "body"},
		{"null", "null", "body"},
		{"trailing", reportBody + "{}", "body"},
		{"duplicate", strings.Replace(reportBody, "{", `{"kind":"other",`, 1), "body"},
		{"escaped duplicate", strings.Replace(reportBody, "{", `{"\u006bind":"other",`, 1), "body"},
		{"case variant", strings.Replace(reportBody, "app", "App", 1), "body"},
		{"context twice", strings.Replace(reportBody, "{", `{"context":{},`, 1), "body"},
		{"screen twice", strings.Replace(reportBody, `"screen"`, `"screen":"/home","screen"`, 1), "body"},
		{"screen case variant", strings.Replace(reportBody, "screen", "Screen", 1), "body"},
		{"null context", strings.Replace(reportBody, `{"screen":"/calendar"}`, "null", 1), "body"},
		{"null screen", strings.Replace(reportBody, `"/calendar"`, "null", 1), "body"},
		{"screen type", strings.Replace(reportBody, `"/calendar"`, "7", 1), "body"},
		{"null media", strings.Replace(reportBody, "[]", "null", 1), "body"},
		{"media type", strings.Replace(reportBody, "[]", "{}", 1), "body"},
		{"reporter", strings.Replace(reportBody, "{", `{"reporterId":"injected",`, 1), "body"},
		{"extra context", strings.Replace(reportBody, "screen", "email", 1), "body"},
		{"kind", strings.Replace(reportBody, "bug", "injected", 1), "kind"},
		{"description", strings.Replace(reportBody, s.row.Description, "short", 1), "description"},
		{"screen", strings.Replace(reportBody, "/calendar", strings.Repeat("a", 101), 1), "context.screen"},
		{"media", strings.Replace(reportBody, "[]", `["`+uuid.NewString()+`"]`, 1), "mediaIds"},
		{"long key", reportBody, "Idempotency-Key"},
		{"form", reportBody, "body"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			media, key := "application/json", ""
			if tc.name == "long key" {
				key = strings.Repeat("a", 129)
			}
			if tc.name == "form" {
				media = "application/x-www-form-urlencoded"
			}
			resp := reportRequest(t, app, "POST", "member", tc.body, media, key, 400)
			body := documentedResponse(t, "POST", "/problem-reports", resp)
			var p struct {
				Code   string
				Fields []string
			}
			if err := json.Unmarshal(body, &p); err != nil || p.Code != "problem_report_invalid" || len(p.Fields) != 1 || p.Fields[0] != tc.field || strings.Contains(string(body), "injected") || strings.Contains(string(body), "untrusted") {
				t.Fatalf("unexpected invalid response %s", body)
			}
		})
	}
	if s.reporter != uuid.Nil {
		t.Fatal("invalid request reached storage")
	}
}

func TestPersonalProblemReportsErrors(t *testing.T) {
	d, s := reportDeps(t)
	app := httpx.New(d)
	for _, tc := range []struct {
		method string
		err    error
		status int
		code   string
	}{
		{"POST", nil, 400, "problem_report_app_unknown"},
		{"POST", problemreport.ErrIdempotencyConflict, 409, "idempotency_conflict"},
		{"POST", &problemreport.RateLimitError{RetryAfter: 23*time.Hour + time.Millisecond}, 429, "problem_report_rate_limited"},
		{"POST", problemreport.ErrUnavailable, 503, "problem_report_unavailable"},
		{"GET", problemreport.ErrUnavailable, 503, "problem_report_unavailable"},
		{"POST", problemreport.ErrForbidden, 403, "problem_report_forbidden"},
		{"GET", errors.New("private row details"), 500, "internal_error"},
	} {
		s.err = tc.err
		path, body := "/problem-reports", reportBody
		if tc.err == nil {
			body = strings.Replace(body, "skyapp", "unknown", 1)
		}
		if tc.method == "GET" {
			path += "/me"
			body = ""
		}
		resp := reportRequest(t, app, tc.method, "member", body, "application/json", "example", tc.status)
		b := documentedResponse(t, tc.method, path, resp)
		var p struct {
			Code              string
			RetryAfterSeconds int
		}
		if err := json.Unmarshal(b, &p); err != nil || p.Code != tc.code || resp.Header.Get("Cache-Control") != "no-store" || strings.Contains(string(b), "private row") {
			t.Fatalf("unexpected problem %s", b)
		}
		if tc.status == 429 && (resp.Header.Get("Retry-After") != "82801" || p.RetryAfterSeconds != 82801) {
			t.Fatalf("lost daily retry time: %s", b)
		}
	}
}

func TestPersonalProblemReportsBodyLimit(t *testing.T) {
	d, s := reportDeps(t)
	app := httpx.New(d)
	body := strings.Replace(reportBody, s.row.Description, strings.Repeat(`\ud83d\ude01`, 2000), 1)
	// A client may omit context and mediaIds entirely.
	reportRequest(t, app, "POST", "member", `{"app":"skyapp","kind":"other","description":"1234567890"}`, "application/json", "", 201)
	// All six documented fields also survive decoding at the escaped body limit.
	device := problemreport.DeviceContext{
		AppVersion: "0.2.0+14", Platform: "ios", OSVersion: "18.6", Device: "iPhone15,3", Locale: "tr-TR", Screen: "/calendar",
	}
	raw, err := json.Marshal(device)
	if err != nil {
		t.Fatal(err)
	}
	body = strings.Replace(body, `{"screen":"/calendar"}`, string(raw), 1)
	reportRequest(t, app, "POST", "admin", body, "application/json", "", 201)
	if s.reporter != s.admin || s.input.Description != strings.Repeat("😁", 2000) || s.input.Context != device || s.key != nil {
		t.Fatal("valid escaped description or keyless submission changed")
	}
	resp := reportRequest(t, app, "POST", "member", strings.Repeat(" ", handlers.MediumBody+1), "application/json", "", 413)
	b := documentedResponse(t, "POST", "/problem-reports", resp)
	var p struct {
		Code string
		Max  int
	}
	if err := json.Unmarshal(b, &p); err != nil || p.Code != "body_too_large" || p.Max != handlers.MediumBody || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected size error %s", b)
	}
}
