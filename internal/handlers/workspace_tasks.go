package handlers

import (
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// The team workspace's task routes (docs/team-workspace.md "Tasks").

// taskRoute is the caller and the route's task id; a written answer
// otherwise.
func taskRoute(c fiber.Ctx) (authz.Principal, uuid.UUID, error) {
	p, err := workspaceCaller(c)
	if err != nil {
		return p, uuid.Nil, err
	}
	id, err := uuid.Parse(c.Params("taskId"))
	if err != nil {
		return p, uuid.Nil, problem(c, fiber.StatusNotFound, "Not Found")
	}
	return p, id, nil
}

// assignmentRoute is taskRoute with the route's person.
func assignmentRoute(c fiber.Ctx) (authz.Principal, uuid.UUID, uuid.UUID, error) {
	p, id, err := taskRoute(c)
	if err != nil {
		return p, id, uuid.Nil, err
	}
	person, err := uuid.Parse(c.Params("userId"))
	if err != nil {
		return p, id, uuid.Nil, problem(c, fiber.StatusNotFound, "Not Found")
	}
	return p, id, person, nil
}

// ListTasks answers GET /v1/workspaces/{groupId}/tasks?status=&season=&
// scope=&archived=.
func (h *WorkspaceHandler) ListTasks(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	var q workspace.TaskQuery
	if raw := strings.TrimSpace(c.Query("status")); raw != "" {
		for _, item := range strings.Split(raw, ",") {
			st := workspace.TaskStatus(strings.TrimSpace(item))
			if st != workspace.TaskDraft && st != workspace.TaskPublished {
				return problem(c, fiber.StatusBadRequest, "Bad Request")
			}
			q.Statuses = append(q.Statuses, st)
		}
	}
	if raw := strings.TrimSpace(c.Query("season")); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return problem(c, fiber.StatusBadRequest, "Bad Request")
		}
		q.SeasonID = &id
	}
	if raw := strings.TrimSpace(c.Query("scope")); raw != "" {
		if _, err := uuid.Parse(raw); err != nil {
			return problem(c, fiber.StatusBadRequest, "Bad Request")
		}
		q.Scope = raw
	}
	q.Archived = c.Query("archived") == "true"
	tasks, err := h.svc.ListTasks(c.Context(), p, c.Params("groupId"), q)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, tasks)
}

// CreateTask answers POST /v1/workspaces/{groupId}/tasks.
func (h *WorkspaceHandler) CreateTask(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	var in workspace.TaskInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	t, err := h.svc.CreateTask(c.Context(), p, c.Params("groupId"), in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, t)
}

// GetTask answers GET /v1/workspaces/{groupId}/tasks/{taskId}.
func (h *WorkspaceHandler) GetTask(c fiber.Ctx) error {
	p, id, err := taskRoute(c)
	if err != nil {
		return err
	}
	t, err := h.svc.GetTask(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, t)
}

// UpdateTask answers PATCH /v1/workspaces/{groupId}/tasks/{taskId}.
func (h *WorkspaceHandler) UpdateTask(c fiber.Ctx) error {
	p, id, err := taskRoute(c)
	if err != nil {
		return err
	}
	var in workspace.TaskInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	t, err := h.svc.UpdateTask(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, t)
}

// PublishTask answers POST …/tasks/{taskId}/publish.
func (h *WorkspaceHandler) PublishTask(c fiber.Ctx) error {
	p, id, err := taskRoute(c)
	if err != nil {
		return err
	}
	t, err := h.svc.PublishTask(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, t)
}

// ArchiveTask answers POST …/tasks/{taskId}/archive.
func (h *WorkspaceHandler) ArchiveTask(c fiber.Ctx) error {
	p, id, err := taskRoute(c)
	if err != nil {
		return err
	}
	t, err := h.svc.ArchiveTask(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, t)
}

// RestoreTask answers POST …/tasks/{taskId}/restore.
func (h *WorkspaceHandler) RestoreTask(c fiber.Ctx) error {
	p, id, err := taskRoute(c)
	if err != nil {
		return err
	}
	t, err := h.svc.RestoreTask(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, t)
}

