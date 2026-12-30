package handlers

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/membershipterm"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/shorturl"
	"github.com/skylab-kulubu/core-backend/internal/skypass"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The short link, Season, SkyPass, Media and membership term routes say why
// they refuse a request (docs/problem-codes.md).
func TestRemainingRefusalsCarryTheirCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer func(fiber.Ctx, error) error
		err    error
		status int
		code   string
		reason any
	}{
		{"alias taken", urlError, shorturl.ErrConflict, 409, "slug_taken", nil},
		{"form's own link", urlError, shorturl.ErrManaged, 409, "managed", nil},
		{"alias reserved", urlError, &shorturl.InvalidError{Reason: shorturl.ReasonAliasReserved}, 400, "short_url_invalid", "alias_reserved"},
		{"link without a reason", urlError, shorturl.ErrInvalid, 400, "short_url_invalid", nil},
		{"click by a blocked account", urlError, user.ErrAccountBlocked, 401, "account_blocked", nil},
		{"click not attributable", urlError, errURLAttributionUnavailable, 503, "attribution_unavailable", nil},
		{"season", seasonError, &season.InvalidError{Reason: season.ReasonActiveNull}, 400, "season_invalid", "active_null"},
		{"season's event", seasonError, event.ErrInvalid, 400, "season_invalid", nil},
		{"pass", skypassError, skypass.ErrInvalid, 400, "skypass_invalid", nil},
		{"Apple Wallet pass revoked", skypassError, skypass.ErrApplePassRevoked, 410, "skypass_apple_pass_revoked", nil},
		{"card of another person", skypassError, skypass.ErrConflict, 409, "skypass_conflict", nil},
		{"media", mediaError, media.ErrInvalid, 400, "media_invalid", nil},
		{"media removed for good", mediaError, media.ErrPurged, 410, "media_purged", nil},
		{"media being removed", mediaError, media.ErrPurgeInProgress, 409, "media_purge_in_progress", nil},
		{"term's end", termError, membershipterm.ErrEndsAtInvalid, 400, "ends_at_invalid", nil},
		{"term", termError, membershipterm.ErrInvalid, 400, "term_invalid", nil},
		{"event without a reason", eventError, event.ErrInvalid, 400, "event_invalid", nil},
		{"event changed meanwhile", eventError, event.ErrChanged, 409, "event_changed", nil},
		{"ticket without a reason", ticketError, ticket.ErrInvalid, 400, "ticket_request_invalid", nil},
		{"certificate without a reason", certError, certificate.ErrInvalid, 400, "certificate_invalid", nil},
	} {
		app := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
		app.Get("/", func(c fiber.Ctx) error { return tc.answer(c, fmt.Errorf("x: %w", tc.err)) })
		got := callCoded(t, app, fiber.MethodGet, "/", "")
		wantCode(t, tc.name, got, tc.status, tc.code)
		if got.body["reason"] != tc.reason {
			t.Errorf("%s: reason %v, want %v", tc.name, got.body["reason"], tc.reason)
		}
	}
}

func TestShortLinkRequestsSayWhatToFix(t *testing.T) {
	t.Parallel()
	app := urlApp(t, authn.Identity{ID: uuid.New(), Groups: []string{"/ADMIN"}})
	taken := `{"url":"https://example.com","alias":"gecekodu"}`
	if got := callCoded(t, app, fiber.MethodPost, "/v1/urls", taken); got.status != fiber.StatusCreated {
		t.Fatalf("create: %d %s", got.status, got.raw)
	}
	id := "/v1/urls/" + uuid.NewString()
	for _, tc := range []struct {
		method, path, body string
		status             int
		code, key, value   string
	}{
		{"POST", "/v1/urls", `{`, 400, "invalid_body", "", ""},
		{"POST", "/v1/urls", taken, 409, "slug_taken", "", ""},
		{"POST", "/v1/urls", `{"alias":"bos"}`, 400, "short_url_invalid", "reason", "url_required"},
		{"POST", "/v1/urls", `{"url":"etkinlik formu"}`, 400, "short_url_invalid", "reason", "url_invalid"},
		{"POST", "/v1/urls", `{"url":"https://example.com","alias":"api"}`, 400, "short_url_invalid", "reason", "alias_reserved"},
		{"POST", "/v1/urls", `{"url":"https://example.com","alias":"a b"}`, 400, "short_url_invalid", "reason", "alias_invalid"},
		{"PATCH", "/v1/urls/bad", `{}`, 400, "invalid_id", "param", "id"},
		{"GET", "/v1/urls?lifecycle=x", ``, 400, "invalid_query", "param", "lifecycle"},
		{"GET", id + "/stats?days=x", ``, 400, "invalid_query", "param", "days"},
	} {
		name := tc.method + " " + tc.path + " " + tc.body
		got := callCoded(t, app, tc.method, tc.path, tc.body)
		wantCode(t, name, got, tc.status, tc.code)
		if tc.key != "" && got.body[tc.key] != tc.value {
			t.Errorf("%s: %s = %v, want %s", name, tc.key, got.body[tc.key], tc.value)
		}
	}
}

