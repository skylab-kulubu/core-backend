package httpx_test

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// predictionStore is one Entrant's predictions, person's, and the Stage's key,
// kept here.
type predictionStore struct {
	person  uuid.UUID
	key     *competition.MetricKey
	mine    []competition.Prediction
	refusal error
}

func (s *predictionStore) Key(context.Context, uuid.UUID, uuid.UUID) (*competition.MetricKey, error) {
	return s.key, nil
}

func (s *predictionStore) SetKey(_ context.Context, w competition.KeyWrite) error {
	if s.refusal == nil {
		s.key = &competition.MetricKey{Columns: w.Columns[:], Rows: w.Rows, PublicRows: 1, Ready: true, UpdatedAt: time.Now()}
	}
	return s.refusal
}

func (s *predictionStore) Mine(_ context.Context, _, _, person uuid.UUID) (competition.MyPredictions, error) {
	if person != s.person {
		return competition.MyPredictions{}, competition.ErrNotFound
	}
	out := competition.MyPredictions{EntrantID: person, Predictions: s.mine}
	if errors.As(s.refusal, &out.SubmitRefusal); s.key != nil {
		out.Settings = &competition.PredictionSettings{Metric: scoring.MetricAccuracy, Columns: s.key.Columns, Rows: s.key.Rows, PublicFraction: 300, MaxFileMiB: 10, DailyLimit: 5, FinalSelections: 2}
	}
	out.CanSubmit = out.SubmitRefusal == ""
	return out, nil
}

func (s *predictionStore) Submit(_ context.Context, w competition.PredictionWrite) (competition.Prediction, bool, error) {
	if w.Person != s.person {
		return competition.Prediction{}, false, competition.ErrNotFound
	}
	if s.refusal != nil {
		return competition.Prediction{}, false, s.refusal
	}
	if len(s.mine) > 0 {
		return s.mine[0], false, nil
	}
	s.mine = []competition.Prediction{{ID: uuid.New(), EntrantID: w.Person, SubmittedAt: time.Now(), State: competition.PredictionQueued}}
	return s.mine[0], true, nil
}

func (s *predictionStore) Select(_ context.Context, _, _, person uuid.UUID, ids []uuid.UUID) error {
	if person != s.person {
		return competition.ErrNotFound
	}
	return s.refusal
}

func (s *predictionStore) List(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) ([]competition.Prediction, error) {
	return s.mine, s.refusal
}

// uploadedCSV is a private file of data.
type uploadedCSV struct {
	media.PrivateObjects
	data string
}

func (u *uploadedCSV) Read(context.Context, media.SealedObject) ([]byte, error) {
	return []byte(u.data), nil
}

