package httpx_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
)

// A YK member scores a Competition by questions: reads the strategies, sets
// the Stage up, adds questions and writes verdicts. Each call and refusal is
// checked against the document.
func TestOpenAPISampleCompetitionStages(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	yk, nobody := groupToken(t, keys, uuid.NewString(), "/UYELER/YK"), groupToken(t, keys, uuid.NewString())
	eventID := competitionsSampleEvent(t, app, yk)
	const get, post, patch = fiber.MethodGet, fiber.MethodPost, fiber.MethodPatch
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

	strategies := sample(nobody, get, "/competition-strategies", "/v1/competition-strategies", "", fiber.StatusOK)
	sample("", get, "/competition-strategies", "/v1/competition-strategies", "", fiber.StatusUnauthorized)
	var listed []struct {
		Key     string
		Presets []struct {
			Config     json.RawMessage
			NeedsStart *bool
			ItemSchema *struct{ Properties map[string]any }
		}
		ConfigSchema struct{ Properties map[string]any }
		ItemSchema   *struct{ Properties map[string]any }
	}
	if err := json.Unmarshal(strategies, &listed); err != nil || len(listed) != 2 || listed[0].Key != "manual" || listed[0].Presets == nil ||
		listed[0].ItemSchema != nil || listed[1].Key != "problems" || listed[1].ConfigSchema.Properties["preset"] == nil || listed[1].ItemSchema.Properties["points"] == nil {
		t.Fatalf("strategies %s, %v", strategies, err)
	}
	for i, takes := range []string{"points", "", "points", "points", "subtasks"} {
		p := listed[1].Presets[i]
		if p.NeedsStart == nil || p.ItemSchema == nil || p.ItemSchema.Properties == nil ||
			takes == "" && len(p.ItemSchema.Properties) != 0 || takes != "" && (len(p.ItemSchema.Properties) != 1 || p.ItemSchema.Properties[takes] == nil) {
			t.Errorf("preset %s: %+v", p.Config, p)
		}
	}

	sendJSON(t, app, yk, post, "/v1/events/"+eventID+"/applications/guest", `{"firstName":"Ada","lastName":"Lovelace","email":"ada@example.com"}`)
	var created struct {
		ID     string
		Stages []struct{ ID string }
	}
	if err := json.Unmarshal(sample(yk, post, "/events/{eventId}/competitions", "/v1/events/"+eventID+"/competitions", `{"name":"AGC"}`, fiber.StatusCreated), &created); err != nil {
		t.Fatal(err)
	}
	comp := "/v1/competitions/" + created.ID
	const stagePath, itemsPath, verdictsPath = "/competitions/{id}/stages/{stageId}", "/competitions/{id}/stages/{stageId}/items", "/competitions/{id}/stages/{stageId}/verdicts"
	stage := comp + "/stages/" + created.Stages[0].ID
	ticket := competitionsSampleField(t, sample(yk, get, "/competitions/{id}/entrant-candidates", comp+"/entrant-candidates", "", fiber.StatusOK), "ticketId")
	entrant := competitionsSampleField(t, sample(yk, post, "/competitions/{id}/entrants", comp+"/entrants", `{"ticketIds":["`+ticket+`"]}`, fiber.StatusCreated), "id")

	sample(yk, post, itemsPath, stage+"/items", `{"key":"A"}`, fiber.StatusBadRequest, `"reason":"stage_takes_no_items"`)
	sample(yk, patch, stagePath, stage, `{"strategy":"problems"}`, fiber.StatusBadRequest,
		`"code":"competition_invalid"`, `"reason":"stage_config_invalid"`, `"fields":["config.preset"]`)
	sample(yk, patch, stagePath, stage, `{"startsAt":"yarın"}`, fiber.StatusBadRequest, "invalid_body")
	sample(nobody, patch, stagePath, stage, `{"strategy":"manual"}`, fiber.StatusForbidden)
	sample("", patch, stagePath, stage, `{}`, fiber.StatusUnauthorized)
	sample(yk, patch, stagePath, comp+"/stages/"+uuid.NewString(), `{"config":{}}`, fiber.StatusNotFound, "stage_not_found")
	sample(yk, patch, stagePath, comp+"/stages/1", `{}`, fiber.StatusBadRequest, "invalid_id")
	sample(yk, patch, stagePath, stage, `{"strategy":"problems","config":{"preset":"fixed"},"startsAt":"2026-12-01T10:00:00+03:00","endsAt":null}`, fiber.StatusOK,
		`"strategy":"problems"`, `"configVersion":2`, `"startsAt":"2026-12-01T07:00:00Z"`)

	item := competitionsSampleField(t, sample(yk, post, itemsPath, stage+"/items", `{"key":"A","name":"Köprüler","config":{"points":2.5}}`, fiber.StatusCreated, `"points":2.5`), "id")
	sample(yk, post, itemsPath, stage+"/items", `{"key":"a"}`, fiber.StatusBadRequest, "item_key_taken")
	sample(yk, post, itemsPath, stage+"/items", `{"key":"B","config":{"points":"5"}}`, fiber.StatusBadRequest, `"fields":["config.points"]`)
	sample(nobody, post, itemsPath, stage+"/items", `{"key":"B"}`, fiber.StatusForbidden)
	sample(yk, get, itemsPath, stage+"/items", "", fiber.StatusOK, item)
	sample(nobody, get, itemsPath, stage+"/items", "", fiber.StatusForbidden)
	itemPath := itemsPath + "/{itemId}"
	sample(yk, patch, itemPath, stage+"/items/"+item, `{"name":"Yollar","position":1}`, fiber.StatusOK, "Yollar")
	sample(yk, patch, itemPath, stage+"/items/"+uuid.NewString(), `{"name":"x"}`, fiber.StatusNotFound, "item_not_found")

	verdict := func(on, what, when string) string {
		return `{"entrantId":"` + entrant + `","itemId":"` + on + `","verdict":"` + what + `","occurredAt":"` + when + `"}`
	}
	row := sample(yk, post, verdictsPath, stage+"/verdicts", verdict(item, "accepted", "2026-12-01T10:47:59+03:00"), fiber.StatusCreated,
		`"points":null`, `"verdict":"accepted"`, `"itemId":"`+item+`"`)
	sample(yk, post, verdictsPath, stage+"/verdicts", verdict(item, "ok", "2026-12-01T10:47:59+03:00"), fiber.StatusBadRequest, "verdict_invalid")
	sample(yk, post, verdictsPath, stage+"/verdicts", verdict(item, "accepted", "2026-12-01T09:00:00+03:00"), fiber.StatusBadRequest, "verdict_outside_stage")
	sample(yk, post, verdictsPath, stage+"/verdicts", verdict(item, "accepted", "2126-12-01T09:00:00+03:00"), fiber.StatusBadRequest, "verdict_in_future")
	sample(yk, post, verdictsPath, stage+"/verdicts", `{"entrantId":"`+entrant+`","itemId":"`+item+`","verdict":"accepted"}`, fiber.StatusBadRequest, "verdict_time_required")
	sample(yk, post, verdictsPath, stage+"/verdicts", verdict(uuid.NewString(), "accepted", "2026-12-01T10:47:59+03:00"), fiber.StatusBadRequest, "unknown_item")
	sample(yk, post, verdictsPath, stage+"/verdicts", `{"verdict":"accepted"}`, fiber.StatusBadRequest, "missing_field")
	sample(nobody, post, verdictsPath, stage+"/verdicts", verdict(item, "accepted", "2026-12-01T10:47:59+03:00"), fiber.StatusForbidden)

	const solved = `"items":[{"itemId":`
	sample(yk, get, "/competitions/{id}/leaderboard", comp+"/leaderboard", "", fiber.StatusOK, solved, `"solved":true`, `"attempts":1`, `"minute":47`, `"points":2.5`)
	sample(yk, get, "/competitions/{id}/results/preview", comp+"/results/preview", "", fiber.StatusOK, solved)
	sample(yk, get, "/competitions/{id}/entries", comp+"/entries", "", fiber.StatusOK, `"verdict":"accepted"`)
	sample(yk, patch, stagePath, stage, `{"strategy":"manual"}`, fiber.StatusBadRequest, "reason_required")
	sample(yk, patch, itemPath, stage+"/items/"+item, `{"archived":true}`, fiber.StatusBadRequest, "reason_required")
	sample(yk, patch, stagePath, stage, `{"config":{"preset":"icpc"},"reason":"ICPC"}`, fiber.StatusBadRequest, "item_config_invalid", `"fields":["items.A.config.points"]`)
	sample(yk, patch, stagePath, stage, `{"config":{"preset":"icpc"},"clearItemConfigs":"evet","reason":"ICPC"}`, fiber.StatusBadRequest, "invalid_body")
	sample(yk, patch, stagePath, stage, `{"config":{"preset":"icpc"},"clearItemConfigs":true,"startsAt":null,"reason":"ICPC"}`, fiber.StatusBadRequest, "stage_start_required", `"fields":["startsAt"]`)
	sample(yk, patch, stagePath, stage, `{"config":{"preset":"icpc"},"clearItemConfigs":true,"configVersion":1,"reason":"ICPC"}`, fiber.StatusConflict, "stage_changed")
	sample(yk, patch, stagePath, stage, `{"config":{"preset":"icpc"},"clearItemConfigs":true,"reason":"ICPC"}`, fiber.StatusOK)
	sample(yk, get, "/competitions/{id}/leaderboard", comp+"/leaderboard", "", fiber.StatusOK, `"score":1`, `"minute":47,"penaltyTime":47`)
	sample(yk, get, "/competitions/{id}/results/preview", comp+"/results/preview", "", fiber.StatusOK, `"penaltyTime":47`)
	sample(yk, patch, stagePath, stage, `{"config":{"preset":"atcoder"},"reason":"AtCoder"}`, fiber.StatusOK)
	sample(yk, get, "/competitions/{id}/leaderboard", comp+"/leaderboard", "", fiber.StatusOK, `"score":1`, `"penaltySeconds":2879`)
	sample(yk, get, "/competitions/{id}/results/preview", comp+"/results/preview", "", fiber.StatusOK, `"penaltySeconds":2879`)
	entry := comp + "/entries/" + competitionsSampleField(t, row, "id")
	sample(yk, post, "/competitions/{id}/entries/{entryId}/revoke", entry+"/revoke", `{"reason":"Yanlış"}`, fiber.StatusOK)
	sample(yk, post, "/competitions/{id}/entries/{entryId}/restore", entry+"/restore", `{"reason":"Doğruymuş"}`, fiber.StatusCreated, `"verdict":"accepted"`)
	sample(yk, post, "/competitions/{id}/entries/{entryId}/restore", entry+"/restore", `{"reason":"Yine"}`, fiber.StatusConflict, "competition_conflict")
	sample(yk, patch, stagePath, stage, `{"config":{"preset":"ioi"},"reason":"IOI"}`, fiber.StatusOK)
	sample(yk, patch, itemPath, stage+"/items/"+item, `{"config":{"subtasks":[30,70]},"reason":"IOI"}`, fiber.StatusOK, `"subtasks":[30,70]`)
	partial := func(subtasks string) string {
		return strings.Replace(verdict(item, "rejected", "2026-12-01T10:50:00+03:00"), "}", `,"subtasks":`+subtasks+"}", 1)
	}
	sample(yk, post, verdictsPath, stage+"/verdicts", partial("[30,12.5]"), fiber.StatusCreated, `"subtasks":[30,12.5]`)
	sample(yk, post, verdictsPath, stage+"/verdicts", partial("[30]"), fiber.StatusBadRequest, "verdict_subtasks_invalid")
	sample(yk, post, verdictsPath, stage+"/verdicts", partial(`["30",0]`), fiber.StatusBadRequest, "invalid_body")
	sample(yk, get, "/competitions/{id}/leaderboard", comp+"/leaderboard", "", fiber.StatusOK, `"score":100`, `"subtasks":[30,70]`)
	sample(yk, get, "/competitions/{id}/history", comp+"/history", "", fiber.StatusOK, `"stageId":`, `"itemId":`, `"configVersion":`,
		`{"field":"items.config","from":{"points":2.5},"to":{}}`, `{"field":"startsAt","from":null,"to":"2026-12-01T07:00:00Z"}`)
	sample(yk, post, "/competitions/{id}/cancel", comp+"/cancel", `{"reason":"Ertelendi"}`, fiber.StatusOK)
	sample(yk, patch, stagePath, stage, `{"config":{}}`, fiber.StatusConflict, "competition_status")
}
