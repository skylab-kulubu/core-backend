package httpx_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/clamd"
	"github.com/skylab-kulubu/core-backend/internal/clamd/clamdtest"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/media/s3test"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/shorturl"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/teamcode"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// newsGroups is a realm with AIRLAB (its Leaders and coordinators, the
// Sub-teams CV with its Leaders and SECURE, a protected one), WEBLAB and
// the Privileged roots.
var newsGroups = []identity.Group{
	{Name: "UYELER", Path: "/UYELER"},
	{Name: "ARGE", Path: "/UYELER/ARGE"},
	{Name: "AIRLAB", Path: "/UYELER/ARGE/AIRLAB", Attributes: map[string]string{"display_name_tr": "Yapay Zekâ"}},
	{Name: "LIDERLER", Path: "/UYELER/ARGE/AIRLAB/LIDERLER"},
	{Name: "KOORDINATORLER", Path: "/UYELER/ARGE/AIRLAB/KOORDINATORLER"},
	{Name: "CV", Path: "/UYELER/ARGE/AIRLAB/CV"},
	{Name: "LIDERLER", Path: "/UYELER/ARGE/AIRLAB/CV/LIDERLER"},
	{Name: "SECURE", Path: "/UYELER/ARGE/AIRLAB/SECURE"},
	{Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB"},
	{Name: "LIDERLER", Path: "/UYELER/ARGE/WEBLAB/LIDERLER"},
	{Name: "YK", Path: "/UYELER/YK"},
	{Name: "DK", Path: "/UYELER/DK"},
	{Name: "ADMIN", Path: "/ADMIN"},
}

const (
	newsAirlab = "/UYELER/ARGE/AIRLAB"
	newsCV     = "/UYELER/ARGE/AIRLAB/CV"
)

var newsNow = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

type newsEnv struct {
	t          *testing.T
	app        *fiber.App
	keys       *testauth.Bundle
	dir        *identity.Memory
	ids        map[string]string
	people     map[string]uuid.UUID
	pool       *pgxpool.Pool
	delegation *identity.TeamDelegation
	audit      *teamaudit.Memory
	published  uuid.UUID
	draftEvent uuid.UUID
	season     uuid.UUID
	clock      sync.Mutex
	ticks      int
	// shift moves the clock ahead (the workflow's scheduler).
	shift time.Duration
	// outbox records the publisher's jobs.
	outbox newsOutbox
	// down makes the News decisions' Keycloak reads fail.
	down atomic.Bool
	// hangs: Keycloak does not answer a read of a Team.
	hangs atomic.Bool
	// mediaStore, r2 and scans are core's Media on the env's database, a
	// fake S3 and a fake clamd: News images and files.
	mediaStore *media.PostgresStore
	r2         *media.R2
	scans      *media.ScanWorker
	// inscribed is the publisher's: nil, no publisher.
	inscribed news.Inscribed
	// hooks are the sites the next service made tells about a change.
	hooks map[string]news.RevalidateHook
	// logf takes the lines of the next service made (nil: t.Logf).
	logf func(string, ...any)
	// notify is the SkyNotify of the News e-mails; mailOff, the next service made
	// sends none.
	notify  *newsNotify
	mailOff bool
	// pub is the core whose publisher passes the tests run (publish).
	pub *news.Service
}

// newsCDN is the env's public Media base.
const newsCDN = "https://cdn.example.test"

// newsDirectory is the delegation's reads, failing while down and, a Team's,
// waiting for the caller to give up while hangs.
type newsDirectory struct {
	*identity.TeamDelegation
	down, hangs *atomic.Bool
}

var errKeycloakDown = errors.New("keycloak: connection refused")

func (d newsDirectory) WorkspaceGroup(ctx context.Context, id string) (identity.WorkspaceGroup, error) {
	if d.down.Load() {
		return identity.WorkspaceGroup{}, errKeycloakDown
	}
	if d.hangs.Load() {
		select {
		case <-ctx.Done():
			return identity.WorkspaceGroup{}, ctx.Err()
		case <-time.After(time.Minute):
			return identity.WorkspaceGroup{}, errKeycloakDown
		}
	}
	return d.TeamDelegation.WorkspaceGroup(ctx, id)
}

func (d newsDirectory) WorkspaceMemberships(ctx context.Context, userID uuid.UUID) ([]identity.Group, error) {
	if d.down.Load() {
		return nil, errKeycloakDown
	}
	return d.TeamDelegation.WorkspaceMemberships(ctx, userID)
}

func (d newsDirectory) TeamWithCode(ctx context.Context, code string) (string, error) {
	if d.down.Load() {
		return "", errKeycloakDown
	}
	return d.TeamDelegation.TeamWithCode(ctx, code)
}

// now moves a second on each read, so that the lists' order (the latest
// change first) is the order of the writes.
func (e *newsEnv) now() time.Time {
	e.clock.Lock()
	defer e.clock.Unlock()
	e.ticks++
	return newsNow.Add(e.shift + time.Duration(e.ticks)*time.Second)
}

func newNewsEnv(t *testing.T, mode news.Mode) *newsEnv {
	t.Helper()
	return newNewsEnvWith(t, mode, nil)
}

// newNewsEnvWith is newNewsEnv whose service publishes to inscribed.
func newNewsEnvWith(t *testing.T, mode news.Mode, inscribed news.Inscribed) *newsEnv {
	t.Helper()
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	e := &newsEnv{t: t, keys: testauth.New(t), dir: identity.NewMemory(), ids: map[string]string{}, people: map[string]uuid.UUID{},
		pool: pool, audit: teamaudit.NewMemory(), published: uuid.New(), draftEvent: uuid.New(), season: uuid.New(),
		inscribed: inscribed, notify: newNewsNotify()}
	for _, sql := range []string{
		`INSERT INTO seasons (id, name, start_date, end_date, active) VALUES ('` + e.season.String() + `', '2026-2027', '2026-09-01', '2027-06-30', true)`,
		`INSERT INTO events (id, name, location, owner_team, status) VALUES ('` + e.published.String() + `', 'Hack', 'YTÜ', 'AIRLAB', 'published')`,
		`INSERT INTO events (id, name, location, owner_team, status) VALUES ('` + e.draftEvent.String() + `', 'Taslak', 'YTÜ', 'AIRLAB', 'draft')`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	for _, g := range newsGroups {
		g.ID = uuid.NewString()
		e.ids[g.Path] = g.ID
		e.dir.PutGroup(g)
	}
	// Postgres: a Media's uploader is an account row.
	users := user.NewPostgresStore(pool)
	for name, paths := range map[string][]string{
		"leader":    {newsAirlab + "/LIDERLER"},
		"coord":     {newsAirlab + "/KOORDINATORLER"},
		"member":    {newsAirlab},
		"cvLeader":  {newsCV + "/LIDERLER"},
		"cvMember":  {newsCV},
		"webLeader": {"/UYELER/ARGE/WEBLAB/LIDERLER"},
		"outsider":  {"/UYELER/ARGE/WEBLAB"},
		"yk":        {"/UYELER/YK"},
		// DK's member who leads AIRLAB writes its News as its Leader
		// (ADR-0077); dkOnly is DK alone and writes nothing.
		"dk":     {"/UYELER/DK", newsAirlab + "/LIDERLER"},
		"dkOnly": {"/UYELER/DK"},
		"admin":  {"/ADMIN"},
	} {
		id := uuid.New()
		e.people[name] = id
		e.dir.PutUser(identity.Person{ID: id, Email: strings.ToLower(name) + "@example.test", FirstName: name, LastName: "K", Username: "u-" + name})
		if _, _, err := users.Upsert(ctx, user.User{ID: id, Email: strings.ToLower(name) + "@example.test", FirstName: name, LastName: "K", Username: "u-" + name}); err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			if err := e.dir.AddMember(ctx, e.ids[path], id); err != nil {
				t.Fatal(err)
			}
		}
	}
	// YK maps core's roles (the protection canary); SECURE maps one: a
	// protected Group, Privileged's alone.
	if err := e.dir.SetGroupClientRoles(ctx, e.ids["/UYELER/YK"], []identity.ClientRole{{ClientID: "core", Role: authz.RoleGroupsManage}}); err != nil {
		t.Fatal(err)
	}
	if err := e.dir.SetGroupClientRoles(ctx, e.ids[newsAirlab+"/SECURE"], []identity.ClientRole{{ClientID: "core", Role: authz.RoleEventManage}}); err != nil {
		t.Fatal(err)
	}
	policy := authz.DefaultPolicy()
	policy.TeamDelegation = true
	az := authz.NewAuthorizer(policy)
	e.delegation = identity.NewTeamDelegation(policy, e.dir, e.dir, identity.TeamDelegationOptions{})
	surfaces, err := news.LoadSurfaces()
	if err != nil {
		t.Fatal(err)
	}
	e.mediaStore = media.NewPostgresStore(pool)
	e.r2 = media.NewR2(media.R2Config{Endpoint: s3test.New(t).URL, AccessKey: "access", SecretKey: "secret", Bucket: "media"})
	e.scans, err = media.NewScanWorker(media.ScanWorkerConfig{Store: e.mediaStore, Scanner: clamd.New(clamdtest.New(t).Addr()), Public: e.r2})
	if err != nil {
		t.Fatal(err)
	}
	store := news.NewPostgresStore(pool)
	links := shorturl.NewService(shorturl.NewPostgresStore(pool).WithHitBudget(time.Minute), az, shorturl.WithNewsPages(news.Pages{Store: store, Surfaces: surfaces}))
	svc, err := news.NewService(news.Options{Mode: mode, ShortLinks: links, Store: store, Dir: newsDirectory{e.delegation, &e.down, &e.hangs}, Authz: az,
		Events: event.NewPostgresStore(pool), Seasons: season.NewPostgresStore(pool), Surfaces: surfaces,
		Media:  news.MediaLookup{Media: e.mediaStore, Linked: store, Addresses: media.Addresses{Base: newsCDN}},
		Outbox: &e.outbox, Inscribed: inscribed, Names: news.AccountNames{Accounts: users}, Logf: t.Logf, Now: e.now})
	if err != nil {
		t.Fatal(err)
	}
	svc.SendMailWith(e.mail())
	options := identity.Options{TeamCodes: teamcode.NewMemoryLedger(), TeamAudit: e.audit, Delegation: e.delegation,
		NewsWorkflow: mode == news.ModeOn}
	deps := memoryDepsDecidedBy(e.dir, options, az)
	deps.Users = user.NewService(users)
	deps.Identity = identity.NewServiceWithOptions(identity.AuditedDirectory(e.dir, e.audit, nil), users, az, options)
	deps.ParseToken = e.keys.Parse()
	deps.ManagedTeams = e.delegation
	deps.News = svc
	deps.URLs = links
	deps.Media = media.NewServiceWithOptions(e.mediaStore, e.r2, az, newsCDN, media.ServiceOptions{
		ServiceProducts: deps.ServiceClients.Products(),
		Direct: media.DirectUploadConfig{Storage: e.r2, Limiter: media.NewDirectUploadLimiter(media.DefaultDirectUploadLimits(), time.Now),
			Purposes: []string{media.PurposeNewsFile}},
		Scans:       e.scans,
		NewsAuthors: svc,
	})
	e.app = httpx.New(deps)
	return e
}

func (e *newsEnv) token(name string) string {
	e.t.Helper()
	switch name {
	case "":
		return ""
	case "service":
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

type newsResponse struct {
	rawResponse
	etag string
}

func (e *newsEnv) sendToken(token, method, path, body string, headers map[string]string) newsResponse {
	e.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := e.app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return newsResponse{rawResponse: rawResponse{status: resp.StatusCode, body: raw}, etag: resp.Header.Get(fiber.HeaderETag)}
}

func (e *newsEnv) send(as, method, path, body string) newsResponse {
	e.t.Helper()
	return e.sendToken(e.token(as), method, path, body, nil)
}

func (e *newsEnv) create(as, team, body string) newsResponse {
	e.t.Helper()
	owner := ""
	if team != "" {
		owner = `"ownerTeamId":"` + e.ids[team] + `",`
	}
	return e.send(as, fiber.MethodPost, "/v1/news", `{`+owner+strings.TrimPrefix(body, "{"))
}

func (e *newsEnv) mustCreate(as, team, body string) (string, newsResponse) {
	e.t.Helper()
	r := e.create(as, team, body)
	if r.status != fiber.StatusCreated {
		e.t.Fatalf("%s creates for %s: %d %s", as, team, r.status, r.body)
	}
	return newsDoc(e.t, r)["id"].(string), r
}

func (e *newsEnv) patch(as, id, etag, body string) newsResponse {
	e.t.Helper()
	headers := map[string]string{"Content-Type": "application/merge-patch+json"}
	if etag != "" {
		headers["If-Match"] = etag
	}
	return e.sendToken(e.token(as), fiber.MethodPatch, "/v1/news/"+id+"/draft", body, headers)
}

func (e *newsEnv) setting(as, path, body string) newsResponse {
	e.t.Helper()
	return e.send(as, fiber.MethodPut, "/v1/groups/"+e.ids[path]+"/settings", body)
}

func newsDoc(t *testing.T, r newsResponse) map[string]any {
	t.Helper()
	out := map[string]any{}
	if err := json.Unmarshal(r.body, &out); err != nil {
		t.Fatalf("%s: %v", r.body, err)
	}
	return out
}

func draftOf(t *testing.T, r newsResponse) map[string]any {
	t.Helper()
	d, ok := newsDoc(t, r)["draft"].(map[string]any)
	if !ok {
		t.Fatalf("no draft in %s", r.body)
	}
	return d
}

const haber = `{"kind":"haber","title":"Çağrı Şenliği başlıyor"}`

// NEWS_WORKFLOW off (the default) serves none of the routes and the
// capabilities say off.
func TestNewsOffServesNothing(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOff)
	for _, r := range []struct{ method, path string }{
		{fiber.MethodPost, "/v1/news"}, {fiber.MethodGet, "/v1/news"}, {fiber.MethodGet, "/v1/news/" + uuid.NewString()},
		{fiber.MethodPatch, "/v1/news/" + uuid.NewString() + "/draft"}, {fiber.MethodPost, "/v1/news/" + uuid.NewString() + "/trash"},
		{fiber.MethodGet, "/v1/news/" + uuid.NewString() + "/preview"},
	} {
		wantStatus(t, "yk "+r.method+" "+r.path, e.send("yk", r.method, r.path, haber).rawResponse, fiber.StatusNotFound, "")
	}
	caps := newsDoc(t, e.send("leader", fiber.MethodGet, "/v1/users/me/capabilities", ""))
	if n := caps["news"].(map[string]any); n["mode"] != "off" || len(n["writableTeams"].([]any)) != 0 {
		t.Errorf("capabilities %v", n)
	}
	// The Team setting is neither taken nor answered while the switch is
	// off, as the workspace's settings.
	wantStatus(t, "the setting alone", e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"members"}`).rawResponse, 400, "")
	got := e.setting("leader", newsAirlab, `{"competitionManagers":"leaders","newsMemberAuthoring":"members"}`)
	if got.status != 200 || string(got.body) != `{"competitionManagers":"leaders"}` {
		t.Errorf("off: %d %s", got.status, got.body)
	}
	if g, _ := e.dir.GetGroup(context.Background(), e.ids[newsAirlab]); g.Attributes[identity.TeamAttrNewsMemberAuthoring] != "" {
		t.Errorf("written while off: %v", g.Attributes)
	}
}

// Who writes and who reads (spec §6.1, ADR 0099): the owner Team's
// Leaders and coordinators, a Leader of a Team above, news:manage (YK,
// ADMIN); not a member while the Team keeps it to its Leaders, not a
// Sub-team's Leader on the Team above, not another Team's Leader, never
// DK (who reads everything), never a service account, never without
// signing in. Another Team's News is 404 to its outsiders.
func TestNewsAuthorizationMatrix(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	for _, c := range []struct {
		as, team string
		status   int
		code     string
	}{
		{"leader", newsAirlab, 201, ""}, {"coord", newsAirlab, 201, ""}, {"yk", newsAirlab, 201, ""}, {"admin", newsAirlab, 201, ""},
		{"member", newsAirlab, 403, news.CodeMemberAuthoringOff}, {"cvMember", newsAirlab, 403, news.CodeMemberAuthoringOff},
		// A Sub-team's Leader is a member of the Team above.
		{"cvLeader", newsAirlab, 403, news.CodeMemberAuthoringOff}, {"webLeader", newsAirlab, 403, news.CodeNotWritable},
		{"outsider", newsAirlab, 403, news.CodeNotWritable}, {"dk", newsAirlab, 201, ""},
		{"dkOnly", newsAirlab, 403, news.CodeNotWritable},
		{"service", newsAirlab, 403, news.CodeNotWritable}, {"", newsAirlab, 401, ""},
		{"cvLeader", newsCV, 201, ""}, {"leader", newsCV, 201, ""}, {"cvMember", newsCV, 403, news.CodeMemberAuthoringOff},
		{"member", newsCV, 403, news.CodeNotWritable},
		{"yk", "", 201, ""}, {"admin", "", 201, ""}, {"leader", "", 403, news.CodeNotWritable}, {"dk", "", 403, news.CodeNotWritable},
		{"dkOnly", "", 403, news.CodeNotWritable},
		// A protected Sub-team's Leaders above lead it no more (Manages); YK
		// writes its News.
		{"leader", newsAirlab + "/SECURE", 403, news.CodeNotWritable}, {"yk", newsAirlab + "/SECURE", 201, ""},
	} {
		wantStatus(t, c.as+" creates for "+c.team, e.create(c.as, c.team, haber).rawResponse, c.status, c.code)
	}
	wantStatus(t, "a Group that is no Team", e.create("yk", newsAirlab+"/LIDERLER", haber).rawResponse, 422, news.CodeTeamInvalid)

	id, created := e.mustCreate("leader", newsAirlab, haber)
	path := "/v1/news/" + id
	for _, c := range []struct {
		as     string
		status int
	}{
		{"leader", 200}, {"coord", 200}, {"yk", 200}, {"admin", 200}, {"dk", 200}, {"dkOnly", 200},
		{"member", 404}, {"cvLeader", 404}, {"cvMember", 404}, {"webLeader", 404}, {"outsider", 404}, {"service", 404}, {"", 401},
	} {
		wantStatus(t, c.as+" reads", e.send(c.as, fiber.MethodGet, path, "").rawResponse, c.status, "")
		wantStatus(t, c.as+" previews", e.send(c.as, fiber.MethodGet, path+"/preview", "").rawResponse, c.status, "")
	}
	for _, c := range []struct {
		as     string
		status int
		code   string
	}{
		{"coord", 200, ""}, {"dk", 200, ""}, {"dkOnly", 403, news.CodeNotWritable}, {"webLeader", 404, ""}, {"member", 404, ""},
		{"cvLeader", 404, ""},
		{"service", 404, ""},
	} {
		current := e.send("leader", fiber.MethodGet, path, "").etag
		wantStatus(t, c.as+" edits", e.patch(c.as, id, current, `{"summary":"`+c.as+`"}`).rawResponse, c.status, c.code)
	}
	wantStatus(t, "another Team's Leader trashes", e.send("webLeader", fiber.MethodPost, path+"/trash", "").rawResponse, 404, "")
	wantStatus(t, "DK alone trashes", e.send("dkOnly", fiber.MethodPost, path+"/trash", "").rawResponse, 403, news.CodeNotWritable)
	_ = created

	// A Sub-team's News: its Leader and the Leader above read and write it.
	// The audit row names the Team whose Leader group grants the write.
	above, _ := e.mustCreate("leader", newsCV, haber)
	if ev := newsEventsOf(t, e.pool, above); len(ev) != 1 || ev[0].basis != news.BasisLeader || ev[0].via != e.ids[newsAirlab] ||
		ev[0].owner != e.ids[newsCV] {
		t.Errorf("the Leader above's row %+v", ev)
	}
	cv, _ := e.mustCreate("cvLeader", newsCV, haber)
	if ev := newsEventsOf(t, e.pool, cv); len(ev) != 1 || ev[0].via != e.ids[newsCV] {
		t.Errorf("CV's Leader's row %+v", ev)
	}
	for _, as := range []string{"cvLeader", "leader", "yk"} {
		current := e.send(as, fiber.MethodGet, "/v1/news/"+cv, "")
		wantStatus(t, as+" reads CV's", current.rawResponse, 200, "")
		wantStatus(t, as+" edits CV's", e.patch(as, cv, current.etag, `{"summary":"x"}`).rawResponse, 200, "")
	}
	wantStatus(t, "an AIRLAB member reads CV's", e.send("member", fiber.MethodGet, "/v1/news/"+cv, "").rawResponse, 404, "")

	// The club's News: news:manage alone writes it; DK reads it.
	club, _ := e.mustCreate("yk", "", haber)
	wantStatus(t, "a Leader reads the club's", e.send("leader", fiber.MethodGet, "/v1/news/"+club, "").rawResponse, 404, "")
	wantStatus(t, "DK reads the club's", e.send("dk", fiber.MethodGet, "/v1/news/"+club, "").rawResponse, 200, "")
	wantStatus(t, "a bad id", e.send("yk", fiber.MethodGet, "/v1/news/not-an-id", "").rawResponse, 400, "invalid_id")
}

// "Haber yazabilenler" (ADR 0099, an exception to ADR-0065): the
// Team's Leader and a Leader above open it to the members and close it, a
// member may not, a protected Group is Privileged's; each change is a
// group.attributes row. Open, a member writes and edits their own drafts
// only; the Team above's setting does not open a Sub-team; closed again, a
// member still reads their draft and edits it no more. A value core does
// not know is leaders.
func TestNewsMemberAuthoringSetting(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	before := len(e.audit.Rows())
	got := e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"members"}`)
	wantStatus(t, "the Leader opens it", got.rawResponse, 200, "")
	if doc := newsDoc(t, got); doc["newsMemberAuthoring"] != "members" {
		t.Errorf("answer %s", got.body)
	}
	rows := e.audit.Rows()[before:]
	if len(rows) != 1 || rows[0].Action != teamaudit.ActionGroupAttributes || rows[0].Outcome != teamaudit.OutcomeOK ||
		rows[0].After == nil || rows[0].After.Attributes[identity.TeamAttrNewsMemberAuthoring] != "members" ||
		rows[0].Actor.Basis != teamaudit.BasisLeader {
		t.Errorf("rows %+v", rows)
	}
	for _, as := range []string{"member", "cvLeader", "webLeader"} {
		wantStatus(t, as+" sets it", e.setting(as, newsAirlab, `{"newsMemberAuthoring":"leaders"}`).rawResponse, 403, "")
	}
	wantStatus(t, "a Leader above on a Sub-team", e.setting("leader", newsCV, `{"newsMemberAuthoring":"leaders"}`).rawResponse, 200, "")
	wantStatus(t, "a protected Group's Leader above", e.setting("leader", newsAirlab+"/SECURE", `{"newsMemberAuthoring":"members"}`).rawResponse,
		403, authz.RefusalProtectedGroup)
	wantStatus(t, "YK on a protected Group", e.setting("yk", newsAirlab+"/SECURE", `{"newsMemberAuthoring":"members"}`).rawResponse, 200, "")
	wantStatus(t, "an unknown value", e.setting("yk", newsAirlab, `{"newsMemberAuthoring":"everyone"}`).rawResponse, 400, "")

	mine, created := e.mustCreate("member", newsAirlab, haber)
	if ev := newsEventsOf(t, e.pool, mine); len(ev) != 1 || ev[0].kind != "created" || ev[0].basis != news.BasisMember ||
		ev[0].via != e.ids[newsAirlab] || ev[0].actor != e.people["member"].String() || ev[0].owner != e.ids[newsAirlab] {
		t.Errorf("audit %+v", ev)
	}
	wantStatus(t, "a member edits their own", e.patch("member", mine, created.etag, `{"summary":"benim"}`).rawResponse, 200, "")
	wantStatus(t, "a CV member writes for AIRLAB", e.create("cvMember", newsAirlab, haber).rawResponse, 201, "")
	wantStatus(t, "the Team above's setting opens no Sub-team", e.create("cvMember", newsCV, haber).rawResponse, 403, news.CodeMemberAuthoringOff)
	theirs, _ := e.mustCreate("leader", newsAirlab, haber)
	wantStatus(t, "a member reads the Leader's", e.send("member", fiber.MethodGet, "/v1/news/"+theirs, "").rawResponse, 404, "")
	leaderView := e.send("leader", fiber.MethodGet, "/v1/news/"+mine, "")
	wantStatus(t, "the Leader edits the member's", e.patch("leader", mine, leaderView.etag, `{"summary":"lider"}`).rawResponse, 200, "")

	wantStatus(t, "the Leader closes it", e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"leaders"}`).rawResponse, 200, "")
	current := e.send("member", fiber.MethodGet, "/v1/news/"+mine, "")
	wantStatus(t, "closed: the member reads their own", current.rawResponse, 200, "")
	if can := newsDoc(t, current)["can"].(map[string]any); can["write"] != false {
		t.Errorf("can %v", can)
	}
	wantStatus(t, "closed: the member edits it", e.patch("member", mine, current.etag, `{"summary":"x"}`).rawResponse, 403, news.CodeMemberAuthoringOff)
	wantStatus(t, "closed: the member writes", e.create("member", newsAirlab, haber).rawResponse, 403, news.CodeMemberAuthoringOff)

	// A value core does not know (the console wrote it) is leaders.
	g, err := e.dir.GetGroup(context.Background(), e.ids[newsAirlab])
	if err != nil {
		t.Fatal(err)
	}
	g.Attributes = map[string]string{identity.TeamAttrNewsMemberAuthoring: "everyone"}
	if _, err := e.dir.UpdateGroup(context.Background(), g); err != nil {
		t.Fatal(err)
	}
	e.delegation.ForgetAll()
	wantStatus(t, "an unknown value", e.create("member", newsAirlab, haber).rawResponse, 403, news.CodeMemberAuthoringOff)
	settings := newsDoc(t, e.setting("leader", newsAirlab, `{"competitionManagers":"leaders"}`))
	if settings["newsMemberAuthoring"] != "leaders" {
		t.Errorf("answered %v", settings)
	}
}

// Leadership is what core reads from Keycloak now, never the token's
// groups: a token naming AIRLAB's Leaders writes nothing for a person who
// is not in them; a Leader taken out of them writes no more though their
// token still names them.
func TestNewsLeadershipFromKeycloak(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	forged := e.keys.Token(t, jwt.MapClaims{"sub": e.people["outsider"].String(), "email": "outsider@example.test",
		"groups": []string{newsAirlab + "/LIDERLER", newsAirlab}})
	wantStatus(t, "a token naming the Leaders", e.sendToken(forged, fiber.MethodPost, "/v1/news",
		`{"ownerTeamId":"`+e.ids[newsAirlab]+`","kind":"haber","title":"x"}`, nil).rawResponse, 403, news.CodeNotWritable)

	id, created := e.mustCreate("leader", newsAirlab, haber)
	stale := e.token("leader")
	if err := e.dir.RemoveMember(context.Background(), e.ids[newsAirlab+"/LIDERLER"], e.people["leader"]); err != nil {
		t.Fatal(err)
	}
	e.delegation.ForgetAll()
	r := e.sendToken(stale, fiber.MethodPatch, "/v1/news/"+id+"/draft", `{"summary":"x"}`, map[string]string{"If-Match": created.etag})
	wantStatus(t, "a former Leader edits", r.rawResponse, 404, "")
	wantStatus(t, "a former Leader writes", e.sendToken(stale, fiber.MethodPost, "/v1/news",
		`{"ownerTeamId":"`+e.ids[newsAirlab]+`","kind":"haber","title":"x"}`, nil).rawResponse, 403, news.CodeNotWritable)
}

// A draft is a merge patch over itself with If-Match: what is left out
// stays, null clears, a stale or missing tag is refused; each field is
// checked and the body cleaned (spec §4.1, §4.4, §5).
func TestNewsDraftPatch(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	id, created := e.mustCreate("leader", newsAirlab, `{"kind":"haber","title":"İlk","summary":"Özet","tags":["ai","etkinlik"],
		"links":[{"url":"https://example.test/a","label":"Kaynak"}]}`)
	d := draftOf(t, created)
	// ARTLAB's site is AIRLAB's to choose, not its default.
	if s := d["surfaces"].([]any); len(s) != 3 || s[0] != "ana-site" || s[1] != "uygulama" || s[2] != "arge" {
		t.Errorf("default surfaces %v", s)
	}
	if created.etag != `"1"` {
		t.Errorf("etag %q", created.etag)
	}
	wantStatus(t, "no If-Match", e.patch("leader", id, "", `{"summary":"x"}`).rawResponse, 428, news.CodeIfMatchRequired)
	wantStatus(t, "a weak tag", e.patch("leader", id, `W/"1"`, `{"summary":"x"}`).rawResponse, 428, news.CodeIfMatchRequired)
	wantStatus(t, "*", e.patch("leader", id, `*`, `{"summary":"x"}`).rawResponse, 428, news.CodeIfMatchRequired)
	next := e.patch("leader", id, created.etag, `{"title":"İkinci","tags":null,"body":"<p onclick=\"x()\">a</p><script>alert(1)</script><a href=\"javascript:x\">b</a>"}`)
	wantStatus(t, "a patch", next.rawResponse, 200, "")
	d = draftOf(t, next)
	if d["title"] != "İkinci" || d["summary"] != "Özet" || len(d["tags"].([]any)) != 0 || len(d["links"].([]any)) != 1 ||
		d["body"] != "<p>a</p>b" || next.etag != `"2"` {
		t.Errorf("after the patch %s (etag %s)", next.body, next.etag)
	}
	wantStatus(t, "the old tag", e.patch("leader", id, created.etag, `{"summary":"x"}`).rawResponse, 412, news.CodeVersionConflict)
	wantStatus(t, "a tag of nothing", e.patch("leader", id, `"abc"`, `{"summary":"x"}`).rawResponse, 412, news.CodeVersionConflict)

	etag := next.etag
	step := func(name, as, body string, status int, code string) newsResponse {
		t.Helper()
		r := e.patch(as, id, etag, body)
		wantStatus(t, name, r.rawResponse, status, code)
		if r.status == 200 {
			etag = r.etag
		}
		return r
	}
	step("a surface of another Team", "leader", `{"surfaces":["ana-site","yildizjam"]}`, 422, news.CodeSurfaceNotAllowed)
	step("no such surface", "leader", `{"surfaces":["gecekodu"]}`, 422, news.CodeSurfaceNotAllowed)
	step("YK adds any surface", "yk", `{"surfaces":["ana-site","yildizjam"]}`, 200, "")
	step("the Leader keeps what YK added", "leader", `{"title":"Üçüncü"}`, 200, "")
	step("the Leader narrows it", "leader", `{"surfaces":["yildizjam"]}`, 200, "")
	step("a draft Event", "leader", `{"eventId":"`+e.draftEvent.String()+`"}`, 422, news.CodeEventNotPublished)
	step("no Event", "leader", `{"eventId":"`+uuid.NewString()+`"}`, 422, news.CodeEventNotPublished)
	step("a published Event", "leader", `{"eventId":"`+e.published.String()+`","seasonId":"`+e.season.String()+`"}`, 200, "")
	step("no Season", "leader", `{"seasonId":"`+uuid.NewString()+`"}`, 422, news.CodeSeasonInvalid)
	step("a javascript link", "leader", `{"links":[{"url":"javascript:alert(1)","label":"x"}]}`, 422, news.CodeLinkInvalid)
	step("a relative CTA", "leader", `{"cta":{"href":"/kayit","label":"Kayıt"}}`, 422, news.CodeLinkInvalid)
	step("a mailto form", "leader", `{"formUrl":"mailto:a@example.test"}`, 422, news.CodeLinkInvalid)
	step("a CTA", "leader", `{"cta":{"href":"https://forms.example.test/f","label":"Kayıt"}}`, 200, "")
	step("nine tags", "leader", `{"tags":["a","b","c","d","e","f","g","h","i"]}`, 422, news.CodeFieldInvalid)
	step("a long title", "leader", `{"title":"`+strings.Repeat("x", 121)+`"}`, 422, news.CodeFieldInvalid)
	step("no title", "leader", `{"title":null}`, 422, news.CodeFieldInvalid)
	step("a cover that is no Media", "leader", `{"cover":{"mediaId":"`+uuid.NewString()+`","alt":"x"}}`, 422, news.CodeMediaInvalid)
	step("featuring is YK's", "leader", `{"featuredUntil":"2026-12-10T00:00:00Z"}`, 403, news.CodeFeaturedNotAllowed)
	step("YK features it", "yk", `{"featuredUntil":"2026-12-10T00:00:00Z"}`, 200, "")
	step("too long featured", "yk", `{"featuredUntil":"2027-02-10T00:00:00Z"}`, 422, news.CodeScheduleInvalid)
	step("a past publication", "leader", `{"publishAt":"2026-11-01T00:00:00Z"}`, 422, news.CodeScheduleInvalid)
	step("too far ahead", "leader", `{"publishAt":"2027-06-01T00:00:00Z"}`, 422, news.CodeScheduleInvalid)
	step("YK publishes in the past (an import)", "yk", `{"publishAt":"2026-11-01T00:00:00Z"}`, 200, "")
	step("the kind", "leader", `{"kind":"duyuru"}`, 422, news.CodeKindImmutable)
	step("an unknown field", "leader", `{"status":"live"}`, 400, "invalid_body")
	step("an e-mail request", "leader", `{"email":{"requested":true,"audience":{"teamIds":["`+e.ids[newsAirlab]+`"]},"format":"summary","commercialContentAbsent":true}}`, 200, "")
	step("an e-mail request without audience", "leader", `{"email":{"audience":{"teamIds":null}}}`, 422, news.CodeFieldInvalid)

	duyuru, made := e.mustCreate("leader", newsAirlab, `{"kind":"duyuru","title":"Duyuru"}`)
	madeAt, err := time.Parse(time.RFC3339Nano, newsDoc(t, made)["createdAt"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if end := draftOf(t, made)["expiresAt"]; end != madeAt.Add(30*24*time.Hour).Truncate(time.Second).Format(time.RFC3339) {
		t.Errorf("a duyuru's default end %v, made %v", end, madeAt)
	}
	wantStatus(t, "a duyuru without an end", e.patch("leader", duyuru, made.etag, `{"expiresAt":null}`).rawResponse, 422, news.CodeExpiresRequired)
	wantStatus(t, "a kind", e.create("leader", newsAirlab, `{"kind":"blog","title":"x"}`).rawResponse, 422, news.CodeFieldInvalid)
}

// The trash takes a News never published, keeps it readable, and
// refuses its edits; the lists answer by view (spec §11).
func TestNewsTrashAndLists(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	a, _ := e.mustCreate("leader", newsAirlab, `{"kind":"haber","title":"A"}`)
	b, bMade := e.mustCreate("leader", newsAirlab, `{"kind":"duyuru","title":"B","seasonId":"`+e.season.String()+`"}`)
	cv, _ := e.mustCreate("cvLeader", newsCV, `{"kind":"haber","title":"CV"}`)
	web, _ := e.mustCreate("webLeader", "/UYELER/ARGE/WEBLAB", `{"kind":"haber","title":"WEB"}`)
	club, _ := e.mustCreate("yk", "", `{"kind":"haber","title":"Kulüp"}`)

	list := func(as, query string, status int) []string {
		t.Helper()
		r := e.send(as, fiber.MethodGet, "/v1/news"+query, "")
		code := ""
		switch {
		case status == 403 && as != "service":
			code = news.CodeViewNotAllowed
		case status == 400:
			code = "invalid_query"
		}
		wantStatus(t, as+" lists "+query, r.rawResponse, status, code)
		if r.status != 200 {
			return nil
		}
		var page struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(r.body, &page); err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, item := range page.Items {
			out = append(out, item.ID)
		}
		return out
	}
	same := func(name string, got []string, want ...string) {
		t.Helper()
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	same("the Leader's own", list("leader", "", 200), b, a)
	same("the Leader's Teams", list("leader", "?view=team", 200), cv, b, a)
	same("the CV Leader's Team", list("cvLeader", "?view=team", 200), cv)
	same("a member's Teams", list("member", "?view=team", 200))
	same("by kind", list("leader", "?view=team&kind=duyuru", 200), b)
	same("by Season", list("leader", "?view=team&season="+e.season.String(), 200), b)
	same("by Team", list("leader", "?view=team&team="+e.ids[newsCV], 200), cv)
	same("everything (YK)", list("yk", "?view=all", 200), club, web, cv, b, a)
	same("everything (DK)", list("dk", "?view=all", 200), club, web, cv, b, a)
	same("a page", list("yk", "?view=all&limit=2", 200), club, web)
	list("leader", "?view=all", 403)
	list("leader", "?view=queue", 403)
	same("YK's queue", list("yk", "?view=queue", 200))
	same("the review queue", list("leader", "?view=review", 200))
	list("leader", "?view=other", 400)
	list("leader", "?state=published", 400)
	list("leader", "?limit=1000", 400)
	list("service", "", 403)
	list("", "", 401)

	trashed := e.sendToken(e.token("leader"), fiber.MethodPost, "/v1/news/"+b+"/trash", "", map[string]string{"If-Match": bMade.etag})
	wantStatus(t, "the Leader trashes", trashed.rawResponse, 200, "")
	if doc := newsDoc(t, trashed); doc["state"] != "trashed" || doc["trashedAt"] == nil {
		t.Errorf("trashed %s", trashed.body)
	}
	wantStatus(t, "trashed twice", e.send("leader", fiber.MethodPost, "/v1/news/"+b+"/trash", "").rawResponse, 409, news.CodeTrashed)
	wantStatus(t, "edit in the trash", e.patch("leader", b, trashed.etag, `{"title":"x"}`).rawResponse, 409, news.CodeTrashed)
	wantStatus(t, "a stale tag", e.sendToken(e.token("leader"), fiber.MethodPost, "/v1/news/"+a+"/trash", "",
		map[string]string{"If-Match": `"9"`}).rawResponse, 412, news.CodeVersionConflict)
	same("the trash is left out", list("leader", "?view=team", 200), cv, a)
	same("the trash", list("leader", "?view=team&state=trashed", 200), b)
	if ev := newsEventsOf(t, e.pool, b); len(ev) != 2 || ev[1].kind != "trashed" || ev[1].basis != news.BasisLeader ||
		ev[1].via != e.ids[newsAirlab] || ev[1].owner != e.ids[newsAirlab] {
		t.Errorf("audit %+v", ev)
	}

	// A News someone published (the publisher writes it) never goes to the trash.
	if _, err := e.pool.Exec(context.Background(), `UPDATE news SET published_slug = 'kulup', inscribed_state = 'live' WHERE id = $1`, club); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "a published News", e.send("yk", fiber.MethodPost, "/v1/news/"+club+"/trash", "").rawResponse, 409, news.CodeNotTrashable)
}

// The preview is what the readers would get: the owner Team's byline, the
// slug its title would get, the canonical address, and no person.
func TestNewsPreviewAndCapabilities(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	id, _ := e.mustCreate("leader", newsAirlab, `{"kind":"haber","title":"Çağrı Şenliği başlıyor","body":"<h2>Ne?</h2><p>Bir şenlik.</p>"}`)
	r := e.send("dk", fiber.MethodGet, "/v1/news/"+id+"/preview", "")
	wantStatus(t, "preview", r.rawResponse, 200, "")
	p := newsDoc(t, r)
	if p["author"] != "AIRLAB · Yapay Zekâ" || p["slug"] != "cagri-senligi-basliyor" || p["slugFixed"] != false ||
		p["canonicalUrl"] != "https://yildizskylab.com/haberler/cagri-senligi-basliyor" || p["ownerTeam"] != "AIRLAB" ||
		p["body"] != "<h2>Ne?</h2><p>Bir şenlik.</p>" {
		t.Errorf("preview %s", r.body)
	}
	for name, person := range e.people {
		if strings.Contains(string(r.body), person.String()) {
			t.Errorf("the preview names %s", name)
		}
	}
	wantStatus(t, "no pending version", e.send("leader", fiber.MethodGet, "/v1/news/"+id+"/preview?version=pending", "").rawResponse, 404, "")
	club, _ := e.mustCreate("yk", "", `{"kind":"haber","title":"Çağrı Şenliği başlıyor"}`)
	if p := newsDoc(t, e.send("yk", fiber.MethodGet, "/v1/news/"+club+"/preview", "")); p["author"] != news.ClubAuthor ||
		p["canonicalUrl"] != "https://yildizskylab.com/haberler/cagri-senligi-basliyor" {
		t.Errorf("the club's preview %v", p)
	}
	// A duyuru's page; a Team whose own site has no News pages (AR-GE)
	// points at the main site; a News on no site with pages has none.
	duyuru, _ := e.mustCreate("yk", "", `{"kind":"duyuru","title":"Genel kurul"}`)
	if p := newsDoc(t, e.send("yk", fiber.MethodGet, "/v1/news/"+duyuru+"/preview", "")); p["canonicalUrl"] != "https://yildizskylab.com/duyurular/genel-kurul" {
		t.Errorf("a duyuru's page %v", p["canonicalUrl"])
	}
	web, _ := e.mustCreate("webLeader", "/UYELER/ARGE/WEBLAB", `{"kind":"haber","title":"Web"}`)
	if p := newsDoc(t, e.send("webLeader", fiber.MethodGet, "/v1/news/"+web+"/preview", "")); p["canonicalUrl"] != "https://yildizskylab.com/haberler/web" {
		t.Errorf("WEBLAB's page %v", p["canonicalUrl"])
	}
	only, _ := e.mustCreate("yk", "", `{"kind":"haber","title":"Uygulama","surfaces":["uygulama","skydays","arge"]}`)
	if p := newsDoc(t, e.send("yk", fiber.MethodGet, "/v1/news/"+only+"/preview", "")); p["canonicalUrl"] != "" {
		t.Errorf("no page %v", p["canonicalUrl"])
	}

	caps := func(as string) map[string]any {
		t.Helper()
		return newsDoc(t, e.send(as, fiber.MethodGet, "/v1/users/me/capabilities", ""))["news"].(map[string]any)
	}
	teams := func(c map[string]any, key string) []string {
		out := []string{}
		for _, item := range c[key].([]any) {
			m := item.(map[string]any)
			out = append(out, m["code"].(string)+":"+func() string { b, _ := m["basis"].(string); return b }())
		}
		return out
	}
	// SECURE is protected: its Leaders above lead it no more (Manages).
	if c := caps("leader"); c["mode"] != "on" || strings.Join(teams(c, "writableTeams"), ",") != "AIRLAB:leader,CV:leader" ||
		c["canApprove"] != false {
		t.Errorf("leader %v", c)
	}
	if c := caps("member"); len(c["writableTeams"].([]any)) != 0 {
		t.Errorf("member %v", c)
	}
	wantStatus(t, "open", e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"members"}`).rawResponse, 200, "")
	if c := caps("member"); strings.Join(teams(c, "writableTeams"), ",") != "AIRLAB:member" {
		t.Errorf("member, open %v", c)
	}
	if c := caps("yk"); c["canApprove"] != true || c["canManage"] != true || len(c["surfaces"].([]any)) != 6 {
		t.Errorf("yk %v", c)
	}
	if c := caps("dk"); c["canReadAll"] != true || c["canManage"] != false || c["canApprove"] != false ||
		strings.Join(teams(c, "writableTeams"), ",") != "AIRLAB:leader,CV:leader" {
		t.Errorf("dk %v", c)
	}
	if c := caps("dkOnly"); c["canReadAll"] != true || c["canManage"] != false || len(c["writableTeams"].([]any)) != 0 {
		t.Errorf("dkOnly %v", c)
	}
}

