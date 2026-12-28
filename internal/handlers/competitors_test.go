package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competitor"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func competitorApp(t *testing.T, ident authn.Identity, events event.Store, comps competitor.Store) *fiber.App {
	t.Helper()
	svc := competitor.NewService(comps, events, authz.NewAuthorizer(authz.DefaultPolicy()))
	h := NewCompetitorHandler(svc)
	app := fiber.New()
	app.Use(func(c fiber.Ctx) error {
		if ident.ID != uuid.Nil || len(ident.Groups) > 0 {
			c.Locals(authn.LocalsIdentity, ident)
		}
		return c.Next()
	})
	app.Get("/v1/competitors", h.List)
	app.Get("/v1/competitors/me", h.Mine)
	app.Get("/v1/competitors/leaderboard/team/:ownerTeam", h.LeaderboardByTeam)
	app.Get("/v1/competitors/leaderboard/season/:seasonId/team/:ownerTeam", h.LeaderboardBySeason)
	app.Get("/v1/competitors/user/:userId", h.ListByUser)
	app.Get("/v1/competitors/team/:ownerTeam", h.ListByOwnerTeam)
	app.Get("/v1/competitors/:id", h.Get)
	app.Post("/v1/competitors", h.Create)
	app.Put("/v1/competitors/:id", h.Update)
	app.Delete("/v1/competitors/:id", h.Delete)
	app.Post("/v1/competitors/:id/reinstate", h.Reinstate)
	app.Get("/v1/events/:eventId/competitors", h.ListByEvent)
	app.Get("/v1/events/:eventId/competitors/winner", h.Winner)
	return app
}

func TestCompetitorRequestProblems(t *testing.T) {
	t.Parallel()
	events := event.NewMemoryStore()
	comps := competitor.NewMemoryStore(events)
	app := competitorApp(t, weblabLeader(), events, comps)
	anon := competitorApp(t, authn.Identity{}, events, comps)
	for _, tc := range []struct{ method, path, param string }{
		{"GET", "/v1/competitors/bad", "id"},
		{"PUT", "/v1/competitors/bad", "id"},
		{"DELETE", "/v1/competitors/bad", "id"},
		{"POST", "/v1/competitors/bad/reinstate", "id"},
		{"GET", "/v1/events/bad/competitors", "eventId"},
		{"GET", "/v1/events/bad/competitors/winner", "eventId"},
		{"GET", "/v1/competitors/user/bad", "userId"},
		{"GET", "/v1/competitors/leaderboard/season/bad/team/WEBLAB", "seasonId"},
	} {
		wantCode(t, tc.path, callCoded(t, anon, tc.method, tc.path, "{"), fiber.StatusUnauthorized, "")
		got := callCoded(t, app, tc.method, tc.path, "{")
		wantCode(t, tc.path, got, fiber.StatusBadRequest, "invalid_id")
		if got.body["param"] != tc.param || got.body["detail"] != "Bad Request" {
			t.Fatalf("%s: %s", tc.path, got.raw)
		}
	}
	const base = "/v1/competitors"
	got := callCoded(t, app, fiber.MethodGet, base+"?lifecycle=private-value", "")
	wantCode(t, "lifecycle", got, fiber.StatusBadRequest, "invalid_query")
	if got.body["param"] != "lifecycle" || strings.Contains(got.raw, "private-value") {
		t.Fatalf("lifecycle: %s", got.raw)
	}
	wantCode(t, "update", callCoded(t, app, fiber.MethodPut, base+"/"+uuid.NewString(), "{"), fiber.StatusBadRequest, "invalid_body")
}

