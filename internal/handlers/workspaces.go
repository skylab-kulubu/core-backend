package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// WorkspaceHandler serves the team workspace's routes
// (docs/team-workspace.md). They are mounted only while TEAM_WORKSPACE is
// pilot or on; off, every one is 404.
type WorkspaceHandler struct {
	svc  *workspace.Service
	logf func(string, ...any)
}

func NewWorkspaceHandler(svc *workspace.Service) *WorkspaceHandler {
	return &WorkspaceHandler{svc: svc, logf: log.Printf}
}

// WorkspaceCapabilitiesSource answers the capabilities' workspace field
// (workspace.Service).
type WorkspaceCapabilitiesSource interface {
	CapabilitiesFor(ctx context.Context, p authz.Principal) (workspace.Capabilities, error)
}

// decodeStrict reads a JSON body into out: an unknown field, a second
// value or a body that is no object is an error.
func decodeStrict(body []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}
	return nil
}

// workspaceError answers err of a workspace route.
func workspaceError(c fiber.Ctx, err error) error {
	var refused *workspace.ProblemError
	var limited *workspace.RateLimitError
	var ambiguous *workspace.AmbiguousError
	switch {
	case errors.As(err, &limited):
		seconds := int(math.Ceil(limited.RetryAfter.Seconds()))
		c.Set(fiber.HeaderRetryAfter, strconv.Itoa(seconds))
		return problemWithFields(c, fiber.StatusTooManyRequests, "Too Many Requests",
			"too many wrong codes; try again in a few minutes", workspace.CodeRateLimited, fiber.Map{"retryAfterSeconds": seconds})
	case errors.As(err, &ambiguous):
		return problemWithFields(c, fiber.StatusConflict, "Conflict",
			"the code is open at more than one of your meetings; pick one and send its meetingId", workspace.CodeAmbiguous,
			fiber.Map{"options": ambiguous.Options})
	case errors.As(err, &refused):
		title := http.StatusText(refused.Status)
		return problemDetailCode(c, refused.Status, title, refused.Detail, refused.Code)
	case errors.Is(err, workspace.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, workspace.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, workspace.ErrInvalid):
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	case errors.Is(err, workspace.ErrUnavailable):
		c.Set(fiber.HeaderCacheControl, "no-store")
		c.Set(fiber.HeaderRetryAfter, "30")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "directory_unavailable")
	}
	return err
}

// workspaceCaller is the route's caller; without one, fiber.ErrUnauthorized,
// which the handler returns and the error handler answers 401. The
// route helpers return their refusals as errors, not as an answer already
// written: writing one returns nil, and the handler would go on with an
// empty caller or id and answer again over it (a request without a token
// was 403).
func workspaceCaller(c fiber.Ctx) (authz.Principal, error) {
	p, err := caller(c)
	if err != nil {
		return p, fiber.ErrUnauthorized
	}
	return p, nil
}

// workspaceAnswer writes v as a read's answer, kept by no cache.
func workspaceAnswer(c fiber.Ctx, status int, v any) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.Status(status).JSON(v)
}

// MyWork answers GET /v1/users/me/work.
func (h *WorkspaceHandler) MyWork(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	work, err := h.svc.MyWork(c.Context(), p)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, work)
}

// Get answers GET /v1/workspaces/{groupId}.
func (h *WorkspaceHandler) Get(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	summary, err := h.svc.Workspace(c.Context(), p, c.Params("groupId"))
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, summary)
}

// ListSeries answers GET /v1/workspaces/{groupId}/meeting-series.
func (h *WorkspaceHandler) ListSeries(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	series, err := h.svc.ListSeries(c.Context(), p, c.Params("groupId"), c.Query("archived") == "true")
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, series)
}

// CreateSeries answers POST /v1/workspaces/{groupId}/meeting-series.
func (h *WorkspaceHandler) CreateSeries(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	var in workspace.SeriesInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	series, err := h.svc.CreateSeries(c.Context(), p, c.Params("groupId"), in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, series)
}

// UpdateSeries answers PATCH /v1/workspaces/{groupId}/meeting-series/{seriesId}.
func (h *WorkspaceHandler) UpdateSeries(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	id, err := uuid.Parse(c.Params("seriesId"))
	if err != nil {
		return problem(c, fiber.StatusNotFound, "Not Found")
	}
	var in workspace.SeriesInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	series, err := h.svc.UpdateSeries(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, series)
}