func TestScheduleRequestsSayWhatToFix(t *testing.T) {
	t.Parallel()
	app := scheduleApp(t, authn.Identity{ID: uuid.New(), Groups: []string{"/ADMIN"}}, event.NewMemoryStore(), season.NewMemoryStore())
	day := uuid.NewString()
	for _, tc := range []struct{ method, path, body, code, key, value string }{
		{"POST", "/v1/seasons", `{}`, "season_invalid", "reason", "name_required"},
		{"POST", "/v1/seasons", `{`, "invalid_body", "", ""},
		{"GET", "/v1/seasons?lifecycle=x", ``, "invalid_query", "param", "lifecycle"},
		{"POST", "/v1/seasons/" + day + "/events/bad", ``, "invalid_id", "param", "eventId"},
		{"POST", "/v1/events", `{"name":"Gecekodu","location":"YTÜ","ownerTeam":"WEBLAB","startDate":"2027-03-14T19:00:00Z","endDate":"2027-03-14T18:00:00Z"}`, "event_dates_invalid", "", ""},
		{"POST", "/v1/event-days", `{}`, "field_required", "field", "eventId"},
		{"GET", "/v1/event-days/bad", ``, "invalid_id", "param", "id"},
		{"GET", "/v1/event-days/" + day + "/current-session?at=now", ``, "invalid_query", "param", "at"},
		{"POST", "/v1/sessions", `{}`, "field_required", "field", "eventDayId"},
		{"POST", "/v1/sessions", `{"eventDayId":"` + day + `"}`, "field_required", "field", "title"},
		{"POST", "/v1/sessions", `{"eventDayId":"` + day + `","title":"Açılış"}`, "field_required", "field", "speakerName"},
		{"POST", "/v1/sessions", `{"eventDayId":"` + day + `","title":"Açılış","speakerName":"Ada"}`, "field_required", "field", "sessionType"},
		{"POST", "/v1/sessions", `{"eventDayId":"` + day + `","title":"Açılış","speakerName":"Ada","sessionType":"TALK","startTime":"2027-03-14T19:00:00Z","endTime":"2027-03-14T18:00:00Z"}`, "session_times_invalid", "", ""},
	} {
		name := tc.method + " " + tc.path + " " + tc.body
		got := callCoded(t, app, tc.method, tc.path, tc.body)
		wantCode(t, name, got, fiber.StatusBadRequest, tc.code)
		if tc.key != "" && got.body[tc.key] != tc.value {
			t.Errorf("%s: %s = %v, want %s", name, tc.key, got.body[tc.key], tc.value)
		}
	}
}

func TestSkyPassAndMediaRequestsSayWhatToFix(t *testing.T) {
	t.Parallel()
	admin := authn.Identity{ID: uuid.New(), Groups: []string{"/ADMIN"}}
	pass := skypassApp(t, admin, nil, nil)
	files := mediaApp(t, admin, media.NewMemoryStore(), media.NewMemoryBlob())
	wantCode(t, "verify body", callCoded(t, pass, "POST", "/v1/skypass/verify", `{`), 400, "invalid_body")
	wantCode(t, "verify token", callCoded(t, pass, "POST", "/v1/skypass/verify", `{"token":"x"}`), 400, "skypass_invalid")
	wantCode(t, "card uid", callCoded(t, pass, "POST", "/v1/skypass/card-bind", `{"uid":"zz"}`), 400, "skypass_invalid")
	wantCode(t, "upload without a file", callCoded(t, files, "POST", "/v1/media", `{}`), 400, "file_required")
	got := callCoded(t, files, "GET", "/v1/media/bad", "")
	wantCode(t, "media id", got, 400, "invalid_id")
	if got.body["param"] != "id" {
		t.Errorf("param = %v", got.body["param"])
	}
}

