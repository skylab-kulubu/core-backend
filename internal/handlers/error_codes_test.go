package handlers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/accessgate"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/middlewares"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// Every answer the error handler and the middlewares before a route give
// carries a code (docs/problem-codes.md, "Any route" and "The caller"), with
// the status and the WWW-Authenticate each had before.

func TestErrorHandlerCodesEveryBranch(t *testing.T) {
	t.Parallel()
	app := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
	answers := map[string]error{
		"/user-conflict": fmt.Errorf("sky number: %w", user.ErrConflict),
		"/too-large":     fiber.ErrRequestEntityTooLarge,
		"/headers":       fiber.ErrRequestHeaderFieldsTooLarge,
		"/malformed":     fiber.ErrBadRequest,
		"/limited":       fiber.ErrTooManyRequests,
		"/forbidden":     fiber.ErrForbidden,
		"/unauthorized":  fiber.ErrUnauthorized,
		"/hidden":        fiber.ErrNotFound,
		"/unavailable":   fiber.ErrServiceUnavailable,
		"/teapot":        fiber.ErrTeapot,
		"/unknown":       errors.New("pq: relation \"users\" does not exist"),
		"/own-500":       fiber.NewError(fiber.StatusInternalServerError, "dial tcp 10.0.0.7:5432"),
		"/own-502":       fiber.NewError(fiber.StatusBadGateway, "dial tcp 10.0.0.7:5432"),
	}
	for path, err := range answers {
		app.Get(path, func(fiber.Ctx) error { return err })
	}
	for _, tc := range []struct {
		method, path string
		status       int
		title, code  string
		headers      []string
	}{
		{fiber.MethodGet, "/nowhere", 404, "Not Found", "route_not_found", nil},
		{fiber.MethodPost, "/hidden", 405, "Method Not Allowed", "method_not_allowed", nil},
		{fiber.MethodGet, "/hidden", 404, "Not Found", "not_found", nil},
		{fiber.MethodGet, "/user-conflict", 409, "Conflict", "user_conflict", nil},
		{fiber.MethodGet, "/too-large", 413, "Request Entity Too Large", "body_too_large", nil},
		{fiber.MethodGet, "/headers", 431, "Request Header Fields Too Large", "headers_too_large", nil},
		{fiber.MethodGet, "/malformed", 400, "Bad Request", "request_malformed", nil},
		{fiber.MethodGet, "/limited", 429, "Too Many Requests", "rate_limited", nil},
		{fiber.MethodGet, "/forbidden", 403, "Forbidden", "forbidden", nil},
		{fiber.MethodGet, "/unauthorized", 401, "Unauthorized", "token_missing", nil},
		{fiber.MethodGet, "/unauthorized", 401, "Unauthorized", "unauthorized", []string{"Authorization", "Bearer x"}},
		{fiber.MethodGet, "/unavailable", 503, "Service Unavailable", "service_unavailable", nil},
		{fiber.MethodGet, "/unknown", 500, "Internal Server Error", "internal_error", nil},
		{fiber.MethodGet, "/own-500", 500, "Internal Server Error", "internal_error", nil},
		{fiber.MethodGet, "/own-502", 502, "Bad Gateway", "", nil},
		{fiber.MethodGet, "/teapot", 418, "I'm a teapot", "", nil},
	} {
		got := callCoded(t, app, tc.method, tc.path, "", tc.headers...)
		name := tc.method + " " + tc.path
		wantCode(t, name, got, tc.status, tc.code)
		if got.body["title"] != tc.title {
			t.Errorf("%s title = %v, want %q", name, got.body["title"], tc.title)
		}
		if strings.Contains(got.raw, "pq:") || strings.Contains(got.raw, "10.0.0.7") {
			t.Errorf("%s answers the error's own text: %s", name, got.raw)
		}
	}
	if got := callCoded(t, app, fiber.MethodGet, "/too-large", ""); got.body["max"] != float64(UploadBody) {
		t.Errorf("max = %v, want %d", got.body["max"], UploadBody)
	}
}

// A 409 without a code of its own stays without one: a released client reads
// it as "already there".
func TestACodelessConflictStaysCodeless(t *testing.T) {
	t.Parallel()
	app := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
	app.Get("/", func(c fiber.Ctx) error { return problem(c, fiber.StatusConflict, "Conflict") })
	if got := callCoded(t, app, fiber.MethodGet, "/", ""); got.status != fiber.StatusConflict || got.body["code"] != nil {
		t.Fatalf("status %d body %s", got.status, got.raw)
	}
}

