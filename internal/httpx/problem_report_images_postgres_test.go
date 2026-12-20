package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/clamd"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/problemreport"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/transit"
	"github.com/skylab-kulubu/core-backend/internal/transit/transittest"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Synthetic screenshots on PostgreSQL behind the real routes: the media,
// report and directory services core runs, one media service for upload
// and reading, an in-memory OpenBao, an in-memory bucket and a scanner that
// reads the decrypted file and answers without any network.

const mobilab = "/UYELER/ARGE/MOBILAB"

type reportImageEnv struct {
	t          *testing.T
	pool       *pgxpool.Pool
	keys       *testauth.Bundle
	dir        *identity.Memory
	groups     map[string]identity.Group
	people     map[string]uuid.UUID
	tokens     map[string]string
	scans      *media.ScanWorker
	scanner    *verdictScanner
	mediaStore *media.PostgresStore
	app        *fiber.App
}

// verdictScanner reads the whole decrypted stream, as clamd would, and
// rejects it while reject is set.
type verdictScanner struct {
	reject  atomic.Bool
	scanned atomic.Int32
}

func (s *verdictScanner) Scan(_ context.Context, r io.Reader) (clamd.Result, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return clamd.Result{}, err
	}
	if _, _, err := image.DecodeConfig(bytes.NewReader(data)); err != nil {
		return clamd.Result{}, err
	}
	s.scanned.Add(1)
	if s.reject.Load() {
		return clamd.Result{Signature: "Synthetic.Test"}, nil
	}
	return clamd.Result{}, nil
}