// The prediction routes, each call and refusal checked against the document.
func TestOpenAPISampleCompetitionPredictions(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	person, organizer := uuid.New(), uuid.New()
	store, files := &predictionStore{person: person, mine: []competition.Prediction{}}, &uploadedCSV{data: "id,label\na,x\nb,y\n"}
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	events, tickets, users := event.NewMemoryStore(), ticket.NewMemoryStore(), user.NewMemoryStore()
	competitions, uploads := competition.NewMemoryStore(events, tickets, users), media.NewMemoryStore()
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	deps.Events = event.NewService(events, az)
	deps.Competitions = competition.NewService(competitions, events, az, competition.WithPredictions())
	deps.CompetitionPredictions = competition.NewPredictions(competitions, events, az, store,
		competition.PredictionMedia{Store: uploads, Linker: media.NewLinker(uploads), Objects: files})
	app := httpx.New(deps)
	yk, me, other := groupToken(t, keys, organizer.String(), "/UYELER/YK"), groupToken(t, keys, person.String()), groupToken(t, keys, uuid.NewString())
	eventID := competitionsSampleEvent(t, app, yk)
	const get, post, put, patch = fiber.MethodGet, fiber.MethodPost, fiber.MethodPut, fiber.MethodPatch
	sample := func(token, method, path, target, body string, status int, says ...string) []byte {
		t.Helper()
		resp := competitionsSampleCall(t, app, token, method, target, body)
		if cache := resp.Header.Get(fiber.HeaderCacheControl); !strings.Contains(cache, "no-store") && method != patch && !strings.HasPrefix(path, "/events/") && path != "/competition-strategies" {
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
	upload := func(by uuid.UUID, purpose string) string {
		t.Helper()
		m := media.Media{ID: uuid.New(), Name: "dosya.csv", Type: "text/csv", Size: 8, Purpose: purpose, UploadedBy: by, Visibility: media.VisibilityPrivate,
			Status: media.StatusPending, Encryption: &media.Encryption{Algorithm: "x", WrappedKey: "y", KeyVersion: 1}}
		m.Key = "files/" + m.ID.String()
		created, err := uploads.Create(t.Context(), m)
		if err != nil {
			t.Fatal(err)
		}
		return `{"mediaId":"` + created.ID.String() + `"}`
	}
	var created struct {
		ID     string
		Stages []struct{ ID string }
	}
	if err := json.Unmarshal(sample(yk, post, "/events/{eventId}/competitions", "/v1/events/"+eventID+"/competitions", `{"name":"Datathon"}`, fiber.StatusCreated), &created); err != nil {
		t.Fatal(err)
	}
	const (
		stagePath  = "/competitions/{id}/stages/{stageId}"
		keyPath    = stagePath + "/metric-key"
		submitPath = stagePath + "/predictions"
		minePath   = submitPath + "/mine"
		finalPath  = submitPath + "/final"
	)
	stage := "/v1/competitions/" + created.ID + "/stages/" + created.Stages[0].ID
	key, submit, mine, final := stage+"/metric-key", stage+"/predictions", stage+"/predictions/mine", stage+"/predictions/final"

	// The answer key.
	sample(yk, get, "/competition-strategies", "/v1/competition-strategies", "", fiber.StatusOK, `"metric"`, `"kaggle"`)
	sample(yk, get, keyPath, key, "", fiber.StatusOK, `"key":null`)
	sample(me, get, keyPath, key, "", fiber.StatusForbidden, `"forbidden"`)
	sample("", get, keyPath, key, "", fiber.StatusUnauthorized)
	sample(yk, get, keyPath, "/v1/competitions/"+created.ID+"/stages/"+uuid.NewString()+"/metric-key", "", fiber.StatusNotFound, `"stage_not_found"`)
	sample(yk, put, keyPath, key, upload(organizer, media.PurposeCompetitionAnswerKey), fiber.StatusConflict, `"predictions_not_taken"`)
	sample(yk, patch, stagePath, stage, `{"strategy":"metric","config":{"metric":"accuracy"}}`, fiber.StatusOK, `"metric"`)
	sample(yk, put, keyPath, key, `{}`, fiber.StatusBadRequest, `"invalid_body"`)
	sample(yk, put, keyPath, key, `{"mediaId":"`+uuid.NewString()+`"}`, fiber.StatusUnprocessableEntity, `"file_invalid"`)
	sample(yk, put, keyPath, key, upload(person, media.PurposeCompetitionAnswerKey), fiber.StatusUnprocessableEntity, `"file_invalid"`)
	sample(yk, put, keyPath, key, upload(organizer, media.PurposeCompetitionPrediction), fiber.StatusUnprocessableEntity, `"file_invalid"`)
	files.data = "id,label\na,x\na,y\n"
	sample(yk, put, keyPath, key, upload(organizer, media.PurposeCompetitionAnswerKey), fiber.StatusUnprocessableEntity, `"metric_key_invalid"`, `"reason":"row_twice"`, `"line":3`)
	files.data = "id,label\na,x\nb,y\n"
	sample(me, put, keyPath, key, upload(person, media.PurposeCompetitionAnswerKey), fiber.StatusForbidden, `"forbidden"`)
	sample(yk, put, keyPath, key, upload(organizer, media.PurposeCompetitionAnswerKey), fiber.StatusOK, `"columns":["id","label"]`, `"rows":2`, `"ready":true`)
	for err, code := range map[error]string{competition.ErrPredictionsExist: `"predictions_exist"`, competition.ErrStageChanged: `"stage_changed"`, competition.ErrStatus: `"competition_status"`} {
		store.refusal = err
		sample(yk, put, keyPath, key, upload(organizer, media.PurposeCompetitionAnswerKey), fiber.StatusConflict, code)
	}
	store.refusal = competition.ErrCompetesHere
	sample(yk, put, keyPath, key, upload(organizer, media.PurposeCompetitionAnswerKey), fiber.StatusForbidden, `"competes_here"`)
	store.refusal = nil

	// The Entrant's.
	sample(me, get, minePath, mine, "", fiber.StatusOK, `"canSubmit":true`, `"predictions":[]`, `"dailyLimit":5`)
	sample(other, get, minePath, mine, "", fiber.StatusNotFound, `"not_found"`)
	sample("", get, minePath, mine, "", fiber.StatusUnauthorized)
	file := upload(person, media.PurposeCompetitionPrediction)
	sample(other, post, submitPath, submit, file, fiber.StatusNotFound, `"not_found"`)
	sample(me, post, submitPath, submit, `{"file":"x"}`, fiber.StatusBadRequest, `"invalid_body"`)
	sample(me, post, submitPath, submit, `{"mediaId":"`+uuid.NewString()+`"}`, fiber.StatusUnprocessableEntity, `"file_invalid"`)
	for _, refusal := range []competition.PredictionRefusal{competition.PredictionsStatus, competition.PredictionsNotTaken, competition.PredictionsNotOpen, competition.PredictionsClosed, competition.PredictionsLimit} {
		store.refusal = refusal
		if got := sample(me, post, submitPath, submit, file, fiber.StatusConflict, `"`+string(refusal)+`"`); strings.Contains(string(got), `"detail":""`) || !strings.Contains(string(got), `"detail"`) {
			t.Errorf("%s says nothing: %s", refusal, got)
		}
		sample(me, get, minePath, mine, "", fiber.StatusOK, `"submitRefusal":"`+string(refusal)+`"`, `"canSubmit":false`)
	}
	store.refusal = competition.ErrFileTooBig
	sample(me, post, submitPath, submit, file, fiber.StatusBadRequest, `"submission_file_too_big"`)
	store.refusal = nil
	if got := sample(me, post, submitPath, submit, file, fiber.StatusCreated, `"queued"`, `"publicScore":null`); strings.Contains(string(got), "privateScore") {
		t.Errorf("the answer has a private score: %s", got)
	}
	sample(me, post, submitPath, submit, file, fiber.StatusOK, `"queued"`)

	choice := `{"predictionIds":["` + store.mine[0].ID.String() + `"]}`
	sample(me, put, finalPath, final, choice, fiber.StatusOK, `"predictions"`)
	sample(me, put, finalPath, final, `{"predictionIds":[]}`, fiber.StatusOK)
	sample(me, put, finalPath, final, `{}`, fiber.StatusBadRequest, `"invalid_body"`)
	sample(other, put, finalPath, final, choice, fiber.StatusNotFound, `"not_found"`)
	store.refusal = competition.ErrTooManySelected
	sample(me, put, finalPath, final, choice, fiber.StatusBadRequest, `"too_many_selected"`)
	store.refusal = competition.ErrPredictionNotFound
	sample(me, put, finalPath, final, choice, fiber.StatusNotFound, `"prediction_not_found"`)
	store.refusal = competition.PredictionsClosed
	sample(me, put, finalPath, final, choice, fiber.StatusConflict, `"predictions_closed"`)
	store.refusal = nil

	// The organizers'.
	public, private := scoring.Points(87500), scoring.Points(85125)
	store.mine[0].State, store.mine[0].PublicScore, store.mine[0].PrivateScore = competition.PredictionScored, &public, &private
	ofOne := submit + "?entrantId=" + person.String()
	sample(yk, get, submitPath, ofOne, "", fiber.StatusOK, `"publicScore":87.5`, `"privateScore":85.125`)
	sample(yk, get, submitPath, submit, "", fiber.StatusBadRequest, `"invalid_query"`)
	sample(other, get, submitPath, ofOne, "", fiber.StatusForbidden, `"forbidden"`)
	sample("", get, submitPath, ofOne, "", fiber.StatusUnauthorized)
}

// Off (COMPETITION_METRIC), the routes are not there, no Stage can be scored
// so, and nothing else of a Stage changes.
func TestCompetitionPredictionsAreOffByDefault(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	yk := groupToken(t, keys, uuid.NewString(), "/UYELER/YK")
	stage := "/v1/competitions/" + uuid.NewString() + "/stages/" + uuid.NewString()
	for _, call := range [][2]string{{fiber.MethodGet, "/metric-key"}, {fiber.MethodPut, "/metric-key"}, {fiber.MethodGet, "/predictions/mine"},
		{fiber.MethodGet, "/predictions"}, {fiber.MethodPost, "/predictions"}, {fiber.MethodPut, "/predictions/final"}} {
		if resp := competitionsSampleCall(t, app, yk, call[0], stage+call[1], `{}`); resp.StatusCode != fiber.StatusNotFound {
			t.Errorf("%s %s: %d", call[0], call[1], resp.StatusCode)
		}
	}
	resp := competitionsSampleCall(t, app, yk, fiber.MethodGet, "/v1/competition-strategies", "")
	if body := string(competitionsSampleStatus(t, fiber.MethodGet, "/competition-strategies", resp, fiber.StatusOK)); strings.Contains(body, "kaggle") {
		t.Errorf("offered: %s", body)
	}
}
