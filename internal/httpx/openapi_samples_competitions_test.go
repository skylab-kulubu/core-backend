package httpx_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competitor"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
)

// The sample answers of the competition module and the old competitor
// routes (api-belge 08 C): each is called for real and its answer checked
// against the document.

// competitionsSampleCall sends method target with token (none when empty)
// and a JSON body (none when empty) and returns the answer unread.
func competitionsSampleCall(t *testing.T, app *fiber.App, token, method, target, body string) *http.Response {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	if body != "" {
		req.Header.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSON)
	}
	if token != "" {
		req.Header.Set(fiber.HeaderAuthorization, "Bearer "+token)
	}
	resp, err := app.Test(req, slowRequest)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// competitionsSampleStatus checks resp against the document's operation
// method path and that it answered want; it returns the body.
func competitionsSampleStatus(t *testing.T, method, path string, resp *http.Response, want int) []byte {
	t.Helper()
	body := documentedResponse(t, method, path, resp)
	if resp.StatusCode != want {
		t.Fatalf("%s %s: %d, want %d: %s", method, path, resp.StatusCode, want, body)
	}
	return body
}

// competitionsSampleField reads a top-level string field of a JSON object
// body, or of the first element of a JSON array body.
func competitionsSampleField(t *testing.T, body []byte, field string) string {
	t.Helper()
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	if list, ok := value.([]any); ok && len(list) > 0 {
		value = list[0]
	}
	object, _ := value.(map[string]any)
	got, _ := object[field].(string)
	if got == "" {
		t.Fatalf("no %s in %s", field, body)
	}
	return got
}

// competitionsSampleEvent creates a published Event of WEBLAB as yk and
// returns its id.
func competitionsSampleEvent(t *testing.T, app *fiber.App, yk string) string {
	t.Helper()
	created := sendJSON(t, app, yk, fiber.MethodPost, "/v1/events", `{"name":"Hack","location":"YTÜ","ownerTeam":"WEBLAB"}`)
	if created.status != fiber.StatusCreated {
		t.Fatalf("event %d %v", created.status, created.body)
	}
	return created.body["id"].(string)
}

