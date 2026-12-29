package httpx_test

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/accessrequest"
	"github.com/skylab-kulubu/core-backend/internal/accessreview"
	"github.com/skylab-kulubu/core-backend/internal/apppref"
	"github.com/skylab-kulubu/core-backend/internal/attendancedisplay"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/handlers"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mapregion"
	"github.com/skylab-kulubu/core-backend/internal/membership"
	"github.com/skylab-kulubu/core-backend/internal/membershipterm"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/openapi"
	"github.com/skylab-kulubu/core-backend/internal/problemreport"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/teaminvite"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/ticketimage"
	"github.com/skylab-kulubu/core-backend/internal/ticketpage"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// hiddenFromOpenAPI are the routes the API reference leaves out on purpose
// (ADR-0102): Prometheus' metrics, internal only; skyl.app's bare root,
// which only the short-link host reaches (api.yildizskylab.com/ is the API
// reference itself); and skyl.app's files for the mobile app, which only the
// phones read (docs/app-links.md).
var hiddenFromOpenAPI = map[string]bool{
	"GET /v1/metrics": true,
	"GET /":           true,
	"GET /v1/go/.well-known/apple-app-site-association": true,
	"GET /v1/go/.well-known/assetlinks.json":            true,
}

// These services are never called. The app is only read for its routes.
type unusedReportStore struct{ problemreport.Store }
type unusedRaffles struct{ handlers.Raffles }
type unusedEventMessages struct{ handlers.EventMessages }
type unusedClubMembershipMails struct{ handlers.ClubMembershipMails }
type unusedClubMembershipRenewals struct {
	handlers.ClubMembershipRenewals
}

// openAPIApp is the app with every route group server.go can mount: the
// groups TestEveryRouteButThePublicOnesReadsTheBearer assembles, and the ones
// behind a switch (the News workflow on, the team workspace on, management
// membership terms in apply mode, team invitations and access requests on), raffles and the ticket image. Its
// services are never called.
func openAPIApp(t *testing.T) *fiber.App {
	t.Helper()
	return httpx.New(openAPIDeps(t))
}

// openAPIDeps are openAPIApp's dependencies.
func openAPIDeps(t *testing.T) httpx.Deps {
	t.Helper()
	deps := memoryDeps()
	dir := identity.NewMemory()
	delegation := identity.NewTeamDelegation(authz.DefaultPolicy(), dir, dir, identity.TeamDelegationOptions{})
	surfaces, err := news.LoadSurfaces()
	if err != nil {
		t.Fatal(err)
	}
	deps.News, err = news.NewService(news.Options{Mode: news.ModeOn, Store: news.NewPostgresStore(nil), Dir: delegation,
		Authz: deps.Authz, Events: event.NewMemoryStore(), Seasons: season.NewMemoryStore(), Surfaces: surfaces})
	if err != nil {
		t.Fatal(err)
	}
	deps.Workspace, err = workspace.NewService(workspace.Options{Config: workspace.Config{Mode: workspace.ModeOn},
		Store: workspace.NewPostgresStore(nil), Dir: delegation, Authz: deps.Authz, Seasons: season.NewMemoryStore()})
	if err != nil {
		t.Fatal(err)
	}
	deps.AccessReviews, err = accessreview.NewService(accessreview.Config{Mode: accessreview.ModeDryRun,
		Store: accessreview.NewPostgresStore(nil), Directory: dir, Seasons: season.NewMemoryStore(), Accounts: user.NewMemoryStore(),
		Teams: delegation, Rosters: teammail.DirectoryRosters{Directory: dir}, Authz: deps.Authz})
	if err != nil {
		t.Fatal(err)
	}
	deps.ManagementTerms, err = membershipterm.NewService(membershipterm.Config{Mode: membershipterm.ModeApply,
		Store: membershipterm.NewPostgresStore(nil), Directory: dir, Seasons: season.NewMemoryStore(),
		Rosters: teammail.DirectoryRosters{Directory: dir}, Audit: teamaudit.NewMemory()})
	if err != nil {
		t.Fatal(err)
	}
	deps.TeamInvitations, err = teaminvite.NewService(teaminvite.Config{Settings: teaminvite.Settings{Enabled: true},
		Store: teaminvite.NewPostgresStore(nil), Memberships: deps.Identity, Groups: dir,
		People: teammail.DirectoryPeople{}, Accounts: user.NewMemoryStore(), Directory: identity.NewMemoryAccounts(), YTUProvider: "OBS", Mail: &invitationPost{},
		DeclineKey: teaminvite.DeriveDeclineKey(nil)})
	if err != nil {
		t.Fatal(err)
	}
	deps.AccessRequests, err = accessrequest.NewService(accessrequest.Config{Enabled: true, Store: accessrequest.NewPostgresStore(nil),
		Memberships: deps.Identity, Teams: delegation, Groups: dir, Accounts: user.NewMemoryStore(),
		Mail: accessrequest.MailConfig{Mailer: &requestPost{}, People: teammail.DirectoryPeople{}, Directory: dir, AccountCenterURL: "https://my.test"}})
	if err != nil {
		t.Fatal(err)
	}
	deps.ClubMembership = &membership.Service{}
	deps.Raffles = unusedRaffles{}
	deps.EventMessages = unusedEventMessages{}
	deps.TicketImages = &ticketimage.Service{}
	deps.ProblemReports = problemreport.NewServiceWithImages(unusedReportStore{}, reportAppOwner{})
	deps.ProblemReportTeams = &problemreport.TeamService{}
	// The screenshot routes: PROBLEM_REPORT_IMAGES on.
	deps.ProblemReportImages = &reportImageReader{}
	deps.Media = &reportUploadService{Service: deps.Media}
	deps.MapRegions = &mapregion.Service{}
	deps.CompetitionSubmissions = &competition.Submissions{}
	deps.CompetitionPredictions = &competition.Predictions{}
	deps.CompetitionJudging = &competition.Judging{}
	deps.CompetitionTeamSignup = &competition.TeamSignup{}
	deps.CompetitionFlags = &competition.Flags{}
	deps.TicketPage = ticketpage.New(ticket.NewMemoryStore(), event.NewMemoryStore(), user.NewMemoryStore(), nil, nil, nil, ticketpage.Config{})
	deps.AttendanceDisplays = &attendancedisplay.Service{}
	deps.SelfDeletion = unusedSelfDeletion{}
	deps.GithubActivity = unusedGithubActivity{}
	deps.FeedbackInvites = unusedFeedbackCounter{}
	deps.FeedbackSender = unusedFeedbackSender{}
	deps.FeedbackReminders = unusedFeedbackReminder{}
	deps.EventMail = unusedEventMail{}
	deps.FormBackfills = unusedFormBackfills{}
	deps.FormMappings = unusedFormMappings{}
	deps.FormRespondents = unusedFormRespondents{}
	deps.ClubMembershipMails = unusedClubMembershipMails{}
	deps.ClubMembershipRenewals = unusedClubMembershipRenewals{}
	deps.AppAssignments = true
	clients, err := apppref.ParseClients("forms:skyforms")
	if err != nil {
		t.Fatal(err)
	}
	deps.AppPreferences = apppref.NewService(clients, apppref.NewMemoryStore())
	return deps
}

