package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/accessgate"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/handlers"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/problemreport"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// The real report service tests the directory and record decisions.
// Here the boundary records which subject and IDs reach each operation.
type reportImageReader struct {
	owner, report, image uuid.UUID
	path, token, ip      string
	calls                int
	err                  error
	closed, empty        bool
}

func (s *reportImageReader) ImagesEnabled() bool { return true }

func (s *reportImageReader) check(p authz.Principal, report uuid.UUID) error {
	s.calls++
	if p.ID != s.owner.String() {
		return problemreport.ErrForbidden
	}
	if report != s.report {
		return problemreport.ErrNotFound
	}
	return s.err
}
func (s *reportImageReader) ImageLinks(_ context.Context, p authz.Principal, report uuid.UUID) ([]media.ReadLink, error) {
	if err := s.check(p, report); err != nil {
		return nil, err
	}
	if s.empty {
		return nil, nil
	}
	return []media.ReadLink{{URL: s.path + "?token=" + s.token, ExpiresAt: time.Now().UTC().Add(media.ReadLinkTTL)}}, nil
}
func (s *reportImageReader) OpenImage(_ context.Context, p authz.Principal, report, id uuid.UUID, token, ip string) (media.Content, error) {
	if err := s.check(p, report); err != nil {
		return media.Content{}, err
	}
	if id != s.image {
		return media.Content{}, media.ErrNotFound
	}
	if token != s.token {
		return media.Content{}, media.ErrLinkInvalid
	}
	s.ip = ip
	return media.Content{Name: "private-name.png", Type: "image/png", Size: 4, Body: &imageBody{strings.NewReader("data"), s}}, nil
}

type imageBody struct {
	*strings.Reader
	s *reportImageReader
}

func (b *imageBody) Close() error { b.s.closed = true; return nil }

func imageRequest(t *testing.T, app *fiber.App, method, path, who, body string, status int) (string, http.Header) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if who != "" {
		req.Header.Set("Authorization", "Bearer "+who)
	}
	req.Header.Set("X-Forwarded-For", "192.0.2.55")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != status {
		t.Fatalf("%s as %q: got %d, want %d, error %v", method, who, resp.StatusCode, status, err)
	}
	return string(data), resp.Header
}

func reportImageDeps(t *testing.T) (httpx.Deps, *reportStore) {
	t.Helper()
	d, s := reportDeps(t)
	d.ProblemReports = problemreport.NewServiceWithImages(s, reportAppOwner{team: s.team})
	d.ProblemReportImages = &reportImageReader{owner: s.member, report: s.row.ID}
	d.Media = &reportUploadService{Service: d.Media}
	return d, s
}

