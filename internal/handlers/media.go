package handlers

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/clientip"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

type MediaHandler struct {
	svc                 media.Service
	trustedProxies      clientip.Ranges
	problemReportImages bool
	// screenshots is each person's budget for problem report screenshots.
	screenshots *media.UploadLimiter
	// logf is nil: the default logger with the request's ids
	// (privateLogf); a test reads what would be logged.
	logf func(format string, args ...any)
}

func NewMediaHandler(svc media.Service) *MediaHandler {
	return &MediaHandler{svc: svc}
}

func (h *MediaHandler) EnableProblemReportImages() {
	h.problemReportImages = true
	h.screenshots = media.NewUploadLimiter(media.ProblemReportImageLimits(), time.Now)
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
	case errors.Is(err, media.ErrCMSEditorsUnknown):
		return true, problemWithFields(c, fiber.StatusUnprocessableEntity, "Unprocessable Content",
			"Only a CMS editor may upload for this purpose, and core cannot tell now who is one: Keycloak could not be read, or no site is configured (CMS_SITES). Nothing is stored.",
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
	if handled, problemErr := privateProblem(c, err, nil); handled {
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
		return problemCode(c, fiber.StatusGone, "Gone", "media_purged")
	case errors.Is(err, media.ErrPurgeInProgress):
		return problemCode(c, fiber.StatusConflict, "Conflict", "media_purge_in_progress")
	case errors.Is(err, media.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "media_invalid")
	default:
		return err
	}
}

// mediaUploadForm is POST /v1/media's form, for the document: the file, and
// the Media purpose it is uploaded for.
type mediaUploadForm struct {
	File    []byte `json:"file" swaggertype:"string" format:"binary" validate:"required"`
	Purpose string `json:"purpose" example:"cms_image"`
	// App is the application a problem report screenshot is for; sent only
	// with purpose problem_report_image.
	App string `json:"app,omitempty" example:"skyapp"`
} //	@name	MediaUploadForm

// Upload is POST /v1/media: a file sent through core, for a Media purpose or
// without one.
//
//	@Summary		Medya yükle
//	@Description	Çok parçalı formun file alanındaki dosyayı tek adımda saklar ve Medya kaydını 201 ile döner. purpose alanı (yalnız form gövdesinden okunur, sorgudaki sayılmaz) Medya amaç kataloğundaki bir amaçtır; dosyanın türü içeriğinden anlaşılır, adı ve bildirilen türü sayılmaz. Tek adımlı amaçlar: profile_picture (JPEG, PNG, WebP, GIF; 5 MiB; her kişi), event_cover ve event_gallery (resim ya da SVG; 10 MiB; etkinlik oluşturabilen ya da Ortak düzenleyici), cms_image (resim ya da SVG; 10 MiB; bir sitenin CMS editörü), cms_file (PDF; 20 MiB; her kişi), news_image (resim; 10 MiB; haber yazarı), team_logo (PNG, WebP; 1 MiB; her kişi; kare olması ekibe bağlanırken aranır), certificate_asset (PNG, JPEG, PDF; 20 MiB; sertifika şablonu oluşturabilen, etkinlik düzenleyebilen ya da Ortak düzenleyici) ve certificate_font (TTF, OTF, WOFF2; 10 MiB; sertifika şablonu oluşturabilen) özel; answer_file (PDF, JPEG, PNG, DOCX; 50 MiB; her kişi) ve answer_file_guest (PDF, JPEG, PNG; 50 MiB; yalnız media:attach taşıyan Forms servis hesabı) özel ve virüs taramalı; team_submission (PDF, JPEG, PNG, DOCX, ZIP; 50 MiB; çalışma alanı açıkken kişi) ve team_resource (PDF, JPEG, PNG, DOCX, PPTX, ZIP; 50 MiB; çalışma alanı açıkken kişi) özel ve taramalı; competition_submission (PDF, JPEG, PNG, DOCX, PPTX, ZIP; 50 MiB; COMPETITION_SUBMISSIONS açıkken kişi) yarışma teslimidir, özel ve taramalıdır; problem_report_image (PNG, JPEG; 10 MiB; yalnız PROBLEM_REPORT_IMAGES açıkken, kişi) sorun bildirimi ekran görüntüsüdür, özel ve taramalıdır, yeniden kodlanır ve konum ile cihaz bilgisi silinir; bir kişi her sunucu kopyasında 24 saatte en çok 30 ekran görüntüsü yükler, aşınca 429 media_rate_limited döner. Bu amaçta app alanı uygulama adını (skyapp) taşır; purpose ve app form gövdesinde birer kez gelir, sorgu dizesindeki ya da farklı yazılmış bir purpose isteği 400 ile reddettirir. club_file, news_file ve video Doğrudan yüklemeyle (POST /uploads) gönderilir. purpose yoksa dosya eski kurallarla saklanır: resim en çok 10 MiB, PDF ve başka dosya en çok 20 MiB, adında uzantı gerekir. İstek gövdesi en çok 50 MiB. Özel Medyanın adresi (url) yoktur, okuma bağlantısıyla açılır. Kişi başına yükleme bütçesi (10 dakikada 100 yükleme, günde 2 GiB; sunucuda değişebilir) aşılınca 429 media_rate_limited (Retry-After; limit, maxUploads, uploadWindowSeconds, maxDailyBytes, retryAfterSeconds); core'un kendi hatasıyla biten yükleme bütçeden düşülmez. Amaç reddinde problem gövdesi purpose'u ve düzeltmek için gerekeni (allowedTypes, maxBytes, maxPixels) taşır.
//	@ID				uploadMedia
//	@Tags			Medya
//	@Security		keycloak
//	@Accept			multipart/form-data
//	@Produce		json
//	@Param			body	body		mediaUploadForm	true	"Dosya (file), isteğe bağlı amaç (purpose) ve ekran görüntüsünün uygulaması (app)"
//	@Success		201		{object}	media.Media
//	@Failure		400		{object}	openapi.Problem	"Dosya yok ya da boş ya da eski kurallara uymuyor; amaç bilinmiyor (purpose_unknown), amaç Doğrudan yüklemeyle gönderilir (purpose_requires_direct_upload), dosya adı geçersiz (media_name_invalid), ekran görüntüsünün purpose ya da app alanı belirsiz (invalid_body)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Kişi bu amaçla yükleyemez (purpose_forbidden) ya da hesap silinmekte"
//	@Failure		413		{object}	openapi.Problem	"Dosya amacın sınırından büyük (media_too_large, maxBytes) ya da resim piksel sınırını aşıyor (media_image_too_large, maxPixels)"
//	@Failure		415		{object}	openapi.Problem	"Dosyanın türü amaca uymuyor (media_type_not_allowed, allowedTypes)"
//	@Failure		422		{object}	openapi.Problem	"Özel Medya kapalı (private_media_disabled) ya da amaç burada kullanılamıyor: bağlayacak ürün yok, tarayıcı yok ya da kişinin CMS editörü olup olmadığı şu an okunamıyor (purpose_not_available)"
//	@Failure		429		{object}	openapi.Problem	"Kişinin yükleme bütçesi aşıldı (media_rate_limited)"
//	@Failure		503		{object}	openapi.Problem	"core başka resimleri çözüyor, yeniden deneyin (media_busy, retryAfterSeconds) ya da özel Medya deposuna ulaşılamıyor (private_media_unavailable)"
//	@Router			/media [post]
func (h *MediaHandler) Upload(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return mediaError(c, err)
	}
	header, err := c.FormFile("file")
	if err != nil || header == nil {
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "file_required")
	}
	// With report screenshots off, the purpose is read as it always was:
	// the media service does not know the screenshot purpose.
	purpose, app := formPurpose(c), ""
	if h.problemReportImages {
		var valid bool
		if purpose, app, valid = uploadPurpose(c); !valid {
			return badBody(c)
		}
		if purpose == media.PurposeProblemReportImage {
			c.Set(fiber.HeaderCacheControl, "no-store")
			if p.ServiceAccount || p.Product != "" {
				return mediaError(c, media.ErrForbidden)
			}
		}
	}
	f, err := header.Open()
	if err != nil {
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "file_unreadable")
	}
	defer f.Close()
	data, err := readUploadedFile(f, header.Size)
	if err != nil {
		return err
	}
	var created media.Media
	var charge media.UploadCharge
	if h.problemReportImages && purpose == media.PurposeProblemReportImage {
		id, parseErr := uuid.Parse(p.ID)
		if parseErr != nil {
			return mediaError(c, media.ErrForbidden)
		}
		var refusal *media.UploadLimitRefusal
		if charge, refusal = h.screenshots.Admit(id, int64(len(data))); refusal != nil {
			return uploadRateLimited(c, *refusal)
		}
	}
	if purpose != "" {
		created, err = h.svc.UploadForPurpose(c.Context(), p, purpose, media.UploadedFile{
			Name: header.Filename, ContentType: header.Header.Get("Content-Type"), Data: data,
			ProblemReportApp: app,
		})
	} else {
		// Without a purpose the Media is legacy, under the rules Media
		// uploaded without a purpose have always had.
		created, err = h.svc.Upload(c.Context(), p, header.Filename, header.Header.Get("Content-Type"), data)
	}
	if err != nil {
		answered := mediaError(c, err)
		if answered != nil || c.Response().StatusCode() >= fiber.StatusInternalServerError {
			// Core's failure, not the person's.
			charge.Refund()
		}
		return answered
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

// uploadPurpose reads the purpose and app while report screenshots are on.
// Both come from the multipart body. A screenshot must never fall back to
// a public purpose through a second purpose field or the query string.
func uploadPurpose(c fiber.Ctx) (string, string, bool) {
	// A query cannot select a purpose. If a caller put the private purpose
	// there by mistake, refuse it instead of storing a public legacy file.
	for key, value := range c.Request().URI().QueryArgs().All() {
		if strings.EqualFold(strings.TrimSpace(string(key)), "purpose") && strings.EqualFold(strings.TrimSpace(string(value)), media.PurposeProblemReportImage) {
			return "", "", false
		}
	}
	form, err := c.MultipartForm()
	if err != nil || form == nil {
		return "", "", false
	}
	for key := range form.File {
		if strings.EqualFold(strings.TrimSpace(key), "purpose") || strings.EqualFold(strings.TrimSpace(key), "app") {
			return "", "", false
		}
	}
	for key := range form.Value {
		if (strings.EqualFold(strings.TrimSpace(key), "purpose") && key != "purpose") || (strings.EqualFold(strings.TrimSpace(key), "app") && key != "app") {
			return "", "", false
		}
	}
	purposes, apps := form.Value["purpose"], form.Value["app"]
	for _, purpose := range purposes {
		if strings.EqualFold(strings.TrimSpace(purpose), media.PurposeProblemReportImage) {
			if purpose != media.PurposeProblemReportImage || len(purposes) != 1 || len(apps) != 1 ||
				apps[0] == "" || strings.TrimSpace(apps[0]) != apps[0] {
				return "", "", false
			}
			return purpose, apps[0], true
		}
	}
	if len(apps) != 0 {
		return "", "", false
	}
	if len(purposes) == 0 {
		return "", "", true
	}
	return purposes[0], "", true
}

// Get is GET /v1/media/{id}: a Media's metadata.
//
//	@Summary		Medyayı getir
//	@Description	Arşivde olmayan Medyanın kaydı. Yükleyen (uploadedBy), dosya adı (name) ve arşivleyen (deletedBy) kişisel veridir: yalnız Medya yöneticisine (media:manage ya da ADMIN, YK grubu, Privileged okuyucu DK, global:read), yükleyene ve amacın sahibi ürünün servis hesabına döner; başka girişli kişi kaydın geri kalanını alır. Token göndermeden de çağrılabilir: o zaman yalnız gösterim alanları döner (id, type, url, size, kind, width, height, sizes, coverColors, createdAt, updatedAt). Özel Medya yalnız Medya yöneticisine (media:manage ya da ADMIN, YK grubu, Privileged okuyucu DK, global:read), amacının sahibi ürünün servis hesabına ve tarama bitene dek (pending, scanning, rejected) yükleyene görünür, başkasına 404; adresi (url) hiç yoktur.
//	@ID				getMedia
//	@Tags			Medya
//	@Security		keycloak
//	@Security
//	@Produce		json
//	@Param			id	path		string	true	"Medya kimliği"	format(uuid)
//	@Success		200	{object}	media.Media
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Gönderilen token geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Medya yok, arşivde ya da görülemeyen özel Medya"
//	@Router			/media/{id} [get]
func (h *MediaHandler) Get(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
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
//	@Description	Bütün Medya kayıtları, sayfasız. lifecycle ile arşivdekiler de istenebilir. Yetki: media:manage (ya da ADMIN, YK grubu) ya da Privileged okuyucu (DK, global:read); servis hesabı listeleyemez.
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
		return badQuery(c, "lifecycle")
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
//	@Description	Arşivlenmiş Medyayı geri alır ve kaydını döner; arşivde değilse olduğu gibi döner. Geri alınan Medyanın bağlanmamışsa silinme süresi amacına göre yeniden başlar. Dosyası silinmişse 410, silinmekteyse 409. Yetki: media:manage (ya da ADMIN, YK grubu); Privileged okuyucu (DK) ve servis hesabı geri alamaz.
//	@ID				restoreMedia
//	@Tags			Medya
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Medya kimliği"	format(uuid)
//	@Success		200	{object}	media.Media
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Medya yönetme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Medya yok"
//	@Failure		409	{object}	openapi.Problem	"Dosyası silinmekte"
//	@Failure		410	{object}	openapi.Problem	"Dosyası silinmiş"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/media/{id}/restore [post]
func (h *MediaHandler) Restore(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return mediaError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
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
//	@Description	Medyayı arşive alır; dosyası silinme süresi dolana dek durur ve POST /media/{id}/restore ile geri alınabilir. Arşivdekini yeniden arşivlemek de 204. Yetki: media:manage (ya da ADMIN, YK grubu); Privileged okuyucu (DK) ve servis hesabı arşivleyemez.
//	@ID				deleteMedia
//	@Tags			Medya
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Medya kimliği"	format(uuid)
//	@Success		204	"Arşivlendi"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Medya yönetme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Medya yok"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/media/{id} [delete]
func (h *MediaHandler) Delete(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return mediaError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	if err := h.svc.Delete(c.Context(), p, id); err != nil {
		return mediaError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}
