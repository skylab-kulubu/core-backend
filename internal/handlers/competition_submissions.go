package handlers

import (
	"errors"
	"fmt"
	"log"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
)

// CompetitionSubmissionHandler serves what the Entrants hand in for a Stage
// (docs/competition-submissions.md, COMPETITION_SUBMISSIONS).
type CompetitionSubmissionHandler struct {
	svc *competition.Submissions
}

func NewCompetitionSubmissionHandler(svc *competition.Submissions) *CompetitionSubmissionHandler {
	return &CompetitionSubmissionHandler{svc: svc}
}

var submissionInputDetails = map[competition.InvalidReason]string{
	competition.ErrSubmissionEmpty:    "Teslim için en az bir bağlantı ya da dosya ekleyin.",
	competition.ErrTooManyLinks:       fmt.Sprintf("En fazla %d bağlantı ekleyin.", competition.MaxSubmissionLinks),
	competition.ErrLinkInvalid:        fmt.Sprintf("Bağlantı https:// ile başlamalı, boşluk ve kullanıcı adı içermemeli, en fazla %d karakter olmalı.", competition.MaxSubmissionLinkRunes),
	competition.ErrLinksNotTaken:      "Bu aşamada bağlantı teslim edilmiyor.",
	competition.ErrTooManyFiles:       "Bu aşama için izin verilenden fazla dosya eklediniz.",
	competition.ErrDuplicateFile:      "Aynı dosyayı birden fazla kez eklediniz.",
	competition.ErrFilesNotTaken:      "Bu aşamada dosya teslim edilmiyor.",
	competition.ErrFileTypeNotTaken:   "Bu aşama bu türde dosya almıyor.",
	competition.ErrFileTooBig:         "Dosya bu aşama için izin verilenden büyük.",
	competition.ErrSubmissionWindow:   "Son teslim zamanını girin. Açılış, son teslimden önce olmalı.",
	competition.ErrSubmissionTakes:    "Bağlantı ya da dosyadan en az birini seçin.",
	competition.ErrSubmissionFiles:    fmt.Sprintf("Dosya sayısı 1–%d arasında olmalı.", competition.MaxSubmissionFiles),
	competition.ErrSubmissionFileSize: fmt.Sprintf("Dosya boyutu 1–%d MiB arasında olmalı.", competition.MaxSubmissionFileMiB),
	competition.ErrSubmissionTypes:    "Dosya türlerini listeden seçin, en az bir tür gerekir.",
	competition.ErrSubmissionStatus:   "Teslimin durumu geçersiz. Listeden birini seçin.",
}

var submitRefusalDetails = map[competition.SubmitRefusal]string{
	competition.RefusedStatus:       "Yarışma şu an teslim almıyor.",
	competition.RefusedNotTaken:     "Bu aşamada teslim alınmıyor.",
	competition.RefusedNotOpen:      "Teslim henüz açılmadı.",
	competition.RefusedClosed:       "Son teslim zamanı geçti.",
	competition.RefusedDisqualified: "Tesliminiz yarışma dışı bırakıldı, yeniden teslim edemezsiniz.",
	competition.RefusedLimit:        fmt.Sprintf("Bu aşama için en fazla %d kez teslim edebilirsiniz.", competition.MaxSubmissionVersions),
}

func submissionError(c fiber.Ctx, err error) error {
	if handled, answer := privateProblem(c, err, log.Printf); handled {
		return answer
	}
	var refusal competition.SubmitRefusal
	var reason competition.InvalidReason
	var changed competition.SubmissionChanged
	switch {
	case errors.As(err, &refusal):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", submitRefusalDetails[refusal], string(refusal))
	case errors.As(err, &reason) && submissionInputDetails[reason] != "":
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", submissionInputDetails[reason], "competition_invalid", fiber.Map{"reason": string(reason)})
	case errors.Is(err, competition.ErrFileInvalid):
		return problemDetailCode(c, fiber.StatusUnprocessableEntity, "Unprocessable Content", "Dosyayı yeniden yükleyip tekrar deneyin.", "file_invalid")
	case errors.Is(err, competition.ErrSubmissionNotFound):
		return problemDetailCode(c, fiber.StatusNotFound, "Not Found", "Bu aşamada böyle bir teslim yok.", "submission_not_found")
	case errors.As(err, &changed):
		last := fiber.Map{"lastVersion": changed.Version}
		if changed.Status != "" {
			last["lastStatus"] = changed.Status
		}
		return problemWithFields(c, fiber.StatusConflict, "Conflict", "Teslim siz bakarken değişti. Son hâlini açıp yeniden deneyin.", "submission_changed", last)
	case errors.Is(err, competition.ErrCompetesHere):
		return problemDetailCode(c, fiber.StatusForbidden, "Forbidden", "Yarıştığınız yarışmanın teslimlerini siz yönetemezsiniz.", "competes_here")
	}
	return competitionError(c, err)
}