type newsEventRow struct {
	kind, basis, via, actor, owner string
}

func newsEventsOf(t *testing.T, pool *pgxpool.Pool, id string) []newsEventRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT kind, COALESCE(actor_basis, ''), COALESCE(actor_via_group_id::text, ''),
		COALESCE(actor_id::text, ''), COALESCE(owner_team_group_id::text, '') FROM news_events WHERE news_id = $1 ORDER BY occurred_at, kind`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []newsEventRow
	for rows.Next() {
		var r newsEventRow
		if err := rows.Scan(&r.kind, &r.basis, &r.via, &r.actor, &r.owner); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// The edges: Keycloak that cannot be read decides nothing (503); two
// writes of the same revision, one wins; a member trashes their own draft;
// the editor hears of the images the body lost; a body too large is
// refused unread; ?state= is the state an answer shows.
func TestNewsEdges(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	id, made := e.mustCreate("leader", newsAirlab, haber)

	// Two writes of the same revision at once: one 200, one 412.
	results := make(chan int, 2)
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- e.patch("leader", id, made.etag, `{"summary":"yarış `+string(rune('a'+i))+`"}`).status
		}()
	}
	wg.Wait()
	close(results)
	got := map[int]int{}
	for status := range results {
		got[status]++
	}
	if got[200] != 1 || got[412] != 1 {
		t.Errorf("two writes of one revision: %v", got)
	}

	current := e.send("leader", fiber.MethodGet, "/v1/news/"+id, "")
	r := e.patch("leader", id, current.etag, `{"body":"<p>a</p><img src=\"https://evil.example/x.png\" alt=\"x\"><img src=\"https://cdn.example.test/y.png\">"}`)
	wantStatus(t, "a body with foreign images", r.rawResponse, 200, "")
	warnings, _ := newsDoc(t, r)["warnings"].([]any)
	if len(warnings) != 1 || warnings[0].(map[string]any)["code"] != news.WarnBodyImagesRemoved || warnings[0].(map[string]any)["count"] != float64(2) ||
		draftOf(t, r)["body"] != "<p>a</p>" {
		t.Errorf("warnings %s", r.body)
	}
	if w := newsDoc(t, e.send("leader", fiber.MethodGet, "/v1/news/"+id, ""))["warnings"]; w != nil {
		t.Errorf("a read warns %v", w)
	}
	big := `{"summary":"` + strings.Repeat("x", news.MaxBody) + `","body":"` + strings.Repeat("y", 500000) + `"}`
	wantStatus(t, "a body over 512 KiB", e.patch("leader", id, r.etag, big).rawResponse, 413, "news_body_too_large")
	wantStatus(t, "a create over 512 KiB", e.create("leader", newsAirlab, `{"kind":"haber","title":"x","body":"`+strings.Repeat("y", 600000)+`"}`).rawResponse,
		413, "news_body_too_large")

	// A member trashes their own draft.
	wantStatus(t, "open", e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"members"}`).rawResponse, 200, "")
	mine, _ := e.mustCreate("member", newsAirlab, haber)
	wantStatus(t, "a member trashes their own", e.send("member", fiber.MethodPost, "/v1/news/"+mine+"/trash", "").rawResponse, 200, "")
	wantStatus(t, "a member trashes the Leader's", e.send("member", fiber.MethodPost, "/v1/news/"+id+"/trash", "").rawResponse, 404, "")

	// ?state= is the latest version's state; the queue lists the waiting
	// version (submitted; the second one has a new draft over it).
	waiting, _ := e.mustCreate("leader", newsAirlab, `{"kind":"haber","title":"Bekleyen","summary":"s","body":"<p>b</p>"}`)
	both, _ := e.mustCreate("leader", newsAirlab, `{"kind":"haber","title":"İkisi","summary":"s","body":"<p>b</p>"}`)
	for _, n := range []string{waiting, both} {
		e.mustAction("leader", n, "submit", "")
	}
	if r := e.patch("leader", both, e.send("leader", fiber.MethodGet, "/v1/news/"+both, "").etag, `{"title":"İkisi, yeni"}`); r.status != 200 {
		t.Fatalf("a draft over the waiting version: %d %s", r.status, r.body)
	}
	ids := func(as, query string) string {
		t.Helper()
		var page struct {
			Items []struct {
				ID           string `json:"id"`
				State        string `json:"state"`
				PendingState string `json:"pendingState"`
			} `json:"items"`
		}
		r := e.send(as, fiber.MethodGet, "/v1/news"+query, "")
		if err := json.Unmarshal(r.body, &page); err != nil {
			t.Fatalf("%s: %s", query, r.body)
		}
		var out []string
		for _, item := range page.Items {
			out = append(out, item.ID+":"+item.State+":"+item.PendingState)
		}
		return strings.Join(out, ",")
	}
	if got := ids("leader", "?view=team&state=in_review"); got != waiting+":in_review:in_review" {
		t.Errorf("?state=in_review %s", got)
	}
	if got := ids("yk", "?view=queue"); got != both+":draft:in_review,"+waiting+":in_review:in_review" {
		t.Errorf("the queue %s", got)
	}

	// Keycloak cannot be read: nothing is decided.
	e.down.Store(true)
	r = e.send("leader", fiber.MethodGet, "/v1/news/"+id, "")
	wantStatus(t, "Keycloak cannot be read", r.rawResponse, 503, "directory_unavailable")
	wantStatus(t, "a write while it cannot", e.create("leader", newsAirlab, haber).rawResponse, 503, "directory_unavailable")
}