// A YK member runs a Competition through its life: creates it, adds a
// guest's Ticket as an Entrant, moves its status, writes, corrects and
// revokes a score, cancels, archives and restores it.
func TestOpenAPISampleCompetitions(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	yk := groupToken(t, keys, uuid.NewString(), "/UYELER/YK")
	eventID := competitionsSampleEvent(t, app, yk)
	if applied := sendJSON(t, app, yk, fiber.MethodPost, "/v1/events/"+eventID+"/applications/guest",
		`{"firstName":"Ada","lastName":"Lovelace","email":"ada@example.com"}`); applied.status != fiber.StatusCreated && applied.status != fiber.StatusOK {
		t.Fatalf("guest apply %d %v", applied.status, applied.body)
	}
	call := func(token, method, target, body string) *http.Response {
		return competitionsSampleCall(t, app, token, method, target, body)
	}
	const (
		get, post, patch, del = fiber.MethodGet, fiber.MethodPost, fiber.MethodPatch, fiber.MethodDelete
	)
	byEvent := "/v1/events/" + eventID + "/competitions"

	created := competitionsSampleStatus(t, post, "/events/{eventId}/competitions",
		call(yk, post, byEvent, `{"name":"AGC Hafta 1","description":"İlk hafta"}`), fiber.StatusCreated)
	id := competitionsSampleField(t, created, "id")
	competitionsSampleStatus(t, post, "/events/{eventId}/competitions",
		call(yk, post, byEvent, `{"name":"Takım","entrantMode":"pairs"}`), fiber.StatusBadRequest)
	competitionsSampleStatus(t, get, "/events/{eventId}/competitions", call(yk, get, byEvent+"?lifecycle=all", ""), fiber.StatusOK)
	competitionsSampleStatus(t, get, "/events/{eventId}/competitions", call(yk, get, byEvent+"?lifecycle=gone", ""), fiber.StatusBadRequest)
	competitionsSampleStatus(t, get, "/events/{eventId}/competitions", call("", get, byEvent, ""), fiber.StatusUnauthorized)
	competitionsSampleStatus(t, get, "/events/{eventId}/competitions",
		call(groupToken(t, keys, uuid.NewString()), get, byEvent, ""), fiber.StatusForbidden)

	copyBody := `{"id":"` + uuid.NewString() + `","sourceCompetitionId":"` + id + `","name":"AGC Hafta 2"}`
	// The panel reads whether core serves the copy from the capabilities.
	var caps struct {
		Features struct {
			CompetitionCopy bool `json:"competitionCopy"`
		} `json:"features"`
	}
	answered := competitionsSampleStatus(t, get, "/users/me/capabilities", call(yk, get, "/v1/users/me/capabilities", ""), fiber.StatusOK)
	if err := json.Unmarshal(answered, &caps); err != nil || !caps.Features.CompetitionCopy {
		t.Fatalf("features.competitionCopy: %v %s", err, answered)
	}
	const copyPath = "/events/{eventId}/competitions/copy"
	competitionsSampleStatus(t, post, copyPath, call(yk, post, byEvent+"/copy", copyBody), fiber.StatusCreated)
	competitionsSampleStatus(t, post, copyPath, call(yk, post, byEvent+"/copy", copyBody), fiber.StatusOK)
	competitionsSampleStatus(t, post, copyPath, call(yk, post, byEvent+"/copy",
		`{"id":"`+id+`","sourceCompetitionId":"`+id+`"}`), fiber.StatusConflict)
	competitionsSampleStatus(t, post, copyPath, call(yk, post, byEvent+"/copy", `{}`), fiber.StatusBadRequest)
	competitionsSampleStatus(t, post, copyPath, call("", post, byEvent+"/copy", copyBody), fiber.StatusUnauthorized)
	competitionsSampleStatus(t, post, copyPath, call(yk, post, byEvent+"/copy",
		`{"id":"`+uuid.NewString()+`","sourceCompetitionId":"`+uuid.NewString()+`"}`), fiber.StatusNotFound)

	one := "/v1/competitions/" + id
	competitionsSampleStatus(t, get, "/competitions/{id}", call(yk, get, one, ""), fiber.StatusOK)
	competitionsSampleStatus(t, get, "/competitions/{id}", call(yk, get, "/v1/competitions/"+uuid.NewString(), ""), fiber.StatusNotFound)
	competitionsSampleStatus(t, patch, "/competitions/{id}", call(yk, patch, one, `{"name":"AGC Hafta 1 (final)"}`), fiber.StatusOK)

	candidates := competitionsSampleStatus(t, get, "/competitions/{id}/entrant-candidates",
		call(yk, get, one+"/entrant-candidates?q=ada&checkedIn=false", ""), fiber.StatusOK)
	ticketID := competitionsSampleField(t, candidates, "ticketId")
	competitionsSampleStatus(t, get, "/competitions/{id}/entrant-candidates",
		call(yk, get, one+"/entrant-candidates?checkedIn=yes", ""), fiber.StatusBadRequest)
	added := competitionsSampleStatus(t, post, "/competitions/{id}/entrants",
		call(yk, post, one+"/entrants", `{"ticketIds":["`+ticketID+`"]}`), fiber.StatusCreated)
	entrantID := competitionsSampleField(t, added, "id")
	competitionsSampleStatus(t, post, "/competitions/{id}/entrants",
		call(yk, post, one+"/entrants", `{"ticketIds":["`+ticketID+`"]}`), fiber.StatusConflict)
	competitionsSampleStatus(t, get, "/competitions/{id}/entrants", call(yk, get, one+"/entrants", ""), fiber.StatusOK)

	competitionsSampleStatus(t, post, "/competitions/{id}/entrants/from-attendance",
		call(yk, post, one+"/entrants/from-attendance", `{"scope":"all"}`), fiber.StatusOK)
	competitionsSampleStatus(t, post, "/competitions/{id}/entrants/from-attendance",
		call(yk, post, one+"/entrants/from-attendance", `{"scope":"everyone"}`), fiber.StatusBadRequest)

	for _, step := range []struct{ action, path string }{
		{"open", "/competitions/{id}/open"},
		{"start", "/competitions/{id}/start"},
		{"close", "/competitions/{id}/close"},
		{"reopen", "/competitions/{id}/reopen"},
	} {
		competitionsSampleStatus(t, post, step.path, call(yk, post, one+"/"+step.action, ""), fiber.StatusOK)
	}
	competitionsSampleStatus(t, post, "/competitions/{id}/open", call(yk, post, one+"/open", ""), fiber.StatusConflict)
	competitionsSampleStatus(t, get, "/competitions/{id}/history", call(yk, get, one+"/history", ""), fiber.StatusOK)
	competitionsSampleStatus(t, get, "/competitions/{id}/history",
		call(groupToken(t, keys, uuid.NewString()), get, one+"/history", ""), fiber.StatusForbidden)

	// A member enters with their own Ticket and reads their own list; "me"
	// is not read as a Competition's id.
	member := groupToken(t, keys, uuid.NewString())
	applied := sendJSON(t, app, member, post, "/v1/events/"+eventID+"/applications/me", "")
	if applied.status != fiber.StatusCreated {
		t.Fatalf("apply %d %v", applied.status, applied.body)
	}
	competitionsSampleStatus(t, post, "/competitions/{id}/entrants",
		call(yk, post, one+"/entrants", `{"ticketIds":["`+applied.body["id"].(string)+`"]}`), fiber.StatusCreated)
	mine := competitionsSampleStatus(t, get, "/competitions/me", call(member, get, "/v1/competitions/me", ""), fiber.StatusOK)
	if !strings.Contains(string(mine), `"id":"`+id+`"`) {
		t.Errorf("the member's own list %s, want competition %s", mine, id)
	}
	competitionsSampleStatus(t, get, "/competitions/me", call("", get, "/v1/competitions/me", ""), fiber.StatusUnauthorized)
	competitionsSampleStatus(t, get, "/competitions/me", call(serviceToken(t, keys, "forms"), get, "/v1/competitions/me", ""), fiber.StatusForbidden)

	scored := competitionsSampleStatus(t, post, "/competitions/{id}/scores",
		call(yk, post, one+"/scores", `{"entrantId":"`+entrantID+`","points":50.5}`), fiber.StatusCreated)
	entryID := competitionsSampleField(t, scored, "id")
	competitionsSampleStatus(t, post, "/competitions/{id}/scores",
		call(yk, post, one+"/scores", `{"entrantId":"`+entrantID+`","points":60}`), fiber.StatusConflict)
	competitionsSampleStatus(t, post, "/competitions/{id}/scores",
		call(yk, post, one+"/scores", `{"entrantId":"`+entrantID+`","points":"60"}`), fiber.StatusBadRequest)
	bulk := func(points, more string) string {
		return `{"items":[{"entrantId":"` + entrantID + `","points":` + points + more + `}],"reason":"Yeniden okundu"}`
	}
	rescored := competitionsSampleStatus(t, post, "/competitions/{id}/scores/bulk",
		call(yk, post, one+"/scores/bulk", bulk("55", `,"replacesId":"`+entryID+`"`)), fiber.StatusCreated)
	entryID = competitionsSampleField(t, rescored, "id")
	competitionsSampleStatus(t, post, "/competitions/{id}/scores/bulk", call(yk, post, one+"/scores/bulk", bulk("55", "")), fiber.StatusConflict)
	competitionsSampleStatus(t, post, "/competitions/{id}/scores/bulk", call(yk, post, one+"/scores/bulk", bulk(`"55"`, "")), fiber.StatusBadRequest)
	fined := competitionsSampleStatus(t, post, "/competitions/{id}/adjustments",
		call(yk, post, one+"/adjustments", `{"entrantId":"`+entrantID+`","kind":"penalty","points":10,"reason":"Geç teslim"}`), fiber.StatusCreated)
	competitionsSampleStatus(t, post, "/competitions/{id}/adjustments",
		call(yk, post, one+"/adjustments", `{"entrantId":"`+entrantID+`","kind":"bonus","reason":"Ek görev"}`), fiber.StatusBadRequest)
	competitionsSampleStatus(t, post, "/competitions/{id}/adjustments",
		call(yk, post, one+"/adjustments", `{"entrantId":"`+entrantID+`","kind":"tiebreak","reason":"Ani ölüm turu"}`), fiber.StatusConflict)
	competitionsSampleStatus(t, get, "/competitions/{id}/leaderboard", call(yk, get, one+"/leaderboard", ""), fiber.StatusOK)
	fine := one + "/adjustments/" + competitionsSampleField(t, fined, "id") + "/revoke"
	competitionsSampleStatus(t, post, "/competitions/{id}/adjustments/{adjustmentId}/revoke",
		call(yk, post, fine, `{"reason":"İtiraz haklı"}`), fiber.StatusOK)
	competitionsSampleStatus(t, post, "/competitions/{id}/adjustments/{adjustmentId}/revoke",
		call(yk, post, fine, `{"reason":"İtiraz haklı"}`), fiber.StatusConflict)
	competitionsSampleStatus(t, get, "/competitions/{id}/adjustments", call(yk, get, one+"/adjustments", ""), fiber.StatusOK)
	competitionsSampleStatus(t, post, "/competitions/{id}/entries/{entryId}/revoke",
		call(yk, post, one+"/entries/"+entryID+"/revoke", `{"reason":"Yanlış girildi"}`), fiber.StatusOK)
	competitionsSampleStatus(t, post, "/competitions/{id}/entries/{entryId}/revoke",
		call(yk, post, one+"/entries/"+entryID+"/revoke", `{"reason":"Yanlış girildi"}`), fiber.StatusConflict)
	restore := one + "/entries/" + entryID + "/restore"
	competitionsSampleStatus(t, post, "/competitions/{id}/entries/{entryId}/restore", call(yk, post, restore, `{}`), fiber.StatusBadRequest)
	competitionsSampleStatus(t, post, "/competitions/{id}/entries/{entryId}/restore",
		call(yk, post, restore, `{"reason":"Doğruymuş"}`), fiber.StatusCreated)
	competitionsSampleStatus(t, post, "/competitions/{id}/entries/{entryId}/restore",
		call(yk, post, restore, `{"reason":"Doğruymuş"}`), fiber.StatusConflict)
	competitionsSampleStatus(t, get, "/competitions/{id}/entries", call(yk, get, one+"/entries", ""), fiber.StatusOK)

	for _, step := range []struct{ action, path string }{
		{"withdraw", "/competitions/{id}/entrants/{entrantId}/withdraw"},
		{"disqualify", "/competitions/{id}/entrants/{entrantId}/disqualify"},
		{"reinstate", "/competitions/{id}/entrants/{entrantId}/reinstate"},
	} {
		target := one + "/entrants/" + entrantID + "/" + step.action
		competitionsSampleStatus(t, post, step.path, call(yk, post, target, `{"reason":"Karar"}`), fiber.StatusOK)
		competitionsSampleStatus(t, post, step.path, call(yk, post, target, `{"reason":"Karar"}`), fiber.StatusConflict)
		competitionsSampleStatus(t, post, step.path, call(yk, post, target, `{"reason":" "}`), fiber.StatusBadRequest)
	}
	competitionsSampleStatus(t, get, "/competitions/{id}/entrants", call(yk, get, one+"/entrants", ""), fiber.StatusOK)

	const results, hide = "/competitions/{id}/results", "/competitions/{id}/results/names/{entrantId}/hide"
	competitionsSampleStatus(t, get, results, call(yk, get, one+"/results", ""), fiber.StatusOK)
	const awards, award = "/competitions/{id}/awards", "/competitions/{id}/awards/{awardId}"
	first := one + "/awards/" + competitionsSampleField(t, competitionsSampleStatus(t, post, awards,
		call(yk, post, one+"/awards", `{"title":"Birincilik","kind":"rank_range","rankFrom":1}`), fiber.StatusCreated), "id")
	design := one + "/awards/" + competitionsSampleField(t, competitionsSampleStatus(t, post, awards,
		call(yk, post, one+"/awards", `{"title":"En iyi tasarım","kind":"manual"}`), fiber.StatusCreated), "id")
	competitionsSampleStatus(t, post, awards, call(yk, post, one+"/awards", `{"title":"x","kind":"rank_range"}`), fiber.StatusBadRequest)
	competitionsSampleStatus(t, get, awards, call(yk, get, one+"/awards", ""), fiber.StatusOK)
	competitionsSampleStatus(t, patch, award, call(yk, patch, first, `{"rankTo":2}`), fiber.StatusOK)
	competitionsSampleStatus(t, patch, award, call(yk, patch, one+"/awards/"+uuid.NewString(), `{}`), fiber.StatusNotFound)
	competitionsSampleStatus(t, post, award+"/recipients", call(yk, post, design+"/recipients", `{}`), fiber.StatusBadRequest)
	competitionsSampleStatus(t, post, award+"/recipients", call(yk, post, design+"/recipients", `{"entrantId":"`+entrantID+`"}`), fiber.StatusOK)
	competitionsSampleStatus(t, del, award+"/recipients/{entrantId}", call(yk, del, design+"/recipients/"+entrantID, ""), fiber.StatusOK)
	competitionsSampleStatus(t, post, award+"/archive", call(yk, post, design+"/archive", ""), fiber.StatusOK)
	competitionsSampleStatus(t, post, award+"/restore", call(yk, post, design+"/restore", ""), fiber.StatusOK)
	previewed := competitionsSampleStatus(t, get, results+"/preview", call(yk, get, one+"/results/preview", ""), fiber.StatusOK)
	publish := `{"basedOn":"` + competitionsSampleField(t, previewed, "basedOn") + `"}`
	competitionsSampleStatus(t, post, results, call(yk, post, one+"/results", `{}`), fiber.StatusBadRequest)
	competitionsSampleStatus(t, post, results, call(groupToken(t, keys, uuid.NewString()), post, one+"/results", publish), fiber.StatusForbidden)
	competitionsSampleStatus(t, post, results, call(yk, post, one+"/results", publish), fiber.StatusCreated)
	competitionsSampleStatus(t, post, results, call(yk, post, one+"/results", publish), fiber.StatusConflict)
	competitionsSampleStatus(t, del, award, call(yk, del, first, ""), fiber.StatusConflict)
	competitionsSampleStatus(t, del, award, call(yk, del, design, ""), fiber.StatusNoContent)
	competitionsSampleStatus(t, get, results, call(yk, get, one+"/results", ""), fiber.StatusOK)
	competitionsSampleStatus(t, get, results+"/{version}", call(yk, get, one+"/results/1", ""), fiber.StatusOK)
	competitionsSampleStatus(t, get, results+"/{version}", call(yk, get, one+"/results/2", ""), fiber.StatusNotFound)
	competitionsSampleStatus(t, get, results+"/{version}", call(yk, get, one+"/results/son", ""), fiber.StatusBadRequest)
	competitionsSampleStatus(t, get, "/competitions/{id}", call(yk, get, one, ""), fiber.StatusOK)
	name := one + "/results/names/" + entrantID + "/hide"
	competitionsSampleStatus(t, post, hide, call(yk, post, name, `{"reason":" "}`), fiber.StatusBadRequest)
	competitionsSampleStatus(t, post, hide, call(yk, post, name, `{"reason":"İtiraz"}`), fiber.StatusNoContent)
	competitionsSampleStatus(t, get, results+"/{version}", call(yk, get, one+"/results/1", ""), fiber.StatusOK)
	competitionsSampleStatus(t, get, "/competitions/{id}/history", call(yk, get, one+"/history", ""), fiber.StatusOK)

	competitionsSampleStatus(t, post, "/competitions/{id}/cancel", call(yk, post, one+"/cancel", `{"reason":""}`), fiber.StatusBadRequest)
	competitionsSampleStatus(t, post, "/competitions/{id}/cancel", call(yk, post, one+"/cancel", `{"reason":"Etkinlik ertelendi"}`), fiber.StatusOK)
	competitionsSampleStatus(t, patch, "/competitions/{id}", call(yk, patch, one, `{"name":"x"}`), fiber.StatusConflict)
	competitionsSampleStatus(t, post, "/competitions/{id}/archive", call(yk, post, one+"/archive", ""), fiber.StatusNoContent)
	competitionsSampleStatus(t, get, "/competitions/{id}/leaderboard", call(yk, get, one+"/leaderboard", ""), fiber.StatusNotFound)
	competitionsSampleStatus(t, post, "/competitions/{id}/restore", call(yk, post, one+"/restore", ""), fiber.StatusOK)
}