func TestProblemReportImageRoutes(t *testing.T) {
	d, s := reportImageDeps(t)
	r := &reportImageReader{owner: s.member, report: s.row.ID, image: uuid.New(), token: "sensitive-opaque-value"}
	base := "/v1/problem-reports/" + r.report.String() + "/images/"
	r.path = base + r.image.String() + "/content"
	links, content := base+"links", r.path+"?token="+r.token
	var logs bytes.Buffer
	d.Observability = obs.NewHTTP(obs.HTTPOptions{Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
	d.ProblemReportImages = r
	gate := &httpAccessGate{decision: accessgate.Allowed}
	d.AccountAccessGate = gate
	app := httpx.New(d)
	request := func(method, path, who, body string, status int) string {
		t.Helper()
		data, headers := imageRequest(t, app, method, path, who, body, status)
		if !strings.Contains(headers.Get("Cache-Control"), "no-store") || headers.Get("Referrer-Policy") != "no-referrer" || headers.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("missing privacy headers on %d: %v", status, headers)
		}
		if strings.Contains(data, "private-name") || strings.Contains(fmt.Sprint(headers), "private-name") || strings.Contains(logs.String(), r.token) || (status != 201 && strings.Contains(data, r.token)) {
			t.Fatal("private data in headers, problem or access log")
		}
		if status == 200 && (headers.Get("Content-Type") != "image/png" || headers.Get("Content-Disposition") != "attachment" || headers.Get("Content-Security-Policy") == "") {
			t.Fatal("unexpected image headers")
		}
		return data
	}
	for _, route := range []struct{ method, path string }{{"POST", links}, {"GET", content}} {
		for who, status := range map[string]int{"": 401, "bad": 401, "service": 403, "forms": 403} {
			request(route.method, route.path, who, "", status)
		}
		gate.decision = accessgate.Blocked
		request(route.method, route.path, "member", "", 401)
		gate.decision = accessgate.Allowed
	}
	request("POST", links, "member", `{"onBehalfOf":"bad"}`, 400)
	request("POST", links, "member", strings.Repeat("x", 16385), 413)
	request("GET", r.path, "member", "", 403)
	request("GET", content+"&token=second", "member", "", 403)
	request("GET", strings.Replace(content, r.image.String(), "bad", 1), "member", "", 400)
	request("POST", strings.Replace(links, r.report.String(), "bad", 1), "member", "", 400)
	if r.calls != 0 {
		t.Fatal("invalid request reached the image service")
	}
	r.empty = true
	if got := request("POST", links, "member", "", 201); got != "[]" {
		t.Fatal("unexpected empty list")
	}
	r.empty = false
	var got []media.ReadLink
	now := time.Now()
	if err := json.Unmarshal([]byte(request("POST", links, "member", "", 201)), &got); err != nil || len(got) != 1 || got[0].URL != content || got[0].ExpiresAt.Before(now.Add(media.ReadLinkTTL)) || got[0].ExpiresAt.After(time.Now().Add(media.ReadLinkTTL)) {
		t.Fatal("bad image link")
	}
	if got := request("GET", content, "member", "", 200); got != "data" || !r.closed || r.ip != "192.0.2.55" {
		t.Fatal("stream, close or trusted proxy address")
	}
	request("GET", content, "admin", "", 403)
	request("GET", strings.Replace(content, r.report.String(), uuid.NewString(), 1), "member", "", 404)
	request("GET", strings.Replace(content, r.image.String(), uuid.NewString(), 1), "member", "", 404)
	request("GET", r.path+"?token=incorrect", "member", "", 403)
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{problemreport.ErrForbidden, 403, "problem_report_forbidden"},
		{problemreport.ErrUnavailable, 503, "problem_report_unavailable"},
		{media.ErrLinkExpired, 403, "media_link_expired"},
		{media.ErrPrivateMediaDisabled, 422, "private_media_disabled"},
		{media.ErrMediaScanning, 409, "media_scanning"},
		{media.ErrMediaRejected, 410, "media_rejected"},
		{fmt.Errorf("%w: %s", media.ErrPrivateUnavailable, r.token), 503, "private_media_unavailable"},
		{errors.New(r.token), 500, ""},
	} {
		r.err = tc.err
		problem := request("GET", content, "member", "", tc.status)
		if tc.code != "" && !strings.Contains(problem, tc.code) {
			t.Fatalf("missing %s", tc.code)
		}
	}
}
func TestProblemReportImageQueryRemoved(t *testing.T) {
	app := fiber.New()
	app.Use(handlers.ProtectProblemReportImages)
	app.Get("/image", func(c fiber.Ctx) error {
		if c.OriginalURL() != "/image" || len(c.Request().URI().QueryString()) != 0 || c.Query("token") != "" {
			return fiber.ErrInternalServerError
		}
		return c.Status(204).Send(nil)
	})
	for _, suffix := range []string{"?token=secret", "?token=one&token=two", "?token=x&other=y"} {
		imageRequest(t, app, "GET", "/image"+suffix, "", "", 204)
	}
}

type reportAppOwner struct{ team uuid.UUID }

func (o reportAppOwner) ProblemReportOwner(context.Context, string) (uuid.UUID, error) {
	return o.team, nil
}

