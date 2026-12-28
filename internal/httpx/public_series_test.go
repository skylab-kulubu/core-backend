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
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/organizer"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// A public Series as anyone reads it (docs/public-competitions.md "Series"):
// the same rules as the published results', and a fixed set of fields.
func TestPublicSeriesRoutes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	keys := testauth.New(t)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	events, tickets := event.NewMemoryStore(), ticket.NewMemoryStore()
	store := competition.NewMemoryStore(events, tickets, user.NewMemoryStore())
	deps.PublicCompetitions = competition.NewPublic(store, time.Minute)
	svc := competition.NewService(deps.PublicCompetitions.Watch(store), events, deps.Authz)
	app := httpx.New(deps)

	yk := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/YK"}}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	sr, err := svc.CreateSeries(ctx, yk, competition.SeriesInput{OwnerTeam: "WEBLAB", Name: new("AGC")})
	must(err)
	season, start := uuid.New(), time.Date(2020, 3, 2, 15, 0, 0, 0, time.UTC)
	ev, err := events.Create(ctx, event.Event{Name: "AGC Hafta 1", Location: "YTÜ", OwnerTeam: "WEBLAB", StartDate: &start, SeasonID: &season})
	must(err)
	tk, err := tickets.Create(ctx, ticket.Ticket{EventID: ev.ID, TicketType: ticket.Guest, GuestFirstName: "Ada", GuestLastName: "Lovelace", GuestEmail: "ada@example.com"})
	must(err)
	c, err := svc.CreateInSeries(ctx, yk, sr.ID, ev.ID, "")
	must(err)
	entrants, err := svc.AddEntrants(ctx, yk, c.ID, []uuid.UUID{tk.ID})
	must(err)
	_, err = svc.SetScore(ctx, yk, c.ID, competition.ScoreInput{EntrantID: entrants[0].ID, Points: scoring.Points(50500)})
	must(err)
	_, err = svc.Start(ctx, yk, c.ID)
	must(err)
	preview, err := svc.PreviewResult(ctx, yk, c.ID)
	must(err)
	_, err = svc.PublishResult(ctx, yk, c.ID, competition.PublishInput{BasedOn: preview.BasedOn})
	must(err)
	_, err = svc.SetSeriesPeriods(ctx, yk, sr.ID, []competition.SeriesPeriod{{Slug: "bahar", Name: "2020 Bahar", StartsOn: "2020-02-01", EndsOn: "2020-06-30"}}, nil)
	must(err)

	series := "/v1/public/series/" + sr.Slug
	documented := map[string]string{series: "/public/series/{slug}", series + "/leaderboard": "/public/series/{slug}/leaderboard", series + "/competitions": "/public/series/{slug}/competitions"}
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
		route, _, _ := strings.Cut(path, "?")
		return resp, string(documentedResponse(t, fiber.MethodGet, documented[route], resp))
	}
	for path := range documented {
		if resp, body := get(path); resp.StatusCode != fiber.StatusNotFound || !strings.Contains(body, `"not_found"`) || resp.Header.Get(fiber.HeaderCacheControl) != "" {
			t.Errorf("%s of a series that is not public: %d %s", path, resp.StatusCode, body)
		}
	}
	_, err = svc.UpdateSeries(ctx, yk, sr.ID, competition.SeriesInput{Public: new(true)})
	must(err)

	period := `{"slug":"bahar","name":"2020 Bahar","startsOn":"2020-02-01","endsOn":"2020-06-30"}`
	for path, want := range map[string]string{
		series: `{"name":"AGC","ownerTeam":{"code":"WEBLAB","displayName":"` + organizer.Name("WEBLAB") + `"},"periods":[` + period +
			`],"seasons":[{"id":"` + season.String() + `","name":"` + season.String() + `"}],"currentPeriod":"bahar"}`,
		series + "/leaderboard":              `{"period":` + period + `,"seasonId":null,"rows":[{"rank":1,"displayName":"Ada Lovelace","total":50.5,"rounds":1}]}`,
		series + "/leaderboard?period=bahar": `{"period":` + period + `,"seasonId":null,"rows":[{"rank":1,"displayName":"Ada Lovelace","total":50.5,"rounds":1}]}`,
		series + "/leaderboard?season=" + season.String(): `{"period":null,"seasonId":"` + season.String() +
			`","rows":[{"rank":1,"displayName":"Ada Lovelace","total":50.5,"rounds":1}]}`,
		series + "/competitions?period=bahar": `{"period":` + period + `,"items":[{"slug":"` + c.Slug + `","name":"AGC Hafta 1","event":{"startsAt":"2020-03-02T15:00:00Z"}}]}`,
	} {
		resp, body := get(path)
		if etag := resp.Header.Get(fiber.HeaderETag); resp.StatusCode != fiber.StatusOK || body != want || !strings.HasPrefix(etag, "W/") ||
			resp.Header.Get(fiber.HeaderCacheControl) != "public, max-age=60, stale-while-revalidate=300" {
			t.Errorf("%s: %d %v\n%s\nwant\n%s", path, resp.StatusCode, resp.Header, body, want)
		} else if resp, _ := get(path, fiber.HeaderIfNoneMatch, etag, fiber.HeaderAuthorization, "Bearer bozuk"); resp.StatusCode != fiber.StatusNotModified {
			t.Errorf("%s, the same version: %d", path, resp.StatusCode)
		}
	}

	// Nothing in a row tells who the person is but the name.
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]any `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/openapi.json", nil), slowRequest)
	must(err)
	defer resp.Body.Close()
	must(json.NewDecoder(resp.Body).Decode(&doc))
	if got := strings.Join(slices.Sorted(maps.Keys(doc.Components.Schemas["competition.PublicSeriesRow"].Properties)), " "); got != "displayName rank rounds total" {
		t.Errorf("a row has %q", got)
	}

	for query, want := range map[string]struct {
		status int
		code   string
	}{
		"/leaderboard?period=yok":                             {fiber.StatusNotFound, "period_not_found"},
		"/competitions?period=yok":                            {fiber.StatusNotFound, "period_not_found"},
		"/leaderboard?season=x":                               {fiber.StatusBadRequest, "invalid_query"},
		"/leaderboard?period=bahar&season=" + season.String(): {fiber.StatusBadRequest, "invalid_query"},
	} {
		if resp, body := get(series + query); resp.StatusCode != want.status || !strings.Contains(body, `"`+want.code+`"`) || resp.Header.Get(fiber.HeaderCacheControl) != "" {
			t.Errorf("%s: %d %s", query, resp.StatusCode, body)
		}
	}

	// One budget with the published results.
	documented["/v1/public/competitions"] = "/public/competitions"
	limited := false
	for range 130 {
		if resp, _ := get("/v1/public/competitions"); resp.StatusCode == fiber.StatusTooManyRequests {
			limited = true
			break
		}
	}
	delete(documented, "/v1/public/competitions")
	for path := range documented {
		if resp, _ := get(path); !limited || resp.StatusCode != fiber.StatusTooManyRequests {
			t.Errorf("%s has a budget of its own: limited %t, then %d", path, limited, resp.StatusCode)
		}
	}

	app = memoryApp(keys.Parse())
	for path := range documented {
		if resp, body := get(path); resp.StatusCode != fiber.StatusNotFound || !strings.Contains(body, `"not_found"`) {
			t.Errorf("%s while off: %d %s", path, resp.StatusCode, body)
		}
	}
}