// A YK member makes a team Competition: adds a team, renames it, hides one
// member's name and is refused what a team does not take.
func TestOpenAPISampleCompetitionTeams(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	yk := groupToken(t, keys, uuid.NewString(), "/UYELER/YK")
	eventID := competitionsSampleEvent(t, app, yk)
	if applied := sendJSON(t, app, yk, fiber.MethodPost, "/v1/events/"+eventID+"/applications/guest",
		`{"firstName":"Ada","lastName":"Lovelace","email":"ada@example.com"}`); applied.status != fiber.StatusCreated && applied.status != fiber.StatusOK {
		t.Fatalf("guest apply %d %v", applied.status, applied.body)
	}
	call := func(method, target, body string) *http.Response {
		return competitionsSampleCall(t, app, yk, method, target, body)
	}
	const (
		get, post, patch = fiber.MethodGet, fiber.MethodPost, fiber.MethodPatch
		entrants         = "/competitions/{id}/entrants"
	)
	id := competitionsSampleField(t, competitionsSampleStatus(t, post, "/events/{eventId}/competitions",
		call(post, "/v1/events/"+eventID+"/competitions", `{"name":"Hackathon","entrantMode":"team","teamMin":2,"teamMax":4}`), fiber.StatusCreated), "id")
	one := "/v1/competitions/" + id
	ticketID := competitionsSampleField(t, competitionsSampleStatus(t, get, "/competitions/{id}/entrant-candidates",
		call(get, one+"/entrant-candidates", ""), fiber.StatusOK), "ticketId")
	competitionsSampleStatus(t, post, entrants, call(post, one+"/entrants", `{"ticketIds":["`+ticketID+`"]}`), fiber.StatusConflict)
	competitionsSampleStatus(t, post, entrants, call(post, one+"/entrants", `{"teamName":"Kediler","ticketIds":["`+ticketID+`"]}`), fiber.StatusBadRequest)
	const list = "/competitions/{id}/entrants/import"
	competitionsSampleStatus(t, post, list, call(post, one+"/entrants/import?dryRun=true", `{"text":"takim,eposta\nKuşlar,ada@example.com\nKuşlar,yok@example.com"}`), fiber.StatusOK)
	competitionsSampleStatus(t, post, list, call(post, one+"/entrants/import", `{"text":"takim,eposta\nKuşlar,yok@example.com"}`), fiber.StatusBadRequest)
	competitionsSampleStatus(t, post, list, call(post, one+"/entrants/import?dryRun=1", `{"text":""}`), fiber.StatusBadRequest)
	teamID := competitionsSampleField(t, competitionsSampleStatus(t, post, entrants,
		call(post, one+"/entrants", `{"kind":"team","teamName":"Kediler","ticketIds":["`+ticketID+`"]}`), fiber.StatusCreated), "id")
	competitionsSampleStatus(t, patch, "/competitions/{id}", call(patch, one, `{"entrantMode":"both"}`), fiber.StatusConflict)
	competitionsSampleStatus(t, patch, "/competitions/{id}", call(patch, one, `{"teamMax":0}`), fiber.StatusOK)

	other := competitionsSampleField(t, competitionsSampleStatus(t, post, "/events/{eventId}/competitions",
		call(post, "/v1/events/"+eventID+"/competitions", `{"name":"İkinci","entrantMode":"team"}`), fiber.StatusCreated), "id")
	competitionsSampleStatus(t, post, list, call(post, "/v1/competitions/"+other+"/entrants/import", `{"text":"takim,eposta\nKuşlar,ada@example.com"}`), fiber.StatusCreated)

	const team = "/competitions/{id}/entrants/{entrantId}"
	target := one + "/entrants/" + teamID
	competitionsSampleStatus(t, patch, team, call(patch, target, `{"teamName":"Köpekler","reason":"Ad değişti"}`), fiber.StatusOK)
	competitionsSampleStatus(t, patch, team, call(patch, target, `{"removeTicketIds":["`+ticketID+`"]}`), fiber.StatusBadRequest)
	competitionsSampleStatus(t, patch, team, call(patch, target, `{"addTicketIds":["`+ticketID+`"]}`), fiber.StatusConflict)
	competitionsSampleStatus(t, patch, team, call(patch, one+"/entrants/"+uuid.NewString(), `{"teamName":"x"}`), fiber.StatusNotFound)

	const hide = "/competitions/{id}/results/names/{entrantId}/hide"
	name := one + "/results/names/" + teamID + "/hide"
	competitionsSampleStatus(t, post, hide, call(post, name, `{"reason":"İtiraz","ticketId":"`+uuid.NewString()+`"}`), fiber.StatusNotFound)
	competitionsSampleStatus(t, post, hide, call(post, name, `{"reason":"İtiraz","ticketId":"`+ticketID+`"}`), fiber.StatusNoContent)
	competitionsSampleStatus(t, get, entrants, call(get, one+"/entrants", ""), fiber.StatusOK)
	competitionsSampleStatus(t, get, "/competitions/{id}/history", call(get, one+"/history", ""), fiber.StatusOK)
}

