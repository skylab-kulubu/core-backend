package handlers

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/testjson"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type competitionEnv struct {
	events  *event.MemoryStore
	tickets *ticket.MemoryStore
	users   *user.MemoryStore
	svc     competition.Service
}

func newCompetitionEnv() competitionEnv {
	events := event.NewMemoryStore()
	tickets := ticket.NewMemoryStore()
	users := user.NewMemoryStore()
	store := competition.NewMemoryStore(events, tickets, users)
	return competitionEnv{events: events, tickets: tickets, users: users,
		svc: competition.NewService(store, events, authz.NewAuthorizer(authz.DefaultPolicy()))}
}

func (e competitionEnv) app(ident *authn.Identity) *fiber.App {
	h := NewCompetitionHandler(e.svc)
	app := fiber.New()
	app.Use(func(c fiber.Ctx) error {
		if ident != nil {
			c.Locals(authn.LocalsIdentity, *ident)
		}
		return c.Next()
	})
	app.Get("/v1/events/:eventId/competitions", h.ListByEvent)
	app.Post("/v1/events/:eventId/competitions", h.Create)
	app.Post("/v1/events/:eventId/competitions/copy", h.Copy)
	app.Get("/v1/competitions/me", h.Mine)
	app.Get("/v1/competitions/:id", h.Get)
	app.Patch("/v1/competitions/:id", h.Update)
	for _, action := range []string{"open", "start", "close", "reopen", "cancel"} {
		app.Post("/v1/competitions/:id/"+action, h.Transition(action))
	}
	app.Post("/v1/competitions/:id/archive", h.Archive)
	app.Post("/v1/competitions/:id/restore", h.Restore)
	app.Get("/v1/competitions/:id/entrants", h.Entrants)
	app.Post("/v1/competitions/:id/entrants", h.AddEntrants)
	app.Get("/v1/competitions/:id/entrant-candidates", h.EntrantCandidates)
	app.Post("/v1/competitions/:id/scores", h.SetScore)
	app.Post("/v1/competitions/:id/scores/bulk", h.SetScores)
	app.Post("/v1/competitions/:id/entrants/from-attendance", h.AddEntrantsFromAttendance)
	app.Post("/v1/competitions/:id/entrants/:entrantId/withdraw", h.WithdrawEntrant)
	app.Post("/v1/competitions/:id/entrants/:entrantId/disqualify", h.DisqualifyEntrant)
	app.Post("/v1/competitions/:id/entrants/:entrantId/reinstate", h.ReinstateEntrant)
	app.Post("/v1/competitions/:id/entries/:entryId/restore", h.RestoreEntry)
	app.Get("/v1/competitions/:id/entries", h.Entries)
	app.Post("/v1/competitions/:id/entries/:entryId/revoke", h.RevokeEntry)
	app.Get("/v1/competitions/:id/adjustments", h.Adjustments)
	app.Post("/v1/competitions/:id/adjustments", h.Adjust)
	app.Post("/v1/competitions/:id/adjustments/:adjustmentId/revoke", h.RevokeAdjustment)
	app.Get("/v1/competitions/:id/awards", h.Awards)
	app.Post("/v1/competitions/:id/awards", h.CreateAward)
	app.Patch("/v1/competitions/:id/awards/:awardId", h.UpdateAward)
	app.Delete("/v1/competitions/:id/awards/:awardId", h.DeleteAward)
	app.Post("/v1/competitions/:id/awards/:awardId/archive", h.ArchiveAward)
	app.Post("/v1/competitions/:id/awards/:awardId/restore", h.RestoreAward)
	app.Post("/v1/competitions/:id/awards/:awardId/recipients", h.GiveAward)
	app.Delete("/v1/competitions/:id/awards/:awardId/recipients/:entrantId", h.TakeAward)
	app.Get("/v1/competitions/:id/leaderboard", h.Leaderboard)
	app.Get("/v1/competitions/:id/results/preview", h.PreviewResult)
	app.Get("/v1/competitions/:id/results", h.Results)
	app.Post("/v1/competitions/:id/results", h.PublishResult)
	app.Get("/v1/competitions/:id/results/:version", h.Result)
	app.Post("/v1/competitions/:id/results/names/:entrantId/hide", h.HideResultName)
	return app
}

type competitionAnswer struct {
	status int
	raw    string
	body   map[string]any
	list   []any
}

func competitionCall(t *testing.T, app *fiber.App, method, path, body string) competitionAnswer {
	t.Helper()
	return competitionSend(t, app, method, path, body, "")
}

// competitionCallWithKey is a POST with an Idempotency-Key.
func competitionCallWithKey(t *testing.T, app *fiber.App, path, body, key string) competitionAnswer {
	t.Helper()
	return competitionSend(t, app, fiber.MethodPost, path, body, key)
}

func competitionSend(t *testing.T, app *fiber.App, method, path, body, key string) competitionAnswer {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	a := competitionAnswer{status: resp.StatusCode, raw: string(raw)}
	_ = json.Unmarshal(raw, &a.body)
	_ = json.Unmarshal(raw, &a.list)
	return a
}

