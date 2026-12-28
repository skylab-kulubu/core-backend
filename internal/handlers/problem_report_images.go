package handlers

import (
	"context"
	"errors"
	"log"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/limiter"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/clientip"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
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

// reportImageCaller is the person and a path ID, refused as the other
// report routes refuse them.
func reportImageCaller(c fiber.Ctx, param string) (authz.Principal, uuid.UUID, bool, error) {
	p, err := problemReportCaller(c)
	if err != nil {
		return p, uuid.Nil, false, problemReportError(c, err)
	}
	id, ok := pathID(c, param)
	if !ok || id == uuid.Nil {
		return p, uuid.Nil, false, problemReportError(c, &problemreport.InvalidError{Fields: []string{param}})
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

// ProblemReportImageStatusPerMinute is how many scan states one person may
// ask for per minute: each answer reads the person from Keycloak. Polling
// each of three screenshots every ProblemReportImageStatusPollSeconds fits.
const (
	ProblemReportImageStatusPerMinute   = 60
	ProblemReportImageStatusPollSeconds = 3
)

// ProblemReportImageStatusLimit budgets the status route by the caller's
// token subject, like the SkyPass Wallet links. Requests without an
// identity pass through to the handler, which answers 401.
func ProblemReportImageStatusLimit() fiber.Handler {
	return limiter.New(limiter.Config{
		Max:        ProblemReportImageStatusPerMinute,
		Expiration: time.Minute,
		Next: func(c fiber.Ctx) bool {
			_, ok := c.Locals(authn.LocalsIdentity).(authn.Identity)
			return !ok
		},
		KeyGenerator: func(c fiber.Ctx) string {
			ident, _ := c.Locals(authn.LocalsIdentity).(authn.Identity)
			return ident.ID.String()
		},
		LimitReached: func(c fiber.Ctx) error {
			// The limiter has set Retry-After already.
			seconds, _ := strconv.Atoi(string(c.Response().Header.Peek(fiber.HeaderRetryAfter)))
			return problemWithFields(c, fiber.StatusTooManyRequests, "Too Many Requests",
				"Too many scan state requests; retry after the given seconds.", "problem_report_image_status_rate_limited",
				fiber.Map{"retryAfterSeconds": seconds})
		},
	})
}

// problemReportImageStatus is a screenshot's scan state before it is linked.
type problemReportImageStatus struct {
	Status string `json:"status" enums:"scanning,ready,failed" example:"ready"`
} //	@name	ProblemReportImageStatus

// Status is GET /v1/problem-reports/images/{mediaId}/status. It returns only
// a fixed scan state. Even a report manager may not inspect another
// person's pending upload.
//
//	@Summary		Ekran görüntüsünün tarama durumunu getir
//	@Description	PROBLEM_REPORT_IMAGES açıkken vardır. Yalnız görseli yükleyen kişi, görsel bir bildirime eklenmeden önce durumunu görür: scanning (virüs taraması sürüyor), ready (bildirime eklenebilir) ya da failed (tarama reddetti, dosya silindi). Başkasının görseli, bildirime eklenmiş, süresi dolmuş ya da hiç olmayan görsel aynı 404'ü alır. Dosya, adres ya da Medya kaydı dönmez. Yanıt önbelleğe alınmaz.
//	@Description	Her görsel için en sık üç saniyede bir sorun. Sınır kişi başına ve sunucu örneği başına dakikada 60 istektir; aşılınca 429 döner.
//	@ID				getProblemReportImageStatus
//	@Tags			Sorun bildirimleri
//	@Security		keycloak
//	@Produce		json
//	@Param			mediaId	path	string	true	"POST /media'nın döndürdüğü Medya kimliği (UUID)"
//	@Success		200	{object}	problemReportImageStatus
//	@Failure		400	{object}	openapi.Problem	"Geçersiz Medya kimliği (problem_report_invalid, fields)"
//	@Failure		401	{object}	openapi.Problem	"Oturum yok veya geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kişisel hesap gerekli (problem_report_forbidden)"
//	@Failure		404	{object}	openapi.Problem	"Görsel yok ya da bu kişinin bekleyen görseli değil; veya PROBLEM_REPORT_IMAGES kapalı"
//	@Failure		429	{object}	openapi.Problem	"Kişi başına, sunucu örneği başına dakikada 60 istek aşıldı (problem_report_image_status_rate_limited, retryAfterSeconds)"
//	@Header			429	{string}	Retry-After	"Yeniden denemeden önce beklenecek saniye"
//	@Failure		500	{object}	openapi.Problem	"Beklenmeyen hata"
//	@Router			/problem-reports/images/{mediaId}/status [get]
func (h *ProblemReportImageHandler) Status(c fiber.Ctx) error {
	p, id, ok, err := reportImageCaller(c, "mediaId")
	if !ok {
		return err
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
		return c.JSON(problemReportImageStatus{Status: status})
	default:
		obslog.Printf(c.Context(), log.Default(), "problem report image: unknown scan status %q", status)
		return problemCode(c, fiber.StatusInternalServerError, "Internal Server Error", "internal_error")
	}
}

// Links is POST /v1/problem-reports/{reportId}/images/links. It issues
// short-lived links for the caller, never for a nominated subject.
//
//	@Summary		Sorun bildiriminin ekran görüntülerine okuma bağlantısı al
//	@Description	PROBLEM_REPORT_IMAGES açıkken vardır. Kaydı okuyabilen kişi (bildiren, seçili ekip kapsamı, YK, ADMIN ve DK) her istekte güncel yetkisiyle denetlenir. Görseller gönderildikleri sırayla döner, görselsiz kayıtta boş dizi döner. Her bağlantı yalnız isteği yapan kişi içindir, beş dakika geçerlidir ve GET /problem-reports/{reportId}/images/{mediaId}/content adresini açar. Gövde gönderilmez. Yanıt önbelleğe alınmaz.
//	@ID				createProblemReportImageLinks
//	@Tags			Sorun bildirimleri
//	@Security		keycloak
//	@Produce		json
//	@Param			reportId	path	string	true	"Bildirim kimliği (UUID)"
//	@Success		201	{array}		media.ReadLink
//	@Failure		400	{object}	openapi.Problem	"Geçersiz bildirim kimliği ya da gövde (problem_report_invalid, fields)"
//	@Failure		401	{object}	openapi.Problem	"Oturum yok veya geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Bildirime erişim yok (problem_report_forbidden)"
//	@Failure		404	{object}	openapi.Problem	"Bildirim bulunamadı (problem_report_not_found) veya PROBLEM_REPORT_IMAGES kapalı"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB sınırını aşıyor (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Özel Medya kapalı (private_media_disabled)"
//	@Failure		500	{object}	openapi.Problem	"Beklenmeyen hata"
//	@Failure		503	{object}	openapi.Problem	"Erişim denetlenemedi (problem_report_unavailable) ya da özel Medya deposuna ulaşılamıyor (private_media_unavailable)"
//	@Router			/problem-reports/{reportId}/images/links [post]
func (h *ProblemReportImageHandler) Links(c fiber.Ctx) error {
	p, id, ok, err := reportImageCaller(c, "reportId")
	if !ok {
		return err
	}
	if bodyLen(c) != 0 {
		return problemReportError(c, &problemreport.InvalidError{Fields: []string{"body"}})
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

// Content is GET /v1/problem-reports/{reportId}/images/{mediaId}/content.
// It requires both a personal session and a link for this exact report,
// image and person. Never redirect to the public Media route.
//
//	@Summary		Sorun bildiriminin ekran görüntüsünü indir
//	@Description	PROBLEM_REPORT_IMAGES açıkken vardır. Hem oturum hem de aynı kişiye bu kayıt ve görsel için verilmiş okuma bağlantısının token'ı gerekir. Kayda erişim her açılışta yeniden denetlenir: ekip kapsamı daralır ya da kişi ekipten çıkarsa süresi dolmamış bağlantı da açılmaz. Görsel her zaman indirilir (Content-Disposition attachment) ve her açılış erişim kaydına yazılır. Token yalnız bu adreste kabul edilir ve günlüklere yazılmaz. Yanıt önbelleğe alınmaz.
//	@ID				downloadProblemReportImage
//	@Tags			Sorun bildirimleri
//	@Security		keycloak
//	@Produce		image/png,image/jpeg
//	@Param			reportId	path	string	true	"Bildirim kimliği (UUID)"
//	@Param			mediaId		path	string	true	"Görselin Medya kimliği (UUID)"
//	@Param			token		query	string	true	"Okuma bağlantısının token'ı"
//	@Success		200	{file}		binary	"PNG ya da JPEG"
//	@Header			200	{string}	Content-Disposition	"attachment"
//	@Failure		400	{object}	openapi.Problem	"Geçersiz kimlik (problem_report_invalid, fields)"
//	@Failure		401	{object}	openapi.Problem	"Oturum yok veya geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Bildirime erişim yok (problem_report_forbidden), token bu kişi ve görsel için değil (media_link_invalid) ya da süresi geçti (media_link_expired)"
//	@Failure		404	{object}	openapi.Problem	"Bildirim ya da görsel bulunamadı (problem_report_not_found) veya PROBLEM_REPORT_IMAGES kapalı"
//	@Failure		422	{object}	openapi.Problem	"Özel Medya kapalı (private_media_disabled)"
//	@Failure		500	{object}	openapi.Problem	"Beklenmeyen hata"
//	@Failure		503	{object}	openapi.Problem	"Erişim denetlenemedi (problem_report_unavailable) ya da özel Medya deposuna ulaşılamıyor (private_media_unavailable)"
//	@Router			/problem-reports/{reportId}/images/{mediaId}/content [get]
func (h *ProblemReportImageHandler) Content(c fiber.Ctx) error {
	p, id, ok, err := reportImageCaller(c, "reportId")
	if !ok {
		return err
	}
	mediaID, ok := pathID(c, "mediaId")
	if !ok || mediaID == uuid.Nil {
		return problemReportError(c, &problemreport.InvalidError{Fields: []string{"mediaId"}})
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
		obslog.Printf(c.Context(), log.Default(), "problem report image: unusable content: type %q, %d bytes", content.Type, content.Size)
		return problemCode(c, fiber.StatusInternalServerError, "Internal Server Error", "internal_error")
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