// A YK member runs a Series: makes it, writes its settings and periods, opens
// a Competition in it, takes that out and puts it back, reads the table,
// archives and restores the Series.
func TestOpenAPISampleSeries(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	yk, nobody := groupToken(t, keys, uuid.NewString(), "/UYELER/YK"), groupToken(t, keys, uuid.NewString())
	eventID := competitionsSampleEvent(t, app, yk)
	const get, post, put, patch = fiber.MethodGet, fiber.MethodPost, fiber.MethodPut, fiber.MethodPatch
	// sample sends the call and checks its status and, on a refusal, its code.
	sample := func(token, method, path, target, body string, status int, code string) []byte {
		t.Helper()
		got := competitionsSampleStatus(t, method, path, competitionsSampleCall(t, app, token, method, target, body), status)
		if code != "" && competitionsSampleField(t, got, "code") != code {
			t.Errorf("%s %s: %s, want %s", method, target, got, code)
		}
		return got
	}

	created := sample(yk, post, "/series", "/v1/series", `{"ownerTeam":"WEBLAB","name":"AGC","scorePresets":[30,50.5]}`, fiber.StatusCreated, "")
	sample(yk, post, "/series", "/v1/series", `{"ownerTeam":"WEBLAB","name":"AGC","slug":"agc"}`, fiber.StatusConflict, "slug_taken")
	sample(yk, post, "/series", "/v1/series", `{"name":"AGC"}`, fiber.StatusBadRequest, "competition_invalid")
	sample(yk, post, "/series", "/v1/series", `{"ownerTeam":"WEBLAB","name":"AGC","scorePresets":["30"]}`, fiber.StatusBadRequest, "invalid_points")
	sample(yk, post, "/series", "/v1/series", `[]`, fiber.StatusBadRequest, "invalid_body")
	sample(nobody, post, "/series", "/v1/series", `{"ownerTeam":"WEBLAB","name":"AGC"}`, fiber.StatusForbidden, "forbidden")
	sample("", get, "/series", "/v1/series", "", fiber.StatusUnauthorized, "")
	sample(yk, get, "/series", "/v1/series?ownerTeam=WEBLAB&lifecycle=all", "", fiber.StatusOK, "")
	sample(yk, get, "/series", "/v1/series?lifecycle=gone", "", fiber.StatusBadRequest, "invalid_query")
	if got := sample(nobody, get, "/series", "/v1/series", "", fiber.StatusOK, ""); string(got) != "[]" {
		t.Errorf("nobody's series %s", got)
	}

	id := competitionsSampleField(t, created, "id")
	one := "/v1/series/" + id
	sample(yk, get, "/series/{id}", one, "", fiber.StatusOK, "")
	sample(yk, get, "/series/{id}", "/v1/series/"+uuid.NewString(), "", fiber.StatusNotFound, "not_found")
	sample(yk, get, "/series/{id}", "/v1/series/agc", "", fiber.StatusBadRequest, "invalid_id")
	sample(yk, patch, "/series/{id}", one, `{"aggregation":"best_n","bestN":5,"public":true}`, fiber.StatusOK, "")
	refused := sample(yk, patch, "/series/{id}", one, `{"name":" "}`, fiber.StatusBadRequest, "competition_invalid")
	if !strings.Contains(string(refused), "Serinin adını girin.") {
		t.Errorf("a series' name: %s", refused)
	}
	sample(nobody, patch, "/series/{id}", one, `{"public":false}`, fiber.StatusForbidden, "forbidden")
	sample(yk, put, "/series/{id}/periods", one+"/periods", `{"periods":[{"name":"2020 Bahar","startsOn":"2020-02-01","endsOn":"2020-06-30"}]}`, fiber.StatusOK, "")
	refused = sample(yk, put, "/series/{id}/periods", one+"/periods",
		`{"periods":[{"name":"a","startsOn":"2020-02-01","endsOn":"2020-06-30"},{"name":"b","startsOn":"2020-06-30","endsOn":"2020-07-30"}]}`, fiber.StatusBadRequest, "competition_invalid")
	if !strings.Contains(string(refused), `"index":1`) || !strings.Contains(string(refused), `"reason":"period_overlap"`) {
		t.Errorf("an overlap: %s", refused)
	}
	sample(yk, put, "/series/{id}/periods", one+"/periods", `{"periods":[],"basedOn":"2020-01-01T00:00:00Z"}`, fiber.StatusConflict, "series_changed")
	sample(yk, put, "/series/{id}/periods", one+"/periods", `{}`, fiber.StatusBadRequest, "invalid_body")

	opened := sample(yk, post, "/series/{id}/competitions", one+"/competitions", `{"eventId":"`+eventID+`"}`, fiber.StatusCreated, "")
	if !strings.Contains(string(opened), `"scorePresets":[30,50.5]`) || !strings.Contains(string(opened), `"seriesId":"`+id+`"`) {
		t.Errorf("the series' competition: %s", opened)
	}
	sample(yk, post, "/series/{id}/competitions", one+"/competitions", `{}`, fiber.StatusBadRequest, "missing_field")
	other := sendJSON(t, app, yk, post, "/v1/events", `{"name":"Hack","location":"YTÜ","ownerTeam":"GECEKODU"}`)
	sample(yk, post, "/series/{id}/competitions", one+"/competitions", `{"eventId":"`+other.body["id"].(string)+`"}`, fiber.StatusConflict, "series_owner_mismatch")
	const seriesOf = "/competitions/{id}/series"
	of := "/v1/competitions/" + competitionsSampleField(t, opened, "id") + "/series"
	sample(yk, put, seriesOf, of, `{"seriesId":null}`, fiber.StatusOK, "")
	sample(yk, put, seriesOf, of, `{"seriesId":"`+id+`"}`, fiber.StatusOK, "")
	sample(yk, put, seriesOf, of, `{}`, fiber.StatusBadRequest, "invalid_body")
	sample(yk, put, seriesOf, of, `{"seriesId":"`+uuid.NewString()+`"}`, fiber.StatusNotFound, "series_not_found")

	board := one + "/leaderboard"
	sample(yk, get, "/series/{id}/leaderboard", board, "", fiber.StatusOK, "")
	sample(yk, get, "/series/{id}/leaderboard", board+"?period=2020-bahar", "", fiber.StatusOK, "")
	sample(yk, get, "/series/{id}/leaderboard", board+"?season="+uuid.NewString(), "", fiber.StatusOK, "")
	sample(yk, get, "/series/{id}/leaderboard", board+"?season=guz", "", fiber.StatusBadRequest, "invalid_query")
	sample(yk, get, "/series/{id}/leaderboard", board+"?period=2020-bahar&season="+uuid.NewString(), "", fiber.StatusBadRequest, "invalid_query")
	sample(yk, get, "/series/{id}/leaderboard", board+"?period=yok", "", fiber.StatusNotFound, "period_not_found")
	sample(nobody, get, "/series/{id}/leaderboard", board, "", fiber.StatusForbidden, "forbidden")
	hide, show := "/series/{id}/names/{entrantId}/hide", "/series/{id}/names/{entrantId}/show"
	names := one + "/names/"
	if applied := sendJSON(t, app, yk, post, "/v1/events/"+eventID+"/applications/guest",
		`{"firstName":"Ada","lastName":"Lovelace","email":"ada@example.com"}`); applied.status != fiber.StatusCreated && applied.status != fiber.StatusOK {
		t.Fatalf("guest apply %d %v", applied.status, applied.body)
	}
	round := strings.TrimSuffix(of, "/series")
	ticketID := competitionsSampleField(t, sample(yk, get, "/competitions/{id}/entrant-candidates", round+"/entrant-candidates", "", fiber.StatusOK, ""), "ticketId")
	entrantID := competitionsSampleField(t, sample(yk, post, "/competitions/{id}/entrants", round+"/entrants", `{"ticketIds":["`+ticketID+`"]}`, fiber.StatusCreated, ""), "id")
	sample(yk, post, hide, names+entrantID+"/hide", "", fiber.StatusNoContent, "")
	sample(yk, post, show, names+entrantID+"/show", "", fiber.StatusNoContent, "")
	sample(yk, post, hide, names+entrantID+"/hide", `{"ticketId":"`+ticketID+`"}`, fiber.StatusNoContent, "")
	sample(yk, post, show, names+entrantID+"/show", `{"ticketId":"`+ticketID+`"}`, fiber.StatusNoContent, "")
	sample(yk, post, hide, names+entrantID+"/hide", `{"ticketId":"`+uuid.NewString()+`"}`, fiber.StatusNotFound, "not_found")
	sample(yk, post, hide, names+entrantID+"/hide", `{"ticketId":"biri"}`, fiber.StatusBadRequest, "invalid_body")
	sample(yk, post, hide, names+uuid.NewString()+"/hide", "", fiber.StatusNotFound, "not_found")
	sample(yk, post, show, names+"biri/show", "", fiber.StatusBadRequest, "invalid_id")
	sample(nobody, post, hide, names+entrantID+"/hide", "", fiber.StatusForbidden, "forbidden")
	sample("", post, show, names+entrantID+"/show", "", fiber.StatusUnauthorized, "")
	if got := sample(yk, get, "/series/{id}/history", one+"/history", "", fiber.StatusOK, ""); !strings.HasPrefix(string(got), `[{"id"`) ||
		!strings.Contains(string(got), `"kind":"name_shown"`) || !strings.Contains(string(got), `"data":{"entrantId":"`+entrantID+`"}`) {
		t.Errorf("the record of the names: %s", got)
	}
	sample(yk, post, "/series/{id}/archive", one+"/archive", "", fiber.StatusNoContent, "")
	sample(yk, get, "/series/{id}", one, "", fiber.StatusNotFound, "not_found")
	sample(yk, post, "/series/{id}/restore", one+"/restore", "", fiber.StatusOK, "")
}

