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
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// judgeStore keeps one judge, and one submission in the queue of person.
type judgeStore struct {
	judges  []competition.Judge
	refusal error

	person uuid.UUID
	view   competition.JudgingView
	// unscored are the Stages with something left to score.
	unscored []uuid.UUID
}

func (s *judgeStore) Queue(_ context.Context, person uuid.UUID) ([]competition.JudgingCompetition, error) {
	if person != s.person {
		return []competition.JudgingCompetition{}, nil
	}
	return []competition.JudgingCompetition{{Competition: s.view.Competition, Event: s.view.Event,
		Stages: []competition.JudgingQueue{{JudgingStage: s.view.Stage, Submissions: []competition.JudgingSubmission{s.view.JudgingSubmission}}}}}, nil
}

func (s *judgeStore) Unscored(context.Context, uuid.UUID, uuid.UUID) ([]uuid.UUID, error) {
	return s.unscored, nil
}

func (s *judgeStore) Progress(_ context.Context, _, stageID, _ uuid.UUID) (competition.JudgingProgress, error) {
	if stageID != s.view.Stage.ID {
		return competition.JudgingProgress{}, competition.ErrStageNotFound
	}
	return competition.JudgingProgress{Stage: s.view.Stage, Judges: s.judges, Submissions: []competition.JudgedSubmission{{ID: s.view.ID, EntrantName: s.view.EntrantName,
		Judges: []competition.JudgedState{{JudgeID: s.judges[0].ID, State: competition.JudgedPending}}}}}, s.refusal
}

func (s *judgeStore) JudgesNow(_ context.Context, person uuid.UUID) (bool, error) {
	return person == s.person, nil
}

func (s *judgeStore) Submission(_ context.Context, person, submissionID uuid.UUID) (competition.JudgingView, error) {
	if person != s.person || submissionID != s.view.ID {
		return competition.JudgingView{}, competition.ErrNotFound
	}
	return s.view, s.refusal
}

func (s *judgeStore) Score(ctx context.Context, person, submissionID uuid.UUID, in competition.JudgeCardInput) (competition.JudgeCard, error) {
	if _, err := s.Submission(ctx, person, submissionID); err != nil {
		return competition.JudgeCard{}, err
	}
	card := competition.JudgeCard{Comment: in.Comment, RecordedAt: time.Now(), Scores: []competition.JudgePoints{}}
	for _, given := range in.Scores {
		card.Scores = append(card.Scores, competition.JudgePoints{ItemID: given.ItemID, Points: *given.Points})
	}
	s.view.Given = &card
	return card, nil
}