var fiberParam = regexp.MustCompile(`:([A-Za-z0-9_]+)`)

// servedOperations lists "METHOD /path" of every route, in the document's
// form ({id}); HEAD is Fiber's own beside GET and left out.
func servedOperations(app *fiber.App) map[string]bool {
	ops := map[string]bool{}
	for _, r := range app.GetRoutes(true) {
		if r.Method == fiber.MethodHead || r.Method == fiber.MethodOptions || r.Method == fiber.MethodConnect || r.Method == fiber.MethodTrace {
			continue
		}
		path := strings.ReplaceAll(fiberParam.ReplaceAllString(r.Path, "{$1}"), `\:`, ":")
		if len(path) > 1 {
			path = strings.TrimSuffix(path, "/")
		}
		ops[r.Method+" "+path] = true
	}
	return ops
}

// documentedOperations lists "METHOD /path" of every operation in the
// served document (its server, /v1, put in front; a path-level server
// replaces it).
func documentedOperations(t *testing.T, document []byte) map[string]bool {
	t.Helper()
	type server struct {
		URL string `json:"url"`
	}
	var doc struct {
		Servers []server                              `json:"servers"`
		Paths   map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(document, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Servers) != 1 || doc.Servers[0].URL != openapi.Server {
		t.Fatalf("servers = %+v, want [%s]", doc.Servers, openapi.Server)
	}
	ops := map[string]bool{}
	for path, item := range doc.Paths {
		base := doc.Servers[0].URL
		if raw, ok := item["servers"]; ok {
			var servers []server
			if err := json.Unmarshal(raw, &servers); err != nil || len(servers) != 1 {
				t.Fatalf("%s servers = %s", path, raw)
			}
			base = servers[0].URL
		}
		if base == "/" {
			base = ""
		}
		for method := range item {
			switch method {
			case "get", "put", "post", "delete", "patch":
				ops[strings.ToUpper(method)+" "+base+path] = true
			}
		}
	}
	return ops
}

// Every route is in the OpenAPI document or hidden on purpose, and every
// documented operation is a route (ADR-0102). The pending list of the
// documentation's parts (api-belge 06–10) is gone: a new route is
// documented in the change that adds it.
func TestEveryRouteIsDocumented(t *testing.T) {
	served := servedOperations(openAPIApp(t))
	documented := documentedOperations(t, openapi.Document(""))

	var problems []string
	for op := range served {
		if !documented[op] && !hiddenFromOpenAPI[op] {
			problems = append(problems, "not documented (annotate it, make docs): "+op)
		}
	}
	for op := range documented {
		if !served[op] {
			problems = append(problems, "documented but not served: "+op)
		}
		if hiddenFromOpenAPI[op] {
			problems = append(problems, "hidden but documented: "+op)
		}
	}
	for op := range hiddenFromOpenAPI {
		if !served[op] {
			problems = append(problems, "hidden but not served: "+op)
		}
	}
	sort.Strings(problems)
	for _, p := range problems {
		t.Error(p)
	}
}

var documentParam = regexp.MustCompile(`\{([A-Za-z0-9_]+)\}`)

// A documented operation takes no sign-in (security: []) exactly when its
// route is listed ahead of Bearer (route_bearer_test.go): the document
// cannot call a route public that reads the token, nor ask a token of one
// that never reads it.
func TestPublicOperationsAreTheRoutesAheadOfBearer(t *testing.T) {
	type operation struct {
		Security *[]json.RawMessage `json:"security"`
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(openapi.Document(""), &doc); err != nil {
		t.Fatal(err)
	}
	// A path with servers of its own ({"url": "/"}) is outside /v1.
	base := func(item map[string]json.RawMessage) string {
		raw, ok := item["servers"]
		if !ok {
			return openapi.Server
		}
		var servers []struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(raw, &servers); err != nil || len(servers) != 1 {
			t.Fatalf("servers = %s", raw)
		}
		return strings.TrimSuffix(servers[0].URL, "/")
	}
	ahead := map[string]bool{}
	for _, route := range routesAheadOfBearer {
		ahead[route] = true
	}
	checked := 0
	for path, item := range doc.Paths {
		for method, raw := range item {
			switch method {
			case "get", "put", "post", "delete", "patch":
			default:
				continue
			}
			var op operation
			if err := json.Unmarshal(raw, &op); err != nil {
				t.Fatal(err)
			}
			route := strings.ToUpper(method) + " " + base(item) + documentParam.ReplaceAllString(path, ":$1")
			public := op.Security != nil && len(*op.Security) == 0
			switch {
			case public && !ahead[route]:
				t.Errorf("%s is documented with security: [] but reads the token through Bearer", route)
			case !public && ahead[route]:
				t.Errorf("%s is ahead of Bearer but documented with a sign-in", route)
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("no operation checked")
	}
}

// GET /v1/openapi.json takes no sign-in, is revalidated on every read and
// names this deployment's realm.
func TestOpenAPIDocumentIsServedWithTheDeploymentsRealm(t *testing.T) {
	deps := memoryDeps()
	deps.OpenAPIIssuer = "https://e.example.test/realms/e-skylab-sandbox"
	app := httpx.New(deps)

	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != fiber.StatusOK || !strings.HasPrefix(resp.Header.Get(fiber.HeaderContentType), fiber.MIMEApplicationJSON) {
		t.Fatalf("status %d type %q", resp.StatusCode, resp.Header.Get(fiber.HeaderContentType))
	}
	if got := resp.Header.Get(fiber.HeaderCacheControl); got != "no-cache" {
		t.Errorf("Cache-Control %q, want no-cache", got)
	}
	var doc struct {
		OpenAPI    string `json:"openapi"`
		Components struct {
			SecuritySchemes map[string]struct {
				Flows map[string]struct {
					TokenURL string `json:"tokenUrl"`
				} `json:"flows"`
			} `json:"securitySchemes"`
		} `json:"components"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(doc.OpenAPI, "3.1.") {
		t.Errorf("openapi %q", doc.OpenAPI)
	}
	if got := doc.Components.SecuritySchemes["keycloakApp"].Flows["clientCredentials"].TokenURL; got != deps.OpenAPIIssuer+"/protocol/openid-connect/token" {
		t.Errorf("keycloakApp tokenUrl %q", got)
	}

	tag := resp.Header.Get(fiber.HeaderETag)
	if tag == "" {
		t.Fatal("no ETag")
	}
	req := httptest.NewRequest(fiber.MethodGet, "/v1/openapi.json", nil)
	req.Header.Set(fiber.HeaderIfNoneMatch, tag)
	again, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	again.Body.Close()
	if again.StatusCode != fiber.StatusNotModified {
		t.Errorf("If-None-Match: status %d, want 304", again.StatusCode)
	}
}