// ExtendTask answers POST …/tasks/{taskId}/extensions {dueAt}.
func (h *WorkspaceHandler) ExtendTask(c fiber.Ctx) error {
	p, id, err := taskRoute(c)
	if err != nil {
		return err
	}
	var in workspace.ExtensionInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	got, err := h.svc.Extend(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, got)
}

// Submit answers POST …/tasks/{taskId}/submission {files, links, text}.
func (h *WorkspaceHandler) Submit(c fiber.Ctx) error {
	p, id, err := taskRoute(c)
	if err != nil {
		return err
	}
	var in workspace.SubmissionInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	got, err := h.svc.Submit(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, got)
}

// ListAssignments answers GET …/tasks/{taskId}/assignments.
func (h *WorkspaceHandler) ListAssignments(c fiber.Ctx) error {
	p, id, err := taskRoute(c)
	if err != nil {
		return err
	}
	lines, err := h.svc.ListAssignments(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, lines)
}

// GetAssignment answers GET …/tasks/{taskId}/assignments/{userId}.
func (h *WorkspaceHandler) GetAssignment(c fiber.Ctx) error {
	p, id, person, err := assignmentRoute(c)
	if err != nil {
		return err
	}
	got, err := h.svc.GetAssignment(c.Context(), p, c.Params("groupId"), id, person)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, got)
}

// UpdateAssignment answers PATCH …/tasks/{taskId}/assignments/{userId}
// {dueAt, excused}.
func (h *WorkspaceHandler) UpdateAssignment(c fiber.Ctx) error {
	p, id, person, err := assignmentRoute(c)
	if err != nil {
		return err
	}
	var in workspace.AssignmentInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	got, err := h.svc.UpdateAssignment(c.Context(), p, c.Params("groupId"), id, person, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, got)
}

// Review answers POST …/tasks/{taskId}/assignments/{userId}/review
// {decision, comment, score}.
func (h *WorkspaceHandler) Review(c fiber.Ctx) error {
	p, id, person, err := assignmentRoute(c)
	if err != nil {
		return err
	}
	var in workspace.ReviewInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	got, err := h.svc.Review(c.Context(), p, c.Params("groupId"), id, person, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, got)
}

// Comments answers GET …/tasks/{taskId}/assignments/{userId}/comments.
func (h *WorkspaceHandler) Comments(c fiber.Ctx) error {
	p, id, person, err := assignmentRoute(c)
	if err != nil {
		return err
	}
	got, err := h.svc.Comments(c.Context(), p, c.Params("groupId"), id, person)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, got)
}

type commentBody struct {
	Body string `json:"body"`
}

// AddComment answers POST …/tasks/{taskId}/assignments/{userId}/comments
// {body}.
func (h *WorkspaceHandler) AddComment(c fiber.Ctx) error {
	p, id, person, err := assignmentRoute(c)
	if err != nil {
		return err
	}
	var body commentBody
	if err := decodeStrict(c.Body(), &body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	got, err := h.svc.AddComment(c.Context(), p, c.Params("groupId"), id, person, body.Body)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, got)
}

// FileLink answers POST …/tasks/{taskId}/assignments/{userId}/files/
// {mediaId}/link: a five-minute read link, the Media's own errors as
// /v1/media's (media_scanning, media_rejected).
func (h *WorkspaceHandler) FileLink(c fiber.Ctx) error {
	p, id, person, err := assignmentRoute(c)
	if err != nil {
		return err
	}
	mediaID, err := uuid.Parse(c.Params("mediaId"))
	if err != nil {
		return problem(c, fiber.StatusNotFound, "Not Found")
	}
	link, err := h.svc.FileLink(c.Context(), p, c.Params("groupId"), id, person, mediaID)
	if err != nil {
		if handled, answer := privateProblem(c, err, h.logf); handled {
			return answer
		}
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, link)
}
