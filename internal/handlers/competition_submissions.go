package handlers

import (
	"errors"
	"fmt"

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
	competition.ErrSubmissionWindow:   "Son teslim zamanını girin. Açılış, son teslimden önce olmalı.",
	competition.ErrSubmissionTakes:    "Bağlantı ya da dosyadan en az birini seçin.",
	competition.ErrSubmissionFiles:    fmt.Sprintf("Dosya sayısı 1–%d arasında olmalı.", competition.MaxSubmissionFiles),
	competition.ErrSubmissionFileSize: fmt.Sprintf("Dosya boyutu 1–%d MiB arasında olmalı.", competition.MaxSubmissionFileMiB),
	competition.ErrSubmissionTypes:    "Dosya türlerini listeden seçin, en az bir tür gerekir.",
}

func submissionError(c fiber.Ctx, err error) error {
	var reason competition.InvalidReason
	switch {
	case errors.As(err, &reason) && submissionInputDetails[reason] != "":
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", submissionInputDetails[reason], "competition_invalid", fiber.Map{"reason": string(reason)})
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
