package httpx_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/handlers"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// teamSignupStore answers mine, or refuses with refusal.
type teamSignupStore struct {
	mine    competition.MyTeam
	refusal error
	name    string
}

// competitors are people Keycloak knows no rights of, or cannot be asked about.
type competitors struct{ away error }

func (c *competitors) PrincipalFor(_ context.Context, id uuid.UUID) (authz.Principal, error) {
	return authz.Principal{ID: id.String()}, c.away
}

func (s *teamSignupStore) MyTeams(context.Context, uuid.UUID) ([]competition.MyTeam, error) {
	return []competition.MyTeam{s.mine}, s.refusal
}

func (s *teamSignupStore) OpenTeam(_ context.Context, _ uuid.UUID, _ competition.TeamChanger, name string) (competition.MyTeam, error) {
	s.name = name
	return s.mine, s.refusal
}

func (s *teamSignupStore) JoinTeam(context.Context, uuid.UUID, competition.TeamChanger, string) (competition.MyTeam, error) {
	return s.mine, s.refusal
}

func (s *teamSignupStore) LeaveTeam(context.Context, uuid.UUID, competition.TeamChanger) (competition.MyTeam, error) {
	out := s.mine
	out.Team = nil
	return out, s.refusal
}

func (s *teamSignupStore) InviteToTeam(_ context.Context, _, _ uuid.UUID, _ string, ttl time.Duration) (time.Time, error) {
	return time.Now().Add(ttl), s.refusal
}

func (s *teamSignupStore) DropTeamInvite(context.Context, uuid.UUID, uuid.UUID) error {
	return s.refusal
}

const (
	teamsPath      = "/competitions/{id}/teams"
	teamsMinePath  = "/competitions/my-teams"
	teamJoinPath   = teamsPath + "/join"
	teamLeavePath  = teamsPath + "/mine/leave"
	teamInvitePath = teamsPath + "/mine/invite"
)

