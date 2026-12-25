package httpx_test

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// An import, and its revert, change the live table and its ETag; the frozen
// table keeps both.
func TestPublicLeaderboardAndImports(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	events, tickets, users := event.NewMemoryStore(), ticket.NewMemoryStore(), user.NewMemoryStore()
	deps.Events = event.NewService(events, deps.Authz)
	store := competition.NewMemoryStore(events, tickets, users)
	deps.PublicCompetitions = competition.NewPublic(store, time.Nanosecond, competition.WithLiveTTL(time.Nanosecond))
	deps.Competitions = competition.NewService(deps.PublicCompetitions.Watch(store), events, deps.Authz)
	app := httpx.New(deps)
	yk := groupToken(t, keys, uuid.NewString(), "/UYELER/YK")
	const get, post, patch = fiber.MethodGet, fiber.MethodPost, fiber.MethodPatch
	call := func(method, path, body string, status int) {
		t.Helper()
		got := sendJSON(t, app, yk, method, path, body)
		if got.status != status {
			t.Fatalf("%s %s: %d %v", method, path, got.status, got.body)
		}
	}
	eventID := competitionsSampleEvent(t, app, yk)
	var created struct {
		ID, Slug string
		Stages   []struct{ ID string }
	}
	if err := json.Unmarshal(competitionsSampleStatus(t, post, "/events/{eventId}/competitions",
		competitionsSampleCall(t, app, yk, post, "/v1/events/"+eventID+"/competitions", `{"name":"CTF"}`), fiber.StatusCreated), &created); err != nil {
		t.Fatal(err)
	}
	comp := "/v1/competitions/" + created.ID
	stage := comp + "/stages/" + created.Stages[0].ID
	guest, err := tickets.Create(t.Context(), ticket.Ticket{EventID: uuid.MustParse(eventID), TicketType: ticket.Guest, GuestFirstName: "Ada", GuestLastName: "Lovelace", GuestEmail: "ada@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	competitionsSampleStatus(t, post, "/competitions/{id}/entrants", competitionsSampleCall(t, app, yk, post, comp+"/entrants", `{"ticketIds":["`+guest.ID.String()+`"]}`), fiber.StatusCreated)
	call(post, comp+"/start", "", fiber.StatusOK)
	call(patch, stage, `{"visibility":"live","reason":"Salon"}`, fiber.StatusOK)

	upload := func(path string, fields map[string]string, status int) []byte {
		t.Helper()
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		for name, value := range fields {
			if err := form.WriteField(name, value); err != nil {
				t.Fatal(err)
			}
		}
		part, err := form.CreateFormFile("file", "sonuc.csv")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write([]byte("ad;puan;zaman\nAda Lovelace;120,5;2026-12-01 13:30\n")); err != nil {
			t.Fatal(err)
		}
		if err := form.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(post, comp+strings.TrimPrefix(path, "/competitions/{id}"), &body)
		req.Header.Set(fiber.HeaderContentType, form.FormDataContentType())
		req.Header.Set(fiber.HeaderAuthorization, "Bearer "+yk)
		resp, err := app.Test(req, slowRequest)
		if err != nil {
			t.Fatal(err)
		}
		return competitionsSampleStatus(t, post, path, resp, status)
	}
	imported := func() string {
		t.Helper()
		const path = "/competitions/{id}/imports"
		basedOn := competitionsSampleField(t, upload(path+"/preview", map[string]string{"format": "csv"}, fiber.StatusOK), "basedOn")
		return competitionsSampleField(t, upload(path, map[string]string{"format": "csv", "basedOn": basedOn}, fiber.StatusCreated), "id")
	}
	revert := func(importID string) {
		t.Helper()
		call(post, comp+"/imports/"+importID+"/revert", `{"reason":"Yanlış dosya"}`, fiber.StatusOK)
	}
	// table reads it with the ETag of an earlier answer.
	table := func(etag string) (int, string, string) {
		t.Helper()
		req := httptest.NewRequest(get, "/v1/public/competitions/"+created.Slug+"/leaderboard", nil)
		if etag != "" {
			req.Header.Set(fiber.HeaderIfNoneMatch, etag)
		}
		resp, err := app.Test(req, slowRequest)
		if err != nil {
			t.Fatal(err)
		}
		var body bytes.Buffer
		if _, err := body.ReadFrom(resp.Body); err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, body.String(), resp.Header.Get(fiber.HeaderETag)
	}

	_, empty, before := table("")
	if !strings.Contains(empty, `"rows":[]`) || before == "" {
		t.Fatalf("before the import %s, ETag %q", empty, before)
	}
	first := imported()
	status, body, after := table(before)
	if status != fiber.StatusOK || !strings.Contains(body, `"score":120.5`) || after == before {
		t.Errorf("imported: %d %s, ETag %q then %q", status, body, before, after)
	}
	revert(first)
	if status, body, etag := table(after); status != fiber.StatusOK || body != empty || etag != before {
		t.Errorf("taken back: %d %s, ETag %q, want %q", status, body, etag, before)
	}

	second := imported()
	time.Sleep(5 * time.Millisecond)
	freeze := time.Now().UTC().Format(time.RFC3339Nano)
	time.Sleep(5 * time.Millisecond)
	call(patch, stage, `{"visibility":"frozen","freezeAt":"`+freeze+`","reason":"Final"}`, fiber.StatusOK)
	_, frozen, etag := table("")
	if !strings.Contains(frozen, `"score":120.5`) || strings.Contains(frozen, second) {
		t.Errorf("frozen %s", frozen)
	}
	revert(second)
	if status, _, _ := table(etag); status != fiber.StatusNotModified {
		t.Errorf("frozen, its import taken back: %d", status)
	}
	imported()
	if status, _, _ := table(etag); status != fiber.StatusNotModified {
		t.Errorf("frozen, imported again: %d", status)
	}
}