func TestCompetitionInvalidReasons(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err          error
		reason, hint string
	}{
		{competition.ErrNameRequired, "name_required", "adını girin"},
		{competition.ErrNameTooLong, "name_too_long", "200 karakter"},
		{competition.ErrDescriptionTooLong, "description_too_long", "5000 karakter"},
		{competition.ErrReasonTooLong, "reason_too_long", "1000 karakter"},
		{competition.ErrEntrantModeInvalid, "entrant_mode_invalid", "Bireysel, takım"},
		{competition.ErrTeamSize, "team_size_invalid", "1–100"},
		{competition.ErrTeamNameRequired, "team_name_required", "adını"},
		{competition.ErrTeamNameTooLong, "team_name_too_long", "100"},
		{competition.ErrTeamNameInvalid, "team_name_invalid", "karakter"},
		{competition.ErrImportColumns, "import_columns_missing", "takım sütunu"},
		{competition.ErrTeamEmpty, "team_empty", "en az bir üye"},
		{competition.ErrNotTeam, "entrant_not_team", "takım değil"},
		{competition.ErrTicketNotMember, "ticket_not_member", "bu takımda değil"},
		{competition.ErrTicketListEmpty, "ticket_list_empty", "en az bir bilet"},
		{competition.ErrTooManyTickets, "too_many_tickets", "500 bilet"},
		{competition.ErrTicketIDRequired, "ticket_id_required", "Kimliği eksik"},
		{competition.ErrDuplicateTicket, "duplicate_ticket", "Tekrarlanan biletleri"},
		{competition.ErrTicketInvalid, "ticket_invalid", "Bilet listesini yenileyip"},
		{competition.ErrStageNotManual, "stage_not_manual", "elle puan"},
		{competition.ErrScoreListEmpty, "score_list_empty", "En az bir puan"},
		{competition.ErrTooManyScores, "too_many_scores", "500 puan"},
		{competition.ErrAttendanceScope, "attendance_scope_invalid", "giriş yapanlar"},
		{competition.ErrSlugInvalid, "slug_invalid", "kısa çizgi"},
		{competition.ErrSeriesAddsScores, "series_needs_rank_points", "derece puanı (rank_points) yapın"},
		{competition.ErrCandidateQueryTooLong, "candidate_query_too_long", "100 karakter"},
		{competition.ErrInvalid, "invalid_input", "Yarışma bilgilerini"},
		{competition.InvalidReason("private-value"), "invalid_input", "Yarışma bilgilerini"},
	} {
		app := fiber.New()
		app.Get("/", func(c fiber.Ctx) error {
			return competitionError(c, fmt.Errorf("private-value: %w", tc.err))
		})
		got := competitionCall(t, app, fiber.MethodGet, "/", "")
		detail, _ := got.body["detail"].(string)
		if got.status != fiber.StatusBadRequest || got.body["title"] != "Bad Request" || got.body["code"] != "competition_invalid" ||
			got.body["reason"] != tc.reason || !strings.Contains(detail, tc.hint) || strings.Contains(got.raw, "private-value") {
			t.Fatalf("%s: %d %s", tc.reason, got.status, got.raw)
		}
	}
}

// A changed tie answers with who is tied now.
func TestCompetitionTieChangedAnswer(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	app := fiber.New()
	app.Get("/", func(c fiber.Ctx) error {
		return competitionError(c, fmt.Errorf("private-value: %w", &competition.TieChangedError{AheadOf: []uuid.UUID{id}}))
	})
	got := competitionCall(t, app, fiber.MethodGet, "/", "")
	list, _ := got.body["aheadOf"].([]any)
	if got.status != fiber.StatusConflict || got.body["code"] != "tie_changed" || len(list) != 1 || list[0] != id.String() || strings.Contains(got.raw, "private-value") {
		t.Fatalf("%d %s", got.status, got.raw)
	}
}

func TestCompetitionRequestProblems(t *testing.T) {
	t.Parallel()
	env := newCompetitionEnv()
	leader := weblabLeader()
	app := env.app(&leader)
	create := "/v1/events/" + uuid.NewString() + "/competitions"
	const base = "/v1/competitions/bad"
	for _, tc := range []struct{ method, path, body, code, param string }{
		{"GET", "/v1/events/bad/competitions", "", "invalid_id", "eventId"},
		{"POST", "/v1/events/bad/competitions", "{", "invalid_id", "eventId"},
		{"GET", base, "", "invalid_id", "id"},
		{"POST", base + "/entries/bad/revoke", "{}", "invalid_id", "entryId"},
		{"POST", base + "/entries/bad/restore", "{}", "invalid_id", "entryId"},
		{"POST", base + "/entrants/bad/withdraw", "{}", "invalid_id", "entrantId"},
		{"POST", base + "/entrants/" + uuid.NewString() + "/reinstate", "{", "invalid_body", ""},
		{"GET", create + "?lifecycle=private-value", "", "invalid_query", "lifecycle"},
		{"GET", base + "/entrant-candidates?checkedIn=private-value", "", "invalid_query", "checkedIn"},
		{"POST", create, "{", "invalid_body", ""},
		{"POST", create + "/copy", "{", "invalid_body", ""},
		{"POST", create + "/copy", `{"id":"private-value"}`, "invalid_body", ""},
		{"POST", create + "/copy", `{"id":"` + uuid.NewString() + `"}`, "missing_field", ""},
		{"POST", create + "/copy", `{"sourceCompetitionId":"` + uuid.NewString() + `"}`, "missing_field", ""},
		{"PATCH", base, "{", "invalid_body", ""},
		{"POST", base + "/cancel", "{", "invalid_body", ""},
		{"POST", base + "/entrants", "{", "invalid_body", ""},
		{"POST", base + "/entrants/from-attendance", "{", "invalid_body", ""},
		{"POST", base + "/scores/bulk", "{", "invalid_body", ""},
		{"POST", base + "/scores/bulk", "{}", "invalid_id", "id"},
		{"POST", base + "/entries/bad/revoke", "{", "invalid_body", ""},
	} {
		got := competitionCall(t, app, tc.method, tc.path, tc.body)
		param, _ := got.body["param"].(string)
		if got.status != fiber.StatusBadRequest || got.body["code"] != tc.code || param != tc.param || strings.Contains(got.raw, "private-value") {
			t.Fatalf("%s %s: %d %s", tc.method, tc.path, got.status, got.raw)
		}
	}
	// Create checks its caller first. Update decodes before withCompetition.
	if got := competitionCall(t, env.app(nil), fiber.MethodPost, create, "{"); got.status != fiber.StatusUnauthorized {
		t.Fatalf("anonymous create: %d %s", got.status, got.raw)
	}
	if got := competitionCall(t, env.app(nil), fiber.MethodPatch, base, "{"); got.status != fiber.StatusBadRequest || got.body["code"] != "invalid_body" {
		t.Fatalf("malformed update: %d %s", got.status, got.raw)
	}
}

