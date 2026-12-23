package httpx_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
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

// The table while the Competition runs, as anyone, as who is in it and as an
// organizer reads it: a fixed set of fields, the same answer to anyone
// whatever they ask with, the same ETag after what a freeze hides, and 404
// everywhere while PUBLIC_COMPETITIONS is off.
func TestPublicLeaderboardRoutes(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	events, tickets, users := event.NewMemoryStore(), ticket.NewMemoryStore(), user.NewMemoryStore()
	deps.Events = event.NewService(events, deps.Authz)
	deps.Tickets = ticket.NewService(tickets, events, deps.Authz, users, identity.NewMemory())
	store := competition.NewMemoryStore(events, tickets, users)
	deps.PublicCompetitions = competition.NewPublic(store, time.Nanosecond, competition.WithLiveTTL(time.Nanosecond))
	deps.Competitions = competition.NewService(deps.PublicCompetitions.Watch(store), events, deps.Authz)
	app := httpx.New(deps)
	ada, _, err := users.Upsert(t.Context(), user.User{ID: uuid.New(), Email: "ada@example.test", FirstName: "Ada", LastName: "Lovelace"})
	if err != nil {
		t.Fatal(err)
	}
	yk, member, stranger := groupToken(t, keys, uuid.NewString(), "/UYELER/YK"), groupToken(t, keys, ada.ID.String()), groupToken(t, keys, uuid.NewString())
	eventID := competitionsSampleEvent(t, app, yk)
	applied := sendJSON(t, app, member, fiber.MethodPost, "/v1/events/"+eventID+"/applications/me", "")
	if applied.status != fiber.StatusCreated {
		t.Fatalf("apply %d %v", applied.status, applied.body)
	}
	var created struct {
		ID, Slug string
		Stages   []struct{ ID, Visibility, UpdatedAt string }
	}
	sample := func(token, method, documented, path, body string, want int, contains ...string) []byte {
		t.Helper()
		raw := competitionsSampleStatus(t, method, documented, competitionsSampleCall(t, app, token, method, path, body), want)
		for _, part := range contains {
			if !strings.Contains(string(raw), part) {
				t.Errorf("%s %s %s: %s, want %s", method, path, body, raw, part)
			}
		}
		return raw
	}
	const get, post, patch = fiber.MethodGet, fiber.MethodPost, fiber.MethodPatch
	if err := json.Unmarshal(sample(yk, post, "/events/{eventId}/competitions", "/v1/events/"+eventID+"/competitions", `{"name":"AGC"}`, fiber.StatusCreated), &created); err != nil {
		t.Fatal(err)
	}
	if created.Stages[0].Visibility != "hidden" {
		t.Errorf("a new Stage %+v", created.Stages)
	}
	one := "/v1/competitions/" + created.ID
	const stagePath, organizers, mine, open = "/competitions/{id}/stages/{stageId}", "/competitions/{id}/leaderboard", "/competitions/{id}/me/leaderboard", "/public/competitions/{slug}/leaderboard"
	stage, table := one+"/stages/"+created.Stages[0].ID, "/v1/public/competitions/"+created.Slug+"/leaderboard"
	entrant := competitionsSampleField(t, sample(yk, post, "/competitions/{id}/entrants", one+"/entrants", `{"ticketIds":["`+applied.body["id"].(string)+`"]}`, fiber.StatusCreated), "id")
	sample(yk, post, "/competitions/{id}/start", one+"/start", "", fiber.StatusOK)
	scored := sample(yk, post, "/competitions/{id}/scores", one+"/scores", `{"entrantId":"`+entrant+`","points":50.5}`, fiber.StatusCreated)

	read := func(path string, headers ...string) (*http.Response, string) {
		t.Helper()
		req := httptest.NewRequest(get, path, nil)
		for i := 0; i < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		resp, err := app.Test(req, slowRequest)
		if err != nil {
			t.Fatal(err)
		}
		return resp, string(documentedResponse(t, get, open, resp))
	}
	want := func(status int, cache string) (string, string) {
		t.Helper()
		resp, body := read(table)
		if resp.StatusCode != status || resp.Header.Get(fiber.HeaderCacheControl) != cache {
			t.Fatalf("%d %q %s, want %d %q", resp.StatusCode, resp.Header.Get(fiber.HeaderCacheControl), body, status, cache)
		}
		return body, resp.Header.Get(fiber.HeaderETag)
	}
	const live, kept = "public, max-age=10, stale-while-revalidate=10", "public, max-age=60, stale-while-revalidate=300"

	want(fiber.StatusNotFound, "")
	sample(member, get, mine, one+"/me/leaderboard", "", fiber.StatusNotFound, "not_found")
	sample(yk, get, organizers, one+"/leaderboard", "", fiber.StatusOK, `"aheadOfPublic":true`, `"state":"hidden"`, `"audience":"nobody"`, `"asOf":null`)
	sample(yk, patch, stagePath, stage, `{"visibility":"live"}`, fiber.StatusBadRequest, "reason_required")
	sample(yk, patch, stagePath, stage, `{"visibility":"open","reason":"x"}`, fiber.StatusBadRequest, "stage_visibility_unknown", `"fields":["visibility"]`)
	sample(yk, patch, stagePath, stage, `{"visibility":"frozen","reason":"x"}`, fiber.StatusBadRequest, "stage_freeze_required")
	sample(yk, patch, stagePath, stage, `{"freezeAt":"2026-12-01T10:00:00Z","reason":"x"}`, fiber.StatusBadRequest, "stage_freeze_invalid", `"fields":["freezeAt"]`)
	sample(stranger, patch, stagePath, stage, `{"visibility":"live","reason":"x"}`, fiber.StatusForbidden)

	asCreated := `"basedOn":"` + created.Stages[0].UpdatedAt + `","reason":"Salon"}`
	sample(yk, patch, stagePath, stage, `{"visibility":"participants",`+asCreated, fiber.StatusOK, `"visibility":"participants"`)
	sample(yk, patch, stagePath, stage, `{"visibility":"live",`+asCreated, fiber.StatusConflict, "stage_changed")
	want(fiber.StatusNotFound, "")
	sample(member, get, mine, one+"/me/leaderboard", "", fiber.StatusOK, `"state":"live"`, `"score":50.5`)
	sample(stranger, get, mine, one+"/me/leaderboard", "", fiber.StatusNotFound, "not_found")
	sample("", get, mine, one+"/me/leaderboard", "", fiber.StatusUnauthorized)
	sample(serviceToken(t, keys, "forms"), get, mine, one+"/me/leaderboard", "", fiber.StatusForbidden)
	sample(member, get, mine, "/v1/competitions/1/me/leaderboard", "", fiber.StatusBadRequest, "invalid_id")

	sample(yk, patch, stagePath, stage, `{"visibility":"live","reason":"Salon"}`, fiber.StatusOK, `"visibility":"live"`)
	body, _ := want(fiber.StatusOK, live)
	sample(yk, get, organizers, one+"/leaderboard", "", fiber.StatusOK, `"aheadOfPublic":false`, `"state":"live"`, `"audience":"everyone"`)
	keysOf := func(raw string) string {
		var object map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &object); err != nil {
			t.Fatal(err)
		}
		var rows []map[string]any
		if err := json.Unmarshal(object["rows"], &rows); err != nil || len(rows) != 1 {
			t.Fatalf("rows %s %v", raw, err)
		}
		return strings.Join(slices.Sorted(maps.Keys(object)), " ") + ": " + strings.Join(slices.Sorted(maps.Keys(rows[0])), " ")
	}
	if got := keysOf(body); got != "event name ownerTeam rows slug state: awards displayName rank score" {
		t.Errorf("a live table has %q", got)
	}

	time.Sleep(5 * time.Millisecond)
	freeze := time.Now().UTC().Format(time.RFC3339Nano)
	time.Sleep(5 * time.Millisecond)
	sample(yk, patch, stagePath, stage, `{"visibility":"frozen","freezeAt":"`+freeze+`","reason":"Final"}`, fiber.StatusOK, `"visibility":"frozen"`, `"freezeAt":`)
	frozen, etag := want(fiber.StatusOK, kept)
	if got := keysOf(frozen); got != "event freezeAt name ownerTeam rows slug state: awards displayName rank score" || !strings.HasPrefix(etag, "W/") {
		t.Errorf("a frozen table has %q, ETag %q", got, etag)
	}
	entry := competitionsSampleField(t, scored, "id")
	sample(yk, post, "/competitions/{id}/scores", one+"/scores", `{"entrantId":"`+entrant+`","points":99,"replacesId":"`+entry+`","reason":"Düzeltme"}`, fiber.StatusCreated)
	sample(yk, get, organizers, one+"/leaderboard", "", fiber.StatusOK, `"score":99`, `"aheadOfPublic":true`, `"state":"frozen"`)
	sample(yk, get, organizers, one+"/leaderboard?asOf="+freeze, "", fiber.StatusOK, `"score":50.5`, `"entryId":null`, `"aheadOfPublic":false`)
	sample(yk, get, organizers, one+"/leaderboard?asOf=dün", "", fiber.StatusBadRequest, "invalid_query", `"param":"asOf"`)
	now := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	for _, query := range []string{"", "?asOf=" + now, "?stage=" + created.Stages[0].ID, "?freezeAt=" + now + "&visibility=live"} {
		for _, authorization := range []string{"Bearer bozuk", "Bearer " + yk} {
			resp, again := read(table+query, fiber.HeaderAuthorization, authorization)
			if resp.StatusCode != fiber.StatusOK || again != frozen || resp.Header.Get(fiber.HeaderETag) != etag || resp.Header.Get(fiber.HeaderCacheControl) != kept ||
				resp.Header.Get(fiber.HeaderLastModified)+resp.Header.Get(fiber.HeaderAge) != "" {
				t.Errorf("%q with %.12s: %d %v %s", query, authorization, resp.StatusCode, resp.Header, again)
			}
		}
	}
	if resp, _ := read(table, fiber.HeaderIfNoneMatch, etag); resp.StatusCode != fiber.StatusNotModified {
		t.Errorf("the same table: %d", resp.StatusCode)
	}
	for _, private := range []string{created.ID, created.Stages[0].ID, eventID, entrant, entry, `"score":99`, "Düzeltme", "Final", "updatedAt", "visibility"} {
		if strings.Contains(frozen, private) {
			t.Errorf("the frozen table tells %q: %s", private, frozen)
		}
	}
	// Its budget is its own: the other public reads are answered still.
	for range 150 {
		if resp, _ := read(table); resp.StatusCode != fiber.StatusOK {
			t.Fatalf("a hall reading the table: %d", resp.StatusCode)
		}
	}
	if status := competitionsSampleCall(t, app, "", get, "/v1/public/competitions", "").StatusCode; status != fiber.StatusOK {
		t.Errorf("the list after the table's reads: %d", status)
	}

	// A closed one has the live table's header: its result is awaited.
	sample(yk, post, "/competitions/{id}/close", one+"/close", "", fiber.StatusOK)
	if ended, _ := want(fiber.StatusOK, live); !strings.Contains(ended, `"state":"ended"`) {
		t.Errorf("closed: %s", ended)
	}

	deps.PublicCompetitions = nil
	app = httpx.New(deps)
	want(fiber.StatusNotFound, "")
	sample(member, get, mine, one+"/me/leaderboard", "", fiber.StatusNotFound, "not_found")
}