// ArchiveSeries answers DELETE /v1/workspaces/{groupId}/meeting-series/{seriesId}.
func (h *WorkspaceHandler) ArchiveSeries(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	id, err := uuid.Parse(c.Params("seriesId"))
	if err != nil {
		return problem(c, fiber.StatusNotFound, "Not Found")
	}
	if err := h.svc.ArchiveSeries(c.Context(), p, c.Params("groupId"), id); err != nil {
		return workspaceError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// ListMeetings answers GET /v1/workspaces/{groupId}/meetings?from=&to=&
// status=&season=&series=&scope=&archived=.
func (h *WorkspaceHandler) ListMeetings(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	var q workspace.MeetingQuery
	for name, target := range map[string]**time.Time{"from": &q.From, "to": &q.To} {
		if raw := strings.TrimSpace(c.Query(name)); raw != "" {
			t, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				return problem(c, fiber.StatusBadRequest, "Bad Request")
			}
			*target = &t
		}
	}
	for name, target := range map[string]**uuid.UUID{"season": &q.SeasonID, "series": &q.SeriesID} {
		if raw := strings.TrimSpace(c.Query(name)); raw != "" {
			id, err := uuid.Parse(raw)
			if err != nil {
				return problem(c, fiber.StatusBadRequest, "Bad Request")
			}
			*target = &id
		}
	}
	if raw := strings.TrimSpace(c.Query("status")); raw != "" {
		for _, item := range strings.Split(raw, ",") {
			st := workspace.Status(strings.TrimSpace(item))
			switch st {
			case workspace.StatusScheduled, workspace.StatusOpen, workspace.StatusClosed, workspace.StatusCancelled:
				q.Statuses = append(q.Statuses, st)
			default:
				return problem(c, fiber.StatusBadRequest, "Bad Request")
			}
		}
	}
	if raw := strings.TrimSpace(c.Query("scope")); raw != "" {
		if _, err := uuid.Parse(raw); err != nil {
			return problem(c, fiber.StatusBadRequest, "Bad Request")
		}
		q.Scope = raw
	}
	q.Archived = c.Query("archived") == "true"
	meetings, err := h.svc.ListMeetings(c.Context(), p, c.Params("groupId"), q)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, meetings)
}

// CreateMeeting answers POST /v1/workspaces/{groupId}/meetings.
func (h *WorkspaceHandler) CreateMeeting(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	var in workspace.MeetingInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	m, err := h.svc.CreateMeeting(c.Context(), p, c.Params("groupId"), in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, m)
}

// meetingRoute is the caller and the route's meeting id; a written answer
// otherwise.
func meetingRoute(c fiber.Ctx) (authz.Principal, uuid.UUID, error) {
	p, err := workspaceCaller(c)
	if err != nil {
		return p, uuid.Nil, err
	}
	id, err := uuid.Parse(c.Params("meetingId"))
	if err != nil {
		return p, uuid.Nil, fiber.ErrNotFound
	}
	return p, id, nil
}

// GetMeeting answers GET /v1/workspaces/{groupId}/meetings/{meetingId}.
func (h *WorkspaceHandler) GetMeeting(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	m, err := h.svc.GetMeeting(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, m)
}

// UpdateMeeting answers PATCH /v1/workspaces/{groupId}/meetings/{meetingId}.
func (h *WorkspaceHandler) UpdateMeeting(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	var in workspace.MeetingInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	m, err := h.svc.UpdateMeeting(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, m)
}

// CancelMeeting answers POST …/meetings/{meetingId}/cancel.
func (h *WorkspaceHandler) CancelMeeting(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	m, err := h.svc.CancelMeeting(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, m)
}

// RestoreMeeting answers POST …/meetings/{meetingId}/restore.
func (h *WorkspaceHandler) RestoreMeeting(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	m, err := h.svc.RestoreMeeting(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, m)
}

// CheckIn answers POST /v1/workspaces/check-in {code, via?, meetingId?}.
func (h *WorkspaceHandler) CheckIn(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	var in workspace.CheckInInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	result, err := h.svc.CheckIn(c.Context(), p, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, result)
}

// OpenAttendance answers POST …/meetings/{meetingId}/open.
func (h *WorkspaceHandler) OpenAttendance(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	m, err := h.svc.OpenAttendance(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, m)
}

// CloseAttendance answers POST …/meetings/{meetingId}/close.
func (h *WorkspaceHandler) CloseAttendance(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	m, err := h.svc.CloseAttendance(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, m)
}

// Code answers GET …/meetings/{meetingId}/code.
func (h *WorkspaceHandler) Code(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	code, err := h.svc.Code(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, code)
}

// Attendance answers GET …/meetings/{meetingId}/attendance.
func (h *WorkspaceHandler) Attendance(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	view, err := h.svc.Attendance(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, view)
}

// AttendanceChanges answers GET …/meetings/{meetingId}/attendance/changes.
func (h *WorkspaceHandler) AttendanceChanges(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	changes, err := h.svc.Changes(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, changes)
}

type markBody struct {
	Status workspace.AttendanceStatus `json:"status"`
}

// Mark answers PUT …/meetings/{meetingId}/attendance/{userId} {status}.
func (h *WorkspaceHandler) Mark(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	userID, err := uuid.Parse(c.Params("userId"))
	if err != nil {
		return problem(c, fiber.StatusNotFound, "Not Found")
	}
	var body markBody
	if err := decodeStrict(c.Body(), &body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	row, err := h.svc.Mark(c.Context(), p, c.Params("groupId"), id, userID, body.Status)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, row)
}

type noticeBody struct {
	Note string `json:"note"`
}

// PutNotice answers PUT …/meetings/{meetingId}/absence-notice {note}.
func (h *WorkspaceHandler) PutNotice(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	var body noticeBody
	if len(bytes.TrimSpace(c.Body())) > 0 {
		if err := decodeStrict(c.Body(), &body); err != nil {
			return problem(c, fiber.StatusBadRequest, "Bad Request")
		}
	}
	notice, err := h.svc.PutNotice(c.Context(), p, c.Params("groupId"), id, body.Note)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, notice)
}

// DeleteNotice answers DELETE …/meetings/{meetingId}/absence-notice.
func (h *WorkspaceHandler) DeleteNotice(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	if err := h.svc.DeleteNotice(c.Context(), p, c.Params("groupId"), id); err != nil {
		return workspaceError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}
