package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/core-backend/internal/ticketpage"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func lifecycleVisibility(c fiber.Ctx) (lifecycle.Visibility, error) {
	return lifecycle.ParseVisibility(c.Query("lifecycle"))
}

// eventStatusCode names why an Event's status refused the request (ADR
// 0066): event_not_published for a draft, event_cancelled for a cancelled
// Event, event_has_tickets or event_has_competitors for one that cannot
// become a draft again, "" for anything else.
func eventStatusCode(err error) string {
	switch {
	case errors.Is(err, event.ErrNotPublished):
		return "event_not_published"
	case errors.Is(err, event.ErrCancelled):
		return "event_cancelled"
	case errors.Is(err, event.ErrHasTickets):
		return "event_has_tickets"
	case errors.Is(err, event.ErrHasCompetitors):
		return "event_has_competitors"
	case errors.Is(err, event.ErrNotDraft):
		return "event_not_draft"
	case errors.Is(err, event.ErrRegistrationClosed):
		return "registration_closed"
	case errors.Is(err, event.ErrEnded):
		return "event_ended"
	case errors.Is(err, event.ErrNotCancelled):
		return "event_not_cancelled"
	case errors.Is(err, event.ErrFormInUse):
		return "form_in_use"
	default:
		return ""
	}
}

func problem(c fiber.Ctx, status int, title string) error {
	return problemDetail(c, status, title, title)
}

func problemDetail(c fiber.Ctx, status int, title, detail string) error {
	return problemDetailCode(c, status, title, detail, "")
}

func problemCode(c fiber.Ctx, status int, title, code string) error {
	return problemDetailCode(c, status, title, title, code)
}

func problemDetailCode(c fiber.Ctx, status int, title, detail, code string) error {
	return problemWithFields(c, status, title, detail, code, nil)
}

// problemWithFields adds extension members (RFC 9457 §3.2) that tell the
// caller how to fix the request. They never replace the standard members.
//
// The instance is the request's path without its query string: a query can
// carry an e-mail or a share token, and the body would hand it back.
func problemWithFields(c fiber.Ctx, status int, title, detail, code string, fields fiber.Map) error {
	instance := c.Path()
	if u := c.Request().URI(); u != nil {
		if path := string(u.Path()); path != "" {
			instance = path
		}
	}
	body := fiber.Map{}
	for name, value := range fields {
		body[name] = value
	}
	body["type"] = "about:blank"
	body["title"] = title
	body["status"] = status
	body["detail"] = detail
	body["instance"] = instance
	if code != "" {
		body["code"] = code
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	c.Set(fiber.HeaderContentType, "application/problem+json")
	return c.Status(status).Send(payload)
}

func ErrorHandler(c fiber.Ctx, err error) error {
	// Name the route so an unmatched path or wrong method is traceable to its
	// caller. The query string stays out: it can carry share tokens, and so
	// does a ticket page's key in its path (loggedPath).
	// A 5xx's line is an error in the JSON log, any other info.
	status := fiber.StatusInternalServerError
	var fe *fiber.Error
	switch {
	case errors.As(err, &fe):
		status = fe.Code
	case errors.Is(err, user.ErrConflict):
		status = fiber.StatusConflict
	}
	level := slog.LevelInfo
	if status >= fiber.StatusInternalServerError {
		level = slog.LevelError
	}
	obslog.Log(c.Context(), log.Default(), level, fmt.Sprintf("http error: %s %s: %v", c.Method(), loggedPath(c.Path()), err))
	switch {
	case fe != nil:
		return problem(c, fe.Code, fe.Message)
	case status == fiber.StatusConflict:
		return problem(c, fiber.StatusConflict, "Conflict")
	}
	return problem(c, fiber.StatusInternalServerError, "Internal Server Error")
}

// ticketPagePrefix is the ticket page's public routes: the segment after it
// is a Ticket's access key, a bearer key (docs/ticket-page.md).
const ticketPagePrefix = "/v1/public/tickets/"

// attendanceDisplayPrefix is an attendance display's route, with a bearer
// key in the same place (docs/attendance-display.md).
const attendanceDisplayPrefix = "/v1/attendance-displays/"

// loggedPath is a request path as a log line may hold it: a ticket page's
// or an attendance display's key cut to its first four characters (ticketpage.LogKey), whatever
// follows it, a route that does not exist and a panic included. The prefix
// is matched in any case, as the router matches routes
// (/V1/PUBLIC/TICKETS/<key> reaches the same handler).
func loggedPath(path string) string {
	for _, p := range [2]string{ticketPagePrefix, attendanceDisplayPrefix} {
		if len(path) < len(p) || !strings.EqualFold(path[:len(p)], p) {
			continue
		}
		key, tail, _ := strings.Cut(path[len(p):], "/")
		if tail != "" {
			tail = "/" + tail
		}
		return path[:len(p)] + ticketpage.LogKey(key) + tail
	}
	return path
}

// directoryUnavailable is 503 directory_unavailable: Keycloak's Groups could
// not be read, so a Team could not be checked or listed; a later try may
// pass (as the News routes answer it).
func directoryUnavailable(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	c.Set(fiber.HeaderRetryAfter, "30")
	return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "directory_unavailable")
}