// A 5xx's correlationId is the X-Request-Id it was answered with and the
// request_id of the log lines; a 4xx has none. Not parallel: it installs the
// process-wide logger.
func TestA5xxNamesTheRequestInTheLog(t *testing.T) {
	var captured bytes.Buffer
	previous, flags := log.Writer(), log.Flags()
	handler := obs.NewLogHandler(&captured, obs.LogOptions{Service: "core-backend"})
	obslog.Install(handler)
	defer func() { log.SetOutput(previous); log.SetFlags(flags) }()

	app := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
	app.Use(obs.NewHTTP(obs.HTTPOptions{}).Middleware())
	app.Get("/boom", func(fiber.Ctx) error { return errors.New("pq: no such column") })

	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/boom", nil))
	if err != nil {
		t.Fatal(err)
	}
	id := resp.Header.Get(fiber.HeaderXRequestID)
	raw := new(bytes.Buffer)
	_, _ = raw.ReadFrom(resp.Body)
	if id == "" || !strings.Contains(raw.String(), `"correlationId":"`+id+`"`) || strings.Contains(raw.String(), "pq:") {
		t.Fatalf("X-Request-Id %q body %s", id, raw)
	}
	if line := captured.String(); !strings.Contains(line, `"request_id":"`+id+`"`) || !strings.Contains(line, "pq: no such column") {
		t.Fatalf("log %s", line)
	}
	if got := callCoded(t, app, fiber.MethodGet, "/nowhere", ""); got.body["correlationId"] != nil {
		t.Fatalf("a 404 carries a correlationId: %s", got.raw)
	}
}

type gateOf accessgate.Decision

func (g gateOf) Check(context.Context, string) accessgate.Decision { return accessgate.Decision(g) }
func (gateOf) Ready(context.Context) error                         { return nil }

type groupsOf struct{ err error }

func (g groupsOf) Paths(context.Context, uuid.UUID) ([]string, bool, error) { return nil, false, g.err }

func TestMiddlewaresCodeTheirRefusals(t *testing.T) {
	t.Parallel()
	const challenge = `Bearer error="invalid_token"`
	person := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	parse := func(token string) (authn.Identity, error) {
		if token != "good" {
			return authn.Identity{}, errors.New("jwt: signature of " + token)
		}
		return authn.Identity{ID: person, GroupOverage: true}, nil
	}
	store := user.NewMemoryStore()
	users := user.NewService(store)
	if _, _, err := users.Ensure(context.Background(), person, user.Profile{Email: "ada@example.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RequestDeletion(context.Background(), person, nil); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, token  string
		use          fiber.Handler
		status       int
		code         string
		authenticate string
	}{
		{"not a bearer token", "Basic YTpi", nil, 401, "token_missing", ""},
		{"token does not verify", "Bearer expired", nil, 401, "token_invalid", ""},
		{"account blocked", "Bearer good", middlewares.AccountAccessGate(gateOf(accessgate.Blocked)), 401, "account_blocked", challenge},
		{"account check down", "Bearer good", middlewares.AccountAccessGate(gateOf(accessgate.Unavailable)), 503, "account_check_unavailable", ""},
		{"subject unknown", "Bearer good", middlewares.GroupOverage(groupsOf{identity.ErrNotFound}), 401, "token_subject_unknown", challenge},
		{"groups unavailable", "Bearer good", middlewares.GroupOverage(groupsOf{identity.ErrGroupsUnavailable}), 503, "groups_unavailable", ""},
		{"account blocked in the store", "Bearer good", middlewares.NewJIT(users).Handle, 401, "account_blocked", ""},
	} {
		app := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
		app.Use(middlewares.Bearer(parse))
		if tc.use != nil {
			app.Use(tc.use)
		}
		app.Get("/", func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) })
		req := httptest.NewRequest(fiber.MethodGet, "/", nil)
		req.Header.Set(fiber.HeaderAuthorization, tc.token)
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != tc.status || !strings.Contains(string(raw), `"code":"`+tc.code+`"`) {
			t.Errorf("%s: status %d body %s, want %d %s", tc.name, resp.StatusCode, raw, tc.status, tc.code)
		}
		if got := resp.Header.Get(fiber.HeaderWWWAuthenticate); got != tc.authenticate {
			t.Errorf("%s: WWW-Authenticate %q, want %q", tc.name, got, tc.authenticate)
		}
		if strings.Contains(string(raw), "signature") {
			t.Errorf("%s answers the parser's words: %s", tc.name, raw)
		}
	}
}

func TestIdentityErrorCodes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{identity.ErrAccountErasureDisabled, 503, "account_erasure_disabled"},
		{identity.ErrAccountAccessUnavailable, 503, "account_access_unavailable"},
		{identity.ErrInvalid, 400, "identity_invalid"},
		{user.ErrConflict, 409, "user_conflict"},
		{user.ErrAccountBlocked, 409, "account_blocked"},
		{identity.ErrNotFound, 404, "not_found"},
		{identity.ErrForbidden, 403, "forbidden"},
	} {
		app := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
		app.Get("/", func(c fiber.Ctx) error { return identityError(c, fmt.Errorf("x: %w", tc.err)) })
		wantCode(t, tc.err.Error(), callCoded(t, app, fiber.MethodGet, "/", ""), tc.status, tc.code)
	}
}
