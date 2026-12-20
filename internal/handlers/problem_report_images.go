package handlers

import (
	"context"
	"errors"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/clientip"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/problemreport"
)

// ProblemReportImages checks current access to the report on both calls.
// Only the report service decides which images belong to this report.
type ProblemReportImages interface {
	ImagesEnabled() bool
	ImageLinks(context.Context, authz.Principal, uuid.UUID) ([]media.ReadLink, error)
	OpenImage(context.Context, authz.Principal, uuid.UUID, uuid.UUID, string, string) (media.Content, error)
}

// ProblemReportUploads gives only the uploader the scan state of a
// pending screenshot. It never returns a file, URL or Media record.
type ProblemReportUploads interface {
	ProblemReportImagesEnabled() bool
	ProblemReportImageStatus(context.Context, authz.Principal, uuid.UUID) (string, error)
}

type ProblemReportImageHandler struct {
	images         ProblemReportImages
	uploads        ProblemReportUploads
	trustedProxies clientip.Ranges
}

func NewProblemReportImageHandler(images ProblemReportImages, uploads ProblemReportUploads, proxies clientip.Ranges) *ProblemReportImageHandler {
	return &ProblemReportImageHandler{images: images, uploads: uploads, trustedProxies: proxies}
}

type reportImageToken struct{}

// ProtectProblemReportImages runs ahead of authentication so refusals
// carry the same privacy headers. Remove the query from both the parsed
// URI and the original request target. Only the content handler needs it.
func ProtectProblemReportImages(c fiber.Ctx) error {
	// The account gate clears Cache-Control after allowing a request.
	// Apply it on the way back, including on errors before the handler.
	defer c.Set(fiber.HeaderCacheControl, "private, no-store")
	c.Set(fiber.HeaderReferrerPolicy, "no-referrer")
	c.Set(fiber.HeaderXContentTypeOptions, "nosniff")
	req := c.Request()
	u := req.URI()
	args := u.QueryArgs()
	if args.Len() == 1 && args.Has("token") {
		c.Locals(reportImageToken{}, string(args.Peek("token")))
	}
	u.SetQueryString("")
	req.Header.SetRequestURIBytes(u.RequestURI())
	return c.Next()
}

func reportImageCaller(c fiber.Ctx) (authz.Principal, uuid.UUID, bool, error) {
	p, err := caller(c)
	if err != nil {
		return p, uuid.Nil, false, err
	}
	if p.ServiceAccount || p.Product != "" {
		return p, uuid.Nil, false, problemReportError(c, problemreport.ErrForbidden)
	}
	id, err := uuid.Parse(c.Params("reportId"))
	if err != nil || id == uuid.Nil {
		return p, uuid.Nil, false, badID(c, "reportId")
	}
	return p, id, true, nil
}

func reportImageError(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, problemreport.ErrNotFound), errors.Is(err, media.ErrNotFound):
		return problemCode(c, fiber.StatusNotFound, "Not Found", "problem_report_not_found")
	case errors.Is(err, media.ErrForbidden), errors.Is(err, media.ErrLinkForbidden):
		return problemReportError(c, problemreport.ErrForbidden)
	}
	// Do not log a wrapped storage error or a request target. Keep only the
	// same public error codes and retry headers as other private media.
	if handled, res := privateProblem(c, err, func(string, ...any) {}); handled {
		return res
	}
	return problemReportError(c, err)
}

// Status returns only a fixed scan state. Even a report manager may not
// inspect another person's pending upload.
func (h *ProblemReportImageHandler) Status(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return err
	}
	if p.ServiceAccount || p.Product != "" {
		return problemReportError(c, problemreport.ErrForbidden)
	}
	id, err := uuid.Parse(c.Params("mediaId"))
	if err != nil || id == uuid.Nil {
		return badID(c, "mediaId")
	}
	status, err := h.uploads.ProblemReportImageStatus(c.Context(), p, id)
	if err != nil {
		if errors.Is(err, media.ErrNotFound) {
			return problem(c, fiber.StatusNotFound, "Not Found")
		}
		return reportImageError(c, err)
	}
	switch status {
	case "scanning", "ready", "failed":
		return c.JSON(fiber.Map{"status": status})
	default:
		return problem(c, fiber.StatusInternalServerError, "Internal Server Error")
	}
}

// Links issues short-lived links for the caller, never for a nominated subject.
func (h *ProblemReportImageHandler) Links(c fiber.Ctx) error {
	p, id, ok, err := reportImageCaller(c)
	if !ok {
		return err
	}
	if bodyLen(c) != 0 {
		return badBody(c)
	}
	links, err := h.images.ImageLinks(c.Context(), p, id)
	if err != nil {
		return reportImageError(c, err)
	}
	if links == nil {
		links = []media.ReadLink{}
	}
	return c.Status(fiber.StatusCreated).JSON(links)
}

// Content requires both a personal session and a link for this exact
// report, image and person. Never redirect to the public Media route.
func (h *ProblemReportImageHandler) Content(c fiber.Ctx) error {
	p, id, ok, err := reportImageCaller(c)
	if !ok {
		return err
	}
	mediaID, err := uuid.Parse(c.Params("mediaId"))
	if err != nil || mediaID == uuid.Nil {
		return badID(c, "mediaId")
	}
	token, _ := c.Locals(reportImageToken{}).(string)
	if token == "" {
		return reportImageError(c, media.ErrLinkInvalid)
	}
	ctx, cancel := context.WithTimeout(c.Context(), contentStreamTimeout)
	content, err := h.images.OpenImage(ctx, p, id, mediaID, token, clientip.FromCtx(c, h.trustedProxies))
	if err != nil {
		cancel()
		return reportImageError(c, err)
	}
	if content.Body == nil || content.Size <= 0 || content.Size > 10<<20 || (content.Type != "image/png" && content.Type != "image/jpeg") {
		cancel()
		if content.Body != nil {
			_ = content.Body.Close()
		}
		return problem(c, fiber.StatusInternalServerError, "Internal Server Error")
	}
	c.Set(fiber.HeaderContentType, content.Type)
	c.Set(fiber.HeaderContentDisposition, "attachment")
	c.Set(fiber.HeaderContentSecurityPolicy, "default-src 'none'; sandbox")
	logf := privateLogf(c.Context(), nil)
	return c.SendStream(&streamBody{body: content.Body, close: func() error {
		cancel()
		return content.Body.Close()
	}, failed: func(error) { logf("problem report image stream ended early") }}, int(content.Size))
}