func TestProblemReportImageSubmissionGate(t *testing.T) {
	d, s := reportImageDeps(t)
	d.ProblemReportImages = nil
	id := uuid.NewString()
	body := strings.Replace(reportBody, "[]", `["`+id+`"]`, 1)
	reportRequest(t, httpx.New(d), "POST", "member", body, "application/json", "", 400)
	if s.reporter != uuid.Nil {
		t.Fatal("created an attachment without a reader")
	}
	d.ProblemReportImages = &reportImageReader{}
	app := httpx.New(d)
	resp := reportRequest(t, app, "POST", "member", body, "application/json", "", 201)
	data, err := io.ReadAll(resp.Body)
	if err != nil || len(s.input.MediaIDs) != 1 || s.input.MediaIDs[0].String() != id || s.reporter != s.member || strings.Contains(string(data), id) {
		t.Fatal("submission or private receipt")
	}
}

func TestProblemReportImagesOff(t *testing.T) {
	d, s := reportDeps(t)
	r := &reportImageReader{}
	for _, enabled := range []bool{false, true} {
		deps := d
		if enabled {
			deps.ProblemReportImages = r
			deps.ProblemReports = nil
		}
		app := httpx.New(deps)
		base := "/v1/problem-reports/" + s.row.ID.String() + "/images/"
		imageRequest(t, app, "GET", base+uuid.NewString()+"/content?token=x", "member", "", 404)
		imageRequest(t, app, "POST", base+"links", "member", "", 404)
	}
	if r.calls != 0 {
		t.Fatal("disabled app called reader")
	}
	app := httpx.New(d)
	reportRequest(t, app, "POST", "member", strings.Replace(reportBody, "[]", `["`+uuid.NewString()+`"]`, 1), "application/json", "", 400)
	reportRequest(t, app, "POST", "member", reportBody, "application/json", "", 201)
	// The same service with images but no reader answers the same.
	partial := d
	partial.ProblemReports = problemreport.NewServiceWithImages(s, reportAppOwner{team: s.team})
	for _, router := range []*fiber.App{app, httpx.New(partial)} {
		requireReportFields(t, router, `["description","mediaIds"]`)
	}

	// Off, an upload reads its purpose as before the screenshots existed:
	// the screenshot purpose is as unknown as any name outside the
	// catalogue, and a purpose in the query string is ignored.
	uploads := &reportUploadService{Service: d.Media, delegate: true}
	d.Media = uploads
	app = httpx.New(d)
	unknown := uploadReportImageBody(t, app, []string{"no_such_purpose"}, nil, "", 400)
	for _, apps := range [][]string{nil, {"skyapp"}} {
		got := uploadReportImageBody(t, app, []string{media.PurposeProblemReportImage}, apps, "", 400)
		if problemCodeOf(t, got) != "purpose_unknown" || problemCodeOf(t, unknown) != "purpose_unknown" || uploads.app != "" {
			t.Fatalf("screenshot purpose while off: %s", got)
		}
	}
	uploads.calls = 0
	uploadReportImage(t, app, nil, nil, "?purpose=problem_report_image&app=skyapp", 201)
	if uploads.calls != 1 || uploads.purpose != media.PurposeLegacy {
		t.Fatal("a query purpose changed an upload while off")
	}
}

// requireReportFields sends a short description with a screenshot: both are
// named together, as before screenshots existed.
func requireReportFields(t *testing.T, app *fiber.App, want string) {
	t.Helper()
	body := `{"app":"skyapp","kind":"bug","description":"kısa","mediaIds":["` + uuid.NewString() + `"]}`
	resp := reportRequest(t, app, "POST", "member", body, "application/json", "", 400)
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var problem struct {
		Code   string          `json:"code"`
		Fields json.RawMessage `json:"fields"`
	}
	if err := json.Unmarshal(data, &problem); err != nil || problem.Code != "problem_report_invalid" || string(problem.Fields) != want {
		t.Fatalf("got %s, want fields %s", data, want)
	}
}

