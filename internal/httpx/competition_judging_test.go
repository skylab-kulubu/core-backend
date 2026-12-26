package httpx_test

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// judgeStore keeps one judge.
type judgeStore struct {
	judges  []competition.Judge
	refusal error
}

func (s *judgeStore) Judges(context.Context, uuid.UUID) ([]competition.Judge, error) {
	return s.judges, nil
}

func (s *judgeStore) AssignJudge(_ context.Context, _ uuid.UUID, in competition.JudgeInput, by audit.Actor) (uuid.UUID, error) {
	if s.refusal != nil {
		return uuid.Nil, s.refusal
	}
	if len(s.judges) > 0 {
		return uuid.Nil, competition.ErrJudgeAssigned
	}
	s.judges = append(s.judges, competition.Judge{ID: uuid.New(), UserID: &in.UserID, Name: "Ada Lovelace", StageIDs: in.StageIDs,
		AssignedAt: time.Now(), AssignedBy: by.ID, AssignedByName: "Ayşe Işık"})
	return s.judges[0].ID, nil
}

func (s *judgeStore) RevokeJudge(_ context.Context, _, judgeID uuid.UUID, _ audit.Actor) error {
	if len(s.judges) == 0 || s.judges[0].ID != judgeID {
		return competition.ErrJudgeNotFound
	}
	s.judges = nil
	return nil
}

// The judges' routes, each call and refusal checked against the document.
func TestOpenAPISampleCompetitionJudges(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	store := &judgeStore{judges: []competition.Judge{}}
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	events, tickets, users := event.NewMemoryStore(), ticket.NewMemoryStore(), user.NewMemoryStore()
	person, _, err := users.Upsert(t.Context(), user.User{ID: uuid.New(), Email: "ada@example.test", FirstName: "Ada", LastName: "Lovelace"})
	if err != nil {
		t.Fatal(err)
	}
	competitions := competition.NewMemoryStore(events, tickets, users)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	deps.Events = event.NewService(events, az)
	deps.Competitions = competition.NewService(competitions, events, az, competition.WithJudging(true))
	deps.CompetitionJudging = competition.NewJudging(competitions, events, az, store, nil, users)
	app := httpx.New(deps)
	yk, other := groupToken(t, keys, uuid.NewString(), "/UYELER/YK"), groupToken(t, keys, uuid.NewString())
	eventID := competitionsSampleEvent(t, app, yk)
	const get, post, del = fiber.MethodGet, fiber.MethodPost, fiber.MethodDelete
	sample := func(token, method, path, target, body string, status int, says ...string) []byte {
		t.Helper()
		resp := competitionsSampleCall(t, app, token, method, target, body)
		if cache := resp.Header.Get(fiber.HeaderCacheControl); !strings.Contains(cache, "no-store") && strings.Contains(path, "judge") && status != fiber.StatusBadRequest {
			t.Errorf("%s %s may be cached: %q", method, target, cache)
		}
		got := competitionsSampleStatus(t, method, path, resp, status)
		for _, want := range says {
			if !strings.Contains(string(got), want) {
				t.Errorf("%s %s %s: %s does not say %s", method, target, body, got, want)
			}
		}
		return got
	}
	var created struct{ ID string }
	if err := json.Unmarshal(sample(yk, post, "/events/{eventId}/competitions", "/v1/events/"+eventID+"/competitions", `{"name":"Jam"}`, fiber.StatusCreated, `"assignJudges":true`), &created); err != nil {
		t.Fatal(err)
	}
	sample(yk, get, "/competition-strategies", "/v1/competition-strategies", "", fiber.StatusOK, `"rubric"`, `"mlh-stack"`)

	const judgesPath, onePath, candidatesPath = "/competitions/{id}/judges", "/competitions/{id}/judges/{judgeId}", "/competitions/{id}/judge-candidates"
	one := "/v1/competitions/" + created.ID
	judges, candidates := one+"/judges", one+"/judge-candidates"
	sample(yk, get, judgesPath, judges, "", fiber.StatusOK, `[]`)
	sample(other, get, judgesPath, judges, "", fiber.StatusForbidden, `"forbidden"`)
	sample("", get, judgesPath, judges, "", fiber.StatusUnauthorized)
	sample(yk, get, judgesPath, "/v1/competitions/x/judges", "", fiber.StatusBadRequest, `"invalid_id"`)
	sample(yk, get, judgesPath, "/v1/competitions/"+uuid.NewString()+"/judges", "", fiber.StatusNotFound, `"not_found"`)

	sample(yk, get, candidatesPath, candidates+"?q=ada%40example.test", "", fiber.StatusOK, `"a***@example.test"`, `"judge":false`)
	sample(yk, get, candidatesPath, candidates+"?q=ad", "", fiber.StatusBadRequest, `"staff_query_too_short"`)
	sample(yk, get, candidatesPath, candidates+"?q=lovelace", "", fiber.StatusServiceUnavailable, `"directory_unavailable"`)
	sample(other, get, candidatesPath, candidates+"?q=lovelace", "", fiber.StatusForbidden, `"forbidden"`)

	body := `{"userId":"` + person.ID.String() + `"}`
	sample(yk, post, judgesPath, judges, `{}`, fiber.StatusBadRequest, `"invalid_body"`)
	sample(yk, post, judgesPath, judges, `{"userId":"`+person.ID.String()+`","stageIds":["`+uuid.NewString()+`"]}`, fiber.StatusBadRequest, `"competition_invalid"`, `"judge_stages_invalid"`)
	sample(other, post, judgesPath, judges, body, fiber.StatusForbidden, `"forbidden"`)
	store.refusal = competition.ErrJudgeNoAccount
	sample(yk, post, judgesPath, judges, body, fiber.StatusBadRequest, `"judge_no_account"`)
	store.refusal = competition.ErrStatus
	sample(yk, post, judgesPath, judges, body, fiber.StatusConflict, `"competition_status"`)
	store.refusal = nil
	sample(yk, post, judgesPath, judges, body, fiber.StatusCreated, `"stageIds":[]`, `"Ada Lovelace"`)
	sample(yk, post, judgesPath, judges, body, fiber.StatusConflict, `"judge_assigned"`)
	sample(yk, get, candidatesPath, candidates+"?q=ada%40example.test", "", fiber.StatusOK, `"judge":true`)

	judge := judges + "/" + store.judges[0].ID.String()
	sample(yk, del, onePath, judges+"/x", "", fiber.StatusBadRequest, `"invalid_id"`)
	sample(other, del, onePath, judge, "", fiber.StatusForbidden, `"forbidden"`)
	sample(yk, del, onePath, judge, "", fiber.StatusNoContent)
	sample(yk, del, onePath, judge, "", fiber.StatusNotFound, `"judge_not_found"`)
}