// The routes of the competitors' own teams, each call and refusal checked
// against the document.
func TestOpenAPISampleCompetitionTeamSignup(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	least, most, ends := 2, 4, time.Now().Add(time.Hour)
	store := &teamSignupStore{mine: competition.MyTeam{
		Competition:  competition.TeamCompetition{ID: uuid.New(), Name: "Jam", Status: competition.StatusOpen, TeamMin: &least, TeamMax: &most},
		Event:        competition.MyCompetitionEvent{ID: uuid.New(), Name: "Oyun Günleri"},
		EnterRefusal: competition.TeamRefusedTaken,
		Team: &competition.OwnTeam{ID: uuid.New(), TeamName: "Kediler", Status: competition.EntrantActive, Captain: true, InviteExpiresAt: &ends, CanLeave: true,
			Members: []competition.TeamMate{{DisplayName: "Ada Lovelace", Captain: true, Me: true}}},
	}}
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	events, tickets, users := event.NewMemoryStore(), ticket.NewMemoryStore(), user.NewMemoryStore()
	people := &competitors{}
	deps.CompetitionTeamSignup = competition.NewTeamSignup(competition.NewMemoryStore(events, tickets, users), events, authz.NewAuthorizer(authz.DefaultPolicy()), people, store)
	app := httpx.New(deps)
	const get, post, del = fiber.MethodGet, fiber.MethodPost, fiber.MethodDelete
	teams := "/v1/competitions/" + store.mine.Competition.ID.String() + "/teams"
	// Each call is another person's: the budget is one person's.
	sample := func(method, path, target, body string, status int, says ...string) {
		t.Helper()
		resp := competitionsSampleCall(t, app, groupToken(t, keys, uuid.NewString()), method, target, body)
		if cache := resp.Header.Get(fiber.HeaderCacheControl); !strings.Contains(cache, "no-store") {
			t.Errorf("%s %s may be cached: %q", method, target, cache)
		}
		got := competitionsSampleStatus(t, method, path, resp, status)
		for _, want := range says {
			if !strings.Contains(string(got), want) {
				t.Errorf("%s %s %s: %s does not say %s", method, target, body, got, want)
			}
		}
	}
	const open, join = `{"teamName":"Kediler"}`, `{"code":"7K2M-9QXT-4B8C-HJ5R"}`
	routes := []struct {
		method, path, target, body string
		status                     int
		says                       string
	}{
		{get, teamsMinePath, "/v1/competitions/my-teams", "", fiber.StatusOK, `"inviteExpiresAt"`},
		{post, teamsPath, teams, open, fiber.StatusCreated, `"captain":true`},
		{post, teamJoinPath, teams + "/join", join, fiber.StatusOK, `"enterRefusal":"ticket_taken"`},
		{post, teamLeavePath, teams + "/mine/leave", "", fiber.StatusOK, `"team":null`},
		{post, teamInvitePath, teams + "/mine/invite", "", fiber.StatusCreated, `"code"`},
		{del, teamInvitePath, teams + "/mine/invite", "", fiber.StatusNoContent, ""},
	}
	for _, r := range routes {
		sample(r.method, r.path, r.target, r.body, r.status, r.says)
		competitionsSampleStatus(t, r.method, r.path, competitionsSampleCall(t, app, "", r.method, r.target, r.body), fiber.StatusUnauthorized)
		if r.method != get {
			sample(r.method, r.path, strings.Replace(r.target, store.mine.Competition.ID.String(), "x", 1), r.body, fiber.StatusBadRequest, `"invalid_id"`)
		}
	}
	if store.name != "Kediler" {
		t.Errorf("the team's name is %q", store.name)
	}
	sample(post, teamsPath, teams, `{"teamName":" "}`, fiber.StatusBadRequest, `"competition_invalid"`, `"team_name_required"`)
	sample(post, teamsPath, teams, `{"name":"Kediler"}`, fiber.StatusBadRequest, `"invalid_body"`)
	sample(post, teamJoinPath, teams+"/join", `{}{}`, fiber.StatusBadRequest, `"invalid_body"`)
	for _, c := range []struct {
		refusal              error
		status               int
		code                 string
		method, path, target string
		body                 string
	}{
		{competition.ErrNotFound, 404, "not_found", post, teamsPath, teams, open},
		{competition.ErrTeamNameTaken, 409, "team_name_taken", post, teamsPath, teams, open},
		{competition.TeamRefusedLimit, 409, "team_limit", post, teamsPath, teams, open},
		{competition.TeamRefusedMode, 409, "entrant_mode", post, teamsPath, teams, open},
		{competition.TeamRefusedJudge, 409, "judge_assigned", post, teamsPath, teams, open},
		{competition.ErrForbidden, 403, "forbidden", post, teamsPath, teams, open},
		{competition.TeamRefusedInvite, 404, "invite_not_found", post, teamJoinPath, teams + "/join", join},
		{competition.TeamRefusedFull, 409, "team_full", post, teamJoinPath, teams + "/join", join},
		{competition.TeamRefusedScored, 409, "team_scored", post, teamJoinPath, teams + "/join", join},
		{competition.TeamRefusedTaken, 409, "ticket_taken", post, teamJoinPath, teams + "/join", join},
		{competition.TeamRefusedStatus, 409, "competition_status", post, teamJoinPath, teams + "/join", join},
		{competition.TeamRefusedNoTeam, 409, "not_in_team", post, teamLeavePath, teams + "/mine/leave", ""},
		{competition.TeamRefusedOrganizers, 409, "team_by_organizer", post, teamLeavePath, teams + "/mine/leave", ""},
		{competition.TeamRefusedInactive, 409, "entrant_status", post, teamLeavePath, teams + "/mine/leave", ""},
		{competition.TeamRefusedOwn, 403, "own_entrant", post, teamLeavePath, teams + "/mine/leave", ""},
		{competition.TeamRefusedCaptain, 403, "not_team_captain", post, teamInvitePath, teams + "/mine/invite", ""},
		{competition.TeamRefusedCaptain, 403, "not_team_captain", del, teamInvitePath, teams + "/mine/invite", ""},
	} {
		store.refusal = c.refusal
		sample(c.method, c.path, c.target, c.body, c.status, `"`+c.code+`"`, `"detail"`)
	}
	store.refusal = nil

	// While Keycloak does not say who runs the Competition nobody opens, joins
	// or leaves a team; the page of one's teams is still there.
	people.away = identity.ErrPrincipalUnavailable
	for _, r := range routes[1:4] {
		sample(r.method, r.path, r.target, r.body, fiber.StatusServiceUnavailable, `"directory_unavailable"`)
	}
	sample(get, teamsMinePath, "/v1/competitions/my-teams", "", fiber.StatusOK, `"leaveRefusal":"directory_unavailable"`)
	people.away = nil

	// Trying codes: a person's eleventh in a minute is not looked at, another
	// person's still is.
	one := groupToken(t, keys, uuid.NewString())
	for i := range handlers.TeamSignupsPerMinute {
		if resp := competitionsSampleCall(t, app, one, post, teams+"/join", join); resp.StatusCode != fiber.StatusOK {
			t.Fatalf("try %d: %d", i+1, resp.StatusCode)
		}
	}
	limited := competitionsSampleCall(t, app, one, post, teams+"/join", join)
	if got := string(competitionsSampleStatus(t, post, teamJoinPath, limited, fiber.StatusTooManyRequests)); !strings.Contains(got, `"team_signup_rate_limited"`) || !strings.Contains(got, `"retryAfterSeconds":`) {
		t.Errorf("past the budget: %s", got)
	}
	sample(post, teamJoinPath, teams+"/join", join, fiber.StatusOK)
}

// Off (COMPETITION_TEAM_SIGNUP), the routes are not there: "my-teams" is read as
// a Competition's id, as before.
func TestCompetitionTeamSignupIsOffByDefault(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	events, tickets, users := event.NewMemoryStore(), ticket.NewMemoryStore(), user.NewMemoryStore()
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	deps.Competitions = competition.NewService(competition.NewMemoryStore(events, tickets, users), events, az)
	app := httpx.New(deps)
	token, teams := groupToken(t, keys, uuid.NewString()), "/v1/competitions/"+uuid.NewString()+"/teams"
	if resp := competitionsSampleCall(t, app, token, fiber.MethodGet, "/v1/competitions/my-teams", ""); resp.StatusCode != fiber.StatusBadRequest {
		t.Errorf("my-teams answers %d", resp.StatusCode)
	}
	for _, route := range [][2]string{{fiber.MethodPost, ""}, {fiber.MethodPost, "/join"}, {fiber.MethodPost, "/mine/leave"}, {fiber.MethodPost, "/mine/invite"}, {fiber.MethodDelete, "/mine/invite"}} {
		if resp := competitionsSampleCall(t, app, token, route[0], teams+route[1], `{}`); resp.StatusCode != fiber.StatusNotFound {
			t.Errorf("%s %s answers %d", route[0], route[1], resp.StatusCode)
		}
	}
}
