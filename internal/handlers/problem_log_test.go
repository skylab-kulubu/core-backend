package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// Not parallel: it captures the process-wide logger, and parallel tests in
// this package run only after it has restored it.
func TestErrorHandlerLogNamesTheRequestWithoutItsQuery(t *testing.T) {
	var captured bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&captured)
	defer log.SetOutput(previous)

	app := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
	app.Get("/v1/known", func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) })

	for _, tc := range []struct {
		method, target string
		status         int
		want           string
	}{
		{fiber.MethodGet, "/api/media?token=secret", fiber.StatusNotFound, "http error: GET /api/media: Not Found"},
		{fiber.MethodPost, "/v1/known", fiber.StatusMethodNotAllowed, "http error: POST /v1/known: Method Not Allowed"},
	} {
		captured.Reset()
		resp, err := app.Test(httptest.NewRequest(tc.method, tc.target, nil))
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != tc.status {
			t.Fatalf("%s %s status = %d, want %d", tc.method, tc.target, resp.StatusCode, tc.status)
		}
		line := captured.String()
		if !strings.Contains(line, tc.want) {
			t.Fatalf("log = %q, want it to contain %q", line, tc.want)
		}
		if strings.Contains(line, "secret") {
			t.Fatalf("log = %q leaks the query string", line)
		}
	}
}

// Through the JSON log's bridge a 5xx's line is an error, a 4xx's info. Not
// parallel: it installs the process-wide logger.
func TestErrorHandlerLogsA5xxAtError(t *testing.T) {
	var captured bytes.Buffer
	previous, flags := log.Writer(), log.Flags()
	obslog.Install(obs.NewLogHandler(&captured, obs.LogOptions{Service: "core-backend"}))
	defer func() { log.SetOutput(previous); log.SetFlags(flags) }()

	app := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
	app.Get("/v1/boom", func(fiber.Ctx) error { return errors.New("boom") })
	app.Get("/v1/busy", func(fiber.Ctx) error { return fiber.ErrServiceUnavailable })

	for _, tc := range []struct{ target, level string }{
		{"/v1/boom", "error"}, {"/v1/busy", "error"}, {"/v1/none", "info"},
	} {
		captured.Reset()
		if _, err := app.Test(httptest.NewRequest(fiber.MethodGet, tc.target, nil)); err != nil {
			t.Fatal(err)
		}
		var line map[string]any
		if err := json.Unmarshal(captured.Bytes(), &line); err != nil {
			t.Fatalf("%s: %q: %v", tc.target, captured.String(), err)
		}
		if line["level"] != tc.level || !strings.HasPrefix(line["msg"].(string), "http error: GET "+tc.target) {
			t.Errorf("%s: line = %v, want level %s", tc.target, line, tc.level)
		}
	}
}
