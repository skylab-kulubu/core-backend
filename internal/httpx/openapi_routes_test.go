package httpx_test

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/apppref"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/mapregion"
	"github.com/skylab-kulubu/core-backend/internal/openapi"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/ticketpage"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// hiddenFromOpenAPI are the routes the API reference leaves out on purpose
// (ADR-0102): Prometheus' metrics, internal only.
var hiddenFromOpenAPI = map[string]bool{
	"GET /v1/metrics": true,
}

// openAPIPendingFile lists the routes not documented yet, one "METHOD /path"
// a line. Tickets 07–10 document them and delete their lines; a line is never
// added (openAPIPendingCeiling).
const openAPIPendingFile = "testdata/openapi-pending.txt"

// openAPIPendingCeiling is the most lines openAPIPendingFile may hold. Lower
// it with every line documented; it reaches 0 with the last part (ticket 10).
const openAPIPendingCeiling = 326

// openAPIApp is the app with every route group the tests can turn on (as
// TestEveryRouteButThePublicOnesReadsTheBearer assembles it).
func openAPIApp(t *testing.T) *fiber.App {
	t.Helper()
	deps := memoryDeps()
	deps.MapRegions = &mapregion.Service{}
	deps.TicketPage = ticketpage.New(ticket.NewMemoryStore(), event.NewMemoryStore(), user.NewMemoryStore(), nil, nil, nil, ticketpage.Config{})
	deps.SelfDeletion = unusedSelfDeletion{}
	deps.GithubActivity = unusedGithubActivity{}
	deps.FeedbackInvites = unusedFeedbackCounter{}
	deps.FeedbackSender = unusedFeedbackSender{}
	deps.FeedbackReminders = unusedFeedbackReminder{}
	deps.EventMail = unusedEventMail{}
	deps.FormBackfills = unusedFormBackfills{}
	deps.FormMappings = unusedFormMappings{}
	deps.FormRespondents = unusedFormRespondents{}
	deps.AppAssignments = true
	clients, err := apppref.ParseClients("forms:skyforms")
	if err != nil {
		t.Fatal(err)
	}
	deps.AppPreferences = apppref.NewService(clients, apppref.NewMemoryStore())
	return httpx.New(deps)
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

func readPending(t *testing.T) []string {
	t.Helper()
	f, err := os.Open(openAPIPendingFile)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var lines []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		if line := strings.TrimSpace(scanner.Text()); line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return lines
}

// Every route is in the OpenAPI document, hidden on purpose, or pending; the
// pending list only shrinks; every documented operation is a route; nothing
// is both documented and pending (ADR-0102).
func TestEveryRouteIsDocumentedOrPending(t *testing.T) {
	served := servedOperations(openAPIApp(t))
	documented := documentedOperations(t, openapi.Document(""))
	pendingLines := readPending(t)
	if len(pendingLines) > openAPIPendingCeiling {
		t.Errorf("%s holds %d routes, more than the ceiling %d: document a new route instead of listing it", openAPIPendingFile, len(pendingLines), openAPIPendingCeiling)
	}
	pending := map[string]bool{}
	for _, op := range pendingLines {
		if pending[op] {
			t.Errorf("%s twice in %s", op, openAPIPendingFile)
		}
		pending[op] = true
	}

	var problems []string
	for op := range served {
		if !documented[op] && !hiddenFromOpenAPI[op] && !pending[op] {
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
		if pending[op] {
			problems = append(problems, "documented, delete it from "+openAPIPendingFile+": "+op)
		}
	}
	for op := range pending {
		if !served[op] {
			problems = append(problems, "pending but not served: "+op)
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
	if len(pendingLines) < openAPIPendingCeiling && len(problems) == 0 {
		t.Logf("%s holds %d routes: lower openAPIPendingCeiling to %d", openAPIPendingFile, len(pendingLines), len(pendingLines))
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
