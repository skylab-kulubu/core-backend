package httpx_test

import (
	"context"
	"encoding/json"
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

// submissionStore is a Stage's settings, kept here.
type submissionStore struct {
	settings *competition.SubmissionSettings
}

func (s *submissionStore) Settings(context.Context, uuid.UUID, uuid.UUID) (*competition.SubmissionSettings, error) {
	return s.settings, nil
}

func (s *submissionStore) SetSettings(_ context.Context, _, _ uuid.UUID, in competition.SubmissionSettings, basedOn *time.Time, _ audit.Actor) (competition.SubmissionSettings, error) {
	if s.settings != nil && basedOn == nil {
		return competition.SubmissionSettings{}, competition.ErrStageChanged
	}
	in.UpdatedAt = time.Now()
	s.settings = &in
	return in, nil
}

// The submission routes, each call and refusal checked against the document.
func TestOpenAPISampleCompetitionSubmissions(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	events, tickets, users := event.NewMemoryStore(), ticket.NewMemoryStore(), user.NewMemoryStore()
	competitions := competition.NewMemoryStore(events, tickets, users)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	deps.Events = event.NewService(events, az)
	deps.Competitions = competition.NewService(competitions, events, az)
	deps.CompetitionSubmissions = competition.NewSubmissions(competitions, events, az, &submissionStore{},
		competition.SubmissionMedia{Types: []string{"application/zip"}})
	app := httpx.New(deps)
	yk, me := groupToken(t, keys, uuid.NewString(), "/UYELER/YK"), groupToken(t, keys, uuid.NewString())
	eventID := competitionsSampleEvent(t, app, yk)
	const get, post, put = fiber.MethodGet, fiber.MethodPost, fiber.MethodPut
	sample := func(token, method, path, target, body string, status int, says ...string) []byte {
		t.Helper()
		resp := competitionsSampleCall(t, app, token, method, target, body)
		if cache := resp.Header.Get(fiber.HeaderCacheControl); !strings.Contains(cache, "no-store") && !strings.HasSuffix(path, "/competitions") {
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
	var created struct {
		ID     string
		Stages []struct{ ID string }
	}
	if err := json.Unmarshal(sample(yk, post, "/events/{eventId}/competitions", "/v1/events/"+eventID+"/competitions", `{"name":"Jam"}`, fiber.StatusCreated), &created); err != nil {
		t.Fatal(err)
	}
	const settingsPath = "/competitions/{id}/stages/{stageId}/submission-settings"
	settings := "/v1/competitions/" + created.ID + "/stages/" + created.Stages[0].ID + "/submission-settings"

	sample(yk, get, settingsPath, settings, "", fiber.StatusOK, `"settings":null`)
	sample(me, get, settingsPath, settings, "", fiber.StatusForbidden, `"forbidden"`)
	sample(yk, put, settingsPath, settings, `{"closesAt":"2027-01-01T00:00:00Z"}`, fiber.StatusBadRequest, `"competition_invalid"`, `"submission_takes_nothing"`)
	sample(yk, put, settingsPath, settings, `{"closesAt":"2027-01-01T00:00:00Z","link":true}`, fiber.StatusBadRequest, `"invalid_body"`)
	const takes = `{"closesAt":"2027-01-01T00:00:00Z","acceptsLinks":true,"acceptsFiles":true,"maxFiles":1,"maxFileMib":50,"fileTypes":["application/zip"]}`
	sample(yk, put, settingsPath, settings, takes, fiber.StatusOK, `"maxFileMib":50`)
	sample(yk, put, settingsPath, settings, takes, fiber.StatusConflict, `"stage_changed"`)
}

// Off (COMPETITION_SUBMISSIONS), the routes are not there, and nothing else
// of a Stage changes.
func TestCompetitionSubmissionsAreOffByDefault(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	yk := groupToken(t, keys, uuid.NewString(), "/UYELER/YK")
	stage := "/v1/competitions/" + uuid.NewString() + "/stages/" + uuid.NewString()
	for _, call := range [][2]string{{fiber.MethodGet, "/submission-settings"}, {fiber.MethodPut, "/submission-settings"}} {
		if resp := competitionsSampleCall(t, app, yk, call[0], stage+call[1], `{}`); resp.StatusCode != fiber.StatusNotFound {
			t.Errorf("%s %s: %d", call[0], call[1], resp.StatusCode)
		}
	}
}
