package handlers

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/requestid"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// NewsHandler serves the News routes (docs/news-workflow.md). They are
// mounted only while NEWS_WORKFLOW is on; off, every one is 404.
type NewsHandler struct {
	svc *news.Service
}

func NewNewsHandler(svc *news.Service) *NewsHandler { return &NewsHandler{svc: svc} }

// NewsCapabilitiesSource answers the capabilities' news field
// (news.Service).
type NewsCapabilitiesSource interface {
	CapabilitiesFor(ctx context.Context, p authz.Principal) (news.Capabilities, error)
}

// newsError answers err of a News route.
func newsError(c fiber.Ctx, err error) error {
	var refused *news.ProblemError
	switch {
	case errors.As(err, &refused):
		var fields fiber.Map
		if refused.Field != "" {
			name := "field"
			if refused.Code == "invalid_query" {
				name = "param"
			}
			fields = fiber.Map{name: refused.Field}
		}
		return problemWithFields(c, refused.Status, http.StatusText(refused.Status), refused.Detail, refused.Code, fields)
	case errors.Is(err, news.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, news.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, news.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "invalid_body")
	case errors.Is(err, news.ErrUnavailable):
		c.Set(fiber.HeaderCacheControl, "no-store")
		c.Set(fiber.HeaderRetryAfter, "30")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "directory_unavailable")
	}
	return err
}

// newsCaller is the route's caller; without one, fiber.ErrUnauthorized
// (401).
func newsCaller(c fiber.Ctx) (authz.Principal, context.Context, error) {
	p, err := caller(c)
	if err != nil {
		return p, nil, fiber.ErrUnauthorized
	}
	// The source of what the caller writes, by their token's client
	// (news.SourceOfClient): audit only.
	ctx := news.WithClient(c.Context(), p.Client)
	return p, news.WithCorrelationID(ctx, requestid.FromContext(c)), nil
}

// newsID reads the path's id: 400 invalid_id otherwise.
func newsID(c fiber.Ctx) (uuid.UUID, error) {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return uuid.Nil, &news.ProblemError{Status: fiber.StatusBadRequest, Code: "invalid_id", Detail: "id is not a UUID"}
	}
	return id, nil
}

// MaxNewsBody is the largest body a News write reads (512 KiB): a version
// is far smaller (a body of at most 200 000 bytes before cleaning, short
// lists), so a larger one is refused before it is parsed.
const MaxNewsBody = 512 << 10

// newsBodyTooLarge refuses a body over MaxNewsBody: 413
// news_body_too_large.
func newsBodyTooLarge(c fiber.Ctx) bool { return len(c.Body()) > MaxNewsBody }

func tooLarge(c fiber.Ctx) error {
	return problemWithFields(c, fiber.StatusRequestEntityTooLarge, "Content Too Large",
		"a News write is at most 512 KiB", "news_body_too_large", fiber.Map{"max": MaxNewsBody})
}

// etag is a News's entity tag: its revision, a strong tag.
func etag(revision int64) string { return `"` + strconv.FormatInt(revision, 10) + `"` }

// ifMatch reads If-Match: the one revision it names, or none. A weak tag
// or * is refused (428): a write names the revision it read; any other tag
// than one of our revisions (a list included) matches nothing (412).
func ifMatch(c fiber.Ctx, required bool) (*int64, error) {
	raw := strings.TrimSpace(c.Get(fiber.HeaderIfMatch))
	if raw == "" {
		if required {
			return nil, &news.ProblemError{Status: fiber.StatusPreconditionRequired, Code: news.CodeIfMatchRequired,
				Detail: "send If-Match with the ETag of the News you read"}
		}
		return nil, nil
	}
	if len(raw) < 3 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return nil, &news.ProblemError{Status: fiber.StatusPreconditionRequired, Code: news.CodeIfMatchRequired,
			Detail: "If-Match names one ETag of this News"}
	}
	n, err := strconv.ParseInt(raw[1:len(raw)-1], 10, 64)
	if err != nil || n < 1 {
		// A tag that is no revision of ours matches nothing.
		return nil, &news.ProblemError{Status: fiber.StatusPreconditionFailed, Code: news.CodeVersionConflict,
			Detail: "the News changed since you read it"}
	}
	return &n, nil
}

func newsAnswer(c fiber.Ctx, status int, v news.View) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	c.Set(fiber.HeaderETag, etag(v.Revision))
	return c.Status(status).JSON(v)
}

// Create answers POST /v1/news.
func (h *NewsHandler) Create(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	if newsBodyTooLarge(c) {
		return tooLarge(c)
	}
	var in news.CreateInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "invalid_body")
	}
	v, err := h.svc.Create(ctx, p, in)
	if err != nil {
		return newsError(c, err)
	}
	c.Location("/v1/news/" + v.ID.String())
	return newsAnswer(c, fiber.StatusCreated, v)
}

// List answers GET /v1/news?view=&state=&team=&kind=&season=&limit=&cursor=.
func (h *NewsHandler) List(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	params := news.ListParams{View: c.Query("view"), State: c.Query("state"), Kind: c.Query("kind"), Cursor: c.Query("cursor")}
	for name, out := range map[string]**uuid.UUID{"team": &params.Team, "season": &params.SeasonID} {
		if raw := c.Query(name); raw != "" {
			id, err := uuid.Parse(raw)
			if err != nil {
				return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", name+" is not a UUID", "invalid_query", fiber.Map{"param": name})
			}
			*out = &id
		}
	}
	if raw := c.Query("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > news.MaxPage {
			return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "limit is 1 to 100", "invalid_query", fiber.Map{"param": "limit"})
		}
		params.Limit = n
	}
	page, err := h.svc.List(ctx, p, params)
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(page)
}

// Get answers GET /v1/news/{id}.
func (h *NewsHandler) Get(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	v, err := h.svc.Get(ctx, p, id)
	if err != nil {
		return newsError(c, err)
	}
	return newsAnswer(c, fiber.StatusOK, v)
}

// PatchDraft answers PATCH /v1/news/{id}/draft: a JSON merge patch
// (application/merge-patch+json or application/json) with If-Match.
func (h *NewsHandler) PatchDraft(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	if newsBodyTooLarge(c) {
		return tooLarge(c)
	}
	revision, err := ifMatch(c, true)
	if err != nil {
		return newsError(c, err)
	}
	v, err := h.svc.PatchDraft(ctx, p, id, *revision, c.Body())
	if err != nil {
		return newsError(c, err)
	}
	return newsAnswer(c, fiber.StatusOK, v)
}

// Trash answers POST /v1/news/{id}/trash; If-Match is optional.
func (h *NewsHandler) Trash(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	revision, err := ifMatch(c, false)
	if err != nil {
		return newsError(c, err)
	}
	v, err := h.svc.Trash(ctx, p, id, revision)
	if err != nil {
		return newsError(c, err)
	}
	return newsAnswer(c, fiber.StatusOK, v)
}

// Preview answers GET /v1/news/{id}/preview?version=latest|draft|pending|live.
func (h *NewsHandler) Preview(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	out, err := h.svc.Preview(ctx, p, id, c.Query("version"))
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(out)
}
