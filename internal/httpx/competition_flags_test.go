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
	"github.com/skylab-kulubu/core-backend/internal/handlers"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// flagStore is one task and one Entrant, person's, kept here.
type flagStore struct {
	person, item uuid.UUID
	flags        []competition.Flag
	hints        []competition.TaskHint
	refusal      error
}

func (s *flagStore) Tasks(context.Context, uuid.UUID, uuid.UUID) ([]competition.Task, error) {
	if s.refusal != nil {
		return nil, s.refusal
	}
	task := competition.Task{ItemID: s.item, Ready: len(s.flags) > 0, Flags: []competition.TaskFlag{}, Hints: append([]competition.TaskHint{}, s.hints...)}
	for _, f := range s.flags {
		task.Flags = append(task.Flags, competition.TaskFlag{Type: f.Type, CaseInsensitive: f.CaseInsensitive})
	}
	return []competition.Task{task}, nil
}

func (s *flagStore) SetFlags(_ context.Context, w competition.TaskWrite, flags []competition.Flag) error {
	if w.ItemID != s.item {
		return competition.ErrItemNotFound
	}
	if s.refusal == nil {
		s.flags = flags
	}
	return s.refusal
}

func (s *flagStore) SetHints(_ context.Context, w competition.TaskWrite, hints []competition.Hint) error {
	if w.ItemID != s.item {
		return competition.ErrItemNotFound
	}
	if s.refusal != nil {
		return s.refusal
	}
	s.hints = nil
	for _, h := range hints {
		s.hints = append(s.hints, competition.TaskHint{ID: uuid.New(), Cost: h.Cost, Text: h.Text})
	}
	return nil
}

func (s *flagStore) Attempts(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) (competition.EntrantAttempts, error) {
	return competition.EntrantAttempts{
		Wrong:    []competition.WrongFlags{{ItemID: s.item, Wrong: 1}},
		Attempts: []competition.FlagAttempt{{ID: uuid.New(), ItemID: s.item, SubmittedAt: time.Now()}},
	}, s.refusal
}

func (s *flagStore) Mine(_ context.Context, _, _, person uuid.UUID, _ bool) (competition.MyTasks, error) {
	if person != s.person {
		return competition.MyTasks{}, competition.ErrNotFound
	}
	out := competition.MyTasks{EntrantID: person, Tasks: []competition.MyTask{}}
	if errors.As(s.refusal, &out.TryRefusal); out.TryRefusal == competition.FlagsNotOpen {
		return out, nil
	}
	out.CanTry = out.TryRefusal == ""
	points := scoring.Points(480) * scoring.Scale
	task := competition.MyTask{ItemID: s.item, Key: "web-1", Name: "Çerez kavanozu", Points: &points, Ready: true, AttemptsLeft: new(4), Hints: []competition.MyHint{}}
	for _, h := range s.hints {
		task.Hints = append(task.Hints, competition.MyHint{ID: h.ID, Cost: h.Cost})
	}
	out.Tasks = append(out.Tasks, task)
	return out, nil
}

func (s *flagStore) Try(_ context.Context, try competition.FlagTry) (competition.FlagResult, error) {
	switch {
	case try.Person != s.person:
		return competition.FlagResult{}, competition.ErrNotFound
	case try.ItemID != s.item:
		return competition.FlagResult{}, competition.ErrItemNotFound
	}
	return competition.FlagResult{Correct: len(s.flags) > 0 && try.Flag == s.flags[0].Flag}, s.refusal
}

func (s *flagStore) OpenHint(_ context.Context, _, _, _, hintID, person uuid.UUID) (competition.MyHint, error) {
	if person != s.person {
		return competition.MyHint{}, competition.ErrNotFound
	}
	if s.refusal != nil {
		return competition.MyHint{}, s.refusal
	}
	for _, h := range s.hints {
		if h.ID == hintID {
			return competition.MyHint{ID: h.ID, Cost: h.Cost, Text: &h.Text}, nil
		}
	}
	return competition.MyHint{}, competition.ErrHintNotFound
}