func problemCodeOf(t *testing.T, body []byte) string {
	t.Helper()
	var problem struct{ Code string }
	if err := json.Unmarshal(body, &problem); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return problem.Code
}

type reportUploadService struct {
	media.Service
	app, purpose string
	calls        int
	disabled     bool
	// delegate lets the wrapped service decide a purpose upload.
	delegate bool
	// fail is what a purpose upload answers.
	fail error
}

func (s *reportUploadService) ProblemReportImagesEnabled() bool { return !s.disabled }
func (*reportUploadService) ProblemReportImageStatus(context.Context, authz.Principal, uuid.UUID) (string, error) {
	return "", media.ErrNotFound
}

func (s *reportUploadService) Upload(context.Context, authz.Principal, string, string, []byte) (media.Media, error) {
	s.calls++
	s.purpose = media.PurposeLegacy
	return media.Media{ID: uuid.New()}, nil
}

func (s *reportUploadService) UploadForPurpose(ctx context.Context, p authz.Principal, purpose string, file media.UploadedFile) (media.Media, error) {
	s.calls++
	s.purpose, s.app = purpose, file.ProblemReportApp
	if s.delegate {
		return s.Service.UploadForPurpose(ctx, p, purpose, file)
	}
	if s.fail != nil {
		return media.Media{}, s.fail
	}
	return media.Media{ID: uuid.New()}, nil
}

func uploadReportImage(t *testing.T, app *fiber.App, purposes, apps []string, query string, status int, extraFiles ...string) {
	t.Helper()
	uploadReportImageBody(t, app, purposes, apps, query, status, extraFiles...)
}

