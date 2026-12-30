package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/middlewares"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/core-backend/internal/ticketpage"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"github.com/skylab-kulubu/skykit-go/obs"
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
	case errors.Is(err, event.ErrChanged):
		return "event_changed"
	default:
		return ""
	}
}

// problem answers a refusal whose reason has no code of its own: the
// status's general code (statusCode) stands in for it.
func problem(c fiber.Ctx, status int, title string) error {
	return problemCode(c, status, title, statusCode(c, status))
}

// statusCode is the general code of a status, "" where a code would say too
// much: a codeless 409 stays so on purpose, because released clients read it
// as "already there" (docs/problem-codes.md, "Answers without a code").
func statusCode(c fiber.Ctx, status int) string {
	switch status {
	case fiber.StatusBadRequest:
		return "bad_request"
	case fiber.StatusUnauthorized:
		if c.Get(fiber.HeaderAuthorization) == "" {
			return middlewares.CodeTokenMissing
		}
		return "unauthorized"
	case fiber.StatusForbidden:
		return "forbidden"
	case fiber.StatusNotFound:
		return "not_found"
	case fiber.StatusInternalServerError:
		return "internal_error"
	case fiber.StatusServiceUnavailable:
		return "service_unavailable"
	default:
		return ""
	}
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
//
// A 5xx carries correlationId, the request's X-Request-Id: every log line of
// the request has it as request_id, so a report that quotes it is enough to
// find what failed.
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
	if id := obs.RequestID(c); id != "" && status >= fiber.StatusInternalServerError {
		body["correlationId"] = id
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
		return fiberProblem(c, err, fe)
	case status == fiber.StatusConflict:
		return problemCode(c, fiber.StatusConflict, "Conflict", "user_conflict")
	}
	return problem(c, fiber.StatusInternalServerError, "Internal Server Error")
}

// fiberProblem answers a fiber.Error: a middleware's refusal with the code
// it carries, the server's own (no such route, a body or headers too large,
// a request it could not read) with theirs. A 5xx says no more than its
// status; what failed is in the log.
func fiberProblem(c fiber.Ctx, err error, fe *fiber.Error) error {
	title := fe.Message
	if fe.Code >= fiber.StatusInternalServerError {
		title = http.StatusText(fe.Code)
	}
	code := middlewares.CodeOf(err)
	if code != "" {
		return problemCode(c, fe.Code, title, code)
	}
	switch fe.Code {
	case fiber.StatusBadRequest:
		code = "request_malformed"
	case fiber.StatusMethodNotAllowed:
		code = "method_not_allowed"
	case fiber.StatusRequestEntityTooLarge:
		return problemWithFields(c, fe.Code, title, title, "body_too_large", fiber.Map{"max": UploadBody})
	case fiber.StatusTooManyRequests:
		code = "rate_limited"
	case fiber.StatusRequestHeaderFieldsTooLarge:
		code = "headers_too_large"
	default:
		code = statusCode(c, fe.Code)
	}
	if fe.Code == fiber.StatusNotFound && !c.Matched() {
		code = "route_not_found"
	}
	return problemCode(c, fe.Code, title, code)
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