func TestCompetitionHTTPFlow(t *testing.T) {
	t.Parallel()
	env := newCompetitionEnv()
	ev, err := env.events.Create(t.Context(), event.Event{Name: "AGC Hafta 3", Location: "YTÜ", OwnerTeam: "AGC"})
	if err != nil {
		t.Fatal(err)
	}
	guest, err := env.tickets.Create(t.Context(), ticket.Ticket{EventID: ev.ID, TicketType: ticket.Guest, GuestFirstName: "Ada", GuestLastName: "Lovelace", GuestEmail: "ada@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	leader := &authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/ARGE/ALGOLAB/AGC/LIDERLER"}}
	member := &authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/ARGE/ALGOLAB/AGC"}}
	app := env.app(leader)

	if got := competitionCall(t, env.app(nil), fiber.MethodPost, "/v1/events/"+ev.ID.String()+"/competitions", `{"name":"x"}`); got.status != fiber.StatusUnauthorized {
		t.Fatalf("anonymous create %d", got.status)
	}
	if got := competitionCall(t, env.app(member), fiber.MethodPost, "/v1/events/"+ev.ID.String()+"/competitions", `{"name":"x"}`); got.status != fiber.StatusForbidden {
		t.Fatalf("member create %d", got.status)
	}
	if got := competitionCall(t, app, fiber.MethodPost, "/v1/events/"+uuid.NewString()+"/competitions", `{"name":"x"}`); got.status != fiber.StatusNotFound {
		t.Fatalf("create without an event %d", got.status)
	}
	if got := competitionCall(t, app, fiber.MethodPost, "/v1/events/"+ev.ID.String()+"/competitions", `{"name":" "}`); got.status != fiber.StatusBadRequest || got.body["code"] != "competition_invalid" || got.body["reason"] != "name_required" {
		t.Fatalf("empty name %d", got.status)
	}
	created := competitionCall(t, app, fiber.MethodPost, "/v1/events/"+ev.ID.String()+"/competitions", `{"name":"AGC Hafta 3"}`)
	if created.status != fiber.StatusCreated || created.body["status"] != "draft" || created.body["ownerTeam"] != "AGC" {
		t.Fatalf("create %d %s", created.status, created.raw)
	}
	id := created.body["id"].(string)
	base := "/v1/competitions/" + id

	added := competitionCall(t, app, fiber.MethodPost, base+"/entrants", `{"ticketIds":["`+guest.ID.String()+`"]}`)
	if added.status != fiber.StatusCreated || len(added.list) != 1 {
		t.Fatalf("add %d %s", added.status, added.raw)
	}
	entrant := added.list[0].(map[string]any)
	if entrant["displayName"] != "Ada Lovelace" {
		t.Fatalf("entrant %v", entrant)
	}
	if got := competitionCall(t, app, fiber.MethodPost, base+"/entrants", `{"ticketIds":["`+guest.ID.String()+`"]}`); got.status != fiber.StatusConflict || got.body["code"] != "ticket_taken" {
		t.Fatalf("again %d %s", got.status, got.raw)
	}
	entrantID := entrant["id"].(string)

	for bad, code := range map[string]string{
		`"points":"30"`:                      "invalid_points",
		`"points":1.2345`:                    "invalid_points",
		`"points":1e3`:                       "invalid_points",
		`"points":null`:                      "missing_field",
		`"points":1000000001`:                "invalid_points",
		`"points":30,"stageId":"not-a-uuid"`: "invalid_body",
		`"points":30,"stageId":"` + id + `"`: "unknown_stage",
	} {
		got := competitionCall(t, app, fiber.MethodPost, base+"/scores", `{"entrantId":"`+entrantID+`",`+bad+`}`)
		if got.status != fiber.StatusBadRequest || got.body["code"] != code {
			t.Errorf("%s: %d %s, want 400 %s", bad, got.status, got.raw, code)
		}
	}
	if got := competitionCall(t, app, fiber.MethodPost, base+"/scores", `{"entrantId":"`+uuid.NewString()+`","points":30}`); got.status != fiber.StatusBadRequest || got.body["code"] != "unknown_entrant" {
		t.Errorf("unknown entrant: %d %s", got.status, got.raw)
	}
	first := competitionCall(t, app, fiber.MethodPost, base+"/scores", `{"entrantId":"`+entrantID+`","points":30.5}`)
	if first.status != fiber.StatusCreated || first.body["points"] != 30.5 || first.body["source"] != "manual" {
		t.Fatalf("score %d %s", first.status, first.raw)
	}
	firstID := first.body["id"].(string)
	// Writing as if there were no score: 409 with the live one.
	got := competitionCall(t, app, fiber.MethodPost, base+"/scores", `{"entrantId":"`+entrantID+`","points":50}`)
	if current, _ := got.body["current"].(map[string]any); got.status != fiber.StatusConflict || got.body["code"] != "score_changed" || current["id"] != firstID {
		t.Fatalf("write over an unseen score %d %s", got.status, got.raw)
	}
	if got := competitionCall(t, app, fiber.MethodPost, base+"/scores", `{"entrantId":"`+entrantID+`","points":50,"replacesId":"`+firstID+`"}`); got.status != fiber.StatusBadRequest || got.body["code"] != "reason_required" {
		t.Fatalf("correction without reason %d %s", got.status, got.raw)
	}
	if got := competitionCall(t, app, fiber.MethodPost, base+"/scores", `{"entrantId":"`+entrantID+`","points":50,"replacesId":"`+firstID+`","reason":"Yanlış girildi"}`); got.status != fiber.StatusCreated || got.body["replacesId"] != firstID {
		t.Fatalf("correction %d %s", got.status, got.raw)
	}
	if got := competitionCall(t, app, fiber.MethodPost, base+"/close", ""); got.status != fiber.StatusOK || got.body["status"] != "closed" {
		t.Fatalf("close %d %s", got.status, got.raw)
	}
	if got := competitionCall(t, app, fiber.MethodPost, base+"/open", ""); got.status != fiber.StatusConflict || got.body["code"] != "competition_status" {
		t.Fatalf("open a closed one %d %s", got.status, got.raw)
	}
	board := competitionCall(t, app, fiber.MethodGet, base+"/leaderboard", "")
	rows, _ := board.body["rows"].([]any)
	if board.status != fiber.StatusOK || len(rows) != 1 {
		t.Fatalf("leaderboard %d %s", board.status, board.raw)
	}
	if row := rows[0].(map[string]any); row["rank"] != 1.0 || row["score"] != 50.0 || row["rawScore"] != 50.0 || row["displayName"] != "Ada Lovelace" || row["entryId"] == nil {
		t.Fatalf("row %v", row)
	}
	// A row without adjustments does not have the field: older clients see
	// the row they know.
	if _, ok := rows[0].(map[string]any)["adjustments"]; ok {
		t.Errorf("adjustments on a row without any: %s", board.raw)
	}
	for body, want := range map[string]struct {
		status       int
		code, reason string
	}{
		`{"entrantId":"` + entrantID + `","kind":"tiebreak","reason":"Ani ölüm"}`:               {fiber.StatusConflict, "not_tied", ""},
		`{"entrantId":"` + entrantID + `","kind":"hint","points":1,"reason":"x"}`:               {fiber.StatusBadRequest, "competition_invalid", "adjustment_kind_invalid"},
		`{"entrantId":"` + entrantID + `","kind":"bonus","points":-1,"reason":"x"}`:             {fiber.StatusBadRequest, "competition_invalid", "adjustment_points_invalid"},
		`{"entrantId":"` + entrantID + `","kind":"tiebreak","points":1,"reason":"x"}`:           {fiber.StatusBadRequest, "competition_invalid", "tiebreak_points"},
		`{"entrantId":"` + entrantID + `","kind":"penalty","points":"1","reason":"x"}`:          {fiber.StatusBadRequest, "invalid_points", ""},
		`{"entrantId":"` + entrantID + `","kind":"penalty","points":1}`:                         {fiber.StatusBadRequest, "reason_required", ""},
		`{"entrantId":"` + entrantID + `","kind":"bonus","points":1,"reason":"x","aheadOf":[]}`: {fiber.StatusBadRequest, "competition_invalid", "ahead_of_not_tiebreak"},
		`{"kind":"penalty","points":1,"reason":"x"}`:                                            {fiber.StatusBadRequest, "missing_field", ""},
		`{"entrantId":"` + uuid.NewString() + `","kind":"bonus","points":1,"reason":"x"}`:       {fiber.StatusBadRequest, "unknown_entrant", ""},
	} {
		got := competitionCall(t, app, fiber.MethodPost, base+"/adjustments", body)
		if reason, _ := got.body["reason"].(string); got.status != want.status || got.body["code"] != want.code || reason != want.reason {
			t.Errorf("adjust %s: %d %s", body, got.status, got.raw)
		}
	}
	const key = "3f0e8e0a-0f3c-4a52-9a0e-2f8f6a7f4f11"
	fine := `{"entrantId":"` + entrantID + `","kind":"penalty","points":7.5,"reason":"Geç teslim"}`
	penalty := competitionCallWithKey(t, app, base+"/adjustments", fine, key)
	if penalty.status != fiber.StatusCreated || penalty.body["points"] != 7.5 || penalty.body["kind"] != "penalty" {
		t.Fatalf("penalty %d %s", penalty.status, penalty.raw)
	}
	board = competitionCall(t, app, fiber.MethodGet, base+"/leaderboard", "")
	if row := board.body["rows"].([]any)[0].(map[string]any); row["score"] != 42.5 || row["rawScore"] != 50.0 || row["adjustments"] != -7.5 || row["tieReopened"] != false {
		t.Errorf("row after the penalty %v", row)
	}
	if got := competitionCallWithKey(t, app, base+"/adjustments", fine, " "+key+" "); got.status != fiber.StatusCreated || got.body["id"] != penalty.body["id"] {
		t.Errorf("the same request again %d %s", got.status, got.raw)
	}
	if got := competitionCallWithKey(t, app, base+"/adjustments", strings.Replace(fine, "7.5", "8", 1), key); got.status != fiber.StatusConflict || got.body["code"] != "idempotency_conflict" {
		t.Errorf("the key for another penalty %d %s", got.status, got.raw)
	}
	if got := competitionCallWithKey(t, app, base+"/adjustments", fine, strings.Repeat("k", 129)); got.status != fiber.StatusBadRequest || got.body["code"] != "request_key_too_long" {
		t.Errorf("too long a key %d %s", got.status, got.raw)
	}
	if got := competitionCall(t, app, fiber.MethodGet, base+"/adjustments", ""); len(got.list) != 1 || got.list[0].(map[string]any)["lapsed"] != false {
		t.Errorf("adjustments %s", got.raw)
	}
	undo := base + "/adjustments/" + penalty.body["id"].(string) + "/revoke"
	if got := competitionCall(t, app, fiber.MethodPost, undo, `{"reason":"İtiraz"}`); got.status != fiber.StatusOK || got.body["revokeReason"] != "İtiraz" {
		t.Errorf("revoke the penalty %d %s", got.status, got.raw)
	}
	if got := competitionCall(t, app, fiber.MethodPost, undo, `{"reason":"İtiraz"}`); got.status != fiber.StatusConflict || got.body["code"] != "competition_conflict" {
		t.Errorf("revoke the penalty twice %d %s", got.status, got.raw)
	}
	entries := competitionCall(t, app, fiber.MethodGet, base+"/entries", "")
	if entries.status != fiber.StatusOK || len(entries.list) != 2 {
		t.Fatalf("entries %d %s", entries.status, entries.raw)
	}
	live := entries.list[1].(map[string]any)["id"].(string)
	if got := competitionCall(t, app, fiber.MethodPost, base+"/entries/"+live+"/revoke", `{}`); got.status != fiber.StatusBadRequest || got.body["code"] != "reason_required" {
		t.Fatalf("revoke without reason %d %s", got.status, got.raw)
	}
	if got := competitionCall(t, app, fiber.MethodPost, base+"/entries/"+live+"/revoke", `{"reason":"Katılmadı"}`); got.status != fiber.StatusOK || got.body["revokeReason"] != "Katılmadı" {
		t.Fatalf("revoke %d %s", got.status, got.raw)
	}
	if got := competitionCall(t, app, fiber.MethodPost, base+"/entries/"+live+"/revoke", `{"reason":"tekrar"}`); got.status != fiber.StatusConflict || got.body["code"] != "competition_conflict" || got.body["title"] != "Conflict" {
		t.Fatalf("revoke twice %d %s", got.status, got.raw)
	}
	if got := competitionCall(t, env.app(member), fiber.MethodGet, base+"/leaderboard", ""); got.status != fiber.StatusForbidden {
		t.Fatalf("member leaderboard %d", got.status)
	}
	if got := competitionCall(t, app, fiber.MethodPatch, base, `{"description":"Haftalık AGC"}`); got.status != fiber.StatusOK || got.body["description"] != "Haftalık AGC" || got.body["name"] != "AGC Hafta 3" {
		t.Fatalf("patch %d %s", got.status, got.raw)
	}
	if got := competitionCall(t, app, fiber.MethodPost, base+"/cancel", `{}`); got.status != fiber.StatusBadRequest {
		t.Fatalf("cancel without reason %d %s", got.status, got.raw)
	}
	if got := competitionCall(t, app, fiber.MethodPost, base+"/archive", ""); got.status != fiber.StatusNoContent {
		t.Fatalf("archive %d %s", got.status, got.raw)
	}
	if got := competitionCall(t, app, fiber.MethodGet, base, ""); got.status != fiber.StatusNotFound {
		t.Fatalf("archived get %d", got.status)
	}
	if got := competitionCall(t, app, fiber.MethodGet, "/v1/events/"+ev.ID.String()+"/competitions?lifecycle=inactive", ""); got.status != fiber.StatusOK || len(got.list) != 1 {
		t.Fatalf("archived list %d %s", got.status, got.raw)
	}
	if got := competitionCall(t, app, fiber.MethodPost, base+"/restore", ""); got.status != fiber.StatusOK {
		t.Fatalf("restore %d %s", got.status, got.raw)
	}
	if got := competitionCall(t, app, fiber.MethodGet, "/v1/competitions/not-a-uuid", ""); got.status != fiber.StatusBadRequest {
		t.Fatalf("bad id %d", got.status)
	}
}

