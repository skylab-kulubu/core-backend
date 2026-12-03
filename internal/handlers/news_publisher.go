package handlers

import (
	"errors"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// The publisher's routes (docs/news-workflow.md "Consistency"): the
// consistency check of inscribed against core.

// ConsistencyCheck answers POST /v1/news/consistency-check
// ({reapply?}): the report; 503 news_inscribed_unavailable (with the
// report so far) when inscribed could not be read to its end.
func (h *NewsHandler) ConsistencyCheck(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	var in news.ConsistencyInput
	if newsBodyTooLarge(c) {
		return tooLarge(c)
	}
	if len(c.Body()) > 0 {
		if err := decodeStrict(c.Body(), &in); err != nil {
			return problemCode(c, fiber.StatusBadRequest, "Bad Request", "invalid_body")
		}
	}
	report, err := h.svc.ConsistencyCheck(ctx, p, in)
	c.Set(fiber.HeaderCacheControl, "no-store")
	var refused *news.ProblemError
	if errors.As(err, &refused) && refused.Code == news.CodeInscribedUnavailable {
		c.Set(fiber.HeaderRetryAfter, "60")
		return problemWithFields(c, refused.Status, "Service Unavailable", refused.Detail, refused.Code, fiber.Map{"report": report})
	}
	if err != nil {
		return newsError(c, err)
	}
	return c.JSON(report)
}

// LastConsistencyCheck answers GET /v1/news/consistency-check: the latest
// report, 404 before the first.
func (h *NewsHandler) LastConsistencyCheck(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	report, err := h.svc.LastConsistencyCheck(ctx, p)
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(report)
}