// The routes of the tasks, each call and refusal checked against the document.
func TestOpenAPISampleCompetitionFlags(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	person, organizer := uuid.New(), uuid.New()
	store := &flagStore{person: person, item: uuid.New()}
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	events, tickets, users := event.NewMemoryStore(), ticket.NewMemoryStore(), user.NewMemoryStore()
	competitions := competition.NewMemoryStore(events, tickets, users)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	deps.Events = event.NewService(events, az)
	deps.Competitions = competition.NewService(competitions, events, az, competition.WithFlags())
	deps.CompetitionFlags = competition.NewFlags(competitions, events, az, store)
	app := httpx.New(deps)
	yk, me, other := groupToken(t, keys, organizer.String(), "/UYELER/YK"), groupToken(t, keys, person.String()), groupToken(t, keys, uuid.NewString())
	eventID := competitionsSampleEvent(t, app, yk)
	const get, post, put, patch = fiber.MethodGet, fiber.MethodPost, fiber.MethodPut, fiber.MethodPatch
	const flag = "bayrak{gizli-metin}"
	sample := func(token, method, path, target, body string, status int, says ...string) []byte {
		t.Helper()
		resp := competitionsSampleCall(t, app, token, method, target, body)
		if cache := resp.Header.Get(fiber.HeaderCacheControl); !strings.Contains(cache, "no-store") && strings.Contains(path, "{stageId}/") {
			t.Errorf("%s %s may be cached: %q", method, target, cache)
		}
		if status == fiber.StatusTooManyRequests && resp.Header.Get(fiber.HeaderRetryAfter) == "" {
			t.Errorf("%s %s says not when to try again", method, target)
		}
		got := competitionsSampleStatus(t, method, path, resp, status)
		for _, want := range says {
			if !strings.Contains(string(got), want) {
				t.Errorf("%s %s: %s does not say %s", method, target, got, want)
			}
		}
		if strings.Contains(string(got), "gizli-metin") {
			t.Errorf("%s %s answers with the flag: %s", method, target, got)
		}
		return got
	}
	var created struct {
		ID     string
		Stages []struct{ ID string }
	}
	if err := json.Unmarshal(sample(yk, post, "/events/{eventId}/competitions", "/v1/events/"+eventID+"/competitions", `{"name":"CTF"}`, fiber.StatusCreated), &created); err != nil {
		t.Fatal(err)
	}
	const (
		stagePath    = "/competitions/{id}/stages/{stageId}"
		tasksPath    = stagePath + "/tasks"
		minePath     = tasksPath + "/mine"
		listPath     = stagePath + "/attempts"
		itemPath     = stagePath + "/items/{itemId}"
		flagsPath    = itemPath + "/flags"
		hintsPath    = itemPath + "/hints"
		attemptsPath = itemPath + "/attempts"
		openPath     = hintsPath + "/{hintId}/open"
	)
	stage := "/v1/competitions/" + created.ID + "/stages/" + created.Stages[0].ID
	item, unknown := stage+"/items/"+store.item.String(), stage+"/items/"+uuid.NewString()
	sample(yk, get, "/competition-strategies", "/v1/competition-strategies", "", fiber.StatusOK, `"ctf"`, `"ctfd-dynamic"`)
	sample(yk, patch, stagePath, stage, `{"strategy":"ctf","config":{"preset":"ctfd-dynamic"}}`, fiber.StatusOK, `"ctf"`)

	// The organizers' flags.
	sample(yk, get, tasksPath, stage+"/tasks", "", fiber.StatusOK, `"ready":false`, `"flags":[]`, `"hints":[]`)
	sample(me, get, tasksPath, stage+"/tasks", "", fiber.StatusForbidden, `"forbidden"`)
	sample("", get, tasksPath, stage+"/tasks", "", fiber.StatusUnauthorized)
	good := `{"flags":[{"type":"static","flag":"` + flag + `"},{"type":"regex","flag":"bayrak\\{\\d+\\}","caseInsensitive":true}]}`
	sample(yk, put, flagsPath, item+"/flags", good, fiber.StatusOK, `"ready":true`, `{"type":"static","caseInsensitive":false}`, `{"type":"regex","caseInsensitive":true}`)
	sample(yk, put, flagsPath, unknown+"/flags", good, fiber.StatusNotFound, `"item_not_found"`)
	sample(me, put, flagsPath, item+"/flags", good, fiber.StatusForbidden, `"forbidden"`)
	many := `{"flags":[` + strings.Repeat(`{"type":"static","flag":"a"},`, competition.MaxFlags) + `{"type":"static","flag":"a"}]}`
	for body, reason := range map[string]string{
		`{"flags":[{"type":"text","flag":"a"}]}`:                                        `"flag_type_invalid"`,
		`{"flags":[{"type":"static","flag":"  "}]}`:                                     `"flag_invalid"`,
		`{"flags":[{"type":"static","flag":"` + strings.Repeat("a", 501) + `"}]}`:       `"flag_invalid"`,
		`{"flags":[{"type":"regex","flag":"gizli-metin("}]}`:                            `"flag_pattern_invalid"`,
		`{"flags":[{"type":"regex","flag":"a)|(b"}]}`:                                   `"flag_pattern_invalid"`,
		`{"flags":[{"type":"regex","flag":"a*"}]}`:                                      `"flag_pattern_invalid"`,
		`{"flags":[{"type":"regex","flag":"(?=gizli-metin)", "caseInsensitive":true}]}`: `"flag_pattern_invalid"`,
		many: `"too_many_flags"`,
		`{}`: `"invalid_body"`,
		`{"flags":[{"type":"static","flag":"gizli-metin","flags":1}]}`: `"invalid_body"`,
	} {
		sample(yk, put, flagsPath, item+"/flags", body, fiber.StatusBadRequest, reason)
	}

	// The organizers' hints.
	sample(yk, put, hintsPath, item+"/hints", `{"hints":[{"cost":50,"text":"Başlıklara bakın."},{"text":"Ücretsiz"}]}`, fiber.StatusOK, `"cost":50`, `"openedBy":0`, `"Ücretsiz"`)
	many = `{"hints":[` + strings.Repeat(`{"text":"a"},`, competition.MaxHints) + `{"text":"a"}]}`
	twice := `{"id":"` + uuid.NewString() + `","text":"a"}`
	for body, reason := range map[string]string{
		`{"hints":[{"text":" "}]}`:                `"hint_invalid"`,
		`{"hints":[{"text":"a","cost":-1}]}`:      `"hint_invalid"`,
		`{"hints":[{"text":"a","cost":1000001}]}`: `"hint_invalid"`,
		`{"hints":[` + twice + `,` + twice + `]}`: `"hint_invalid"`,
		`{"hints":[{"text":"a","cost":0.5}]}`:     `"invalid_body"`,
		`{"hints":null}`:                          `"invalid_body"`,
		many:                                      `"too_many_hints"`,
	} {
		sample(yk, put, hintsPath, item+"/hints", body, fiber.StatusBadRequest, reason)
	}
	for err, code := range map[error]string{competition.ErrNotFlagged: `"flags_not_taken"`, competition.ErrStatus: `"competition_status"`} {
		store.refusal = err
		sample(yk, put, flagsPath, item+"/flags", good, fiber.StatusConflict, code)
		sample(yk, put, hintsPath, item+"/hints", `{"hints":[]}`, fiber.StatusConflict, code)
	}
	store.refusal = competition.ErrHintOpened
	sample(yk, put, hintsPath, item+"/hints", `{"hints":[]}`, fiber.StatusConflict, `"hint_opened"`)
	store.refusal = competition.ErrHintNotFound
	sample(yk, put, hintsPath, item+"/hints", `{"hints":[]}`, fiber.StatusNotFound, `"hint_not_found"`)
	store.refusal = competition.ErrCompetesHere
	sample(yk, put, flagsPath, item+"/flags", good, fiber.StatusForbidden, `"competes_here"`)
	sample(yk, put, hintsPath, item+"/hints", `{"hints":[]}`, fiber.StatusForbidden, `"competes_here"`)
	store.refusal = competition.ErrNotFlagged
	sample(yk, get, tasksPath, stage+"/tasks", "", fiber.StatusConflict, `"flags_not_taken"`)
	store.refusal = nil

	// The Entrant's.
	mine := string(sample(me, get, minePath, stage+"/tasks/mine", "", fiber.StatusOK, `"canTry":true`, `"points":480`, `"attemptsLeft":4`, `"solvedAt":null`, `"text":null`))
	if strings.Contains(mine, "Başlıklara") {
		t.Errorf("a hint nobody opened is told: %s", mine)
	}
	sample(other, get, minePath, stage+"/tasks/mine", "", fiber.StatusNotFound, `"not_found"`)
	sample("", get, minePath, stage+"/tasks/mine", "", fiber.StatusUnauthorized)
	try := `{"flag":" ` + flag + ` "}`
	sample(me, post, attemptsPath, item+"/attempts", try, fiber.StatusOK, `"correct":true`, `"attemptsLeft":null`)
	sample(me, post, attemptsPath, item+"/attempts", `{"flag":"yanlış"}`, fiber.StatusOK, `"correct":false`)
	sample(me, post, attemptsPath, unknown+"/attempts", try, fiber.StatusNotFound, `"item_not_found"`)
	sample(other, post, attemptsPath, item+"/attempts", try, fiber.StatusNotFound, `"not_found"`)
	sample("", post, attemptsPath, item+"/attempts", try, fiber.StatusUnauthorized)
	sample(me, post, attemptsPath, item+"/attempts", `{"flag":" "}`, fiber.StatusBadRequest, `"flag_invalid"`)
	sample(me, post, attemptsPath, item+"/attempts", `{"answer":"x"}`, fiber.StatusBadRequest, `"invalid_body"`)
	hint := item + "/hints/" + store.hints[0].ID.String() + "/open"
	sample(me, post, openPath, hint, "", fiber.StatusOK, `"text":"Başlıklara bakın."`, `"cost":50`)
	sample(other, post, openPath, hint, "", fiber.StatusNotFound, `"not_found"`)
	sample(me, post, openPath, item+"/hints/"+uuid.NewString()+"/open", "", fiber.StatusNotFound, `"hint_not_found"`)
	sample("", post, openPath, hint, "", fiber.StatusUnauthorized)
	refused := func(method, path, target, body string, refusal competition.FlagRefusal) {
		t.Helper()
		got := string(sample(me, method, path, target, body, fiber.StatusConflict, `"`+string(refusal)+`"`, `"detail"`))
		if strings.Contains(got, `"detail":""`) {
			t.Errorf("%s says nothing: %s", refusal, got)
		}
	}
	for _, refusal := range []competition.FlagRefusal{competition.FlagsStatus, competition.FlagsNotTaken, competition.FlagsNotOpen, competition.FlagsClosed} {
		store.refusal = refusal
		refused(post, attemptsPath, item+"/attempts", try, refusal)
		refused(post, openPath, hint, "", refusal)
		sample(me, get, minePath, stage+"/tasks/mine", "", fiber.StatusOK, `"tryRefusal":"`+string(refusal)+`"`, `"canTry":false`)
	}
	for _, refusal := range []competition.FlagRefusal{competition.TaskNotReady, competition.TaskSolved, competition.AttemptsUsed} {
		store.refusal = refusal
		refused(post, attemptsPath, item+"/attempts", try, refusal)
	}
	store.refusal = competition.HintTooDear
	refused(post, openPath, hint, "", competition.HintTooDear)
	store.refusal = &competition.FlagRateError{RetryAfter: 12400 * time.Millisecond}
	sample(me, post, attemptsPath, item+"/attempts", try, fiber.StatusTooManyRequests, `"flag_rate_limited"`, `"retryAfterSeconds":13`)
	store.refusal = nil

	// What was tried, for the organizers.
	list := stage + "/attempts"
	sample(yk, get, listPath, list+"?entrantId="+person.String(), "", fiber.StatusOK, `"wrong":1`, `"correct":false`)
	sample(yk, get, listPath, list, "", fiber.StatusBadRequest, `"invalid_query"`)
	sample(other, get, listPath, list+"?entrantId="+person.String(), "", fiber.StatusForbidden, `"forbidden"`)
	sample("", get, listPath, list+"?entrantId="+person.String(), "", fiber.StatusUnauthorized)

	// One person's calls are budgeted, nobody else's with them.
	last := fiber.StatusOK
	for range handlers.FlagCallsPerMinute + 1 {
		last = competitionsSampleCall(t, app, me, post, item+"/attempts", try).StatusCode
	}
	if last != fiber.StatusTooManyRequests {
		t.Errorf("after %d calls: %d", handlers.FlagCallsPerMinute, last)
	}
	sample(me, post, attemptsPath, item+"/attempts", try, fiber.StatusTooManyRequests, `"flag_rate_limited"`, `"retryAfterSeconds"`)
	sample(other, post, attemptsPath, item+"/attempts", try, fiber.StatusNotFound)
}