// onStage runs do for the caller and the :id Competition's :stageId; its
// answer is never cached.
func (h *CompetitionSubmissionHandler) onStage(c fiber.Ctx, do func(p authz.Principal, id, stageID uuid.UUID) (any, int, error)) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	p, err := caller(c)
	if err != nil {
		return submissionError(c, err)
	}
	id, ok := pathID(c, "id")
	if !ok {
		return badID(c, "id")
	}
	stageID, ok := pathID(c, "stageId")
	if !ok {
		return badID(c, "stageId")
	}
	out, status, err := do(p, id, stageID)
	if err != nil {
		return submissionError(c, err)
	}
	if out == nil {
		return c.SendStatus(status)
	}
	return c.Status(status).JSON(out)
}

// stageSubmissionSettings is a Stage's settings, null when it takes nothing.
type stageSubmissionSettings struct {
	Settings *competition.SubmissionSettings `json:"settings"`
} //	@name	CompetitionStageSubmissionSettings

// Settings is GET /v1/competitions/{id}/stages/{stageId}/submission-settings.
//
//	@Summary		Aşamanın teslim ayarını al
//	@Description	Aşamanın ne teslim aldığı ve ne zamana kadar. settings null ise aşama teslim almıyor. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_SUBMISSIONS on iken var (off iken 404). Yetki: yarışmayı okuyabilen düzenleyiciler.
//	@ID				getCompetitionSubmissionSettings
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string	true	"Aşama"	format(uuid)
//	@Success		200		{object}	CompetitionStageSubmissionSettings
//	@Failure		400		{object}	openapi.Problem	"id ya da stageId geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı okuma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Yarışma yok, arşivde ya da kişi etkinliği göremiyor (not_found); aşama yok (stage_not_found)"
//	@Router			/competitions/{id}/stages/{stageId}/submission-settings [get]
func (h *CompetitionSubmissionHandler) Settings(c fiber.Ctx) error {
	return h.onStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		settings, err := h.svc.Settings(c.Context(), p, id, stageID)
		return stageSubmissionSettings{settings}, fiber.StatusOK, err
	})
}

// SetSettings is PUT /v1/competitions/{id}/stages/{stageId}/submission-settings.
//
//	@Summary		Aşamanın teslim ayarını yaz
//	@Description	Aşamanın teslim almasını açar ya da ayarını değiştirir; gövde ayarın tamamıdır. closesAt zorunlu; opensAt null ise yarışma açılır açılmaz teslim alınır. acceptsFiles true iken maxFiles (1–10), maxFileMib (1–50) ve fileTypes (application/pdf, image/jpeg, image/png, application/zip ve Word ile PowerPoint'in docx, pptx türleri) zorunludur. basedOn okunan ayarın updatedAt değeridir, ayar yokken null; ayar o arada değiştiyse 409 stage_changed. Son teslimi ileri almak kapanmış teslimi yeniden açar. Değişiklik yarışmanın geçmişine eski ve yeni değeriyle yazılır. Yarışmanın kendisinde yarışan düzenleyici değiştiremez. Yarışmayı kopyalamak bu ayarı kopyalamaz. Rota yalnız COMPETITION_SUBMISSIONS on iken var (off iken 404). Yetki: yarışmayı düzenleyebilenler, görevliler dahil.
//	@ID				setCompetitionSubmissionSettings
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string								true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string								true	"Aşama"	format(uuid)
//	@Param			body	body		competition.SubmissionSettingsInput	true	"Ayarın tamamı"
//	@Success		200		{object}	CompetitionStageSubmissionSettings
//	@Failure		400		{object}	openapi.Problem	"id (invalid_id) ya da gövde (invalid_body) geçersiz, ayar geçersiz (competition_invalid; reason: submission_window_invalid, submission_takes_nothing, submission_max_files_invalid, submission_max_file_size_invalid, submission_file_types_invalid)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı düzenleme yetkisi yok (forbidden) ya da kişi bu yarışmada yarışıyor (competes_here)"
//	@Failure		404		{object}	openapi.Problem	"Yarışma yok, arşivde ya da kişi etkinliği göremiyor (not_found); aşama yok (stage_not_found)"
//	@Failure		409		{object}	openapi.Problem	"Ayar o arada değişti (stage_changed) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/stages/{stageId}/submission-settings [put]
func (h *CompetitionSubmissionHandler) SetSettings(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	var in competition.SubmissionSettingsInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	return h.onStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		settings, err := h.svc.SetSettings(c.Context(), p, id, stageID, in)
		return stageSubmissionSettings{&settings}, fiber.StatusOK, err
	})
}

