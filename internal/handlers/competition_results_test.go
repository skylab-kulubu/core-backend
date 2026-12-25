package handlers

import (
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// Preview, publish, correct and hide a name over HTTP; every refusal has its
// code.
func TestCompetitionResultsHTTP(t *testing.T) {
	t.Parallel()
	env := newCompetitionEnv()
	ev, err := env.events.Create(t.Context(), event.Event{Name: "AGC Hafta 5", Location: "YTÜ", OwnerTeam: "AGC"})
	if err != nil {
		t.Fatal(err)
	}
	guest, err := env.tickets.Create(t.Context(), ticket.Ticket{EventID: ev.ID, TicketType: ticket.Guest, GuestFirstName: "Ada", GuestLastName: "Lovelace", GuestEmail: "ada@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	app := env.app(&authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/ARGE/ALGOLAB/AGC/LIDERLER"}})
	call := func(method, path, body string, status int, code string) competitionAnswer {
		t.Helper()
		got := competitionCall(t, app, method, path, body)
		answered, _ := got.body["code"].(string)
		if got.status != status || answered != code {
			t.Fatalf("%s %s: %d %s, want %d %q", method, path, got.status, got.raw, status, code)
		}
		return got
	}
	id := call("POST", "/v1/events/"+ev.ID.String()+"/competitions", `{"name":"AGC Hafta 5"}`, fiber.StatusCreated, "").body["id"].(string)
	base := "/v1/competitions/" + id
	if got := call("GET", base, "", fiber.StatusOK, ""); got.body["publicResults"] != true || got.body["latestResult"] != nil ||
		got.body["unpublishedChanges"] != false || got.body["can"].(map[string]any)["publish"] != true {
		t.Fatalf("a new competition: %s", got.raw)
	}
	entrant := call("POST", base+"/entrants", `{"ticketIds":["`+guest.ID.String()+`"]}`, fiber.StatusCreated, "").list[0].(map[string]any)["id"].(string)
	call("POST", base+"/scores", `{"entrantId":"`+entrant+`","points":50.5}`, fiber.StatusCreated, "")
	digest := func() string {
		t.Helper()
		return call("GET", base+"/results/preview", "", fiber.StatusOK, "").body["basedOn"].(string)
	}
	publish := func(basedOn, reason string, status int, code string) competitionAnswer {
		t.Helper()
		return call("POST", base+"/results", `{"basedOn":"`+basedOn+`","reason":"`+reason+`"}`, status, code)
	}

	publish(digest(), "", fiber.StatusConflict, "competition_status")
	call("POST", base+"/open", "", fiber.StatusOK, "")
	call("POST", base+"/start", "", fiber.StatusOK, "")
	call("POST", base+"/results", `{}`, fiber.StatusBadRequest, "missing_field")
	call("POST", base+"/results", `{`, fiber.StatusBadRequest, "invalid_body")
	publish("eski", "", fiber.StatusConflict, "result_changed")
	first := publish(digest(), "", fiber.StatusCreated, "")
	row := first.body["rows"].([]any)[0].(map[string]any)
	if first.body["version"] != 1.0 || row["score"] != 50.5 || row["rawScore"] != 50.5 || row["rank"] != 1.0 || row["displayName"] != "Ada Lovelace" || row["nameState"] != "shown" {
		t.Fatalf("published %s", first.raw)
	}
	publish(digest(), "Tekrar", fiber.StatusConflict, "nothing_to_publish")
	if got := call("GET", base, "", fiber.StatusOK, ""); got.body["status"] != "closed" || got.body["latestResult"].(map[string]any)["version"] != 1.0 {
		t.Fatalf("after the publication: %s", got.raw)
	}
	call("POST", base+"/adjustments", `{"entrantId":"`+entrant+`","kind":"penalty","points":10,"reason":"Geç"}`, fiber.StatusCreated, "")
	publish(digest(), "", fiber.StatusBadRequest, "reason_required")
	if got := publish(digest(), strings.Repeat("a", 1001), fiber.StatusBadRequest, "competition_invalid"); got.body["reason"] != "reason_too_long" {
		t.Fatalf("a long reason: %s", got.raw)
	}
	publish(digest(), "Ceza", fiber.StatusCreated, "")
	if got := call("GET", base+"/results", "", fiber.StatusOK, ""); len(got.list) != 2 || got.list[0].(map[string]any)["version"] != 2.0 {
		t.Fatalf("versions %s", got.raw)
	}
	call("GET", base+"/results/3", "", fiber.StatusNotFound, "not_found")
	for _, version := range []string{"0", "x", "99999999999"} {
		if got := call("GET", base+"/results/"+version, "", fiber.StatusBadRequest, "invalid_id"); got.body["param"] != "version" {
			t.Fatalf("version %s: %s", version, got.raw)
		}
	}

	awards := base + "/awards"
	if got := call("POST", awards, `{"title":" ","kind":"manual"}`, fiber.StatusBadRequest, "competition_invalid"); got.body["reason"] != "award_title_required" {
		t.Fatalf("a blank title: %s", got.raw)
	}
	call("POST", awards, `{"title":"x","kind":"rank_range","rankFrom":"1"}`, fiber.StatusBadRequest, "invalid_body")
	award := call("POST", awards, `{"title":"En iyi tasarım","kind":"manual"}`, fiber.StatusCreated, "")
	if from, ok := award.body["rankFrom"]; !ok || from != nil || award.body["position"] != 1.0 || award.body["published"] != false {
		t.Fatalf("a manual award: %s", award.raw)
	}
	one := awards + "/" + award.body["id"].(string)
	call("PATCH", awards+"/bad", `{}`, fiber.StatusBadRequest, "invalid_id")
	call("PATCH", awards+"/"+uuid.NewString(), `{}`, fiber.StatusNotFound, "award_not_found")
	call("POST", one+"/recipients", `{}`, fiber.StatusBadRequest, "missing_field")
	call("POST", one+"/recipients", `{"entrantId":"`+uuid.NewString()+`"}`, fiber.StatusBadRequest, "unknown_entrant")
	call("DELETE", one+"/recipients/bad", "", fiber.StatusBadRequest, "invalid_id")
	call("POST", one+"/recipients", `{"entrantId":"`+entrant+`"}`, fiber.StatusOK, "")
	if got := publish(digest(), "Ödül", fiber.StatusCreated, ""); !strings.Contains(got.raw, `"title":"En iyi tasarım"`) {
		t.Fatalf("published with an award: %s", got.raw)
	}
	call("DELETE", one, "", fiber.StatusConflict, "award_published")
	call("POST", one+"/archive", "", fiber.StatusOK, "")

	hide := base + "/results/names/" + entrant + "/hide"
	call("POST", hide, `{}`, fiber.StatusBadRequest, "reason_required")
	call("POST", hide, `{`, fiber.StatusBadRequest, "invalid_body")
	call("POST", base+"/results/names/bad/hide", `{"reason":"x"}`, fiber.StatusBadRequest, "invalid_id")
	call("POST", base+"/results/names/"+uuid.NewString()+"/hide", `{"reason":"x"}`, fiber.StatusNotFound, "not_found")
	call("POST", hide, `{"reason":"İtiraz"}`, fiber.StatusNoContent, "")
	if got := call("GET", base+"/results/1", "", fiber.StatusOK, ""); strings.Contains(got.raw, "Ada") || !strings.Contains(got.raw, "Gizli yarışmacı") {
		t.Fatalf("after hiding: %s", got.raw)
	}
	if got := call("PATCH", base, `{"publicResults":false}`, fiber.StatusOK, ""); got.body["publicResults"] != false {
		t.Fatalf("publicResults: %s", got.raw)
	}

	app = env.app(&authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/ARGE/ALGOLAB/AGC"}})
	call("GET", base+"/results/preview", "", fiber.StatusForbidden, "forbidden")
	publish("x", "", fiber.StatusForbidden, "forbidden")
	call("POST", hide, `{"reason":"x"}`, fiber.StatusForbidden, "forbidden")
	app = env.app(nil)
	call("GET", base+"/results", "", fiber.StatusUnauthorized, "unauthorized")
}