// Off (COMPETITION_CTF, or without its key), the routes are not there and no
// Stage can be scored so.
func TestCompetitionFlagsAreOffByDefault(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	yk := groupToken(t, keys, uuid.NewString(), "/UYELER/YK")
	stage := "/v1/competitions/" + uuid.NewString() + "/stages/" + uuid.NewString()
	item := "/items/" + uuid.NewString()
	for _, call := range [][2]string{{fiber.MethodGet, "/tasks"}, {fiber.MethodGet, "/tasks/mine"}, {fiber.MethodGet, "/attempts"},
		{fiber.MethodPut, item + "/flags"}, {fiber.MethodPut, item + "/hints"}, {fiber.MethodPost, item + "/attempts"},
		{fiber.MethodPost, item + "/hints/" + uuid.NewString() + "/open"}} {
		if resp := competitionsSampleCall(t, app, yk, call[0], stage+call[1], `{}`); resp.StatusCode != fiber.StatusNotFound {
			t.Errorf("%s %s: %d", call[0], call[1], resp.StatusCode)
		}
	}
	resp := competitionsSampleCall(t, app, yk, fiber.MethodGet, "/v1/competition-strategies", "")
	if body := string(competitionsSampleStatus(t, fiber.MethodGet, "/competition-strategies", resp, fiber.StatusOK)); strings.Contains(body, "ctf") {
		t.Errorf("offered: %s", body)
	}
}