// Mine is GET /v1/competitions/{id}/stages/{stageId}/submissions/mine.
//
//	@Summary		Kendi teslimlerimi al
//	@Description	Çağıranın bu aşamadaki yarışmacısının (kendisi ya da takımı) teslimleri, son sürüm önce, ve aşamanın ne aldığı. canSubmit şu an teslim edilip edilemeyeceği; edilemiyorsa submitRefusal nedenidir ve teslim aynı kodla 409 alır: competition_status (yarışma açık ya da sürüyor değil), submissions_not_taken (aşama teslim almıyor), submission_not_open, submission_closed (son teslim geçti), submission_disqualified, submission_limit (20 sürüm). Dosyanın scan değeri pending iken dosya açılmaz. Aşamada etkin yarışmacısı olmayan herkes, düzenleyiciler dahil, yarışma ya da aşama yokmuş gibi 404 alır. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_SUBMISSIONS on iken var (off iken 404). Yetki: yarışmacının kendisi ya da takımının şu anki üyesi.
//	@ID				listMyCompetitionSubmissions
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string	true	"Aşama"	format(uuid)
//	@Success		200		{object}	competition.MySubmissions
//	@Failure		400		{object}	openapi.Problem	"id ya da stageId geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabı"
//	@Failure		404		{object}	openapi.Problem	"Yarışma ya da aşama yok ya da çağıran bu aşamada yarışmıyor"
//	@Router			/competitions/{id}/stages/{stageId}/submissions/mine [get]
func (h *CompetitionSubmissionHandler) Mine(c fiber.Ctx) error {
	return h.onStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		mine, err := h.svc.Mine(c.Context(), p, id, stageID)
		return mine, fiber.StatusOK, err
	})
}

// Submit is POST /v1/competitions/{id}/stages/{stageId}/submissions.
//
//	@Summary		Aşamanın görevini teslim et
//	@Description	Çağıranın yarışmacısı (kendisi ya da takımı) adına yeni bir sürüm yazar; geçerli olan son sürümdür, eskiler durur. links en çok 5 https adresidir (en çok 500 karakter; core açmaz ve önizlemez), files önce POST /v1/media ile purpose=competition_submission yüklenen Media kimlikleridir (sayısı, türü ve boyutu aşamanın ayarında). Bu yarışmacının bu aşamadaki sürümlerinde olan bir dosya, kim yüklemiş olursa olsun, yeni sürüme taşınabilir; başka her dosyayı çağıran yüklemiş olmalı ve dosya hiçbir şeye bağlı olmamalı; değilse 422 file_invalid. Son teslim, kayıt yazılırken sunucunun saatiyle denetlenir. Son sürümün aynısı yeniden gelirse yeni sürüm yazılmaz, 200 ile o sürüm döner (son teslimden sonra da). entrantId verilirse düzenleyici o yarışmacı adına gönderir (submittedAs organizer): hesabı olmayan misafir ya da kendisi gönderemeyen için. Son teslimden sonra ve kapanmış yarışmada da olur, sürüm late olarak işaretlenir; 20 sürüm sınırı düzenleyici için geçerli değildir. Yarışmanın geçmişine içeriği olmadan yazılır (submission_sent). basedOnVersion isteğe bağlıdır: ekranda görülen son sürümün numarası, hiç yokken 0; o arada başka sürüm geldiyse hiçbir şey yazılmaz, 409 submission_changed (lastVersion, lastStatus). entrantId'siz istekte aşamada etkin yarışmacısı olmayan herkes, düzenleyiciler dahil, yarışma ya da aşama yokmuş gibi 404 alır. Rota yalnız COMPETITION_SUBMISSIONS on iken var (off iken 404). Yetki: yarışmacının kendisi ya da takımının şu anki üyesi; entrantId ile yarışmayı düzenleyebilen ve orada yarışmayanlar.
//	@ID				submitToCompetitionStage
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string						true	"Aşama"	format(uuid)
//	@Param			body	body		competition.SubmissionInput	true	"Bağlantılar ve dosyalar; entrantId yalnız düzenleyici için"
//	@Success		201		{object}	competition.StageSubmission
//	@Success		200		{object}	competition.StageSubmission	"Son sürümün aynısı; yeni sürüm yazılmadı"
//	@Failure		400		{object}	openapi.Problem	"id (invalid_id) ya da gövde (invalid_body) geçersiz, içerik geçersiz ya da aşama almıyor (competition_invalid; reason: submission_empty, submission_too_many_links, submission_link_invalid, submission_links_not_taken, submission_too_many_files, submission_duplicate_file, submission_files_not_taken, submission_file_type_not_taken, submission_file_too_big), entrantId bu aşamanın etkin yarışmacısı değil ya da kişileri artık yok (unknown_entrant)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabı ya da hesabı silinmekte olan kişi; entrantId ile: düzenleme yetkisi yok (forbidden) ya da kişi bu yarışmada yarışıyor (competes_here)"
//	@Failure		404		{object}	openapi.Problem	"Yarışma ya da aşama yok ya da çağıran bu aşamada yarışmıyor (not_found); entrantId ile aşama yok (stage_not_found)"
//	@Failure		409		{object}	openapi.Problem	"Şu an teslim alınmıyor: competition_status, submissions_not_taken, submission_not_open, submission_closed, submission_disqualified, submission_limit; ya da son sürüm basedOnVersion değil (submission_changed; lastVersion, lastStatus)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422		{object}	openapi.Problem	"Dosya ne yarışmacının bu aşamadaki sürümlerinde ne de çağıranın bunun için yüklediği bir dosya, süresi dolmuş ya da başka yerde kullanılıyor (file_invalid)"
//	@Router			/competitions/{id}/stages/{stageId}/submissions [post]
func (h *CompetitionSubmissionHandler) Submit(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	var in competition.SubmissionInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	return h.onStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		submission, created, err := h.svc.Submit(c.Context(), p, id, stageID, in)
		if created {
			return submission, fiber.StatusCreated, err
		}
		return submission, fiber.StatusOK, err
	})
}