// A score of an Entrant the writer is in is 403 own_entrant; the candidates
// answer names without contact details, and checkedIn takes true or false.
func TestCompetitionHTTPOwnEntrantAndCandidates(t *testing.T) {
	t.Parallel()
	env := newCompetitionEnv()
	ev, err := env.events.Create(t.Context(), event.Event{Name: "AGC Hafta 4", Location: "YTÜ", OwnerTeam: "AGC"})
	if err != nil {
		t.Fatal(err)
	}
	leader := &authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/ARGE/ALGOLAB/AGC/LIDERLER"}}
	if _, _, err := env.users.Upsert(t.Context(), user.User{ID: leader.ID, Email: "lider@example.test", FirstName: "Lider"}); err != nil {
		t.Fatal(err)
	}
	own, err := env.tickets.Create(t.Context(), ticket.Ticket{EventID: ev.ID, TicketType: ticket.Registered, OwnerID: &leader.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.tickets.Create(t.Context(), ticket.Ticket{EventID: ev.ID, TicketType: ticket.Guest, GuestFirstName: "Ada", GuestLastName: "Lovelace", GuestEmail: "ada@example.test"}); err != nil {
		t.Fatal(err)
	}
	app := env.app(leader)
	created := competitionCall(t, app, fiber.MethodPost, "/v1/events/"+ev.ID.String()+"/competitions", `{"name":"AGC Hafta 4"}`)
	base := "/v1/competitions/" + created.body["id"].(string)
	added := competitionCall(t, app, fiber.MethodPost, base+"/entrants", `{"ticketIds":["`+own.ID.String()+`"]}`)
	if added.status != fiber.StatusCreated {
		t.Fatalf("add %d %s", added.status, added.raw)
	}
	entrantID := added.list[0].(map[string]any)["id"].(string)
	if got := competitionCall(t, app, fiber.MethodPost, base+"/scores", `{"entrantId":"`+entrantID+`","points":30}`); got.status != fiber.StatusForbidden || got.body["code"] != "own_entrant" {
		t.Errorf("own score %d %s", got.status, got.raw)
	}
	got := competitionCall(t, app, fiber.MethodGet, base+"/entrant-candidates?q=ada&checkedIn=false", "")
	if got.status != fiber.StatusOK || len(got.list) != 1 || strings.Contains(got.raw, "example.test") || strings.Contains(got.raw, "mail") {
		t.Errorf("candidates %d %s", got.status, got.raw)
	}
	if got := competitionCall(t, app, fiber.MethodGet, base+"/entrant-candidates?checkedIn=1", ""); got.status != fiber.StatusBadRequest {
		t.Errorf("checkedIn=1: %d", got.status)
	}
}

// The person's own list: the exact keys the mobile app reads
// (docs/mobile-competitions.md), and no score the organizers wrote.
func TestMyCompetitionsHTTP(t *testing.T) {
	e := newCompetitionEnv()
	start := time.Now().UTC().Add(time.Hour)
	ev, err := e.events.Create(t.Context(), event.Event{Name: "AGC Buluşması", Location: "YTÜ", OwnerTeam: "AGC", StartDate: &start})
	if err != nil {
		t.Fatal(err)
	}
	me := uuid.New()
	if _, _, err := e.users.Upsert(t.Context(), user.User{ID: me, Email: "ada@example.test", FirstName: "Ada"}); err != nil {
		t.Fatal(err)
	}
	tk, err := e.tickets.Create(t.Context(), ticket.Ticket{EventID: ev.ID, TicketType: ticket.Registered, OwnerID: &me})
	if err != nil {
		t.Fatal(err)
	}
	organizer := e.app(&authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/YK"}})
	created := competitionCall(t, organizer, "POST", "/v1/events/"+ev.ID.String()+"/competitions", `{"name":"AGC 7. Hafta"}`)
	one := "/v1/competitions/" + created.body["id"].(string)
	added := competitionCall(t, organizer, "POST", one+"/entrants", `{"ticketIds":["`+tk.ID.String()+`"]}`)
	entrantID := added.list[0].(map[string]any)["id"].(string)
	if got := competitionCall(t, organizer, "POST", one+"/open", ""); got.status != fiber.StatusOK {
		t.Fatalf("open %d %s", got.status, got.raw)
	}
	if got := competitionCall(t, organizer, "POST", one+"/scores", `{"entrantId":"`+entrantID+`","points":73291.5}`); got.status != fiber.StatusCreated || !testjson.HasNumber(t, []byte(got.raw), 73291.5) {
		t.Fatalf("score %d %s", got.status, got.raw)
	}

	mine := e.app(&authn.Identity{ID: me})
	got := competitionCall(t, mine, "GET", "/v1/competitions/me", "")
	if got.status != fiber.StatusOK || len(got.list) != 1 {
		t.Fatalf("mine %d %s", got.status, got.raw)
	}
	if testjson.HasNumber(t, []byte(got.raw), 73291.5) {
		t.Errorf("an unpublished score is in the answer: %s", got.raw)
	}
	row := got.list[0].(map[string]any)
	for path, want := range map[string][]string{
		"":            {"competition", "entrant", "event", "result"},
		"competition": {"id", "name", "status"},
		"event":       {"endDate", "id", "name", "startDate"},
		"entrant":     {"id", "kind", "teamName"},
	} {
		object := row
		if path != "" {
			object = row[path].(map[string]any)
		}
		if keys := slices.Sorted(maps.Keys(object)); !slices.Equal(keys, want) {
			t.Errorf("%q has keys %v, want %v", path, keys, want)
		}
	}
	if row["result"] != nil || row["entrant"].(map[string]any)["teamName"] != nil || row["event"].(map[string]any)["endDate"] != nil {
		t.Errorf("result, teamName and endDate are not null: %s", got.raw)
	}

	resp, err := mine.Test(httptest.NewRequest("GET", "/v1/competitions/me", nil))
	if err != nil || resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control %q %v", resp.Header.Get("Cache-Control"), err)
	}
	if got := competitionCall(t, e.app(&authn.Identity{ID: uuid.New()}), "GET", "/v1/competitions/me", ""); got.raw != "[]" {
		t.Errorf("somebody else's list %s, want []", got.raw)
	}
	for want, ident := range map[int]*authn.Identity{
		fiber.StatusUnauthorized: nil,
		fiber.StatusForbidden:    {ID: uuid.New(), ServiceAccount: true},
	} {
		if got := competitionCall(t, e.app(ident), "GET", "/v1/competitions/me", ""); got.status != want {
			t.Errorf("%+v: %d, want %d", ident, got.status, want)
		}
	}
}

// The bulk score write over HTTP: written in order, refused with every
// refused item and its code, repeated with a key; and the Entrants from
// attendance before it.
func TestCompetitionBulkScoresHTTP(t *testing.T) {
	t.Parallel()
	env := newCompetitionEnv()
	leader := weblabLeader()
	app := env.app(&leader)
	ev, err := env.events.Create(t.Context(), event.Event{Name: "Hafta 1", Location: "YTÜ", OwnerTeam: "WEBLAB"})
	if err != nil {
		t.Fatal(err)
	}
	owner := leader.ID
	if _, _, err := env.users.Upsert(t.Context(), user.User{ID: owner, Email: "lead@example.com", FirstName: "Lider"}); err != nil {
		t.Fatal(err)
	}
	for _, tk := range []ticket.Ticket{
		{EventID: ev.ID, TicketType: ticket.Guest, GuestFirstName: "Ada", GuestLastName: "Lovelace", GuestEmail: "ada@example.test"},
		{EventID: ev.ID, TicketType: ticket.Guest, GuestFirstName: "Alan", GuestLastName: "Turing", GuestEmail: "alan@example.test"},
		{EventID: ev.ID, TicketType: ticket.Registered, OwnerID: &owner},
	} {
		if _, err := env.tickets.Create(t.Context(), tk); err != nil {
			t.Fatal(err)
		}
	}
	created := competitionCall(t, app, fiber.MethodPost, "/v1/events/"+ev.ID.String()+"/competitions", `{"name":"Hafta 1"}`)
	base := "/v1/competitions/" + created.body["id"].(string)

	if got := competitionCall(t, app, fiber.MethodPost, base+"/entrants/from-attendance", `{"scope":"checked_in"}`); got.status != fiber.StatusOK || !strings.Contains(got.raw, `"added":[]`) || got.body["skipped"] != 0.0 {
		t.Fatalf("nobody came %d %s", got.status, got.raw)
	}
	all := competitionCall(t, app, fiber.MethodPost, base+"/entrants/from-attendance", `{"scope":"all"}`)
	added, _ := all.body["added"].([]any)
	if all.status != fiber.StatusOK || len(added) != 3 || strings.Contains(all.raw, "example.test") {
		t.Fatalf("from attendance %d %s", all.status, all.raw)
	}
	ids := map[string]string{}
	for _, e := range added {
		e := e.(map[string]any)
		kind := e["members"].([]any)[0].(map[string]any)["ticketType"].(string)
		if kind == string(ticket.Guest) {
			kind = e["displayName"].(string)
		}
		ids[kind] = e["id"].(string)
	}
	ada, alan, own := ids["Ada Lovelace"], ids["Alan Turing"], ids[string(ticket.Registered)]
	item := func(entrant, points, more string) string {
		return `{"entrantId":"` + entrant + `","points":` + points + more + `}`
	}
	bulk := func(items ...string) string {
		return `{"items":[` + strings.Join(items, ",") + `],"reason":"Yeniden okundu"}`
	}
	send := func(key string, items ...string) competitionAnswer {
		t.Helper()
		return competitionCallWithKey(t, app, base+"/scores/bulk", bulk(items...), key)
	}

	first := send("tek", item(alan, "20", ""), item(ada, "30.5", ""))
	if first.status != fiber.StatusCreated || len(first.list) != 2 {
		t.Fatalf("bulk %d %s", first.status, first.raw)
	}
	row := first.list[1].(map[string]any)
	if row["entrantId"] != ada || row["points"] != 30.5 || row["basis"] != "leader" || strings.Contains(strings.ToLower(first.raw), "hash") {
		t.Errorf("row %v", row)
	}
	live := row["id"].(string)
	if got := send("tek", item(alan, "20", ""), item(ada, "30.5", "")); got.status != fiber.StatusCreated || got.raw != first.raw {
		t.Errorf("again %d %s", got.status, got.raw)
	}
	if got := send("tek", item(ada, "30.5", "")); got.status != fiber.StatusConflict || got.body["code"] != "idempotency_conflict" {
		t.Errorf("the key for other scores %d %s", got.status, got.raw)
	}
	if got := send(strings.Repeat("k", 129), item(ada, "1", "")); got.status != fiber.StatusBadRequest || got.body["code"] != "request_key_too_long" {
		t.Errorf("too long a key %d %s", got.status, got.raw)
	}

	replaces := `,"replacesId":"` + live + `"`
	stranger := uuid.NewString()
	for _, tc := range []struct {
		name   string
		body   string
		status int
		code   string
		errors []string
	}{
		{"unseen", bulk(item(ada, "31", replaces), item(alan, "21", "")), fiber.StatusConflict, "score_changed", []string{"1 score_changed"}},
		{"400 before 409", bulk(item(alan, "21", ""), item(stranger, "1", ""), item(ada, "31", replaces), item(ada, "31", "")), fiber.StatusBadRequest, "unknown_entrant",
			[]string{"0 score_changed", "1 unknown_entrant", "3 duplicate_entrant"}},
		{"403 first", bulk(item(alan, "21", ""), item(stranger, "1", ""), item(own, "5", "")), fiber.StatusForbidden, "own_entrant",
			[]string{"0 score_changed", "1 unknown_entrant", "2 own_entrant"}},
		{"reason", `{"items":[` + item(ada, "31", replaces) + `]}`, fiber.StatusBadRequest, "reason_required", []string{"0 reason_required"}},
		{"points", bulk(item(ada, "31", replaces), item(alan, `"21"`, ""), `{"entrantId":"`+alan+`"}`, `{"points":3}`, item(alan, "1.2345", "")), fiber.StatusBadRequest, "invalid_points",
			[]string{"1 invalid_points", "2 missing_field", "3 missing_field", "4 invalid_points"}},
	} {
		got := competitionCall(t, app, fiber.MethodPost, base+"/scores/bulk", tc.body)
		var errs []string
		list, _ := got.body["errors"].([]any)
		for _, e := range list {
			e := e.(map[string]any)
			errs = append(errs, fmt.Sprintf("%v %v", e["index"], e["code"]))
			current, has := e["current"].(map[string]any)
			if changed := e["code"] == "score_changed"; changed != has || changed && current["points"] != 20.0 {
				t.Errorf("%s: current of %v", tc.name, e)
			}
		}
		if got.status != tc.status || got.body["code"] != tc.code || !slices.Equal(errs, tc.errors) {
			t.Errorf("%s: %d %s", tc.name, got.status, got.raw)
		}
	}
	if got := competitionCall(t, app, fiber.MethodGet, base+"/entries", ""); len(got.list) != 2 {
		t.Errorf("a refused request wrote: %s", got.raw)
	}

	many := make([]string, 501)
	for i := range many {
		many[i] = item(uuid.NewString(), "null", "")
	}
	if got := send("", many...); got.status != fiber.StatusBadRequest || got.body["reason"] != "too_many_scores" {
		t.Errorf("501 scores %d %s", got.status, got.raw)
	}
	if got := send(""); got.status != fiber.StatusBadRequest || got.body["reason"] != "score_list_empty" {
		t.Errorf("no scores %d %s", got.status, got.raw)
	}
	member := weblabLeader()
	member.Groups = []string{"/UYELER/ARGE/WEBLAB"}
	for path, body := range map[string]string{"/scores/bulk": bulk(item(ada, "1", "")), "/entrants/from-attendance": `{"scope":"all"}`} {
		if got := competitionCall(t, env.app(&member), fiber.MethodPost, base+path, body); got.status != fiber.StatusForbidden {
			t.Errorf("a member: %s %d %s", path, got.status, got.raw)
		}
	}
}

func TestCompetitionCopyHTTP(t *testing.T) {
	t.Parallel()
	env := newCompetitionEnv()
	leader := &authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/ARGE/ALGOLAB/AGC/LIDERLER"}}
	app := env.app(leader)
	created := func(name string) event.Event {
		ev, err := env.events.Create(t.Context(), event.Event{Name: name, Location: "YTÜ", OwnerTeam: "AGC"})
		if err != nil {
			t.Fatal(err)
		}
		return ev
	}
	from, target, cancelled := created("Hafta 1"), created("Hafta 2"), created("İptal")
	if ok, err := env.events.Cancel(t.Context(), cancelled.ID, nil, "", false); err != nil || !ok {
		t.Fatalf("cancel: %v %v", ok, err)
	}
	if got := competitionCall(t, app, fiber.MethodPost, "/v1/events/"+cancelled.ID.String()+"/competitions", `{"name":"x"}`); got.status != fiber.StatusConflict || got.body["code"] != "event_cancelled" {
		t.Errorf("create in a cancelled Event: %d %s", got.status, got.raw)
	}
	source := competitionCall(t, app, fiber.MethodPost, "/v1/events/"+from.ID.String()+"/competitions", `{"name":"AGC"}`).body["id"].(string)
	path := func(ev event.Event) string { return "/v1/events/" + ev.ID.String() + "/competitions/copy" }
	body := func(id, source string) string { return `{"id":"` + id + `","sourceCompetitionId":"` + source + `"}` }
	id := uuid.NewString()
	for _, tc := range []struct {
		name   string
		app    *fiber.App
		event  event.Event
		body   string
		status int
		code   any
	}{
		{"new", app, target, body(id, source), fiber.StatusCreated, nil},
		{"again", app, target, body(id, source), fiber.StatusOK, nil},
		{"id taken", app, target, body(source, source), fiber.StatusConflict, "competition_conflict"},
		{"cancelled Event", app, cancelled, body(uuid.NewString(), source), fiber.StatusConflict, "event_cancelled"},
		{"no source", app, target, body(uuid.NewString(), uuid.NewString()), fiber.StatusNotFound, "not_found"},
		{"blank name", app, target, `{"id":"` + uuid.NewString() + `","sourceCompetitionId":"` + source + `","name":" "}`, fiber.StatusBadRequest, "competition_invalid"},
		{"no right", env.app(&authn.Identity{ID: uuid.New()}), target, body(uuid.NewString(), source), fiber.StatusForbidden, "forbidden"},
		{"anonymous", env.app(nil), target, body(uuid.NewString(), source), fiber.StatusUnauthorized, "unauthorized"},
	} {
		got := competitionCall(t, tc.app, fiber.MethodPost, path(tc.event), tc.body)
		if got.status != tc.status || got.body["code"] != tc.code {
			t.Errorf("%s: %d %s", tc.name, got.status, got.raw)
		}
		if tc.code == nil && (got.body["id"] != id || got.body["name"] != "AGC" || got.body["status"] != "draft") {
			t.Errorf("%s: %s", tc.name, got.raw)
		}
	}
}
