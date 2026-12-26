package handlers

import (
	"errors"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// CompetitionJudgingHandler serves who judges a Competition
// (docs/competition-judging.md, COMPETITION_JUDGING).
type CompetitionJudgingHandler struct {
	svc *competition.Judging
}

func NewCompetitionJudgingHandler(svc *competition.Judging) *CompetitionJudgingHandler {
	return &CompetitionJudgingHandler{svc: svc}
}

var judgingInputDetails = map[competition.InvalidReason]string{
	competition.ErrJudgeNoAccount: "Bu kişinin hesabı yok ya da siliniyor. Önce e-skylab'a bir kez giriş yapması gerekir.",
	competition.ErrJudgeStages:    "Seçilen aşamalardan biri bu yarışmada yok ya da iki kez seçilmiş.",
}

func judgingError(c fiber.Ctx, err error) error {
	var reason competition.InvalidReason
	switch {
	case errors.As(err, &reason) && judgingInputDetails[reason] != "":
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", judgingInputDetails[reason], "competition_invalid", fiber.Map{"reason": string(reason)})
	case errors.Is(err, competition.ErrJudgeAssigned):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Bu kişi zaten bu yarışmanın jürisinde.", "judge_assigned")
	case errors.Is(err, competition.ErrJudgeNotFound):
		return problemDetailCode(c, fiber.StatusNotFound, "Not Found", "Bu kişi bu yarışmanın jürisinde değil.", "judge_not_found")
	case errors.Is(err, competition.ErrJudgingEnded):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Etkinliğin üzerinden 30 gün geçti, yarışma artık değerlendirilmez. Etkinliğin tarihi yanlışsa önce onu düzeltin.", "judging_ended")
	case errors.Is(err, identity.ErrClubMembersUnavailable):
		return directoryUnavailable(c)
	}
	return competitionError(c, err)
}

// onCompetition runs do for the caller and the :id Competition; its answer is
// never cached.
func (h *CompetitionJudgingHandler) onCompetition(c fiber.Ctx, do func(p authz.Principal, id uuid.UUID) (any, int, error)) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	p, err := caller(c)
	if err != nil {
		return judgingError(c, err)
	}
	id, ok := pathID(c, "id")
	if !ok {
		return badID(c, "id")
	}
	out, status, err := do(p, id)
	if err != nil {
		return judgingError(c, err)
	}
	if out == nil {
		return c.SendStatus(status)
	}
	return c.Status(status).JSON(out)
}

// Judges is GET /v1/competitions/{id}/judges.
//
//	@Summary		Yarışmanın jürisini listele
//	@Description	Önce bugünkü jüri, en eski atama önde; sonra jüriden çıkarılan ama verdiği puan sayılanlar (revokedAt dolu). stageIds jürinin puanladığı aşamalardır, boşsa jürili her aşama. Kişinin hesabı silinince ya da etkinliğin üzerinden 90 gün geçince userId gelmez, name 'Silinmiş kullanıcı' olur; puanları durur. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_JUDGING on iken var (off iken 404). Yetki: yarışmayı yönetenler, görevliler dahil.
//	@ID				listCompetitionJudges
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Yarışma"	format(uuid)
//	@Success		200	{array}		competition.Judge
//	@Failure		400	{object}	openapi.Problem	"id geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Yarışmayı okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Router			/competitions/{id}/judges [get]
func (h *CompetitionJudgingHandler) Judges(c fiber.Ctx) error {
	return h.onCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		judges, err := h.svc.Judges(c.Context(), p, id)
		return judges, fiber.StatusOK, err
	})
}

