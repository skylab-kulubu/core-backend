package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/attendancedisplay"
)

type failingDisplays struct {
	AttendanceDisplays
	err error
}

func (d failingDisplays) Current(context.Context, string) (attendancedisplay.Current, error) {
	return attendancedisplay.Current{}, d.err
}

// A screen tells a link that does not exist from a fault by the code.
func TestAttendanceDisplayCurrentErrorCodes(t *testing.T) {
	for _, tt := range []struct {
		err    error
		status int
		code   string
	}{
		{attendancedisplay.ErrNotFound, fiber.StatusNotFound, "not_found"},
		{errors.New("db down"), fiber.StatusInternalServerError, "internal_error"},
	} {
		h := &AttendanceDisplayHandler{displays: failingDisplays{err: tt.err}, logger: log.New(io.Discard, "", 0)}
		app := fiber.New()
		app.Get("/current/:displayKey", h.Current)
		resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/current/abc", nil))
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Code string `json:"code"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != tt.status || body.Code != tt.code {
			t.Errorf("%v: %d %q, want %d %q", tt.err, resp.StatusCode, body.Code, tt.status, tt.code)
		}
	}
}
