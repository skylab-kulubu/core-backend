package handlers

import (
	"encoding/json"
	"errors"
	"log"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/clientip"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

type MediaHandler struct {
	svc            media.Service
	trustedProxies clientip.Ranges
	// logf is log.Printf; a test reads what would be logged.
	logf func(format string, args ...any)
}

func NewMediaHandler(svc media.Service) *MediaHandler {
	return &MediaHandler{svc: svc, logf: log.Printf}
}

// mediaBusyRetrySeconds is the Retry-After of media_busy.
const mediaBusyRetrySeconds = 5

// purposeProblem answers an upload its Media purpose refused: problem+json
// with a stable code and what the caller needs to fix the upload. It also
// answers an upload that waited too long for a decoding slot (503
// media_busy) and a file name core does not keep (400 media_name_invalid).
// handled is false for any other error.
func purposeProblem(c fiber.Ctx, err error) (handled bool, _ error) {
	if errors.Is(err, media.ErrDecodeBusy) {
		// Nothing is stored; the same upload succeeds once other images
		// are decoded.
		c.Set(fiber.HeaderRetryAfter, strconv.Itoa(mediaBusyRetrySeconds))
		return true, problemWithFields(c, fiber.StatusServiceUnavailable, "Service Unavailable",
			"Core is busy decoding other images; retry the upload.", "media_busy",
			fiber.Map{"retryAfterSeconds": mediaBusyRetrySeconds})
	}
	if errors.Is(err, media.ErrNameInvalid) {
		// Whichever way the file was uploaded, with a purpose or without.
		return true, problemWithFields(c, fiber.StatusBadRequest, "Bad Request",
			"The file name carries a control character or a bidirectional formatting control (such as a right-to-left override). Rename the file and upload it again.",
			"media_name_invalid", nil)
	}
	var refusal *media.PurposeRefusal
	if !errors.As(err, &refusal) {
		return false, nil
	}
	fields := fiber.Map{"purpose": refusal.Purpose}
	switch {
	case errors.Is(err, media.ErrLimitsTooWide):
		fields["allowedTypes"] = refusal.AllowedTypes
		fields["maxBytes"] = refusal.MaxBytes
		return true, problemWithFields(c, fiber.StatusBadRequest, "Bad Request",
			"The limits are wider than the purpose's: they may only narrow its types and maximum size.", "media_limits_too_wide", fields)
	case errors.Is(err, media.ErrPurposeUnknown):
		return true, problemWithFields(c, fiber.StatusBadRequest, "Bad Request",
			"The purpose is not in the Media purpose catalogue.", "purpose_unknown", fields)
	case errors.Is(err, media.ErrTypeNotAllowed):
		fields["allowedTypes"] = refusal.AllowedTypes
		return true, problemWithFields(c, fiber.StatusUnsupportedMediaType, "Unsupported Media Type",
			"The file's content is not a type this purpose accepts.", "media_type_not_allowed", fields)
	case errors.Is(err, media.ErrImageTooLarge):
		fields["maxPixels"] = refusal.MaxPixels
		return true, problemWithFields(c, fiber.StatusRequestEntityTooLarge, "Content Too Large",
			"The image has more pixels than core decodes.", "media_image_too_large", fields)
	case errors.Is(err, media.ErrTooLarge):
		fields["maxBytes"] = refusal.MaxBytes
		return true, problemWithFields(c, fiber.StatusRequestEntityTooLarge, "Content Too Large",
			"The file is larger than this purpose allows.", "media_too_large", fields)
	case errors.Is(err, media.ErrPurposeForbidden):
		return true, problemWithFields(c, fiber.StatusForbidden, "Forbidden",
			"The caller may not upload Media for this purpose.", "purpose_forbidden", fields)
	case errors.Is(err, media.ErrPrivateMediaDisabled):
		// Not 503: nothing here is transient; 503 is an unreachable key
		// service (private_media_unavailable).
		return true, problemWithFields(c, fiber.StatusUnprocessableEntity, "Unprocessable Content",
			"Private Media is not enabled; this purpose cannot be uploaded.", "private_media_disabled", fields)
	case errors.Is(err, media.ErrPurposeNeedsScanner):
		return true, problemWithFields(c, fiber.StatusUnprocessableEntity, "Unprocessable Content",
			"This purpose needs a malware scan before its Media can be opened, and core has no scanner configured. Nothing is stored.",
			"purpose_not_available", fields)
	case errors.Is(err, media.ErrDirectUploadSwitchedOff):
		return true, problemWithFields(c, fiber.StatusUnprocessableEntity, "Unprocessable Content",
			"Direct upload of this purpose is not switched on here (MEDIA_DIRECT_UPLOAD_PURPOSES). Nothing is stored.",
			"purpose_not_available", fields)
	case errors.Is(err, media.ErrDirectUploadPrivate):
		return true, problemWithFields(c, fiber.StatusUnprocessableEntity, "Unprocessable Content",
			"A private purpose cannot be sent by Direct upload yet. Nothing is stored.", "purpose_not_available", fields)
	case errors.Is(err, media.ErrPurposeNotAvailable):
		// Like private_media_disabled: nothing is stored, and retrying does
		// not help until a product attaches these Media.
		return true, problemWithFields(c, fiber.StatusUnprocessableEntity, "Unprocessable Content",
			"Nothing can attach Media of this purpose yet: the product that attaches them has no service account core accepts, or none is named. The file would only wait for its expiry.",
			"purpose_not_available", fields)
	case errors.Is(err, media.ErrDirectUploadOnly):
		return true, problemWithFields(c, fiber.StatusBadRequest, "Bad Request",
			"This purpose is uploaded by Direct upload, not through this endpoint.", "purpose_requires_direct_upload", fields)
	case errors.Is(err, media.ErrSingleStepOnly):
		return true, problemWithFields(c, fiber.StatusBadRequest, "Bad Request",
			"This purpose is uploaded through POST /v1/media, not by Direct upload.", "purpose_requires_single_step", fields)
	default:
		return false, nil
	}
}

func mediaError(c fiber.Ctx, err error) error {
	if handled, problemErr := purposeProblem(c, err); handled {
		return problemErr
	}
	if handled, problemErr := privateProblem(c, err, log.Printf); handled {
		return problemErr
	}
	switch {
	case errors.Is(err, fiber.ErrUnauthorized):
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	case errors.Is(err, media.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, media.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, media.ErrPurged):
		return problem(c, fiber.StatusGone, "Gone")
	case errors.Is(err, media.ErrPurgeInProgress):
		return problem(c, fiber.StatusConflict, "Conflict")
	case errors.Is(err, media.ErrInvalid):
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	default:
		return err
	}
}

// mediaUploadForm is POST /v1/media's form, for the document: the file, and
// the Media purpose it is uploaded for.
type mediaUploadForm struct {
	File    []byte `json:"file" swaggertype:"string" format:"binary" validate:"required"`
	Purpose string `json:"purpose" example:"cms_image"`
} //	@name	MediaUploadForm

// Upload is POST /v1/media: a file sent through core, for a Media purpose or
// without one.
//
//	@Summary		Medya yükle
//	@Description	Çok parçalı formun file alanındaki dosyayı tek adımda saklar ve medya kaydını 201 ile döner. purpose yalnız form gövdesinden okunur; dosyanın türü içeriğinden anlaşılır, adı ve bildirilen türü sayılmaz. purpose yoksa resim en çok 10 MiB, PDF ve öteki dosyalar en çok 20 MiB olabilir ve adda uzantı bulunmalıdır; istek gövdesi en çok 50 MiB'tır.
//	@Description
//	@Description	Tek adımlı amaçlar: profile_picture (JPEG, PNG, WebP, GIF; 5 MiB; her kişi); event_cover ve event_gallery (resim ya da SVG; 10 MiB; etkinlik oluşturabilen ya da ortak düzenleyen); cms_image (resim ya da SVG; 10 MiB) ve cms_file (PDF; 20 MiB), her kişi; news_image (resim; 10 MiB; haber yazarı). Özel amaçlar: certificate_asset (PNG, JPEG, PDF; 20 MiB; sertifika şablonu oluşturabilen, etkinlik düzenleyebilen ya da ortak düzenleyen) ve certificate_font (TTF, OTF, WOFF2; 10 MiB; sertifika şablonu oluşturabilen). Özel ve virüs taramalı amaçlar: answer_file (PDF, JPEG, PNG, DOCX; 50 MiB; her kişi), answer_file_guest (PDF, JPEG, PNG; 50 MiB; yalnız media:attach rolü taşıyan Forms servis hesabı) ve team_submission (PDF, JPEG, PNG, DOCX, ZIP; 50 MiB; ekip çalışma alanı açıkken kişi). club_file, news_file ve video parçalı yüklemeyle (POST /uploads) gönderilir. Özel medyanın adresi (url) yoktur, okuma bağlantısıyla açılır.
//	@Description
//	@Description	Kişi başına yükleme sınırı vardır: 10 dakikada 100 yükleme ve günde 2 GiB (ortama göre değişebilir); sunucu hatasıyla biten yükleme sayılmaz. Amaç reddinde problem gövdesi purpose'u ve düzeltmek için gerekeni (allowedTypes, maxBytes, maxPixels) taşır.
//	@Description
//	@Description	Yetki: kişi token'ı; her amaçta yukarıda yazan kişiler.
//	@ID				uploadMedia
//	@Tags			Medya
//	@Security		keycloak
//	@Accept			multipart/form-data
//	@Produce		json
//	@Param			body	body		mediaUploadForm	true	"Dosya (file) ve isteğe bağlı amaç (purpose)"
//	@Success		201		{object}	media.Media
//	@Failure		400		{object}	openapi.Problem	"Dosya yok, boş ya da amaçsız yükleme kurallarına uymuyor; amaç bilinmiyor (purpose_unknown), amaç parçalı yüklemeyle gönderilir (purpose_requires_direct_upload), dosya adı geçersiz (media_name_invalid)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Kişi bu amaçla yükleyemez (purpose_forbidden) ya da hesap silinmekte"
//	@Failure		413		{object}	openapi.Problem	"Dosya amacın sınırından büyük (media_too_large, maxBytes) ya da resim piksel sınırını aşıyor (media_image_too_large, maxPixels)"
//	@Failure		415		{object}	openapi.Problem	"Dosyanın türü amaca uymuyor (media_type_not_allowed, allowedTypes)"
//	@Failure		422		{object}	openapi.Problem	"Özel medya bu ortamda kapalı (private_media_disabled) ya da amaç bu ortamda kullanılamıyor (purpose_not_available)"
//	@Failure		429		{object}	openapi.Problem	"Kişinin yükleme sınırı aşıldı (media_rate_limited; limit, maxUploads, uploadWindowSeconds, maxDailyBytes, retryAfterSeconds)"
//	@Failure		503		{object}	openapi.Problem	"Sunucu şu an başka resimleri işliyor, istek yeniden denenebilir (media_busy, retryAfterSeconds) ya da özel medya deposuna ulaşılamıyor (private_media_unavailable)"
//	@Router			/media [post]
func (h *MediaHandler) Upload(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return mediaError(c, err)
	}
	header, err := c.FormFile("file")
	if err != nil || header == nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	f, err := header.Open()
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	defer f.Close()
	data, err := readUploadedFile(f, header.Size)
	if err != nil {
		return err
	}
	var created media.Media
	if purpose := formPurpose(c); purpose != "" {
		created, err = h.svc.UploadForPurpose(c.Context(), p, purpose, media.UploadedFile{
			Name: header.Filename, ContentType: header.Header.Get("Content-Type"), Data: data,
		})
	} else {
		// Without a purpose the Media is legacy, under the rules Media
		// uploaded without a purpose have always had.
		created, err = h.svc.Upload(c.Context(), p, header.Filename, header.Header.Get("Content-Type"), data)
	}
	if err != nil {
		return mediaError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

// formPurpose is the upload's purpose field. It is read from the multipart
// body only: a purpose in the query string is ignored.
func formPurpose(c fiber.Ctx) string {
	form, err := c.MultipartForm()
	if err != nil || form == nil || len(form.Value["purpose"]) == 0 {
		return ""
	}
	return form.Value["purpose"][0]
}

// Get is GET /v1/media/{id}: a Media's metadata.
//
//	@Summary		Medyayı getir
//	@Description	Arşivde olmayan medyanın kaydını döner. Yükleyen (uploadedBy), dosya adı (name) ve arşivleyen (deletedBy) alanları yalnız medya yöneticisine, yükleyene ve amacın sahibi ürünün servis hesabına gelir; öteki kişiler kaydın geri kalanını alır. Token gönderilmezse yalnız gösterim alanları döner: id, type, url, size, kind, width, height, sizes, coverColors, createdAt, updatedAt.
//	@Description
//	@Description	Özel medyanın adresi (url) yoktur. Özel medya yalnız medya yöneticisine, amacın sahibi ürünün servis hesabına ve tarama bitene dek (pending, scanning, rejected) yükleyene görünür; başkası için yokmuş gibi yanıtlanır.
//	@Description
//	@Description	Yetki: gerekmez; token gönderilirse geçerli olmalıdır. Medya yöneticisi media:manage rolü, ADMIN ya da YK grubudur; DK grubu ve global:read rolü de yönetici gibi okur.
//	@ID				getMedia
//	@Tags			Medya
//	@Security		keycloak
//	@Security
//	@Produce		json
//	@Param			id	path		string	true	"Medya kimliği"	format(uuid)
//	@Success		200	{object}	media.Media
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Gönderilen token geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Medya yok, arşivde ya da çağıranın göremediği özel medya"
//	@Router			/media/{id} [get]
func (h *MediaHandler) Get(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	p, callerErr := caller(c)
	got, err := h.svc.Get(c.Context(), p, id)
	if err != nil {
		return mediaError(c, err)
	}
	if callerErr != nil {
		return c.JSON(publicMediaView(got))
	}
	if !showsMediaDetails(h.svc, p, got) {
		return c.JSON(withoutUploader(got))
	}
	return c.JSON(got)
}

// withoutUploader is a media record without the personal data in it: who
// uploaded it, what they named the file and who archived it. Every other
// field stays, so a client that reads the purpose or the status keeps it.
func withoutUploader(m media.Media) map[string]any {
	raw, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	for _, field := range []string{"name", "uploadedBy", "deletedBy"} {
		delete(out, field)
	}
	return out
}

// showsMediaDetails reports whether p sees got whole (media.DetailReader);
// a service that cannot tell shows the fields that render it only.
func showsMediaDetails(svc media.Service, p authz.Principal, got media.Media) bool {
	reader, ok := svc.(media.DetailReader)
	return ok && reader.ShowsDetails(p, got)
}

// publicMedia is what a caller without a token sees of a media record:
// enough to render it, nothing about who uploaded it or what they named it.
// Until Media purpose ships, Answer files are still Media on this route.
type publicMedia struct {
	ID          uuid.UUID                     `json:"id"`
	Type        string                        `json:"type"`
	URL         string                        `json:"url"`
	Size        int64                         `json:"size"`
	Kind        string                        `json:"kind"`
	Width       int                           `json:"width,omitempty"`
	Height      int                           `json:"height,omitempty"`
	Sizes       map[string]media.ImageAddress `json:"sizes,omitempty"`
	CoverColors []string                      `json:"coverColors"`
	CreatedAt   time.Time                     `json:"createdAt"`
	UpdatedAt   time.Time                     `json:"updatedAt"`
}

func publicMediaView(m media.Media) publicMedia {
	return publicMedia{
		ID:          m.ID,
		Type:        m.Type,
		URL:         m.URL,
		Size:        m.Size,
		Kind:        m.Kind,
		Width:       m.Width,
		Height:      m.Height,
		Sizes:       m.Sizes,
		CoverColors: m.CoverColors,
		CreatedAt:   m.CreatedAt,
		UpdatedAt:   m.UpdatedAt,
	}
}

// List is GET /v1/media: every Media, for the people who manage them.
//
//	@Summary		Medyaları listele
//	@Description	Bütün medya kayıtlarını sayfalamadan döner; lifecycle ile arşivdekiler de istenebilir.
//	@Description
//	@Description	Yetki: media:manage rolü, ADMIN ya da YK grubu; DK grubu ve global:read rolü (yalnız okur). Servis hesabı 403 alır.
//	@ID				listMedia
//	@Tags			Medya
//	@Security		keycloak
//	@Produce		json
//	@Param			lifecycle	query		string	false	"current: güncel; inactive: arşiv; all: ikisi"	Enums(current,inactive,all)	default(current)
//	@Success		200			{array}		media.Media
//	@Failure		400			{object}	openapi.Problem	"lifecycle geçersiz"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Medyaları listeleme yetkisi yok"
//	@Router			/media [get]
func (h *MediaHandler) List(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return mediaError(c, err)
	}
	visibility, err := lifecycleVisibility(c)
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	var items []media.Media
	if visibility == lifecycle.CurrentOnly {
		items, err = h.svc.List(c.Context(), p)
	} else {
		items, err = h.svc.ListLifecycle(c.Context(), p, visibility)
	}
	if err != nil {
		return mediaError(c, err)
	}
	return c.JSON(items)
}

// Restore is POST /v1/media/{id}/restore: an archived Media back, while its
// file is not purged.
//
//	@Summary		Medyayı arşivden geri al
//	@Description	Arşivlenmiş medyayı geri alır ve kaydını döner; arşivde değilse olduğu gibi döner. Hiçbir kayda bağlı olmayan medyanın silinme süresi amacına göre yeniden başlar. Dosyası silinmekte ya da silinmiş medya geri alınamaz.
//	@Description
//	@Description	Yetki: media:manage rolü, ADMIN ya da YK grubu; DK grubu, global:read rolü ve servis hesabı 403 alır.
//	@ID				restoreMedia
//	@Tags			Medya
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Medya kimliği"	format(uuid)
//	@Success		200	{object}	media.Media
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Medyayı yönetme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Medya yok"
//	@Failure		409	{object}	openapi.Problem	"Dosyası silinmekte"
//	@Failure		410	{object}	openapi.Problem	"Dosyası silinmiş"
//	@Router			/media/{id}/restore [post]
func (h *MediaHandler) Restore(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return mediaError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	restored, err := h.svc.Restore(c.Context(), p, id)
	if err != nil {
		return mediaError(c, err)
	}
	return c.JSON(restored)
}

// Delete is DELETE /v1/media/{id}: the Media is archived, not deleted.
//
//	@Summary		Medyayı arşivle
//	@Description	Medyayı arşive alır; dosyası silinme süresi dolana dek saklanır ve POST /media/{id}/restore ile geri alınabilir. Arşivdeki medyayı yeniden arşivlemek de 204 döner.
//	@Description
//	@Description	Yetki: media:manage rolü, ADMIN ya da YK grubu; DK grubu, global:read rolü ve servis hesabı 403 alır.
//	@ID				deleteMedia
//	@Tags			Medya
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Medya kimliği"	format(uuid)
//	@Success		204	"Arşivlendi"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Medyayı yönetme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Medya yok"
//	@Router			/media/{id} [delete]
func (h *MediaHandler) Delete(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return mediaError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	if err := h.svc.Delete(c.Context(), p, id); err != nil {
		return mediaError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}
