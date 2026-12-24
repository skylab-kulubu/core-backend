package httpx_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
)

// A YK member runs a qualifier and a final: adds the final, takes the best to
// it, takes that back, makes the result of both and removes a Stage. Each call
// and refusal is checked against the document.
func TestOpenAPISampleCompetitionAdvancements(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	yk, nobody := groupToken(t, keys, uuid.NewString(), "/UYELER/YK"), groupToken(t, keys, uuid.NewString())
	eventID := competitionsSampleEvent(t, app, yk)
	const get, post, patch, put = fiber.MethodGet, fiber.MethodPost, fiber.MethodPatch, fiber.MethodPut
	sample := func(token, method, path, target, body string, status int, says ...string) []byte {
		t.Helper()
		got := competitionsSampleStatus(t, method, path, competitionsSampleCall(t, app, token, method, target, body), status)
		for _, want := range says {
			if !strings.Contains(string(got), want) {
				t.Errorf("%s %s %s: %s does not say %s", method, target, body, got, want)
			}
		}
		return got
	}
	type stages struct {
		ID     string
		Stages []struct{ ID string }
	}
	read := func(body []byte) stages {
		t.Helper()
		var out stages
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	for _, name := range []string{"Ada", "Bob"} {
		sendJSON(t, app, yk, post, "/v1/events/"+eventID+"/applications/guest", `{"firstName":"`+name+`","lastName":"Test","email":"`+strings.ToLower(name)+`@example.com"}`)
	}
	created := read(sample(yk, post, "/events/{eventId}/competitions", "/v1/events/"+eventID+"/competitions", `{"name":"AGC"}`, fiber.StatusCreated))
	comp := "/v1/competitions/" + created.ID
	const (
		one            = "/competitions/{id}"
		stagesPath     = one + "/stages"
		stagePath      = stagesPath + "/{stageId}"
		advancePath    = stagePath + "/advance"
		archivePath    = stagePath + "/archive"
		advancesPath   = one + "/advancements"
		revokePath     = advancesPath + "/{advancementId}/revoke"
		compositePath  = one + "/composite"
		boardPath      = one + "/leaderboard"
		bulkPath       = one + "/scores/bulk"
		previewPath    = one + "/results/preview"
		advanceRequest = `{"rule":"top_n","n":1,"reason":"İlk 1 finale kaldı"}`
	)
	var tickets []struct{ TicketID, DisplayName string }
	if err := json.Unmarshal(sample(yk, get, one+"/entrant-candidates", comp+"/entrant-candidates", "", fiber.StatusOK), &tickets); err != nil || len(tickets) != 2 {
		t.Fatalf("candidates %+v, %v", tickets, err)
	}
	var entrants []struct{ ID string }
	if err := json.Unmarshal(sample(yk, post, one+"/entrants", comp+"/entrants",
		`{"ticketIds":["`+tickets[0].TicketID+`","`+tickets[1].TicketID+`"]}`, fiber.StatusCreated), &entrants); err != nil || len(entrants) != 2 {
		t.Fatalf("entrants %+v, %v", entrants, err)
	}
	ada, bob := entrants[0].ID, entrants[1].ID
	first := comp + "/stages/" + created.Stages[0].ID

	// Of a Competition with one Stage nothing says there could be more.
	for _, key := range []string{"weight", "outsideEvent", "composite"} {
		if got := sample(yk, get, one, comp, "", fiber.StatusOK); strings.Contains(string(got), `"`+key+`"`) {
			t.Errorf("one stage: %s in %s", key, got)
		}
	}
	sample(yk, post, advancePath, first+"/advance", advanceRequest, fiber.StatusConflict, "no_next_stage")
	sample(yk, put, compositePath, comp+"/composite", `{"kind":"rank_points","rankPoints":[25,18]}`, fiber.StatusBadRequest, "composite_needs_stages")
	sample(yk, post, archivePath, first+"/archive", `{}`, fiber.StatusConflict, "first_stage")

	sample(yk, patch, stagePath, first, `{"name":"Ön eleme","startsAt":"2026-12-01T10:00:00+03:00","endsAt":"2026-12-01T12:00:00+03:00"}`, fiber.StatusOK, `"name":"Ön eleme"`)
	sample(yk, patch, stagePath, first, `{"name":" "}`, fiber.StatusBadRequest, `"reason":"name_required"`)
	sample("", post, stagesPath, comp+"/stages", `{"name":"Final"}`, fiber.StatusUnauthorized)
	sample(nobody, post, stagesPath, comp+"/stages", `{"name":"Final"}`, fiber.StatusForbidden)
	sample(yk, post, stagesPath, "/v1/competitions/"+uuid.NewString()+"/stages", `{"name":"Final"}`, fiber.StatusNotFound, "not_found")
	sample(yk, post, stagesPath, "/v1/competitions/1/stages", `{"name":"Final"}`, fiber.StatusBadRequest, "invalid_id")
	sample(yk, post, stagesPath, comp+"/stages", `{"name":1}`, fiber.StatusBadRequest, "invalid_body")
	sample(yk, post, stagesPath, comp+"/stages", `{}`, fiber.StatusBadRequest, `"reason":"name_required"`)
	sample(yk, post, stagesPath, comp+"/stages", `{"name":"Final","strategy":"zar"}`, fiber.StatusBadRequest, `"reason":"strategy_unknown"`)
	sample(yk, post, stagesPath, comp+"/stages", `{"name":"Final","startsAt":"2026-12-01T11:00:00+03:00"}`, fiber.StatusConflict, "stage_overlap")
	several := read(sample(yk, post, stagesPath, comp+"/stages", `{"name":"Final","startsAt":"2026-12-02T10:00:00+03:00"}`, fiber.StatusCreated,
		`"composite":{"kind":"last_stage"}`, `"name":"Final"`, `"position":2`, `"visibility":"hidden"`))
	final := comp + "/stages/" + several.Stages[1].ID
	sample(yk, patch, stagePath, final, `{"startsAt":"2026-12-01T11:00:00+03:00"}`, fiber.StatusConflict, "stage_overlap")

	sample(yk, post, advancePath, first+"/advance", advanceRequest, fiber.StatusConflict, "nobody_advances")
	sample(yk, post, bulkPath, comp+"/scores/bulk", `{"items":[{"entrantId":"`+ada+`","points":50},{"entrantId":"`+bob+`","points":30}]}`, fiber.StatusCreated)
	sample(yk, post, bulkPath, comp+"/scores/bulk", `{"stageId":"`+several.Stages[1].ID+`","items":[{"entrantId":"`+ada+`","points":50}]}`, fiber.StatusBadRequest,
		"entrant_not_in_stage")
	sample(yk, post, one+"/scores", comp+"/scores", `{"stageId":"`+several.Stages[1].ID+`","entrantId":"`+ada+`","points":50}`, fiber.StatusBadRequest,
		`"reason":"entrant_not_in_stage"`)

	sample("", post, advancePath, first+"/advance", advanceRequest, fiber.StatusUnauthorized)
	sample(nobody, post, advancePath, first+"/advance", advanceRequest, fiber.StatusForbidden)
	sample(yk, post, advancePath, comp+"/stages/"+uuid.NewString()+"/advance", advanceRequest, fiber.StatusNotFound, "stage_not_found")
	sample(yk, post, advancePath, comp+"/stages/1/advance", advanceRequest, fiber.StatusBadRequest, "invalid_id")
	for body, says := range map[string]string{
		`{"rule":"top_n","n":"1","reason":"x"}`:                                     "invalid_body",
		`{"rule":"threshold","threshold":"30","reason":"x"}`:                        "invalid_points",
		`{"rule":"top_n","n":1}`:                                                    "reason_required",
		`{"rule":"kura","reason":"x"}`:                                              `"reason":"advance_rule_invalid"`,
		`{"rule":"top_n","reason":"x"}`:                                             `"reason":"advance_n_invalid"`,
		`{"rule":"threshold","n":1,"reason":"x"}`:                                   `"reason":"advance_n_invalid"`,
		`{"rule":"threshold","reason":"x"}`:                                         `"reason":"advance_threshold_invalid"`,
		`{"rule":"manual","reason":"x"}`:                                            `"reason":"advance_entrants_required"`,
		`{"rule":"manual","entrantIds":["` + ada + `","` + ada + `"],"reason":"x"}`: "duplicate_entrant",
		`{"rule":"manual","entrantIds":["` + uuid.NewString() + `"],"reason":"x"}`:  "unknown_entrant",
		`{"rule":"top_n","n":1,"reason":"` + strings.Repeat("x", 1001) + `"}`:       `"reason":"reason_too_long"`,
	} {
		sample(yk, post, advancePath, first+"/advance", body, fiber.StatusBadRequest, says)
	}
	sample(yk, post, advancePath, first+"/advance", `{"rule":"threshold","threshold":30,"entrantIds":["`+ada+`"],"reason":"30 ve üstü"}`, fiber.StatusConflict,
		`"code":"advance_changed"`, `"entrantIds":["`+ada+`","`+bob+`"]`)
	made := competitionsSampleField(t, sample(yk, post, advancePath, first+"/advance", `{"rule":"threshold","threshold":30.5,"entrantIds":["`+ada+`"],"reason":"30,5 ve üstü"}`,
		fiber.StatusCreated, `"entrantIds":["`+ada+`"]`, `"threshold":30.5`, `"outdated":false`), "id")
	sample(yk, post, advancePath, first+"/advance", advanceRequest, fiber.StatusConflict, "stage_advanced")
	sample(yk, post, archivePath, final+"/archive", `{"reason":"x"}`, fiber.StatusConflict, "stage_advanced")
	sample(yk, get, advancesPath, comp+"/advancements", "", fiber.StatusOK, made)
	sample("", get, advancesPath, comp+"/advancements", "", fiber.StatusUnauthorized)
	sample(nobody, get, advancesPath, comp+"/advancements", "", fiber.StatusForbidden)

	board := sample(yk, get, boardPath, comp+"/leaderboard?stageId="+several.Stages[1].ID, "", fiber.StatusOK, ada, several.Stages[1].ID)
	if strings.Contains(string(board), bob) {
		t.Errorf("who did not advance is in the final: %s", board)
	}
	sample(yk, get, boardPath, comp+"/leaderboard", "", fiber.StatusOK, ada, bob, several.Stages[0].ID)
	sample(yk, get, boardPath, comp+"/leaderboard?stageId=1", "", fiber.StatusBadRequest, "invalid_query")
	sample(yk, get, boardPath, comp+"/leaderboard?stageId="+uuid.NewString(), "", fiber.StatusBadRequest, "unknown_stage")
	sample(yk, get, boardPath+".csv", comp+"/leaderboard.csv?stageId="+several.Stages[1].ID, "", fiber.StatusOK, "Ada")
	sample(yk, get, boardPath+".csv", comp+"/leaderboard.csv?stageId=1", "", fiber.StatusBadRequest, "invalid_query")
	sample(yk, post, one+"/scores", comp+"/scores", `{"stageId":"`+several.Stages[1].ID+`","entrantId":"`+ada+`","points":8}`, fiber.StatusCreated)
	sample(yk, post, one+"/scores", comp+"/scores", `{"stageId":"`+several.Stages[1].ID+`","entrantId":"`+bob+`","points":8}`, fiber.StatusBadRequest,
		`"reason":"entrant_not_in_stage"`)

	weights := func(a, b, more string) string {
		return `{"kind":"weighted_sum","normalization":"max","weights":[{"stageId":"` + several.Stages[0].ID + `","weight":` + a + `},{"stageId":"` +
			several.Stages[1].ID + `","weight":` + b + `}]` + more + `}`
	}
	sample("", put, compositePath, comp+"/composite", weights("40", "60", ""), fiber.StatusUnauthorized)
	sample(nobody, put, compositePath, comp+"/composite", weights("40", "60", ""), fiber.StatusForbidden)
	for body, says := range map[string]string{
		`{"kind":1}`:              "invalid_body",
		weights(`"40"`, "60", ""): "invalid_points",
		weights("40", "60", ""):   "reason_required",
		weights("40", "50", ""):   `"reason":"stage_weights_invalid"`,
		`{"kind":"ortalama"}`:     `"reason":"composite_kind_invalid"`,
		`{"kind":"weighted_sum"}`: `"reason":"normalization_invalid"`,
		`{"kind":"rank_points"}`:  `"reason":"rank_points_invalid"`,
		strings.Replace(weights("40", "60", ""), several.Stages[0].ID, uuid.NewString(), 1): "unknown_stage",
	} {
		sample(yk, put, compositePath, comp+"/composite", body, fiber.StatusBadRequest, says)
	}
	sample(yk, put, compositePath, comp+"/composite", weights("40", "60", `,"reason":"Duyurudaki oranlar"`), fiber.StatusOK,
		`"composite":{"kind":"weighted_sum","normalization":"max"}`, `"weight":40`, `"weight":60`)
	sample(yk, patch, stagePath, final, `{"strategy":"problems","config":{"preset":"fixed"},"reason":"Sorularla"}`, fiber.StatusOK, `"strategy":"problems"`)
	sample(yk, put, compositePath, comp+"/composite", strings.Replace(weights("40", "60", `,"reason":"x"`), `"max"`, `"none"`, 1), fiber.StatusBadRequest,
		`"reason":"normalization_required"`)
	sample(yk, get, previewPath, comp+"/results/preview", "", fiber.StatusOK, `"missing_stage_scores"`, `"score":40`, `"stages":[{`)
	sample(yk, patch, stagePath, final, `{"strategy":"manual","reason":"Elle"}`, fiber.StatusOK)
	preview := sample(yk, get, previewPath, comp+"/results/preview", "", fiber.StatusOK, `"score":100`, `"composite":{"kind":"weighted_sum"`, `"name":"Ön eleme"`, `"points":60`)
	sample(yk, post, one+"/open", comp+"/open", "", fiber.StatusOK)
	sample(yk, post, one+"/start", comp+"/start", "", fiber.StatusOK)
	sample(yk, post, one+"/results", comp+"/results", `{"basedOn":"`+competitionsSampleField(t, preview, "basedOn")+`"}`, fiber.StatusCreated,
		`"composite":{"kind":"weighted_sum"`, `"score":100`, `"stages":[{`)

	undo := comp + "/advancements/" + made + "/revoke"
	sample("", post, revokePath, undo, `{"reason":"Yanlış sınır"}`, fiber.StatusUnauthorized)
	sample(nobody, post, revokePath, undo, `{"reason":"Yanlış sınır"}`, fiber.StatusForbidden)
	sample(yk, post, revokePath, undo, `{}`, fiber.StatusBadRequest, "reason_required")
	sample(yk, post, revokePath, comp+"/advancements/1/revoke", `{"reason":"x"}`, fiber.StatusBadRequest, "invalid_id")
	sample(yk, post, revokePath, comp+"/advancements/"+uuid.NewString()+"/revoke", `{"reason":"x"}`, fiber.StatusNotFound, "not_found")
	sample(yk, post, revokePath, undo, `{"reason":"Yanlış sınır"}`, fiber.StatusOK, `"revokeReason":"Yanlış sınır"`)
	sample(yk, post, revokePath, undo, `{"reason":"Yanlış sınır"}`, fiber.StatusConflict, "competition_conflict")
	sample(yk, get, one+"/results/{version}", comp+"/results/1", "", fiber.StatusOK, `"score":100`)
	preview = sample(yk, get, previewPath, comp+"/results/preview", "", fiber.StatusOK, `"code":"last_stage_empty"`, `"nothingToPublish":true`, `"rows":[]`)
	sample(yk, post, one+"/results", comp+"/results", `{"basedOn":"`+competitionsSampleField(t, preview, "basedOn")+`","reason":"x"}`, fiber.StatusConflict, "last_stage_empty")

	sample("", post, archivePath, final+"/archive", `{"reason":"x"}`, fiber.StatusUnauthorized)
	sample(nobody, post, archivePath, final+"/archive", `{"reason":"x"}`, fiber.StatusForbidden)
	sample(yk, post, archivePath, final+"/archive", `{}`, fiber.StatusBadRequest, "reason_required")
	left := read(sample(yk, post, archivePath, final+"/archive", `{"reason":"Final sayılmayacak"}`, fiber.StatusOK))
	if len(left.Stages) != 1 {
		t.Errorf("stages after the final was removed: %+v", left)
	}
	sample(yk, post, archivePath, final+"/archive", `{"reason":"x"}`, fiber.StatusNotFound, "stage_not_found")
	sample(yk, get, one+"/history", comp+"/history", "", fiber.StatusOK,
		`"kind":"stage_added"`, `"kind":"stage_advanced"`, `"kind":"advancement_revoked"`, `"kind":"stage_archived"`, `"entrants":1`, `"field":"composite"`)
	sample(yk, post, one+"/cancel", comp+"/cancel", `{"reason":"Ertelendi"}`, fiber.StatusOK)
	sample(yk, post, stagesPath, comp+"/stages", `{"name":"Final"}`, fiber.StatusConflict, "competition_status")
}