// No old record is added: whoever is signed in is sent to the Competition's
// Entrants, whatever they ask for, and nothing is written.
func TestCompetitorsAreAddedNoMore(t *testing.T) {
	t.Parallel()
	events := event.NewMemoryStore()
	comps := competitor.NewMemoryStore(events)
	ev, err := events.Create(t.Context(), event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB", Status: event.StatusPublished})
	if err != nil {
		t.Fatal(err)
	}
	const path = "/v1/competitors"
	valid := `{"userId":"` + partialMember().ID.String() + `","eventId":"` + ev.ID.String() + `"}`
	wantCode(t, "anonymous", callCoded(t, competitorApp(t, authn.Identity{}, events, comps), fiber.MethodPost, path, valid), fiber.StatusUnauthorized, "")
	for name, ident := range map[string]authn.Identity{"a Leader": weblabLeader(), "a member": partialMember()} {
		for _, body := range []string{valid, "{", ""} {
			got := callCoded(t, competitorApp(t, ident, events, comps), fiber.MethodPost, path, body)
			wantCode(t, name+" "+body, got, fiber.StatusGone, "competitors_closed")
			if detail, _ := got.body["detail"].(string); !strings.Contains(detail, "POST /v1/competitions/{id}/entrants") {
				t.Errorf("%s is not told where: %s", name, got.raw)
			}
		}
	}
	if left, err := comps.List(t.Context()); err != nil || len(left) != 0 {
		t.Fatalf("written %+v %v", left, err)
	}
}

// A store can refuse reinstatement without identifying an account state.
type refusedReinstatement struct {
	competitor.Store
	err error
}

func (s refusedReinstatement) Reinstate(context.Context, uuid.UUID, *uuid.UUID) error { return s.err }

func TestCompetitorConflictProblems(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	events := event.NewMemoryStore()
	comps := competitor.NewMemoryStore(events)
	ev, err := events.Create(ctx, event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB"})
	if err != nil {
		t.Fatal(err)
	}
	leader := weblabLeader()
	app := competitorApp(t, leader, events, comps)
	member := competitorApp(t, partialMember(), events, comps)
	register := func(userID uuid.UUID) competitor.Competitor {
		t.Helper()
		c, err := comps.Create(ctx, competitor.Competitor{UserID: userID, EventID: ev.ID})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	first, other, own := register(uuid.New()), register(uuid.New()), register(leader.ID)
	const base = "/v1/competitors"
	body := `{"userId":"` + other.UserID.String() + `","eventId":"` + ev.ID.String() + `"}`
	wantCode(t, "update", callCoded(t, app, fiber.MethodPut, base+"/"+first.ID.String(), body), fiber.StatusConflict, "competitor_exists")
	wantCode(t, "own score", callCoded(t, app, fiber.MethodPut, base+"/"+own.ID.String(), `{"userId":"`+other.UserID.String()+`","score":1}`), fiber.StatusForbidden, "own_competitor")
	if err := comps.Withdraw(ctx, other.ID, &leader.ID); err != nil {
		t.Fatal(err)
	}
	path := base + "/" + other.ID.String() + "/reinstate"
	for _, tc := range []struct {
		err  error
		code string
	}{
		{competitor.ErrAccountNotActive, "account_not_active"},
		{competitor.ErrConflict, ""},
	} {
		refused := competitorApp(t, leader, events, refusedReinstatement{comps, fmt.Errorf("private-value: %w", tc.err)})
		got := callCoded(t, refused, fiber.MethodPost, path, "")
		wantCode(t, "reinstate", got, fiber.StatusConflict, tc.code)
		if got.body["title"] != "Conflict" || got.body["detail"] != "Conflict" || strings.Contains(got.raw, "private-value") {
			t.Fatalf("conflict: %s", got.raw)
		}
	}
	if err := events.Archive(ctx, ev.ID, nil); err != nil {
		t.Fatal(err)
	}
	wantCode(t, "archive hidden from member", callCoded(t, member, fiber.MethodPost, path, ""), fiber.StatusForbidden, "")
	wantCode(t, "archived", callCoded(t, app, fiber.MethodPost, path, ""), fiber.StatusConflict, "event_archived")
}

func TestCompetitorOwnReadHTTP(t *testing.T) {
	t.Parallel()
	events := event.NewMemoryStore()
	comps := competitor.NewMemoryStore(events)
	ev, err := events.Create(t.Context(), event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	userID := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	ident := authn.Identity{ID: userID, Profile: user.Profile{Email: "ada@example.com"}}
	app := competitorApp(t, ident, events, comps)

	created, err := comps.Create(t.Context(), competitor.Competitor{UserID: userID, EventID: ev.ID})
	if err != nil {
		t.Fatal(err)
	}

	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/competitors/me", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		t.Fatalf("me status %d", resp.StatusCode)
	}

	resp, err = app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/events/"+ev.ID.String()+"/competitors", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		t.Fatalf("own list status %d", resp.StatusCode)
	}
	var listed []competitor.Competitor
	if err := json.NewDecoder(resp.Body).Decode(&listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].ID != created.ID {
		t.Fatalf("listed %+v", listed)
	}

	public := competitorApp(t, authn.Identity{}, events, comps)
	resp, err = public.Test(httptest.NewRequest(fiber.MethodGet, "/v1/events/"+ev.ID.String()+"/competitors", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("anon list %d", resp.StatusCode)
	}
}

func TestCompetitorStaffScoreAndForbiddenHTTP(t *testing.T) {
	t.Parallel()
	events := event.NewMemoryStore()
	comps := competitor.NewMemoryStore(events)
	ev, err := events.Create(t.Context(), event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	userID := uuid.MustParse("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa")
	created, err := comps.Create(t.Context(), competitor.Competitor{UserID: userID, EventID: ev.ID})
	if err != nil {
		t.Fatal(err)
	}

	stranger := authn.Identity{ID: uuid.MustParse("bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"), Groups: []string{"/UYELER/ARGE/SKYSEC"}}
	app := competitorApp(t, stranger, events, comps)
	req := httptest.NewRequest(fiber.MethodPut, "/v1/competitors/"+created.ID.String(), strings.NewReader(
		`{"userId":"`+userID.String()+`","eventId":"`+ev.ID.String()+`","score":9,"isWinner":true}`,
	))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusForbidden {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("stranger status %d body %s", resp.StatusCode, body)
	}

	leader := authn.Identity{ID: uuid.MustParse("cccccccc-cccc-cccc-cccc-cccccccccccc"), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	app = competitorApp(t, leader, events, comps)
	req = httptest.NewRequest(fiber.MethodPut, "/v1/competitors/"+created.ID.String(), strings.NewReader(
		`{"userId":"`+userID.String()+`","eventId":"`+ev.ID.String()+`","score":9,"isWinner":true}`,
	))
	req.Header.Set("Content-Type", "application/json")
	resp, err = app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("leader status %d body %s", resp.StatusCode, body)
	}

	public := competitorApp(t, authn.Identity{}, events, comps)
	resp, err = public.Test(httptest.NewRequest(fiber.MethodGet, "/v1/events/"+ev.ID.String()+"/competitors/winner", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("anon winner %d", resp.StatusCode)
	}

	resp, err = app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/events/"+ev.ID.String()+"/competitors/winner", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("winner status %d body %s", resp.StatusCode, body)
	}

	resp, err = public.Test(httptest.NewRequest(fiber.MethodGet, "/v1/competitors/leaderboard/team/WEBLAB", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("anon leaderboard %d", resp.StatusCode)
	}

	resp, err = app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/competitors/leaderboard/team/WEBLAB", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		t.Fatalf("leaderboard status %d", resp.StatusCode)
	}
	var board []competitor.LeaderboardEntry
	if err := json.NewDecoder(resp.Body).Decode(&board); err != nil {
		t.Fatal(err)
	}
	if len(board) != 1 || board[0].UserID != userID || board[0].TotalScore != 9 || board[0].Rank != 1 {
		t.Fatalf("board %+v", board)
	}
}

func TestCompetitorDumpAndUserRoutesRequireAuthz(t *testing.T) {
	t.Parallel()
	events := event.NewMemoryStore()
	comps := competitor.NewMemoryStore(events)
	ev, err := events.Create(t.Context(), event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	owner := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	other := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	created, err := comps.Create(t.Context(), competitor.Competitor{UserID: owner, EventID: ev.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := comps.Create(t.Context(), competitor.Competitor{UserID: other, EventID: ev.ID}); err != nil {
		t.Fatal(err)
	}

	anon := competitorApp(t, authn.Identity{}, events, comps)
	resp, err := anon.Test(httptest.NewRequest(fiber.MethodGet, "/v1/competitors", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("anon dump %d", resp.StatusCode)
	}
	resp, err = anon.Test(httptest.NewRequest(fiber.MethodGet, "/v1/competitors/"+created.ID.String(), nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("anon get %d", resp.StatusCode)
	}
	resp, err = anon.Test(httptest.NewRequest(fiber.MethodGet, "/v1/competitors/user/"+owner.String(), nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("anon user %d", resp.StatusCode)
	}

	member := competitorApp(t, authn.Identity{
		ID:     uuid.MustParse("33333333-3333-3333-3333-333333333333"),
		Groups: []string{"/UYELER/ARGE/SKYSEC"},
	}, events, comps)
	resp, err = member.Test(httptest.NewRequest(fiber.MethodGet, "/v1/competitors", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusForbidden {
		t.Fatalf("member dump %d", resp.StatusCode)
	}
	resp, err = member.Test(httptest.NewRequest(fiber.MethodGet, "/v1/competitors/user/"+owner.String(), nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusForbidden {
		t.Fatalf("member other user %d", resp.StatusCode)
	}

	self := competitorApp(t, authn.Identity{ID: owner}, events, comps)
	resp, err = self.Test(httptest.NewRequest(fiber.MethodGet, "/v1/competitors/user/"+owner.String(), nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		t.Fatalf("self user %d", resp.StatusCode)
	}
	var mine []competitor.Competitor
	if err := json.NewDecoder(resp.Body).Decode(&mine); err != nil {
		t.Fatal(err)
	}
	if len(mine) != 1 || mine[0].UserID != owner {
		t.Fatalf("mine %+v", mine)
	}

	yk := competitorApp(t, authn.Identity{
		ID:     uuid.MustParse("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"),
		Groups: []string{"/UYELER/YK"},
	}, events, comps)
	resp, err = yk.Test(httptest.NewRequest(fiber.MethodGet, "/v1/competitors", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("yk dump %d %s", resp.StatusCode, body)
	}
	var all []competitor.Competitor
	if err := json.NewDecoder(resp.Body).Decode(&all); err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("all %+v", all)
	}
}

// Moving a competitor to a draft or a cancelled Event answers 409 with the
// reason's code, and the competitor stays where it was.
func TestCompetitorMoveToAClosedEventHTTP(t *testing.T) {
	t.Parallel()
	events := event.NewMemoryStore()
	comps := competitor.NewMemoryStore(events)
	seed := func(status event.Status) event.Event {
		ev, err := events.Create(t.Context(), event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB", Status: status})
		if err != nil {
			t.Fatal(err)
		}
		return ev
	}
	from := seed(event.StatusPublished)
	created, err := comps.Create(t.Context(), competitor.Competitor{UserID: uuid.New(), EventID: from.ID})
	if err != nil {
		t.Fatal(err)
	}
	leader := authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	app := competitorApp(t, leader, events, comps)
	for _, tc := range []struct {
		target event.Event
		code   string
	}{
		{seed(event.StatusDraft), "event_not_published"},
		{seed(event.StatusCancelled), "event_cancelled"},
	} {
		req := httptest.NewRequest(fiber.MethodPut, "/v1/competitors/"+created.ID.String(), strings.NewReader(
			`{"userId":"`+created.UserID.String()+`","eventId":"`+tc.target.ID.String()+`"}`,
		))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != fiber.StatusConflict || body["code"] != tc.code {
			t.Fatalf("move to %s: %d %v, want 409 %s", tc.target.Status, resp.StatusCode, body, tc.code)
		}
		if got, err := comps.Get(t.Context(), created.ID); err != nil || got.EventID != from.ID {
			t.Fatalf("competitor after the refused move %+v %v", got, err)
		}
	}
}

// A cancelled Event's competitor keeps its person: PUT with another userId
// is 409 event_cancelled; its score stays editable.
func TestCompetitorChangePersonInACancelledEventHTTP(t *testing.T) {
	t.Parallel()
	events := event.NewMemoryStore()
	comps := competitor.NewMemoryStore(events)
	ev, err := events.Create(t.Context(), event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB", Status: event.StatusCancelled})
	if err != nil {
		t.Fatal(err)
	}
	created, err := comps.Create(t.Context(), competitor.Competitor{UserID: uuid.New(), EventID: ev.ID})
	if err != nil {
		t.Fatal(err)
	}
	leader := authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	app := competitorApp(t, leader, events, comps)
	put := func(userID uuid.UUID) (int, map[string]any) {
		req := httptest.NewRequest(fiber.MethodPut, "/v1/competitors/"+created.ID.String(), strings.NewReader(
			`{"userId":"`+userID.String()+`","eventId":"`+ev.ID.String()+`","score":3}`,
		))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, body
	}
	if code, body := put(uuid.New()); code != fiber.StatusConflict || body["code"] != "event_cancelled" {
		t.Fatalf("changing the person: %d %v, want 409 event_cancelled", code, body)
	}
	if got, err := comps.Get(t.Context(), created.ID); err != nil || got.UserID != created.UserID || got.Score != nil {
		t.Fatalf("competitor after the refused edit %+v %v", got, err)
	}
	if code, body := put(created.UserID); code != fiber.StatusOK {
		t.Fatalf("scoring in a cancelled Event: %d %v", code, body)
	}
}