func newReportImageEnv(t *testing.T) *reportImageEnv {
	t.Helper()
	ctx := context.Background()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	e := &reportImageEnv{t: t, pool: pool, keys: testauth.New(t), dir: identity.NewMemory(),
		groups: map[string]identity.Group{}, people: map[string]uuid.UUID{}, tokens: map[string]string{}}
	for _, path := range []string{"/ADMIN", "/YK", "/DK", "/UYELER", "/UYELER/ARGE", mobilab, mobilab + "/LIDERLER",
		mobilab + "/KOORDINATORLER", "/UYELER/ARGE/WEBLAB"} {
		g := identity.Group{ID: uuid.NewString(), Name: path[strings.LastIndex(path, "/")+1:], Path: path}
		e.groups[path] = g
		e.dir.PutGroup(g)
	}
	users := user.NewMemoryStore()
	postgresUsers := user.NewPostgresStore(pool)
	for name, path := range map[string]string{
		"reporter": "/UYELER", "other": "/UYELER", "leader": mobilab + "/LIDERLER",
		"coordinator": mobilab + "/KOORDINATORLER", "labMember": mobilab, "outsider": "/UYELER/ARGE/WEBLAB",
		"yk": "/YK", "dk": "/DK", "admin": "/ADMIN",
	} {
		id := uuid.New()
		e.people[name] = id
		person := user.User{ID: id, Email: strings.ToLower(name) + "@example.test", FirstName: name, LastName: "K", Username: "u-" + name}
		e.dir.PutUser(identity.Person{ID: id, Email: person.Email, FirstName: name, LastName: "K", Username: person.Username})
		for _, store := range []user.Store{users, postgresUsers} {
			if _, _, err := store.Upsert(ctx, person); err != nil {
				t.Fatal(err)
			}
		}
		if err := e.dir.AddMember(ctx, e.groups[path].ID, id); err != nil {
			t.Fatal(err)
		}
	}

	policy := authz.DefaultPolicy()
	policy.ProblemReportImages = true
	az := authz.NewAuthorizer(policy)
	delegation := identity.NewTeamDelegation(policy, e.dir, e.dir, identity.TeamDelegationOptions{})
	apps, err := identity.LoadProblemReportApps(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	deps := memoryDepsDecidedBy(e.dir, identity.Options{}, az)
	people := identity.NewServiceWithOptions(e.dir, users, az, identity.Options{})
	deps.Identity = people
	deps.Users = user.NewService(users)

	bao := transittest.NewServer(t)
	private := media.NewPrivateStorage(media.NewMemoryBlob(), transit.New(bao.Config()))
	e.mediaStore = media.NewPostgresStore(pool)
	e.scanner = &verdictScanner{}
	e.scans, err = media.NewScanWorker(media.ScanWorkerConfig{Store: e.mediaStore, Scanner: e.scanner, Private: private})
	if err != nil {
		t.Fatal(err)
	}
	mediaSvc := media.NewServiceWithOptions(e.mediaStore, media.NewMemoryBlob(), az, "", media.ServiceOptions{
		Scans: e.scans,
		Private: &media.PrivateMedia{Storage: private, LinkKey: bytes.Repeat([]byte{6}, 32),
			LinkOrigin: "https://api.example.test", AccessLog: e.mediaStore},
		ProblemReportImages: true, ProblemReportPeople: people, ProblemReportApps: apps,
	})
	// As cmd/core-backend wires it: one store, and the screenshots read
	// through the same media service that stores them.
	reports := problemreport.NewPostgresStore(pool)
	access := problemreport.NewAuthorizer(apps, people, delegation, policy)
	teams := problemreport.NewTeamServiceWithImages(reports, access, mediaSvc.(media.ProblemReportImages))
	deps.Media = mediaSvc
	deps.ProblemReports = problemreport.NewServiceWithImages(reports, apps)
	deps.ProblemReportTeams = teams
	deps.ProblemReportImages = teams
	deps.ParseToken = e.keys.Parse()
	e.app = httpx.New(deps)
	// Tokens are minted once: what changes later is the directory only.
	for name := range e.people {
		e.tokens[name] = e.token(name)
	}
	return e
}

func (e *reportImageEnv) token(name string) string {
	e.t.Helper()
	mine, err := e.dir.GroupsForUser(context.Background(), e.people[name])
	if err != nil {
		e.t.Fatal(err)
	}
	return e.keys.Token(e.t, jwt.MapClaims{
		"sub": e.people[name].String(), "email": name + "@example.test", "given_name": name, "family_name": "K",
		"groups": identity.GroupPaths(mine),
	})
}

type reportImageAnswer struct {
	status int
	header map[string]string
	body   []byte
}

func (e *reportImageEnv) do(as, method, target, contentType string, body io.Reader) reportImageAnswer {
	e.t.Helper()
	req := httptest.NewRequest(method, target, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if as != "" {
		req.Header.Set("Authorization", "Bearer "+e.tokens[as])
	}
	resp, err := e.app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	header := map[string]string{}
	for _, name := range []string{"Cache-Control", "Content-Type", "Content-Disposition", "Referrer-Policy"} {
		header[name] = resp.Header.Get(name)
	}
	return reportImageAnswer{status: resp.StatusCode, header: header, body: data}
}

func (e *reportImageEnv) want(what string, got reportImageAnswer, status int, code string) reportImageAnswer {
	e.t.Helper()
	if got.status != status || (code != "" && !bytes.Contains(got.body, []byte(`"code":"`+code+`"`))) {
		e.t.Fatalf("%s: %d %s, want %d %s", what, got.status, got.body, status, code)
	}
	return got
}

// upload sends a screenshot as the form fields, and extra as the query.
func (e *reportImageEnv) upload(as string, fields map[string]string, query string) reportImageAnswer {
	e.t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for name, value := range fields {
		if err := form.WriteField(name, value); err != nil {
			e.t.Fatal(err)
		}
	}
	part, err := form.CreateFormFile("file", "IMG_0042 at home.png")
	if err != nil {
		e.t.Fatal(err)
	}
	picture := image.NewRGBA(image.Rect(0, 0, 64, 48))
	for x := range 64 {
		for y := range 48 {
			picture.Set(x, y, color.RGBA{R: uint8(x * 4), G: uint8(y * 5), B: 120, A: 255})
		}
	}
	if err := png.Encode(part, picture); err != nil {
		e.t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		e.t.Fatal(err)
	}
	return e.do(as, fiber.MethodPost, "/v1/media"+query, form.FormDataContentType(), &body)
}

func (e *reportImageEnv) screenshot(as string) string {
	e.t.Helper()
	got := e.want(as+" uploads", e.upload(as, map[string]string{"purpose": media.PurposeProblemReportImage, "app": "skyapp"}, ""), 201, "")
	if !strings.Contains(got.header["Cache-Control"], "no-store") || strings.Contains(string(got.body), "IMG_0042") {
		e.e2eFail("upload answer kept the device file name or was cacheable", got)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(got.body, &created); err != nil || created.ID == "" {
		e.t.Fatalf("%s: %v", got.body, err)
	}
	return created.ID
}

func (e *reportImageEnv) e2eFail(what string, got reportImageAnswer) {
	e.t.Helper()
	e.t.Fatalf("%s: %d %v %s", what, got.status, got.header, got.body)
}

func (e *reportImageEnv) status(as, id string) reportImageAnswer {
	e.t.Helper()
	return e.do(as, fiber.MethodGet, "/v1/problem-reports/images/"+id+"/status", "", nil)
}

func (e *reportImageEnv) scan() {
	e.t.Helper()
	if _, err := e.scans.Pass(context.Background(), func(err error) { e.t.Errorf("scan: %v", err) }); err != nil {
		e.t.Fatal(err)
	}
}

func (e *reportImageEnv) report(as string, ids ...string) reportImageAnswer {
	e.t.Helper()
	list, err := json.Marshal(append([]string{}, ids...))
	if err != nil {
		e.t.Fatal(err)
	}
	body := `{"app":"skyapp","kind":"bug","description":"Etkinlikler sekmesi boş kalıyor.","mediaIds":` + string(list) + `}`
	return e.do(as, fiber.MethodPost, "/v1/problem-reports", fiber.MIMEApplicationJSON, strings.NewReader(body))
}

func (e *reportImageEnv) links(as, report string) reportImageAnswer {
	e.t.Helper()
	return e.do(as, fiber.MethodPost, "/v1/problem-reports/"+report+"/images/links", "", nil)
}

// link is the one path-and-query a reader gets for the report's screenshot.
func (e *reportImageEnv) link(as, report string) string {
	e.t.Helper()
	got := e.want(as+" asks for links", e.links(as, report), 201, "")
	var links []media.ReadLink
	if err := json.Unmarshal(got.body, &links); err != nil || len(links) != 1 {
		e.t.Fatalf("%s: %v", got.body, err)
	}
	path, ok := strings.CutPrefix(links[0].URL, "https://api.example.test")
	if !ok || !strings.HasPrefix(path, "/v1/problem-reports/"+report+"/images/") {
		e.t.Fatalf("unexpected link %s", links[0].URL)
	}
	return path
}

func (e *reportImageEnv) open(as, link string) reportImageAnswer {
	e.t.Helper()
	return e.do(as, fiber.MethodGet, link, "", nil)
}

func (e *reportImageEnv) wantImage(as, link string) {
	e.t.Helper()
	got := e.want(as+" opens the screenshot", e.open(as, link), 200, "")
	config, format, err := image.DecodeConfig(bytes.NewReader(got.body))
	if err != nil || format != "png" || config.Width != 64 || config.Height != 48 ||
		got.header["Content-Type"] != "image/png" || got.header["Content-Disposition"] != "attachment" ||
		!strings.Contains(got.header["Cache-Control"], "no-store") || got.header["Referrer-Policy"] != "no-referrer" {
		e.e2eFail("unexpected screenshot", got)
	}
}

func (e *reportImageEnv) patch(as, report, body string) reportImageAnswer {
	e.t.Helper()
	return e.want(as+" changes the report", e.do(as, fiber.MethodPatch, "/v1/problem-reports/"+report, fiber.MIMEApplicationJSON, strings.NewReader(body)), 200, "")
}

// revision is a report detail's updatedAt, exactly as sent.
func (e *reportImageEnv) revision(got reportImageAnswer) string {
	e.t.Helper()
	var detail struct {
		UpdatedAt string `json:"updatedAt"`
	}
	if err := json.Unmarshal(got.body, &detail); err != nil || detail.UpdatedAt == "" {
		e.t.Fatalf("%s: %v", got.body, err)
	}
	return detail.UpdatedAt
}

func (e *reportImageEnv) setAccess(scope string) {
	e.t.Helper()
	team := e.groups[mobilab]
	team.Attributes = map[string]string{identity.TeamAttrProblemReportAccess: scope}
	e.dir.PutGroup(team)
	e.groups[mobilab] = team
}

func (e *reportImageEnv) mediaCount() int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM media`).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// Upload, the scan's end, the report that takes the screenshot, and its
// reading by every reader the report allows, each in the report's order.
// Nobody else learns of another person's upload.
func TestPostgresProblemReportImageFlow(t *testing.T) {
	e := newReportImageEnv(t)
	mine := e.screenshot("reporter")
	e.want("scanning", e.status("reporter", mine), 200, "")
	if got := e.status("reporter", mine); string(got.body) != `{"status":"scanning"}` {
		e.e2eFail("status while scanning", got)
	}
	for _, other := range []string{"other", "admin", "leader", "dk"} {
		e.want(other+" reads someone's upload status", e.status(other, mine), 404, "")
		e.want(other+" reads the upload", e.do(other, fiber.MethodGet, "/v1/media/"+mine, "", nil), 404, "")
	}
	e.want("the reporter reads the upload through media", e.do("reporter", fiber.MethodGet, "/v1/media/"+mine, "", nil), 404, "")
	e.want("an admin asks for a general read link", e.do("admin", fiber.MethodPost, "/v1/media/"+mine+"/links", "", nil), 404, "")
	e.want("a report with a screenshot still scanning", e.report("reporter", mine), 400, "problem_report_invalid")

	e.scan()
	if got := e.status("reporter", mine); got.status != 200 || string(got.body) != `{"status":"ready"}` {
		e.e2eFail("status once clean", got)
	}
	theirs := e.screenshot("other")
	e.scan()
	e.want("someone else's upload", e.report("reporter", theirs), 400, "problem_report_invalid")
	e.want("someone else's upload beside one's own", e.report("reporter", mine, theirs), 400, "problem_report_invalid")
	e.want("an unknown id", e.report("reporter", uuid.NewString()), 400, "problem_report_invalid")

	created := e.want("the report", e.report("reporter", mine), 201, "")
	if strings.Contains(string(created.body), mine) {
		e.e2eFail("the receipt names the screenshot", created)
	}
	var receipt struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.body, &receipt); err != nil {
		t.Fatal(err)
	}
	report := receipt.ID
	e.want("status once in a report", e.status("reporter", mine), 404, "")
	e.want("a second report with the same screenshot", e.report("reporter", mine), 400, "problem_report_invalid")

	// Every reader the report allows, each with a link of their own.
	for _, reader := range []string{"reporter", "leader", "coordinator", "yk", "admin", "dk"} {
		e.wantImage(reader, e.link(reader, report))
	}
	for _, stranger := range []string{"other", "outsider", "labMember"} {
		e.want(stranger+" asks for links", e.links(stranger, report), 403, "problem_report_forbidden")
	}
	// A link is the person's own: not another reader's, nor a stranger's.
	leaders := e.link("leader", report)
	e.want("the reporter opens the leader's link", e.open("reporter", leaders), 403, "media_link_invalid")
	e.want("a stranger opens the leader's link", e.open("other", leaders), 403, "problem_report_forbidden")
	e.want("without a session", e.open("", leaders), 401, "")
	// The report's link never opens through the general Media route.
	_, query, _ := strings.Cut(leaders, "?")
	e.want("the general content route", e.do("", fiber.MethodGet, "/v1/media/"+mine+"/content?"+query, "", nil), 404, "")
	// Another person's report without screenshots answers an empty list.
	plain := e.want("a report without screenshots", e.report("other"), 201, "")
	var other struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(plain.body, &other); err != nil {
		t.Fatal(err)
	}
	if got := e.want("its links", e.links("other", other.ID), 201, ""); string(got.body) != "[]" {
		e.e2eFail("links of a report without screenshots", got)
	}
	// Answering, closing and reopening work the same with and without
	// screenshots, and leave the screenshots where they were.
	for _, id := range []string{report, other.ID} {
		revision := e.revision(e.want("the leader reads the report", e.do("leader", fiber.MethodGet, "/v1/problem-reports/"+id, "", nil), 200, ""))
		revision = e.revision(e.patch("leader", id, `{"updatedAt":"`+revision+`","status":"closed","answer":"Düzeltildi, teşekkürler."}`))
		e.patch("leader", id, `{"updatedAt":"`+revision+`","status":"open"}`)
	}
	e.wantImage("reporter", e.link("reporter", report))
	if e.scanner.scanned.Load() != 2 {
		t.Fatalf("scanned %d files", e.scanner.scanned.Load())
	}
}

// Access follows the team setting and the membership on every request:
// a link that has not expired stops working once either changes.
func TestPostgresProblemReportImageAccessFollowsTheTeam(t *testing.T) {
	e := newReportImageEnv(t)
	mine := e.screenshot("reporter")
	e.scan()
	created := e.want("the report", e.report("reporter", mine), 201, "")
	var receipt struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.body, &receipt); err != nil {
		t.Fatal(err)
	}
	report := receipt.ID

	e.want("a team member while only leaders read", e.links("labMember", report), 403, "problem_report_forbidden")
	e.setAccess("members")
	members := e.link("labMember", report)
	e.wantImage("labMember", members)
	e.setAccess("leaders")
	e.want("the member's unexpired link after the setting returns", e.open("labMember", members), 403, "problem_report_forbidden")
	e.want("the member asks again", e.links("labMember", report), 403, "problem_report_forbidden")

	leaders := e.link("leader", report)
	e.wantImage("leader", leaders)
	if err := e.dir.RemoveMember(context.Background(), e.groups[mobilab+"/LIDERLER"].ID, e.people["leader"]); err != nil {
		t.Fatal(err)
	}
	e.want("the former leader's unexpired link", e.open("leader", leaders), 403, "problem_report_forbidden")
	e.want("the former leader asks again", e.links("leader", report), 403, "problem_report_forbidden")
	// The reporter keeps their own report's screenshots throughout.
	e.wantImage("reporter", e.link("reporter", report))
}

// A screenshot purpose never falls back to a public upload, whichever
// way it is written; a rejected scan is told only to the uploader.
func TestPostgresProblemReportImageUploadNeverGoesPublic(t *testing.T) {
	e := newReportImageEnv(t)
	before := e.mediaCount()
	for _, tc := range []struct {
		fields map[string]string
		query  string
	}{
		{nil, "?purpose=problem_report_image&app=skyapp"},
		{map[string]string{"app": "skyapp"}, "?purpose=problem_report_image"},
		{map[string]string{"purpose": "event_cover"}, "?purpose=problem_report_image"},
		{map[string]string{"purpose": "Problem_Report_Image", "app": "skyapp"}, ""},
		{map[string]string{"purpose": media.PurposeProblemReportImage}, ""},
		{map[string]string{"Purpose": media.PurposeProblemReportImage, "app": "skyapp"}, ""},
	} {
		e.want("an ambiguous screenshot upload", e.upload("reporter", tc.fields, tc.query), 400, "")
	}
	if e.mediaCount() != before {
		t.Fatal("an ambiguous upload stored a file")
	}
	var public int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM media WHERE visibility='public'`).Scan(&public); err != nil || public != 0 {
		t.Fatalf("public media %d: %v", public, err)
	}

	e.scanner.reject.Store(true)
	rejected := e.screenshot("reporter")
	e.scan()
	if got := e.status("reporter", rejected); got.status != 200 || string(got.body) != `{"status":"failed"}` {
		e.e2eFail("status after a rejected scan", got)
	}
	e.want("someone else asks", e.status("other", rejected), 404, "")
	e.want("a report with a rejected screenshot", e.report("reporter", rejected), 400, "problem_report_invalid")
}

// Deleting a report, as its retention or the reporter's account erasure
// does, ends every link to its screenshots even before they expire, and
// sends the screenshots to the expiry sweep at once.
func TestPostgresProblemReportImageLinksEndWithTheReport(t *testing.T) {
	e := newReportImageEnv(t)
	mine := e.screenshot("reporter")
	e.scan()
	created := e.want("the report", e.report("reporter", mine), 201, "")
	var receipt struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.body, &receipt); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{}
	for _, reader := range []string{"reporter", "leader", "admin"} {
		links[reader] = e.link(reader, receipt.ID)
	}
	if _, err := e.pool.Exec(context.Background(), `DELETE FROM problem_reports WHERE id=$1`, receipt.ID); err != nil {
		t.Fatal(err)
	}
	for reader, link := range links {
		e.want(reader+"'s unexpired link after the deletion", e.open(reader, link), 404, "problem_report_not_found")
		e.want(reader+" asks for links again", e.links(reader, receipt.ID), 404, "problem_report_not_found")
	}
	var swept bool
	if err := e.pool.QueryRow(context.Background(), `SELECT status='detached' AND expires_at<=now()
 AND NOT EXISTS (SELECT 1 FROM media_attachments WHERE media_id=$1) FROM media WHERE id=$1`, mine).Scan(&swept); err != nil || !swept {
		t.Fatalf("the screenshot outlived its report: %v", err)
	}
}
