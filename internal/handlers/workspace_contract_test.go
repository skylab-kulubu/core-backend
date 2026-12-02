package handlers

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// The two check-in refusals sky-app reads beyond the code
// (docs/sky-app-team-workspace.md): ambiguous carries the meetings to
// choose from, which the API reaches only by a one-in-a-million code
// collision, and rate_limited the whole seconds to wait, rounded up, in
// the body and in Retry-After.
func TestWorkspaceCheckInRefusalContract(t *testing.T) {
	t.Parallel()
	starts := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
	option := workspace.CheckInMeeting{
		ID: uuid.New(), Title: "Haftalık toplantı", StartsAt: starts, EndsAt: starts.Add(90 * time.Minute),
		Team: workspace.TeamRef{ID: uuid.NewString(), Code: "AIRLAB", Path: "/UYELER/ARGE/AIRLAB", DisplayName: identity.LocalizedText{TR: "AIR LAB"}},
	}
	app := fiber.New()
	app.Post("/ambiguous", func(c fiber.Ctx) error {
		return workspaceError(c, &workspace.AmbiguousError{Options: []workspace.CheckInMeeting{option, option}})
	})
	app.Post("/limited", func(c fiber.Ctx) error {
		return workspaceError(c, &workspace.RateLimitError{RetryAfter: 90*time.Second + 200*time.Millisecond})
	})
	call := func(path string) (int, string, string, map[string]any) {
		t.Helper()
		resp, err := app.Test(httptest.NewRequest(fiber.MethodPost, path, strings.NewReader(`{"code":"482913"}`)), fiber.TestConfig{Timeout: 0})
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		body := map[string]any{}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		return resp.StatusCode, resp.Header.Get(fiber.HeaderContentType), resp.Header.Get(fiber.HeaderRetryAfter), body
	}

	status, contentType, _, body := call("/ambiguous")
	if status != fiber.StatusConflict || body["code"] != workspace.CodeAmbiguous || !strings.HasPrefix(contentType, "application/problem+json") {
		t.Fatalf("ambiguous: %d %s %v", status, contentType, body)
	}
	options, ok := body["options"].([]any)
	if !ok || len(options) != 2 {
		t.Fatalf("ambiguous options %v", body["options"])
	}
	first, _ := options[0].(map[string]any)
	team, _ := first["team"].(map[string]any)
	for name, value := range map[string]any{
		"id": option.ID.String(), "title": option.Title, "startsAt": "2026-12-01T15:00:00Z", "endsAt": "2026-12-01T16:30:00Z",
	} {
		if first[name] != value {
			t.Errorf("ambiguous option %s: %v, want %v", name, first[name], value)
		}
	}
	for name, value := range map[string]any{"id": option.Team.ID, "code": "AIRLAB", "path": "/UYELER/ARGE/AIRLAB"} {
		if team[name] != value {
			t.Errorf("ambiguous option team %s: %v, want %v", name, team[name], value)
		}
	}
	if name, _ := team["displayName"].(map[string]any); name["tr"] != "AIR LAB" {
		t.Errorf("ambiguous option team displayName %v", team["displayName"])
	}

	status, _, retryAfter, body := call("/limited")
	if status != fiber.StatusTooManyRequests || body["code"] != workspace.CodeRateLimited || body["retryAfterSeconds"] != 91.0 || retryAfter != "91" {
		t.Fatalf("rate limited: %d Retry-After %q %v", status, retryAfter, body)
	}
}
