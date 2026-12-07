package handlers

import (
	"errors"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// directCompletingRetrySeconds is the Retry-After of upload_completing: a
// completion takes seconds.
const directCompletingRetrySeconds = 5

// startUploadBody is the body of POST /v1/uploads.
type startUploadBody struct {
	Purpose string                `json:"purpose"`
	Name    string                `json:"name"`
	Size    int64                 `json:"size"`
	Limits  *media.NarrowedLimits `json:"limits"`
} //	@name	DirectUploadStart

// completeUploadBody is the body of POST /v1/uploads/{id}/complete: every
// part, in order, with the ETag storage answered its PUT with.
type completeUploadBody struct {
	Parts []media.UploadedPart `json:"parts"`
} //	@name	DirectUploadCompletion

// StartUpload starts a Direct upload: 201 with the upload and a presigned
// address for every part. The answer carries those addresses, so it is
// never stored by a cache, and nothing logs it.
//
//	@Summary		Parçalı yüklemeyi başlat
//	@Description	Büyük bir dosyanın tarayıcıdan doğrudan depoya parça parça gönderileceği yüklemeyi başlatır ve 201 ile yüklemeyi, her parça için imzalı adresle döner. Parçalar 16 MiB'tır; her parçanın adresine tam olarak parçanın size değeri kadar bayt PUT edilir ve yanıttaki ETag saklanır. Parça adresleri bir saat, yükleme 12 saat geçerlidir; yanıt önbelleğe alınmaz. size dosyanın tam bayt sayısıdır; limits amacın türlerini ve en büyük boyutunu yalnız daraltabilir.
//	@Description
//	@Description	Amaçlar: club_file (PDF, ZIP; 1 GiB) ve video (MP4; 2 GiB) etkinlik oluşturabilen ya da ortak düzenleyen için, news_file (PDF; 50 MiB) haber yazarı için; yalnız bu ortamda parçalı yüklemeye açılmış amaçlar kullanılabilir, özel amaçlar kullanılamaz. Kişi başına parçalı yükleme sınırı (aynı anda 3 açık yükleme, günde 10 GiB; ortama göre değişebilir) tek adımlı yüklemeninkinden ayrıdır.
//	@Description
//	@Description	Yetki: kişi token'ı; her amaçta yukarıda yazan kişiler.
//	@ID				startDirectUpload
//	@Tags			Medya
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		startUploadBody	true	"Amaç, dosya adı, boyut ve isteğe bağlı daraltılmış sınırlar"
//	@Success		201		{object}	media.DirectUpload
//	@Failure		400		{object}	openapi.Problem	"Gövde ya da boyut geçersiz; amaç bilinmiyor (purpose_unknown), amaç POST /media ile tek adımda yüklenir (purpose_requires_single_step), sınırlar amacınkinden geniş (media_limits_too_wide, allowedTypes, maxBytes), dosya adı geçersiz (media_name_invalid)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Kişi bu amaçla yükleyemez (purpose_forbidden) ya da hesap silinmekte"
//	@Failure		413		{object}	openapi.Problem	"Boyut amacın ya da daraltılmış sınırın üstünde (media_too_large, maxBytes)"
//	@Failure		422		{object}	openapi.Problem	"Amaç bu ortamda parçalı yüklemeye açık değil ya da kullanılamıyor (purpose_not_available), özel medya bu ortamda kapalı (private_media_disabled)"
//	@Failure		429		{object}	openapi.Problem	"Kişinin parçalı yükleme sınırı aşıldı (media_rate_limited; limit, maxOpenUploads, maxDailyBytes, retryAfterSeconds)"
//	@Failure		503		{object}	openapi.Problem	"Parçalı yükleme bu ortamda kurulu değil (direct_upload_unavailable)"
//	@Router			/uploads [post]
func (h *MediaHandler) StartUpload(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return mediaError(c, err)
	}
	var body startUploadBody
	if err := c.Bind().JSON(&body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	upload, err := h.svc.StartDirectUpload(c.Context(), p, media.DirectUploadRequest{
		Purpose: body.Purpose, Name: body.Name, Size: body.Size, Limits: body.Limits,
	})
	if err != nil {
		return directUploadError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.Status(fiber.StatusCreated).JSON(upload)
}

// UploadParts answers the uploader with the parts storage holds and new
// addresses for the others: an interrupted upload continues from there.
//
//	@Summary		Yüklemenin parçalarını yeniden al
//	@Description	Kesilen parçalı yüklemeyi sürdürmek için depodaki parçaları (uploaded, ETag'leriyle) ve kalan parçalar için yeni imzalı adresleri döner. Amaç bu ortamda parçalı yüklemeye kapatıldıysa yükleme sonlanır. Yanıt önbelleğe alınmaz.
//	@Description
//	@Description	Yetki: yalnız yüklemeyi başlatan kişi; başkasının, biten ya da süresi geçen yükleme yokmuş gibi yanıtlanır.
//	@ID				listDirectUploadParts
//	@Tags			Medya
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Yükleme kimliği"	format(uuid)
//	@Success		200	{object}	media.DirectUpload
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Yükleme yok, kişinin değil ya da bitti"
//	@Failure		409	{object}	openapi.Problem	"Yükleme şu an tamamlanıyor (upload_completing, retryAfterSeconds)"
//	@Failure		422	{object}	openapi.Problem	"Amaç parçalı yüklemeye artık açık değil, yükleme sonlandı (purpose_not_available)"
//	@Failure		503	{object}	openapi.Problem	"Parçalı yükleme bu ortamda kurulu değil (direct_upload_unavailable)"
//	@Router			/uploads/{id}/parts [post]
func (h *MediaHandler) UploadParts(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return mediaError(c, err)
	}
	upload, err := h.svc.DirectUploadParts(c.Context(), p, parsedID(c.Params("id")))
	if err != nil {
		return directUploadError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(upload)
}

// CompleteUpload completes a Direct upload: 201 with the Media it created,
// as POST /v1/media answers. A completion retried after its answer was lost
// answers the same Media.
//
//	@Summary		Parçalı yüklemeyi tamamla
//	@Description	Gönderilen parçaları (her biri sırayla, PUT yanıtındaki ETag'le) birleştirir; boyutu ve dosyanın türünü ilk baytlarından denetler, medyayı oluşturur ve POST /media gibi 201 ile döner. Yanıtı kaybolan tamamlama yeniden gönderilirse aynı medya döner. Virüs taramalı amaçta medya scanning durumunda başlar ve temiz bulununca sunulur; amacın reddettiği dosya yüklemeyi sonlandırır ve yeni bir yükleme başlatılmalıdır.
//	@Description
//	@Description	Yetki: yalnız yüklemeyi başlatan kişi.
//	@ID				completeDirectUpload
//	@Tags			Medya
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string				true	"Yükleme kimliği"	format(uuid)
//	@Param			body	body		completeUploadBody	true	"Bütün parçalar, sırayla, ETag'leriyle"
//	@Success		201		{object}	media.Media
//	@Failure		400		{object}	openapi.Problem	"Gövde geçersiz; parçalar depodakiler değil (upload_parts_mismatch); amaç artık bilinmiyor (purpose_unknown)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Kişi bu amaçla artık yükleyemez (purpose_forbidden) ya da hesap silinmekte"
//	@Failure		404		{object}	openapi.Problem	"Yükleme yok, kişinin değil ya da bitti"
//	@Failure		409		{object}	openapi.Problem	"Başka bir istek tamamlıyor; birkaç saniye sonra yeniden denenebilir (upload_completing, retryAfterSeconds)"
//	@Failure		413		{object}	openapi.Problem	"Boyut amacın sınırının üstünde (media_too_large, maxBytes)"
//	@Failure		415		{object}	openapi.Problem	"Dosyanın türü amaca uymuyor (media_type_not_allowed, allowedTypes)"
//	@Failure		422		{object}	openapi.Problem	"Depodaki dosya bildirilen boyutta değil (upload_size_mismatch, declaredSize, size); amaç kullanılamıyor (purpose_not_available)"
//	@Failure		503		{object}	openapi.Problem	"Tamamlama süresini aştı, yeniden denenebilir (upload_claim_lost, retryAfterSeconds); parçalı yükleme bu ortamda kurulu değil (direct_upload_unavailable)"
//	@Router			/uploads/{id}/complete [post]
func (h *MediaHandler) CompleteUpload(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return mediaError(c, err)
	}
	var body completeUploadBody
	if err := c.Bind().JSON(&body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	created, err := h.svc.CompleteDirectUpload(c.Context(), p, parsedID(c.Params("id")), body.Parts)
	if err != nil {
		return directUploadError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

// directUploadError answers a refused Direct upload: the purpose's refusals
// as for POST /v1/media, and Direct upload's own, its budget's included.
func directUploadError(c fiber.Ctx, err error) error {
	if errors.Is(err, media.ErrDirectUploadClaimLost) {
		// Core was too slow and its lease ran out: its failure, and worth a
		// retry, which may complete the upload or find its Media.
		c.Set(fiber.HeaderRetryAfter, strconv.Itoa(directCompletingRetrySeconds))
		return problemWithFields(c, fiber.StatusServiceUnavailable, "Service Unavailable",
			"The completion took longer than its lease and was let go. Retry: the upload may still be completed, or answer the Media another completion created; if it is gone, start a new one.",
			"upload_claim_lost", fiber.Map{"retryAfterSeconds": directCompletingRetrySeconds})
	}
	var limit *media.DirectUploadLimitRefusal
	if errors.As(err, &limit) {
		return directUploadLimited(c, *limit)
	}
	var size *media.DirectUploadRefusal
	switch {
	case errors.As(err, &size):
		return problemWithFields(c, fiber.StatusUnprocessableEntity, "Unprocessable Content",
			"The stored file is not the size the upload declared. The upload is ended; start a new one.",
			"upload_size_mismatch", fiber.Map{"declaredSize": size.DeclaredSize, "size": size.Size})
	case errors.Is(err, media.ErrDirectUploadPartsMismatch):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request",
			"The parts are not the parts storage holds for this upload: send every part, in order, with the ETag its upload answered. POST /v1/uploads/{id}/parts lists them.",
			"upload_parts_mismatch", nil)
	case errors.Is(err, media.ErrDirectUploadCompleting):
		c.Set(fiber.HeaderRetryAfter, strconv.Itoa(directCompletingRetrySeconds))
		return problemWithFields(c, fiber.StatusConflict, "Conflict",
			"Another request is completing this upload. Retry in a few seconds: once it is done, the completion answers its Media.",
			"upload_completing", fiber.Map{"retryAfterSeconds": directCompletingRetrySeconds})
	case errors.Is(err, media.ErrDirectUploadUnavailable):
		return problemWithFields(c, fiber.StatusServiceUnavailable, "Service Unavailable",
			"Direct upload is not available on this core.", "direct_upload_unavailable", nil)
	}
	return mediaError(c, err)
}

// directUploadLimited answers 429 with the Direct upload limit hit and the
// person's whole Direct upload budget, as uploadRateLimited does for
// single-step uploads.
func directUploadLimited(c fiber.Ctx, refusal media.DirectUploadLimitRefusal) error {
	seconds := int64(refusal.RetryAfter / time.Second)
	c.Set(fiber.HeaderRetryAfter, strconv.FormatInt(seconds, 10))
	return problemWithFields(c, fiber.StatusTooManyRequests, "Too Many Requests",
		"The person's Direct upload limit is reached; retry after the given seconds.", "media_rate_limited", fiber.Map{
			"limit":             string(refusal.Limit),
			"maxOpenUploads":    refusal.Limits.MaxOpen,
			"maxDailyBytes":     refusal.Limits.DailyBytes,
			"retryAfterSeconds": seconds,
		})
}