// FileLink is POST
// /v1/competitions/{id}/stages/{stageId}/submissions/{submissionId}/files/{mediaId}/link.
//
//	@Summary		Teslim edilen dosyayı aç
//	@Description	Dosyaya 5 dakika geçerli bir okuma bağlantısı verir. Yalnız virüs taraması temiz bulduğunda; verilen her bağlantı ve her açılış kayda geçer. Çağıranın göremediği teslim ya da dosya, yokmuş gibi 404 alır. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_SUBMISSIONS on iken var (off iken 404). Yetki: yarışmacının kendisi ya da takımının şu anki üyesi; her yarışmacının dosyası için yarışmayı düzenleyebilen ve orada yarışmayanlar.
//	@ID				createCompetitionSubmissionFileLink
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id				path		string	true	"Yarışma"	format(uuid)
//	@Param			stageId			path		string	true	"Aşama"	format(uuid)
//	@Param			submissionId	path		string	true	"Teslim sürümü"	format(uuid)
//	@Param			mediaId			path		string	true	"Dosyanın Media kimliği"	format(uuid)
//	@Success		201				{object}	media.ReadLink
//	@Failure		400				{object}	openapi.Problem	"Kimliklerden biri geçersiz (invalid_id)"
//	@Failure		401				{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403				{object}	openapi.Problem	"Servis hesabı (forbidden) ya da bu yarışmada yarışan ama bu aşamada olmayan düzenleyici (competes_here)"
//	@Failure		404				{object}	openapi.Problem	"Teslim ya da dosya yok ya da çağıran göremiyor"
//	@Failure		409				{object}	openapi.Problem	"Dosya taranıyor (media_scanning; retryAfterSeconds)"
//	@Failure		410				{object}	openapi.Problem	"Tarama dosyayı reddetti, silindi (media_rejected; scanResult)"
//	@Failure		413				{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422				{object}	openapi.Problem	"Özel Media kapalı (private_media_disabled)"
//	@Failure		503				{object}	openapi.Problem	"Özel Media deposuna ulaşılamıyor (private_media_unavailable; Retry-After)"
//	@Router			/competitions/{id}/stages/{stageId}/submissions/{submissionId}/files/{mediaId}/link [post]
func (h *CompetitionSubmissionHandler) FileLink(c fiber.Ctx) error {
	submissionID, ok := pathID(c, "submissionId")
	if !ok {
		return badID(c, "submissionId")
	}
	mediaID, ok := pathID(c, "mediaId")
	if !ok {
		return badID(c, "mediaId")
	}
	return h.onStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		link, err := h.svc.FileLink(c.Context(), p, id, stageID, submissionID, mediaID)
		return link, fiber.StatusCreated, err
	})
}
