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
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// submissionStore is one Entrant's submissions, person's, kept here.
type submissionStore struct {
	person   uuid.UUID
	settings *competition.SubmissionSettings
	mine     []competition.StageSubmission
	refusal  error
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

func (s *submissionStore) Mine(_ context.Context, _, _, person uuid.UUID) (competition.MySubmissions, error) {
	if person != s.person {
		return competition.MySubmissions{}, competition.ErrNotFound
	}
	return competition.MySubmissions{EntrantID: person, Settings: s.settings, CanSubmit: s.refusal == nil, Submissions: s.mine}, nil
}

func (s *submissionStore) List(_ context.Context, _, _, _ uuid.UUID, entrantID *uuid.UUID) ([]competition.StageSubmission, error) {
	if entrantID != nil && *entrantID != s.person {
		return []competition.StageSubmission{}, nil
	}
	return s.mine, s.refusal
}

func (s *submissionStore) Get(_ context.Context, _, _, submissionID, _ uuid.UUID) (competition.StageSubmission, error) {
	if len(s.mine) == 0 || s.mine[0].ID != submissionID {
		return competition.StageSubmission{}, competition.ErrSubmissionNotFound
	}
	return s.mine[0], nil
}

func (s *submissionStore) SetStatus(_ context.Context, _, _, submissionID uuid.UUID, in competition.SubmissionStatusInput, _ audit.Actor) (competition.StageSubmission, error) {
	if s.mine[0].ID != submissionID {
		return competition.StageSubmission{}, competition.ErrSubmissionNotFound
	}
	if s.refusal != nil {
		return competition.StageSubmission{}, s.refusal
	}
	out, now := s.mine[0], time.Now()
	out.Status, out.StatusReason, out.StatusAt = in.Status, in.Reason, &now
	return out, nil
}

func (s *submissionStore) RemoveContent(_ context.Context, _, _, submissionID uuid.UUID, _ audit.Actor) error {
	if s.mine[0].ID != submissionID {
		return competition.ErrSubmissionNotFound
	}
	return s.refusal
}

func (s *submissionStore) Submit(_ context.Context, w competition.SubmissionWrite) (competition.StageSubmission, bool, error) {
	if w.Entrant != nil && *w.Entrant != s.person {
		return competition.StageSubmission{}, false, competition.ErrUnknownEntrant
	}
	if w.Entrant == nil && w.Person != s.person {
		return competition.StageSubmission{}, false, competition.ErrNotFound
	}
	if s.refusal != nil {
		return competition.StageSubmission{}, false, s.refusal
	}
	if len(s.mine) > 0 {
		return s.mine[0], false, nil
	}
	s.mine = []competition.StageSubmission{{ID: uuid.New(), EntrantID: w.Person, Version: 1, Links: w.Links, Status: competition.SubmissionPending,
		SubmittedAs: competition.SubmittedByEntrant, SubmittedAt: time.Now(),
		Files: []competition.SubmissionFile{{MediaID: uuid.New(), Name: "oyun.zip", Type: "application/zip", Size: 8, Scan: competition.ScanPending}}}}
	return s.mine[0], true, nil
}

// submissionLinks answers with err, or a link.
type submissionLinks struct{ err error }

func (l *submissionLinks) IssueCoreReadLink(context.Context, uuid.UUID, string, uuid.UUID) (media.ReadLink, error) {
	return media.ReadLink{URL: "https://core.example.test/x", ExpiresAt: time.Now().Add(time.Minute)}, l.err
}

// The submission routes, each call and refusal checked against the document.
func TestOpenAPISampleCompetitionSubmissions(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	person := uuid.New()
	store, links := &submissionStore{person: person, mine: []competition.StageSubmission{}}, &submissionLinks{}
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	events, tickets, users := event.NewMemoryStore(), ticket.NewMemoryStore(), user.NewMemoryStore()
	competitions := competition.NewMemoryStore(events, tickets, users)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	deps.Events = event.NewService(events, az)
	deps.Competitions = competition.NewService(competitions, events, az)
	deps.CompetitionSubmissions = competition.NewSubmissions(competitions, events, az, store,
		competition.SubmissionMedia{Store: media.NewMemoryStore(), Linker: media.NewLinker(media.NewMemoryStore()), Links: links, Types: []string{"application/zip"}})
	app := httpx.New(deps)
	yk, me, other := groupToken(t, keys, uuid.NewString(), "/UYELER/YK"), groupToken(t, keys, person.String()), groupToken(t, keys, uuid.NewString())
	eventID := competitionsSampleEvent(t, app, yk)
	const get, post, put, del = fiber.MethodGet, fiber.MethodPost, fiber.MethodPut, fiber.MethodDelete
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
	const (
		stagePath    = "/competitions/{id}/stages/{stageId}"
		settingsPath = stagePath + "/submission-settings"
		minePath     = stagePath + "/submissions/mine"
		submitPath   = stagePath + "/submissions"
		statusPath   = submitPath + "/{submissionId}/status"
		contentPath  = submitPath + "/{submissionId}/content"
		linkPath     = submitPath + "/{submissionId}/files/{mediaId}/link"
	)
	stage := "/v1/competitions/" + created.ID + "/stages/" + created.Stages[0].ID
	settings, mine, submit := stage+"/submission-settings", stage+"/submissions/mine", stage+"/submissions"

	sample(yk, get, settingsPath, settings, "", fiber.StatusOK, `"settings":null`)
	sample(me, get, settingsPath, settings, "", fiber.StatusForbidden, `"forbidden"`)
	sample(yk, put, settingsPath, settings, `{"closesAt":"2027-01-01T00:00:00Z"}`, fiber.StatusBadRequest, `"competition_invalid"`, `"submission_takes_nothing"`)
	sample(yk, put, settingsPath, settings, `{"closesAt":"2027-01-01T00:00:00Z","link":true}`, fiber.StatusBadRequest, `"invalid_body"`)
	const takes = `{"closesAt":"2027-01-01T00:00:00Z","acceptsLinks":true,"acceptsFiles":true,"maxFiles":1,"maxFileMib":50,"fileTypes":["application/zip"]}`
	sample(yk, put, settingsPath, settings, takes, fiber.StatusOK, `"maxFileMib":50`)
	sample(yk, put, settingsPath, settings, takes, fiber.StatusConflict, `"stage_changed"`)

	sample(me, get, minePath, mine, "", fiber.StatusOK, `"canSubmit":true`, `"submissions":[]`)
	sample(other, get, minePath, mine, "", fiber.StatusNotFound, `"not_found"`)
	sample("", get, minePath, mine, "", fiber.StatusUnauthorized)
	const handIn = `{"links":["https://github.com/x/y"]}`
	sample(other, post, submitPath, submit, handIn, fiber.StatusNotFound, `"not_found"`)
	sample(me, post, submitPath, submit, `{"links":["http://x.test"]}`, fiber.StatusBadRequest, `"submission_link_invalid"`)
	sample(me, post, submitPath, submit, `{"files":["`+uuid.NewString()+`"]}`, fiber.StatusUnprocessableEntity, `"file_invalid"`)
	store.refusal = competition.RefusedClosed
	sample(me, post, submitPath, submit, handIn, fiber.StatusConflict, `"submission_closed"`)
	store.refusal = nil
	sample(me, post, submitPath, submit, handIn, fiber.StatusCreated, `"version":1`)
	sample(me, post, submitPath, submit, handIn, fiber.StatusOK, `"version":1`)

	file := submit + "/" + store.mine[0].ID.String() + "/files/" + store.mine[0].Files[0].MediaID.String() + "/link"
	sample(me, post, linkPath, file, "", fiber.StatusCreated, `"url"`)
	sample(other, post, linkPath, file, "", fiber.StatusNotFound, `"not_found"`)
	links.err = media.ErrMediaScanning
	sample(me, post, linkPath, file, "", fiber.StatusConflict, `"media_scanning"`)
	links.err = media.ErrPrivateMediaDisabled
	sample(me, post, linkPath, file, "", fiber.StatusUnprocessableEntity, `"private_media_disabled"`)
	links.err = nil

	// The organizers'.
	sample(yk, get, submitPath, submit, "", fiber.StatusOK, `"version":1`)
	sample(yk, get, submitPath, submit+"?entrantId="+uuid.NewString(), "", fiber.StatusOK, `[]`)
	sample(yk, get, submitPath, submit+"?entrantId=x", "", fiber.StatusBadRequest, `"invalid_query"`)
	sample(other, get, submitPath, submit, "", fiber.StatusForbidden, `"forbidden"`)
	sample(yk, post, linkPath, file, "", fiber.StatusCreated, `"url"`)
	sample(yk, post, submitPath, submit, `{"entrantId":"`+person.String()+`","links":["https://x.test"]}`, fiber.StatusOK)
	sample(yk, post, submitPath, submit, `{"entrantId":"`+uuid.NewString()+`","links":["https://x.test"]}`, fiber.StatusBadRequest, `"unknown_entrant"`)
	sample(me, post, submitPath, submit, `{"entrantId":"`+person.String()+`","links":["https://x.test"]}`, fiber.StatusForbidden, `"forbidden"`)
	status := submit + "/" + store.mine[0].ID.String() + "/status"
	sample(yk, post, statusPath, status, `{"status":"rejected","reason":"Oyun açılmıyor"}`, fiber.StatusOK, `"statusReason":"Oyun açılmıyor"`)
	sample(yk, post, statusPath, status, `{"status":"rejected"}`, fiber.StatusBadRequest, `"reason_required"`)
	sample(yk, post, statusPath, status, `{"status":"won"}`, fiber.StatusBadRequest, `"submission_status_invalid"`)
	sample(me, post, statusPath, status, `{"status":"accepted"}`, fiber.StatusForbidden, `"forbidden"`)
	sample(yk, post, statusPath, submit+"/"+uuid.NewString()+"/status", `{"status":"accepted"}`, fiber.StatusNotFound, `"submission_not_found"`)
	sample(yk, post, statusPath, status, `{"status":"accepted","basedOnStatus":"won"}`, fiber.StatusBadRequest, `"submission_status_invalid"`)
	store.refusal = competition.SubmissionChanged{Version: 2, Status: competition.SubmissionRejected}
	sample(yk, post, statusPath, status, `{"status":"accepted","basedOnStatus":"pending"}`, fiber.StatusConflict, `"submission_changed"`, `"status":409`, `"lastVersion":2`, `"lastStatus":"rejected"`)
	store.refusal = competition.SubmissionChanged{}
	if got := sample(yk, post, submitPath, submit, `{"entrantId":"`+person.String()+`","basedOnVersion":1,"links":["https://x.test"]}`, fiber.StatusConflict, `"submission_changed"`, `"lastVersion":0`); strings.Contains(string(got), "lastStatus") {
		t.Errorf("no version has a status: %s", got)
	}
	store.refusal = nil
	content := submit + "/" + store.mine[0].ID.String() + "/content"
	sample(yk, del, contentPath, content, "", fiber.StatusNoContent)
	sample(me, del, contentPath, content, "", fiber.StatusForbidden, `"forbidden"`)
	sample("", del, contentPath, content, "", fiber.StatusUnauthorized)
	sample(yk, del, contentPath, submit+"/x/content", "", fiber.StatusBadRequest, `"invalid_id"`)
	sample(yk, del, contentPath, submit+"/"+uuid.NewString()+"/content", "", fiber.StatusNotFound, `"submission_not_found"`)
	store.refusal = competition.ErrCompetesHere
	sample(yk, get, submitPath, submit, "", fiber.StatusForbidden, `"competes_here"`)
	sample(yk, del, contentPath, content, "", fiber.StatusForbidden, `"competes_here"`)
}

// Off (COMPETITION_SUBMISSIONS), the routes are not there, and nothing else
// of a Stage changes.
func TestCompetitionSubmissionsAreOffByDefault(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	yk := groupToken(t, keys, uuid.NewString(), "/UYELER/YK")
	stage := "/v1/competitions/" + uuid.NewString() + "/stages/" + uuid.NewString()
	one := "/submissions/" + uuid.NewString()
	for _, call := range [][2]string{{fiber.MethodGet, "/submission-settings"}, {fiber.MethodPut, "/submission-settings"},
		{fiber.MethodGet, "/submissions/mine"}, {fiber.MethodGet, "/submissions"}, {fiber.MethodPost, "/submissions"},
		{fiber.MethodPost, one + "/status"}, {fiber.MethodDelete, one + "/content"}, {fiber.MethodPost, one + "/files/" + uuid.NewString() + "/link"}} {
		if resp := competitionsSampleCall(t, app, yk, call[0], stage+call[1], `{}`); resp.StatusCode != fiber.StatusNotFound {
			t.Errorf("%s %s: %d", call[0], call[1], resp.StatusCode)
		}
	}
}