// Off (COMPETITION_JUDGING), the routes are not there, no Competition says its
// judges may be assigned, and no Stage may be scored by them.
func TestCompetitionJudgingIsOffByDefault(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	yk := groupToken(t, keys, uuid.NewString(), "/UYELER/YK")
	call := func(method, target, body string) (int, string) {
		t.Helper()
		resp := competitionsSampleCall(t, app, yk, method, target, body)
		got, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(got)
	}
	eventID := competitionsSampleEvent(t, app, yk)
	status, competition := call(fiber.MethodPost, "/v1/events/"+eventID+"/competitions", `{"name":"Jam"}`)
	if status != fiber.StatusCreated || strings.Contains(competition, "assignJudges") {
		t.Errorf("a Competition while off: %d %s", status, competition)
	}
	one := "/v1/competitions/" + competitionsSampleField(t, []byte(competition), "id")
	for _, route := range [][2]string{{fiber.MethodGet, "/judges"}, {fiber.MethodPost, "/judges"}, {fiber.MethodDelete, "/judges/" + uuid.NewString()},
		{fiber.MethodGet, "/judge-candidates?q=ada"}} {
		if status, body := call(route[0], one+route[1], `{}`); status != fiber.StatusNotFound {
			t.Errorf("%s %s: %d %s", route[0], route[1], status, body)
		}
	}
	if _, body := call(fiber.MethodGet, "/v1/competition-strategies", ""); strings.Contains(body, "rubric") {
		t.Errorf("offered while off: %s", body)
	}
}
