package httpx_test

import (
	"encoding/json"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The published results as anyone reads them (docs/public-competitions.md):
// no sign-in, a fixed set of fields, a weak ETag, one budget per client
// address, and 404 everywhere while PUBLIC_COMPETITIONS is off.
func TestPublicCompetitionRoutes(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	events, tickets, users := event.NewMemoryStore(), ticket.NewMemoryStore(), user.NewMemoryStore()
	deps.Events = event.NewService(events, deps.Authz)
	deps.Tickets = ticket.NewService(tickets, events, deps.Authz, users, identity.NewMemory())
	store := competition.NewMemoryStore(events, tickets, users)
	deps.PublicCompetitions = competition.NewPublic(store, time.Minute)
	deps.Competitions = competition.NewService(deps.PublicCompetitions.Watch(store), events, deps.Authz)
	app := httpx.New(deps)
	yk := groupToken(t, keys, uuid.NewString(), "/UYELER/YK")
	eventID := competitionsSampleEvent(t, app, yk)
	post := func(path, body string, want int) map[string]any {
		t.Helper()
		got := sendJSON(t, app, yk, fiber.MethodPost, path, body)
		if got.status != want {
			t.Fatalf("%s: %d %v", path, got.status, got.body)
		}
		return got.body
	}
	if applied := sendJSON(t, app, yk, fiber.MethodPost, "/v1/events/"+eventID+"/applications/guest",
		`{"firstName":"Ada","lastName":"Lovelace","email":"ada@example.com"}`); applied.status != fiber.StatusCreated && applied.status != fiber.StatusOK {
		t.Fatalf("guest apply %d %v", applied.status, applied.body)
	}
	created := post("/v1/events/"+eventID+"/competitions", `{"name":"AGC Hafta 1"}`, fiber.StatusCreated)
	one, slug := "/v1/competitions/"+created["id"].(string), created["slug"].(string)
	ticketID := competitionsSampleField(t, competitionsSampleStatus(t, fiber.MethodGet, "/competitions/{id}/entrant-candidates",
		competitionsSampleCall(t, app, yk, fiber.MethodGet, one+"/entrant-candidates", ""), fiber.StatusOK), "ticketId")
	entrantID := competitionsSampleField(t, competitionsSampleStatus(t, fiber.MethodPost, "/competitions/{id}/entrants",
		competitionsSampleCall(t, app, yk, fiber.MethodPost, one+"/entrants", `{"ticketIds":["`+ticketID+`"]}`), fiber.StatusCreated), "id")
	post(one+"/scores", `{"entrantId":"`+entrantID+`","points":50.5}`, fiber.StatusCreated)

	const list = "/v1/public/competitions"
	detail := list + "/" + slug
	get := func(path string, headers ...string) (*http.Response, string) {
		t.Helper()
		req := httptest.NewRequest(fiber.MethodGet, path, nil)
		for i := 0; i < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		resp, err := app.Test(req, slowRequest)
		if err != nil {
			t.Fatal(err)
		}
		documented := "/public/competitions"
		if path == detail {
			documented += "/{slug}"
		}
		return resp, string(documentedResponse(t, fiber.MethodGet, documented, resp))
	}
	if resp, body := get(detail); resp.StatusCode != fiber.StatusNotFound || !strings.Contains(body, `"not_found"`) {
		t.Fatalf("before a publication: %d %s", resp.StatusCode, body)
	}
	post(one+"/start", "", fiber.StatusOK)
	award := sendJSON(t, app, yk, fiber.MethodPost, one+"/awards", `{"title":"Birincilik","kind":"rank_range","rankFrom":1}`)
	preview := sendJSON(t, app, yk, fiber.MethodGet, one+"/results/preview", "")
	post(one+"/results", `{"basedOn":"`+preview.body["basedOn"].(string)+`","reason":"Gizli gerekçe"}`, fiber.StatusCreated)

	resp, body := get(detail)
	etag := resp.Header.Get(fiber.HeaderETag)
	if resp.StatusCode != fiber.StatusOK || !strings.HasPrefix(etag, "W/") ||
		resp.Header.Get(fiber.HeaderCacheControl) != "public, max-age=60, stale-while-revalidate=300" {
		t.Fatalf("result: %d %v %s", resp.StatusCode, resp.Header, body)
	}
	var result struct {
		Rows []map[string]any `json:"rows"`
	}
	fields := map[string]any{}
	if err := json.Unmarshal([]byte(body), &result); err != nil || json.Unmarshal([]byte(body), &fields) != nil || len(result.Rows) != 1 {
		t.Fatalf("result: %s %v", body, err)
	}
	keysOf := func(object any) string {
		return strings.Join(slices.Sorted(maps.Keys(object.(map[string]any))), " ")
	}
	for what, tc := range map[string]struct {
		object any
		want   string
	}{
		"result":    {fields, "event name ownerTeam publishedAt rows slug version"},
		"event":     {fields["event"], "name startsAt"},
		"ownerTeam": {fields["ownerTeam"], "code displayName"},
		"row":       {result.Rows[0], "awards displayName rank score"},
	} {
		if got := keysOf(tc.object); got != tc.want {
			t.Errorf("%s has %q, want %q", what, got, tc.want)
		}
	}
	if row := result.Rows[0]; row["displayName"] != "Ada Lovelace" || row["score"] != 50.5 || row["rank"] != 1.0 ||
		!reflect.DeepEqual(row["awards"], []any{"Birincilik"}) {
		t.Errorf("row %v", row)
	}
	for _, private := range []string{award.body["id"].(string), entrantID, ticketID, created["id"].(string), eventID, "ada@example.com", "gerekçe"} {
		if strings.Contains(body, private) {
			t.Errorf("the public result tells %q: %s", private, body)
		}
	}

	resp, page := get(list + "?ownerTeam=WEBLAB&eventId=" + eventID + "&limit=500")
	if resp.StatusCode != fiber.StatusOK || !strings.Contains(page, `"slug":"`+slug+`"`) || !strings.Contains(page, `"nextCursor":null`) || strings.Contains(page, "rows") {
		t.Errorf("list: %d %s", resp.StatusCode, page)
	}
	if resp, page := get(list + "?series=agc"); resp.StatusCode != fiber.StatusOK || !strings.Contains(page, `"items":[]`) {
		t.Errorf("a series: %d %s", resp.StatusCode, page)
	}
	for _, code := range []string{"%FF", "%00"} {
		if resp, page := get(list + "?ownerTeam=" + code); resp.StatusCode != fiber.StatusOK || !strings.Contains(page, `"items":[]`) {
			t.Errorf("ownerTeam=%s: %d %s", code, resp.StatusCode, page)
		}
	}
	far := competition.PublicCursor{At: time.UnixMicro(math.MaxInt64), Slug: slug}.String()
	for _, query := range []string{"eventId=x", "limit=0", "limit=x", "cursor=x", "cursor=" + far} {
		if resp, body := get(list + "?" + query); resp.StatusCode != fiber.StatusBadRequest || !strings.Contains(body, `"invalid_query"`) {
			t.Errorf("%s: %d %s", query, resp.StatusCode, body)
		}
	}

	// Who asks changes nothing, and the version read before is not sent
	// again until the answer changes.
	for _, authorization := range []string{"Bearer bozuk", "Bearer " + yk} {
		if resp, again := get(detail, fiber.HeaderAuthorization, authorization); resp.StatusCode != fiber.StatusOK || again != body {
			t.Errorf("with %.12s: %d %s", authorization, resp.StatusCode, again)
		}
	}
	if resp, _ := get(detail, fiber.HeaderIfNoneMatch, etag); resp.StatusCode != fiber.StatusNotModified {
		t.Errorf("the same version: %d", resp.StatusCode)
	}

	// Scored by questions now: each row has a summary of them, and nothing
	// that names a question to the API or tells a submission.
	stage := one + "/stages/" + created["stages"].([]any)[0].(map[string]any)["id"].(string)
	if got := sendJSON(t, app, yk, fiber.MethodPatch, stage, `{"strategy":"problems","config":{"preset":"icpc"},"startsAt":"2026-12-01T10:00:00Z","reason":"Soruyla"}`); got.status != fiber.StatusOK {
		t.Fatalf("the Stage: %d %v", got.status, got.body)
	}
	itemID := post(stage+"/items", `{"key":"A","name":"Köprüler","reason":"Soruyla"}`, fiber.StatusCreated)["id"].(string)
	for _, verdict := range []string{`"rejected","occurredAt":"2026-12-01T10:05:00Z"`, `"accepted","occurredAt":"2026-12-01T10:30:00Z"`} {
		post(stage+"/verdicts", `{"entrantId":"`+entrantID+`","itemId":"`+itemID+`","verdict":`+verdict+`}`, fiber.StatusCreated)
	}
	preview = sendJSON(t, app, yk, fiber.MethodGet, one+"/results/preview", "")
	post(one+"/results", `{"basedOn":"`+preview.body["basedOn"].(string)+`","reason":"Soruyla"}`, fiber.StatusCreated)
	resp, body = get(detail)
	etag = resp.Header.Get(fiber.HeaderETag)
	result.Rows = nil
	if err := json.Unmarshal([]byte(body), &result); err != nil || len(result.Rows) != 1 {
		t.Fatalf("by questions: %s %v", body, err)
	}
	row := result.Rows[0]
	if got := keysOf(row); got != "awards displayName items penaltyTime rank score solved" {
		t.Errorf("a row by questions has %q", got)
	}
	if got := keysOf(row["items"].([]any)[0]); got != "key solved" || row["solved"] != 1.0 || row["penaltyTime"] != 50.0 {
		t.Errorf("a question has %q: %v", got, row)
	}

	tellsNothing := func() {
		t.Helper()
		for _, query := range []string{detail, list} {
			_, body := get(query)
			for _, private := range []string{"nameHidden", "nameState", "reason", "İtiraz", "gerekçe", entrantID,
				itemID, "Köprüler", "attempts", "acceptedAt", "minute", "points", "problems", "icpc"} {
				if strings.Contains(body, private) {
					t.Errorf("%s tells %q: %s", query, private, body)
				}
			}
		}
	}
	tellsNothing()

	// The questions go with a hidden name.
	post(one+"/results/names/"+entrantID+"/hide", `{"reason":"İtiraz"}`, fiber.StatusNoContent)
	if resp, hidden := get(detail, fiber.HeaderIfNoneMatch, etag); resp.StatusCode != fiber.StatusOK || !strings.Contains(hidden, competition.HiddenDisplayName) || strings.Contains(hidden, "Ada") {
		t.Errorf("a hidden name: %d %s", resp.StatusCode, hidden)
	}
	_, body = get(detail)
	result.Rows = nil
	if err := json.Unmarshal([]byte(body), &result); err != nil || keysOf(result.Rows[0]) != "awards displayName penaltyTime rank score solved" {
		t.Errorf("a hidden row: %s %v", body, err)
	}
	tellsNothing()

	limited := false
	for range 130 {
		if resp, _ := get(list); resp.StatusCode == fiber.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if resp, _ := get(detail); !limited || resp.StatusCode != fiber.StatusTooManyRequests {
		t.Errorf("no budget: limited %t, then %d", limited, resp.StatusCode)
	}

	app = memoryApp(keys.Parse())
	for _, path := range []string{list, detail} {
		if resp, body := get(path); resp.StatusCode != fiber.StatusNotFound || !strings.Contains(body, `"not_found"`) {
			t.Errorf("%s while off: %d %s", path, resp.StatusCode, body)
		}
	}
}