// The old competitor rows: none is added any more; a YK member reads the ones
// there are every way, edits, withdraws and reinstates one.
func TestOpenAPISampleCompetitors(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	app := httpx.New(deps)
	yk := groupToken(t, keys, uuid.NewString(), "/UYELER/YK")
	memberID := uuid.NewString()
	member := groupToken(t, keys, memberID)
	eventID := competitionsSampleEvent(t, app, yk)
	call := func(token, method, target, body string) *http.Response {
		return competitionsSampleCall(t, app, token, method, target, body)
	}
	const (
		get, post, put, del = fiber.MethodGet, fiber.MethodPost, fiber.MethodPut, fiber.MethodDelete
	)

	otherID := uuid.NewString()
	competitionsSampleStatus(t, post, "/competitors",
		call(yk, post, "/v1/competitors", `{"userId":"`+otherID+`","eventId":"`+eventID+`"}`), fiber.StatusGone)
	competitionsSampleStatus(t, post, "/competitors", call("", post, "/v1/competitors", `{}`), fiber.StatusUnauthorized)

	// Records from before the route closed.
	score, id := 42.5, ""
	for _, userID := range []string{memberID, otherID} {
		created, err := deps.Competitors.Create(context.Background(), authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/YK"}},
			competitor.CreateInput{UserID: uuid.MustParse(userID), EventID: uuid.MustParse(eventID), Score: &score, IsWinner: userID == otherID})
		if err != nil {
			t.Fatal(err)
		}
		id = created.ID.String()
	}

	competitionsSampleStatus(t, get, "/competitors", call(yk, get, "/v1/competitors", ""), fiber.StatusOK)
	competitionsSampleStatus(t, get, "/competitors", call(member, get, "/v1/competitors", ""), fiber.StatusForbidden)
	competitionsSampleStatus(t, get, "/competitors", call(yk, get, "/v1/competitors?lifecycle=sometimes", ""), fiber.StatusBadRequest)
	competitionsSampleStatus(t, get, "/competitors/me", call(member, get, "/v1/competitors/me", ""), fiber.StatusOK)
	competitionsSampleStatus(t, get, "/competitors/{id}", call(yk, get, "/v1/competitors/"+id, ""), fiber.StatusOK)
	competitionsSampleStatus(t, get, "/competitors/{id}", call(member, get, "/v1/competitors/"+id, ""), fiber.StatusForbidden)
	competitionsSampleStatus(t, get, "/competitors/{id}", call(yk, get, "/v1/competitors/"+uuid.NewString(), ""), fiber.StatusNotFound)
	competitionsSampleStatus(t, get, "/events/{eventId}/competitors",
		call(yk, get, "/v1/events/"+eventID+"/competitors", ""), fiber.StatusOK)
	competitionsSampleStatus(t, get, "/events/{eventId}/competitors/winner",
		call(yk, get, "/v1/events/"+eventID+"/competitors/winner", ""), fiber.StatusOK)
	competitionsSampleStatus(t, get, "/competitors/user/{userId}",
		call(member, get, "/v1/competitors/user/"+memberID, ""), fiber.StatusOK)
	competitionsSampleStatus(t, get, "/competitors/user/{userId}",
		call(member, get, "/v1/competitors/user/"+otherID, ""), fiber.StatusForbidden)
	competitionsSampleStatus(t, get, "/competitors/team/{ownerTeam}",
		call(yk, get, "/v1/competitors/team/WEBLAB", ""), fiber.StatusOK)
	competitionsSampleStatus(t, get, "/competitors/leaderboard/team/{ownerTeam}",
		call(yk, get, "/v1/competitors/leaderboard/team/WEBLAB", ""), fiber.StatusOK)
	competitionsSampleStatus(t, get, "/competitors/leaderboard/season/{seasonId}/team/{ownerTeam}",
		call(yk, get, "/v1/competitors/leaderboard/season/"+uuid.NewString()+"/team/WEBLAB", ""), fiber.StatusOK)
	competitionsSampleStatus(t, get, "/competitors/leaderboard/season/{seasonId}/team/{ownerTeam}",
		call(yk, get, "/v1/competitors/leaderboard/season/spring/team/WEBLAB", ""), fiber.StatusBadRequest)

	competitionsSampleStatus(t, put, "/competitors/{id}",
		call(yk, put, "/v1/competitors/"+id, `{"score":10.25,"isWinner":false}`), fiber.StatusOK)
	competitionsSampleStatus(t, del, "/competitors/{id}", call(yk, del, "/v1/competitors/"+id, ""), fiber.StatusNoContent)
	competitionsSampleStatus(t, get, "/competitors", call(yk, get, "/v1/competitors?lifecycle=inactive", ""), fiber.StatusOK)
	competitionsSampleStatus(t, post, "/competitors/{id}/reinstate",
		call(yk, post, "/v1/competitors/"+id+"/reinstate", ""), fiber.StatusOK)
}
