package handlers

import (
	"context"
	"strconv"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// The workflow's routes (docs/news-workflow.md "Transitions"): each answers
// the News as GET /v1/news/{id} does, with its ETag.

// newsCall is a transition's caller and News.
type newsCall struct {
	p   authz.Principal
	ctx context.Context
	id  uuid.UUID
}

// newsTransition reads the caller, the id, the If-Match (required or not)
// and the body, and answers what run returns.
func newsTransition[T any](c fiber.Ctx, ifMatchRequired bool, run func(p newsCall, revision *int64, in T) (news.View, error)) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	var in T
	if newsBodyTooLarge(c) {
		return tooLarge(c)
	}
	if len(c.Body()) > 0 {
		if err := decodeStrict(c.Body(), &in); err != nil {
			return problemCode(c, fiber.StatusBadRequest, "Bad Request", "invalid_body")
		}
	}
	revision, err := ifMatch(c, ifMatchRequired)
	if err != nil {
		return newsError(c, err)
	}
	v, err := run(newsCall{p: p, ctx: ctx, id: id}, revision, in)
	if err != nil {
		return newsError(c, err)
	}
	return newsAnswer(c, fiber.StatusOK, v)
}

// Submit answers POST /v1/news/{id}/submit (If-Match required).
func (h *NewsHandler) Submit(c fiber.Ctx) error {
	return newsTransition(c, true, func(x newsCall, revision *int64, in news.SubmitInput) (news.View, error) {
		return h.svc.Submit(x.ctx, x.p, x.id, *revision, in)
	})
}

// Withdraw answers POST /v1/news/{id}/withdraw.
func (h *NewsHandler) Withdraw(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, revision *int64, in news.WithdrawInput) (news.View, error) {
		return h.svc.Withdraw(x.ctx, x.p, x.id, revision, in)
	})
}

// Forward answers POST /v1/news/{id}/review/forward.
func (h *NewsHandler) Forward(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, _ *int64, in news.DecisionInput) (news.View, error) {
		return h.svc.Forward(x.ctx, x.p, x.id, in)
	})
}

// LeaderReturn answers POST /v1/news/{id}/review/return.
func (h *NewsHandler) LeaderReturn(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, _ *int64, in news.DecisionInput) (news.View, error) {
		return h.svc.LeaderReturn(x.ctx, x.p, x.id, in)
	})
}

// LeaderReject answers POST /v1/news/{id}/review/reject.
func (h *NewsHandler) LeaderReject(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, _ *int64, in news.DecisionInput) (news.View, error) {
		return h.svc.LeaderReject(x.ctx, x.p, x.id, in)
	})
}

// Approve answers POST /v1/news/{id}/approve.
func (h *NewsHandler) Approve(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, _ *int64, in news.ApproveInput) (news.View, error) {
		return h.svc.Approve(x.ctx, x.p, x.id, in)
	})
}

// Return answers POST /v1/news/{id}/return.
func (h *NewsHandler) Return(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, _ *int64, in news.DecisionInput) (news.View, error) {
		return h.svc.Return(x.ctx, x.p, x.id, in)
	})
}

// Reject answers POST /v1/news/{id}/reject.
func (h *NewsHandler) Reject(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, _ *int64, in news.DecisionInput) (news.View, error) {
		return h.svc.Reject(x.ctx, x.p, x.id, in)
	})
}

// Restrict answers POST /v1/news/{id}/restrict.
func (h *NewsHandler) Restrict(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, revision *int64, in news.RestrictInput) (news.View, error) {
		return h.svc.Restrict(x.ctx, x.p, x.id, revision, in)
	})
}

// Unpublish answers POST /v1/news/{id}/unpublish.
func (h *NewsHandler) Unpublish(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, revision *int64, in news.OffInput) (news.View, error) {
		return h.svc.Unpublish(x.ctx, x.p, x.id, revision, in)
	})
}

// Archive answers POST /v1/news/{id}/archive.
func (h *NewsHandler) Archive(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, revision *int64, in news.OffInput) (news.View, error) {
		return h.svc.Archive(x.ctx, x.p, x.id, revision, in)
	})
}

// Unarchive answers POST /v1/news/{id}/unarchive.
func (h *NewsHandler) Unarchive(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, revision *int64, in news.OffInput) (news.View, error) {
		return h.svc.Unarchive(x.ctx, x.p, x.id, revision, in)
	})
}

// versionNumber reads the path's {n}: 400 invalid_version otherwise.
func versionNumber(raw string) (int, error) {
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, &news.ProblemError{Status: fiber.StatusBadRequest, Code: "invalid_version", Detail: "a version is a number from 1"}
	}
	return n, nil
}

// RestoreVersion answers POST /v1/news/{id}/versions/{n}/restore (If-Match
// required).
func (h *NewsHandler) RestoreVersion(c fiber.Ctx) error {
	number, err := versionNumber(c.Params("n"))
	if err != nil {
		return newsError(c, err)
	}
	return newsTransition(c, true, func(x newsCall, revision *int64, _ struct{}) (news.View, error) {
		return h.svc.RestoreVersion(x.ctx, x.p, x.id, number, *revision)
	})
}

// Versions answers GET /v1/news/{id}/versions.
func (h *NewsHandler) Versions(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	list, err := h.svc.Versions(ctx, p, id)
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(fiber.Map{"items": list})
}

// Version answers GET /v1/news/{id}/versions/{n}.
func (h *NewsHandler) Version(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	number, err := versionNumber(c.Params("n"))
	if err != nil {
		return newsError(c, err)
	}
	v, err := h.svc.Version(ctx, p, id, number)
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(v)
}

// Diff answers GET /v1/news/{id}/diff?from=&to=.
func (h *NewsHandler) Diff(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	var numbers [2]int
	for i, name := range []string{"from", "to"} {
		n, err := strconv.Atoi(c.Query(name))
		if err != nil || n < 1 {
			return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", name+" is a version number", "invalid_query", fiber.Map{"param": name})
		}
		numbers[i] = n
	}
	d, err := h.svc.Diff(ctx, p, id, numbers[0], numbers[1])
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(d)
}

// Events answers GET /v1/news/{id}/events.
func (h *NewsHandler) Events(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	list, err := h.svc.Events(ctx, p, id)
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(fiber.Map{"items": list})
}