func (s *judgeStore) Recuse(ctx context.Context, person, submissionID uuid.UUID) error {
	_, err := s.Submission(ctx, person, submissionID)
	return err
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

func (s *judgeStore) ExcludeScores(_ context.Context, _, judgeID uuid.UUID, _ bool, _ string, _ audit.Actor) error {
	if len(s.judges) == 0 || s.judges[0].ID != judgeID {
		return competition.ErrJudgeNotFound
	}
	return s.refusal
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
	deps.Competitions = competition.NewService(competitions, events, az, competition.WithJudging(store))
	deps.CompetitionJudging = competition.NewJudging(competition.NewSubmissions(competitions, events, az, nil, competition.SubmissionMedia{}), store, nil, users)
	app := httpx.New(deps)
	yk, other := groupToken(t, keys, uuid.NewString(), "/UYELER/YK"), groupToken(t, keys, uuid.NewString())
	eventID := competitionsSampleEvent(t, app, yk)
	const get, post, del = fiber.MethodGet, fiber.MethodPost, fiber.MethodDelete
	sample := func(token, method, path, target, body string, status int, says ...string) []byte {
		t.Helper()
		resp := competitionsSampleCall(t, app, token, method, target, body)
		if cache := resp.Header.Get(fiber.HeaderCacheControl); !strings.Contains(cache, "no-store") && strings.Contains(path, "judg") && status != fiber.StatusBadRequest {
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
		Stages []struct{ ID uuid.UUID }
	}
	if err := json.Unmarshal(sample(yk, post, "/events/{eventId}/competitions", "/v1/events/"+eventID+"/competitions", `{"name":"Jam"}`, fiber.StatusCreated, `"assignJudges":true`), &created); err != nil {
		t.Fatal(err)
	}
	stage := created.Stages[0].ID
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

	// An organizer who judges, with something left to score.
	store.view.Stage, store.view.EntrantName = competition.JudgingStage{ID: stage, Criteria: []competition.JudgingCriterion{}}, "Kediler"
	const progressPath, boardPath, filePath, previewPath, advancePath = "/competitions/{id}/stages/{stageId}/judging", "/competitions/{id}/leaderboard", "/competitions/{id}/leaderboard.csv", "/competitions/{id}/results/preview", "/competitions/{id}/stages/{stageId}/advance"
	progress := one + "/stages/" + stage.String()
	sample(yk, get, progressPath, progress+"/judging", "", fiber.StatusOK, `"state":"pending"`, `"Kediler"`)
	sample(yk, get, progressPath, one+"/stages/"+uuid.NewString()+"/judging", "", fiber.StatusNotFound, `"stage_not_found"`)
	sample(other, get, progressPath, progress+"/judging", "", fiber.StatusForbidden, `"forbidden"`)
	store.refusal = competition.ErrCompetesHere
	sample(yk, get, progressPath, progress+"/judging", "", fiber.StatusForbidden, `"competes_here"`)
	store.refusal = nil
	sample(yk, get, boardPath, one+"/leaderboard", "", fiber.StatusOK, `"rows":[]`)
	sample(yk, fiber.MethodPatch, "/competitions/{id}/stages/{stageId}", progress, `{"strategy":"rubric","config":{"preset":"weighted"}}`, fiber.StatusOK, `"rubric"`)
	store.unscored = []uuid.UUID{stage}
	for path, target := range map[string]string{boardPath: one + "/leaderboard", filePath: one + "/leaderboard.csv", previewPath: one + "/results/preview"} {
		sample(yk, get, path, target, "", fiber.StatusForbidden, `"judges_here"`)
	}
	sample(yk, post, advancePath, progress+"/advance", `{"rule":"top_n","n":1,"reason":"x"}`, fiber.StatusForbidden, `"judges_here"`)

	judge := judges + "/" + store.judges[0].ID.String()
	const patch, out = fiber.MethodPatch, `{"scoresExcluded":true,"reason":"Rastgele puan verdi"}`
	sample(yk, patch, onePath, judge, out, fiber.StatusNoContent)
	for refusal, code := range map[error]string{competition.ErrJudgeStillAssigned: "judge_assigned", competition.ErrResultPublished: "result_published", competition.ErrStatus: "competition_status"} {
		store.refusal = refusal
		sample(yk, patch, onePath, judge, out, fiber.StatusConflict, `"`+code+`"`)
	}
	store.refusal = competition.ErrCompetesHere
	sample(yk, patch, onePath, judge, out, fiber.StatusForbidden, `"competes_here"`, `jüri`, `başka bir düzenleyici`)
	store.refusal = nil
	sample(yk, patch, onePath, judge, `{"scoresExcluded":true,"reason":" "}`, fiber.StatusBadRequest, `"reason_required"`)
	sample(yk, patch, onePath, judge, `{"scoresExcluded":true,"reason":"`+strings.Repeat("ş", competition.MaxReasonRunes+1)+`"}`, fiber.StatusBadRequest, `"competition_invalid"`, `"reason_too_long"`)
	sample(yk, patch, onePath, judge, `{"scoresExcluded":false}`, fiber.StatusNoContent)
	sample(yk, patch, onePath, judge, `{}`, fiber.StatusBadRequest, `"invalid_body"`)
	sample(yk, patch, onePath, judges+"/x", out, fiber.StatusBadRequest, `"invalid_id"`)
	sample(other, patch, onePath, judge, out, fiber.StatusForbidden, `"forbidden"`)
	sample(yk, patch, onePath, judges+"/"+uuid.NewString(), out, fiber.StatusNotFound, `"judge_not_found"`)
	sample(yk, del, onePath, judges+"/x", "", fiber.StatusBadRequest, `"invalid_id"`)
	sample(other, del, onePath, judge, "", fiber.StatusForbidden, `"forbidden"`)
	sample(yk, del, onePath, judge, "", fiber.StatusNoContent)
	sample(yk, del, onePath, judge, "", fiber.StatusNotFound, `"judge_not_found"`)
}

// What a judge does, each call and refusal checked against the document.
func TestOpenAPISampleJudgingQueue(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	start, file := time.Now(), uuid.New()
	criterion := competition.JudgingCriterion{ItemID: uuid.New(), Key: "tasarim", Name: "Tasarım", Weight: 3000, Min: 1000, Max: 5000}
	store := &judgeStore{person: uuid.New(), view: competition.JudgingView{
		JudgingSubmission: competition.JudgingSubmission{ID: uuid.New(), EntrantID: uuid.New(), EntrantName: "Kediler", Version: 2, SubmittedAt: start},
		Competition:       competition.StaffCompetitionInfo{ID: uuid.New(), Name: "Jam", Status: competition.StatusRunning},
		Event:             competition.MyCompetitionEvent{ID: uuid.New(), Name: "Jam günü", StartDate: &start},
		Stage:             competition.JudgingStage{ID: uuid.New(), Name: "Jüri", Criteria: []competition.JudgingCriterion{criterion}},
		Links:             []string{"https://example.com/oyun"},
		Files:             []competition.SubmissionFile{{MediaID: file, Name: "oyun.zip", Type: "application/zip", Size: 8, Scan: competition.ScanClean}}}}
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	events, tickets, users := event.NewMemoryStore(), ticket.NewMemoryStore(), user.NewMemoryStore()
	links := &submissionLinks{}
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	deps.Authz = az
	deps.CompetitionJudging = competition.NewJudging(competition.NewSubmissions(competition.NewMemoryStore(events, tickets, users), events, az, nil,
		competition.SubmissionMedia{Links: links}), store, nil, users)
	app := httpx.New(deps)
	judge, other := groupToken(t, keys, store.person.String()), groupToken(t, keys, uuid.NewString())
	const get, post, put = fiber.MethodGet, fiber.MethodPost, fiber.MethodPut
	sample := func(token, method, path, target, body string, status int, says ...string) {
		t.Helper()
		resp := competitionsSampleCall(t, app, token, method, target, body)
		if cache := resp.Header.Get(fiber.HeaderCacheControl); !strings.Contains(cache, "no-store") && status != fiber.StatusBadRequest && status != fiber.StatusUnauthorized {
			t.Errorf("%s %s may be cached: %q", method, target, cache)
		}
		got := competitionsSampleStatus(t, method, path, resp, status)
		for _, want := range says {
			if !strings.Contains(string(got), want) {
				t.Errorf("%s %s %s: %s does not say %s", method, target, body, got, want)
			}
		}
	}
	const capabilities, queue = "/users/me/capabilities", "/judging/queue"
	sample(judge, get, capabilities, "/v1"+capabilities, "", fiber.StatusOK, `"competition.judge":true`)
	sample(other, get, capabilities, "/v1"+capabilities, "", fiber.StatusOK, `"competition.judge":false`)
	sample("", get, queue, "/v1"+queue, "", fiber.StatusUnauthorized)
	sample(other, get, queue, "/v1"+queue, "", fiber.StatusOK, `[]`)
	sample(judge, get, queue, "/v1"+queue, "", fiber.StatusOK, `"entrantName":"Kediler"`, `"weight":3`, `"scored":false`)

	const onePath, scoresPath, recusePath, linkPath = "/judging/submissions/{id}", "/judging/submissions/{id}/scores", "/judging/submissions/{id}/recuse", "/judging/submissions/{id}/files/{mediaId}/link"
	one := "/v1/judging/submissions/" + store.view.ID.String()
	link := one + "/files/" + file.String() + "/link"
	body := `{"scores":[{"itemId":"` + criterion.ItemID.String() + `","points":4.5}],"comment":"Güzel"}`
	sample(judge, get, onePath, "/v1/judging/submissions/x", "", fiber.StatusBadRequest, `"invalid_id"`)
	sample(judge, get, onePath, one, "", fiber.StatusOK, `"given":null`, `"oyun.zip"`)
	sample(judge, put, scoresPath, one+"/scores", body, fiber.StatusOK, `"points":4.5`, `"Güzel"`)
	sample(judge, get, onePath, one, "", fiber.StatusOK, `"comment":"Güzel"`)
	sample(judge, put, scoresPath, one+"/scores", `{"points":4}`, fiber.StatusBadRequest, `"invalid_body"`)
	sample(judge, put, scoresPath, one+"/scores", strings.Replace(body, "4.5", "4.5555", 1), fiber.StatusBadRequest, `"invalid_points"`)
	sample(judge, post, linkPath, link, "", fiber.StatusCreated)
	sample(judge, post, linkPath, one+"/files/x/link", "", fiber.StatusBadRequest, `"invalid_id"`)
	links.err = media.ErrMediaScanning
	sample(judge, post, linkPath, link, "", fiber.StatusConflict, `"media_scanning"`)
	sample(judge, post, recusePath, one+"/recuse", "", fiber.StatusNoContent)
	for _, route := range [][4]string{{get, onePath, one, ""}, {put, scoresPath, one + "/scores", body}, {post, recusePath, one + "/recuse", ""}, {post, linkPath, link, ""}} {
		sample(other, route[0], route[1], route[2], route[3], fiber.StatusNotFound, `"not_found"`)
	}
	for refusal, code := range map[error]string{competition.ErrSubmissionChanged: "submission_changed", competition.ErrResultPublished: "result_published",
		competition.ErrPickTaken: "pick_taken", competition.ErrJudgingEnded: "judging_ended", competition.ErrStatus: "competition_status"} {
		store.refusal = refusal
		sample(judge, put, scoresPath, one+"/scores", body, fiber.StatusConflict, `"`+code+`"`)
	}
	for _, reason := range []competition.InvalidReason{competition.ErrJudgeScores, competition.ErrJudgePick, competition.ErrJudgeCommentTooLong} {
		store.refusal = reason
		sample(judge, put, scoresPath, one+"/scores", body, fiber.StatusBadRequest, `"competition_invalid"`, `"`+string(reason)+`"`)
	}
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
	for _, target := range []string{"/v1/judging/queue", "/v1/judging/submissions/" + uuid.NewString(), one + "/stages/" + uuid.NewString() + "/judging"} {
		if status, body := call(fiber.MethodGet, target, ""); status != fiber.StatusNotFound {
			t.Errorf("%s: %d %s", target, status, body)
		}
	}
	if status, body := call(fiber.MethodGet, "/v1/users/me/capabilities", ""); status == fiber.StatusOK && strings.Contains(body, "competition.judge") {
		t.Errorf("a capability while off: %s", body)
	}
	if _, body := call(fiber.MethodGet, "/v1/competition-strategies", ""); strings.Contains(body, "rubric") {
		t.Errorf("offered while off: %s", body)
	}
}