func uploadReportImageBody(t *testing.T, app *fiber.App, purposes, apps []string, query string, status int, extraFiles ...string) []byte {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for _, name := range purposes {
		if err := form.WriteField("purpose", name); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range apps {
		if err := form.WriteField("app", name); err != nil {
			t.Fatal(err)
		}
	}
	for _, field := range extraFiles {
		if _, err := form.CreateFormFile(field, "metadata.txt"); err != nil {
			t.Fatal(err)
		}
	}
	part, err := form.CreateFormFile("file", "screenshot.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(part, "sample"); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/v1/media"+query, &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("Authorization", "Bearer member")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != status {
		t.Fatalf("got %d want %d: %s", resp.StatusCode, status, data)
	}
	return data
}

// Screenshots have a small daily budget of their own. An upload core failed
// to store is given back, and no other upload counts toward it.
func TestProblemReportImageUploadLimit(t *testing.T) {
	d, _ := reportImageDeps(t)
	uploads := d.Media.(*reportUploadService)
	app := httpx.New(d)
	screenshot := func(status int) []byte {
		t.Helper()
		return uploadReportImageBody(t, app, []string{media.PurposeProblemReportImage}, []string{"skyapp"}, "", status)
	}
	uploads.fail = errors.New("storage failed")
	screenshot(500)
	uploads.fail = nil
	most := media.ProblemReportImageLimits().Count
	for range most {
		screenshot(201)
	}
	var refused struct {
		Code       string `json:"code"`
		Limit      string `json:"limit"`
		MaxUploads int    `json:"maxUploads"`
		Window     int    `json:"uploadWindowSeconds"`
		Retry      int    `json:"retryAfterSeconds"`
	}
	calls := uploads.calls
	if err := json.Unmarshal(screenshot(429), &refused); err != nil || refused.Code != "media_rate_limited" || refused.Limit != "uploads" ||
		refused.MaxUploads != most || refused.Window != 86400 || refused.Retry < 1 || uploads.calls != calls {
		t.Fatalf("refusal %+v, %d calls: %v", refused, uploads.calls-calls, err)
	}
	uploadReportImage(t, app, []string{"cms_image"}, nil, "", 201)
}

func TestProblemReportImageUploadApp(t *testing.T) {
	d, _ := reportImageDeps(t)
	uploads := d.Media.(*reportUploadService)
	on := httpx.New(d)
	d.ProblemReportImages = nil
	off := httpx.New(d)
	upload := func(app *fiber.App, purposes, apps []string, status int) {
		t.Helper()
		uploadReportImage(t, app, purposes, apps, "?app=ignored", status)
	}
	// A screenshot never falls back to a legacy upload or another purpose:
	// not through the query string, a second or differently written
	// purpose field, nor a file part named like a field.
	for _, query := range []string{"?purpose=problem_report_image&app=skyapp", "?purpose=event_cover&purpose=problem_report_image", "?PURPOSE=problem_report_image",
		"?purpose=%20Problem_Report_Image%20"} {
		uploadReportImage(t, on, nil, nil, query, 400)
	}
	for _, field := range []string{"purpose", "Purpose", "app", "APP"} {
		uploadReportImage(t, on, nil, nil, "", 400, field)
	}
	upload(on, []string{"", " PROBLEM_REPORT_IMAGE "}, nil, 400)
	upload(on, []string{"event_cover", "Problem_Report_Image"}, nil, 400)
	if uploads.calls != 0 {
		t.Fatal("an ambiguous upload reached the service")
	}
	// Off, the handler reads the purpose as before: the first purpose
	// field, never the query string, and no app.
	uploadReportImage(t, off, nil, nil, "?purpose=problem_report_image", 201)
	if uploads.calls != 1 || uploads.purpose != media.PurposeLegacy {
		t.Fatal("off: the query string chose a purpose")
	}
	purpose := []string{media.PurposeProblemReportImage}
	app := []string{"skyapp"}
	upload(off, purpose, app, 201)
	if uploads.calls != 2 || uploads.purpose != purpose[0] || uploads.app != "" {
		t.Fatal("off: the handler treated the upload as a screenshot")
	}
	uploads.calls = 0
	for _, apps := range [][]string{nil, {""}, {" "}, {"skyapp", "skyapp"}} {
		upload(on, purpose, apps, 400)
	}
	upload(on, []string{"cms_image"}, app, 400)
	upload(on, []string{"cms_image", purpose[0]}, app, 400)
	upload(on, []string{"", purpose[0]}, app, 400)
	upload(on, nil, app, 400)
	if uploads.calls != 0 {
		t.Fatal("invalid screenshot reached service")
	}
	upload(on, purpose, app, 201)
	if uploads.calls != 1 || uploads.app != "skyapp" || uploads.purpose != purpose[0] {
		t.Fatal("wrong purpose or app")
	}
	upload(on, []string{"cms_image"}, nil, 201)
	if uploads.calls != 2 || uploads.app != "" || uploads.purpose != "cms_image" {
		t.Fatal("other upload changed")
	}
}

func TestProblemReportImagePartialSetup(t *testing.T) {
	reasons := map[string]string{
		"text only": "takes no screenshots", "no reader": "reader is not ready", "reader off": "reader is not ready",
		"nil reader": "reader is not ready", "nil media": "cannot take them", "unconfigured media": "switch off",
		"disabled media": "not ready", "typed nil media": "cannot take them",
	}
	if err := httpx.ProblemReportImageRoutes(func() httpx.Deps { d, _ := reportImageDeps(t); return d }()); err != nil {
		t.Fatalf("complete setup: %v", err)
	}
	for _, name := range []string{"text only", "no reader", "reader off", "nil reader", "nil media", "unconfigured media", "disabled media", "typed nil media"} {
		t.Run(name, func(t *testing.T) {
			d, s := reportImageDeps(t)
			switch name {
			case "text only":
				d.ProblemReports = problemreport.NewService(s, reportAppOwner{team: s.team})
			case "no reader":
				d.ProblemReportImages = nil
			case "reader off":
				d.ProblemReportImages = problemreport.NewTeamService(nil, nil)
			case "nil reader":
				d.ProblemReportImages = (*reportImageReader)(nil)
			case "nil media":
				d.Media = nil
			case "unconfigured media":
				d.Media = d.Media.(*reportUploadService).Service
			case "disabled media":
				d.Media.(*reportUploadService).disabled = true
			case "typed nil media":
				d.Media = (*reportUploadService)(nil)
			}
			app := httpx.New(d)
			// The reason core logs is the same decision.
			if err := httpx.ProblemReportImageRoutes(d); err == nil || !strings.Contains(err.Error(), reasons[name]) {
				t.Fatalf("logged reason %v, want %q", err, reasons[name])
			}
			id := uuid.NewString()
			base := "/v1/problem-reports/" + s.row.ID.String() + "/images/"
			imageRequest(t, app, "GET", "/v1/problem-reports/images/"+id+"/status", "member", "", 404)
			imageRequest(t, app, "POST", base+"links", "member", "", 404)
			imageRequest(t, app, "GET", base+id+"/content?token=x", "member", "", 404)
			// Without the whole flow the handler passes the purpose on as
			// before; the media service refuses it (its own tests).
			if uploads, ok := d.Media.(*reportUploadService); ok && uploads != nil {
				uploadReportImage(t, app, []string{media.PurposeProblemReportImage}, []string{"skyapp"}, "", 201)
				if uploads.app != "" {
					t.Fatal("partial setup handled a screenshot upload")
				}
			}
			reportRequest(t, app, "POST", "member", strings.Replace(reportBody, "[]", `["`+id+`"]`, 1), "application/json", "", 400)
			if s.reporter != uuid.Nil {
				t.Fatal("attached image without complete dependencies")
			}
			reportRequest(t, app, "POST", "member", reportBody, "application/json", "", 201)
		})
	}
}

// With the switch on but private Media or the scanner missing, the
// screenshot routes are absent and an upload is told the purpose cannot be
// used here (422), never that the person may not upload one.
func TestProblemReportImageUnavailableSetup(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		private    bool
	}{
		{"private media off", "private_media_disabled", false},
		{"no scanner", "purpose_not_available", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, s := reportImageDeps(t)
			d.ProblemReportImages = &reportImageReader{owner: s.member, report: s.row.ID}
			store := media.NewMemoryStore()
			policy := authz.DefaultPolicy()
			policy.ProblemReportImages = true
			dir := reportImageDirectory{reportAppOwner{team: s.team}}
			options := media.ServiceOptions{ProblemReportImages: true, ProblemReportPeople: dir, ProblemReportApps: dir}
			if tc.private {
				options.Private = &media.PrivateMedia{Storage: media.NewPrivateStorage(media.NewMemoryBlob(), struct{ media.KeyWrapper }{}),
					LinkKey: bytes.Repeat([]byte{4}, 32), LinkOrigin: "https://example.test", AccessLog: store}
			} else {
				options.Scans = struct{ media.ScanQueue }{}
			}
			d.Media = media.NewServiceWithOptions(store, media.NewMemoryBlob(), authz.NewAuthorizer(policy), "", options)
			app := httpx.New(d)
			want := media.ErrPrivateMediaDisabled
			if tc.private {
				want = media.ErrPurposeNeedsScanner
			}
			if err := httpx.ProblemReportImageRoutes(d); !errors.Is(err, want) {
				t.Fatalf("logged reason %v", err)
			}
			imageRequest(t, app, "GET", "/v1/problem-reports/images/"+uuid.NewString()+"/status", "member", "", 404)
			for _, apps := range [][]string{{"skyapp"}, nil} {
				got := uploadReportImageBody(t, app, []string{media.PurposeProblemReportImage}, apps, "", 422)
				if problemCodeOf(t, got) != tc.code {
					t.Fatalf("refused with %s", got)
				}
			}
			if all, _ := store.List(t.Context()); len(all) != 0 {
				t.Fatal("stored a screenshot")
			}
			reportRequest(t, app, "POST", "member", strings.Replace(reportBody, "[]", `["`+uuid.NewString()+`"]`, 1), "application/json", "", 400)
			reportRequest(t, app, "POST", "member", reportBody, "application/json", "", 201)
		})
	}
}