func TestManagementTermRequestsSayWhatToFix(t *testing.T) {
	t.Parallel()
	app := termsApp(&termsFake{})
	base := "/v1/management-memberships"
	term := base + "/" + uuid.NewString()
	for _, tc := range []struct{ method, path, body, code, key, value string }{
		{"GET", base + "?season=x", ``, "invalid_query", "param", "season"},
		{"GET", base + "?role=admin", ``, "invalid_query", "param", "role"},
		{"GET", base + "?status=gone", ``, "invalid_query", "param", "status"},
		{"POST", term + "/extend", `{`, "invalid_body", "", ""},
		{"POST", term + "/extend", `{"endsAt":"30.09.2027"}`, "ends_at_invalid", "", ""},
		{"POST", term + "/handover", `{"mode":"immediate"}`, "field_required", "field", "userId"},
		{"POST", term + "/handover", `{"userId":"` + uuid.NewString() + `","mode":"immediate","endsAt":"x"}`, "ends_at_invalid", "", ""},
	} {
		got := callCoded(t, app, tc.method, tc.path, tc.body)
		wantCode(t, tc.method+" "+tc.path+" "+tc.body, got, fiber.StatusBadRequest, tc.code)
		if tc.key != "" && got.body[tc.key] != tc.value {
			t.Errorf("%s: %s = %v, want %s", tc.path, tc.key, got.body[tc.key], tc.value)
		}
	}
}

// A 500 is coded internal_error, and the log says what failed: for a problem
// report the error's type only, whose text may quote the report. Not
// parallel: it captures the process-wide logger.
func TestUnexpectedErrorsAreCodedAndLogged(t *testing.T) {
	var captured bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&captured)
	defer log.SetOutput(previous)

	failure := fmt.Errorf("list: %w", errors.New("private words"))
	for _, tc := range []struct {
		name   string
		answer func(fiber.Ctx) error
		logged string
	}{
		{"problem reports", func(c fiber.Ctx) error { return problemReportError(c, failure) }, "problem reports: unexpected error of type *errors.errorString"},
		{"door scan without Tickets", func(c fiber.Ctx) error {
			c.Locals(authn.LocalsIdentity, authn.Identity{ID: uuid.New()})
			az := authz.NewAuthorizer(authz.DefaultPolicy())
			return NewSkyPassHandler(skypass.NewService(user.NewMemoryStore(), az, nil), nil).CheckInSession(c)
		}, "no Ticket service"},
	} {
		captured.Reset()
		app := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
		app.Post("/:sessionId", tc.answer)
		got := callCoded(t, app, fiber.MethodPost, "/"+uuid.NewString(), `{}`)
		wantCode(t, tc.name, got, fiber.StatusInternalServerError, "internal_error")
		if line := captured.String(); !strings.Contains(line, tc.logged) || strings.Contains(line+got.raw, "private words") {
			t.Errorf("%s: log %q body %s", tc.name, line, got.raw)
		}
	}
}

// The Event routes name the path id, filter or field they refuse; the
// answers' status is what it was.
func TestEventRequestsSayWhatToFix(t *testing.T) {
	t.Parallel()
	app := eventApp(t, yk(), event.NewMemoryStore())
	id := "/v1/events/" + uuid.NewString()
	poster := id + "/videos/" + uuid.NewString() + "/poster"
	for _, tc := range []struct{ method, path, body, code, key, value string }{
		{"GET", "/v1/events/bad", ``, "invalid_id", "param", "id"},
		{"DELETE", "/v1/events/bad", ``, "invalid_id", "param", "id"},
		{"POST", "/v1/events/bad/restore", ``, "invalid_id", "param", "id"},
		{"POST", "/v1/events/bad/publish", ``, "invalid_id", "param", "id"},
		{"POST", id + "/publish", `{`, "invalid_body", "", ""},
		{"GET", "/v1/events?lifecycle=x", ``, "invalid_query", "param", "lifecycle"},
		{"GET", "/v1/events?drafts=x", ``, "invalid_query", "param", "drafts"},
		{"PUT", "/v1/events/bad/videos/" + uuid.NewString() + "/poster", `{}`, "invalid_id", "param", "id"},
		{"PUT", id + "/videos/bad/poster", `{}`, "invalid_id", "param", "mediaId"},
		{"PUT", poster, `{"posterId":"kapak"}`, "invalid_body", "", ""},
		{"PUT", poster, `{}`, "field_required", "field", "posterId"},
	} {
		name := tc.method + " " + tc.path + " " + tc.body
		got := callCoded(t, app, tc.method, tc.path, tc.body)
		wantCode(t, name, got, fiber.StatusBadRequest, tc.code)
		if tc.key != "" && got.body[tc.key] != tc.value {
			t.Errorf("%s: %s = %v, want %s", name, tc.key, got.body[tc.key], tc.value)
		}
	}
}