// Assign is POST /v1/competitions/{id}/judges.
//
//	@Summary		Yarışmaya jüri üyesi ata
//	@Description	Kişi yarışmacıların teslimlerini görür ve jürili aşamalarda puan verir; başka yetkisi olmaz. Kulüp üyesi olması gerekmez, core'da hesabı olması yeter. stageIds verilirse yalnız o aşamalar, verilmezse ya da boşsa jürili her aşama. Aşamalarını değiştirmek için kişi çıkarılıp yeniden atanır; daha önce verdiği puanlar ve çekilmeleri durur. Yarışmacının üyesi olan kişi de atanabilir, kendi takımının teslimini göremez ve puanlayamaz. Atama yarışmanın geçmişine yazılır; kişiye haber verilmez. Rota yalnız COMPETITION_JUDGING on iken var (off iken 404). Yetki: görevli atayabilenler (yanıttaki can.assignJudges).
//	@ID				assignCompetitionJudge
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string					true	"Yarışma"	format(uuid)
//	@Param			body	body		competition.JudgeInput	true	"Jüri üyesi olacak kişi"
//	@Success		201		{object}	competition.Judge
//	@Failure		400		{object}	openapi.Problem	"id (invalid_id) ya da gövde (invalid_body) geçersiz, kişinin hesabı yok ya da aşama bu yarışmada yok (competition_invalid; reason: judge_no_account, judge_stages_invalid)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Jüri atama yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Kişi zaten jüride (judge_assigned), etkinliğin üzerinden 30 gün geçmiş (judging_ended), yarışma iptal edilmiş (competition_status) ya da atama o sırada geri alındı (competition_conflict)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/judges [post]
func (h *CompetitionJudgingHandler) Assign(c fiber.Ctx) error {
	var in competition.JudgeInput
	if err := decodeStrict(c.Body(), &in); err != nil || in.UserID == uuid.Nil {
		return badBody(c)
	}
	return h.onCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		judge, err := h.svc.Assign(c.Context(), p, id, in)
		return judge, fiber.StatusCreated, err
	})
}

// Revoke is DELETE /v1/competitions/{id}/judges/{judgeId}.
//
//	@Summary		Jüri üyesini çıkar
//	@Description	Kişi o andan sonra teslimleri göremez ve puan veremez. Verdiği puanlar durur ve sayılır. Çıkarma yarışmanın geçmişine yazılır; kişi sonra yeniden atanabilir. İptal edilmiş yarışmada da çalışır. Rota yalnız COMPETITION_JUDGING on iken var (off iken 404). Yetki: jüri atayabilenler.
//	@ID				revokeCompetitionJudge
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Param			id		path	string	true	"Yarışma"	format(uuid)
//	@Param			judgeId	path	string	true	"Jüri kaydının kimliği (id), kişinin değil"	format(uuid)
//	@Success		204		"Çıkarıldı"
//	@Failure		400		{object}	openapi.Problem	"id ya da judgeId geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Jüri atama yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Kişi bu yarışmanın jürisinde değil (judge_not_found); etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/judges/{judgeId} [delete]
func (h *CompetitionJudgingHandler) Revoke(c fiber.Ctx) error {
	judgeID, ok := pathID(c, "judgeId")
	if !ok {
		return badID(c, "judgeId")
	}
	return h.onCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		return nil, fiber.StatusNoContent, h.svc.Revoke(c.Context(), p, id, judgeID)
	})
}

// Candidates is GET /v1/competitions/{id}/judge-candidates.
//
//	@Summary		Jüri üyesi olabilecek kişileri ara
//	@Description	q bir addır ya da tam bir e-posta adresidir. Adla: adında q'nun her kelimesi geçen, hesabı açık Üyeler (görevli aramasıyla aynı), en çok 10; email okul e-postasının maskelisi, yoksa gelmez. Tam adresle: o adresle hesabı olan kişi, Üye olmasa da; adresin bir kısmıyla kimse bulunmaz. judge, kişinin zaten jüride olduğunu söyler. Yanıt saklanmaz (no-store). Kişi başına dakikada 30 arama. Rota yalnız COMPETITION_JUDGING on iken var (off iken 404). Yetki: jüri atayabilenler.
//	@ID				listCompetitionJudgeCandidates
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Yarışma"	format(uuid)
//	@Param			q	query		string	true	"Ad ya da soyad, 3–64 karakter, ya da tam e-posta adresi"
//	@Success		200	{array}		competition.JudgeCandidate
//	@Failure		400	{object}	openapi.Problem	"id geçersiz (invalid_id) ya da q çok kısa ya da uzun (competition_invalid; reason: staff_query_too_short, staff_query_too_long)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Jüri atama yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		429	{object}	openapi.Problem	"Dakikada 30 arama aşıldı (staff_search_rate_limited; retryAfterSeconds)"
//	@Failure		503	{object}	openapi.Problem	"Üyelik okunamıyor (directory_unavailable, Retry-After)"
//	@Router			/competitions/{id}/judge-candidates [get]
func (h *CompetitionJudgingHandler) Candidates(c fiber.Ctx) error {
	return h.onCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		people, err := h.svc.Candidates(c.Context(), p, id, c.Query("q"))
		return people, fiber.StatusOK, err
	})
}