// Each scan state reads the person from Keycloak: a budget per person,
// which another person's polling does not use up.
func TestProblemReportImageStatusLimit(t *testing.T) {
	d, _ := reportImageDeps(t)
	app := httpx.New(d)
	path := "/v1/problem-reports/images/" + uuid.NewString() + "/status"
	for range handlers.ProblemReportImageStatusPerMinute {
		imageRequest(t, app, "GET", path, "member", "", 404)
	}
	body, headers := imageRequest(t, app, "GET", path, "member", "", 429)
	if problemCodeOf(t, []byte(body)) != "problem_report_image_status_rate_limited" || headers.Get("Retry-After") == "" ||
		!strings.Contains(body, `"retryAfterSeconds"`) {
		t.Fatalf("limit answer %s %v", body, headers)
	}
	imageRequest(t, app, "GET", path, "admin", "", 404)
}

type reportImageDirectory struct{ reportAppOwner }

func (reportImageDirectory) PrincipalFor(_ context.Context, id uuid.UUID) (authz.Principal, error) {
	return authz.Principal{ID: id.String()}, nil
}

// Only metadata is needed. Neither the scanner nor a key service is called.
func TestProblemReportImageStatus(t *testing.T) {
	d, s := reportImageDeps(t)
	store := media.NewMemoryStore()
	policy := authz.DefaultPolicy()
	policy.ProblemReportImages = true
	dir := reportImageDirectory{reportAppOwner{team: s.team}}
	d.Media = media.NewServiceWithOptions(store, media.NewMemoryBlob(), authz.NewAuthorizer(policy), "", media.ServiceOptions{
		ProblemReportImages: true, ProblemReportPeople: dir, ProblemReportApps: dir, Scans: struct{ media.ScanQueue }{},
		Private: &media.PrivateMedia{Storage: media.NewPrivateStorage(media.NewMemoryBlob(), struct{ media.KeyWrapper }{}),
			LinkKey: bytes.Repeat([]byte{4}, 32), LinkOrigin: "https://example.test", AccessLog: store},
	})
	app := httpx.New(d)
	expiry := time.Now().Add(time.Hour)
	m := media.Media{ID: uuid.New(), Name: "private.png", Purpose: media.PurposeProblemReportImage, UploadedBy: s.member,
		Type: "image/png", Kind: media.KindImage, Visibility: media.VisibilityPrivate, Encryption: &media.Encryption{}, ExpiresAt: &expiry, Status: media.StatusScanning}
	path := "/v1/problem-reports/images/" + m.ID.String() + "/status"
	check := func(who string, status int, want string) {
		t.Helper()
		if _, err := store.Create(t.Context(), m); err != nil {
			t.Fatal(err)
		}
		body, headers := imageRequest(t, app, "GET", path, who, "", status)
		if !strings.Contains(headers.Get("Cache-Control"), "no-store") || strings.Contains(body, m.Name) || strings.Contains(body, s.member.String()) {
			t.Fatal("private upload information exposed")
		}
		if status == 200 && body != `{"status":"`+want+`"}` {
			t.Fatal("unexpected status response", body)
		}
	}
	check("", 401, "")
	check("service", 403, "")
	check("admin", 404, "")
	check("member", 200, "scanning")
	m.Status, m.ScanResult = media.StatusPending, media.ScanClean
	check("member", 200, "ready")
	for _, who := range []string{"member", "admin", ""} {
		imageRequest(t, app, "GET", "/v1/media/"+m.ID.String(), who, "", 404)
	}
	m.Status, m.ExpiresAt = media.StatusAttached, nil
	check("member", 404, "")
	m.Status = media.StatusRejected
	check("member", 200, "failed")
	expired := time.Now().Add(-time.Hour)
	m.Status, m.ExpiresAt = media.StatusPending, &expired
	check("member", 404, "")
}
