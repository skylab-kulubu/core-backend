package handlers

import (
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
)

// List is GET /v1/competitions/{id}/stages/{stageId}/submissions.
//
//	@Summary		Aşamanın teslimlerini listele
//	@Description	Her yarışmacının son teslimi, en yeni gönderilen önce; hiç teslim etmeyen listede yok. entrantId verilirse o yarışmacının bütün sürümleri, son sürüm önce. Çekilen ya da diskalifiye edilen yarışmacınınkiler de gelir. Arşivdeki yarışmanın, arşivdeki etkinliğin ve çıkarılmış aşamanın teslimleri de gelir, kaldırılacak olan bulunabilsin diye (çıkarılmış aşamanın kimliği yarışmanın geçmişinde, stage_archived; dosyaları açılmaz). Yarışmanın kendisinde yarışan düzenleyici okuyamaz, yalnız kendi teslimlerini görür. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_SUBMISSIONS on iken var (off iken 404). Yetki: yarışmayı düzenleyebilenler, görevliler dahil.
//	@ID				listCompetitionSubmissions
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id			path		string	true	"Yarışma"	format(uuid)
//	@Param			stageId		path		string	true	"Aşama"	format(uuid)
//	@Param			entrantId	query		string	false	"Yalnız bu yarışmacı, bütün sürümleri"	format(uuid)
//	@Success		200			{array}		competition.StageSubmission
//	@Failure		400			{object}	openapi.Problem	"id ya da stageId (invalid_id) ya da entrantId (invalid_query) geçersiz"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Yarışmayı düzenleme yetkisi yok (forbidden) ya da kişi bu yarışmada yarışıyor (competes_here)"
//	@Failure		404			{object}	openapi.Problem	"Yarışma yok ya da kişi etkinliği göremiyor (not_found; düzenleyemeyen için arşivdeki yarışma da yok); aşama yok (stage_not_found)"
//	@Router			/competitions/{id}/stages/{stageId}/submissions [get]
func (h *CompetitionSubmissionHandler) List(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	var entrant *uuid.UUID
	if raw := c.Query("entrantId"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return badQuery(c, "entrantId")
		}
		entrant = &id
	}
	return h.onStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		list, err := h.svc.List(c.Context(), p, id, stageID, entrant)
		return list, fiber.StatusOK, err
	})
}

// SetStatus is POST
// /v1/competitions/{id}/stages/{stageId}/submissions/{submissionId}/status.
//
//	@Summary		Teslimin durumunu belirle
//	@Description	Yarışmacının son teslimine karar yazar: accepted, rejected, hidden, disqualified ya da kararı geri almak için pending. accepted ve pending dışında reason zorunludur (en çok 1000 karakter); yarışmacı durumu ve nedeni kendi teslimlerinde görür. disqualified iken yarışmacı yeni sürüm gönderemez. Puan yazmaz. Jürinin puanladığı aşamada ilk ilandan önce verilen rejected, hidden ya da disqualified kararı jürinin o teslime verdiği puanı sayımdan çıkarır, accepted ya da pending geri alır; ilandan sonraki karar ve öteki aşamalardaki kararlar sıralamayı değiştirmez. Yarışmacı o arada yeni sürüm gönderdiyse ya da içerik silindiyse 409 submission_changed; basedOnStatus (isteğe bağlı, ekranda görülen durum) verilmişse ve durum artık o değilse de, başkasının kararı ezilmesin diye. Durumu ve nedeni aynı olan karar yeniden gelirse bir şey yazılmaz, 200 döner. İçeriği silinmiş disqualified teslim yine de pending durumuna alınabilir, nedeni saklanmaz. Karar yarışmanın geçmişine nedeni olmadan yazılır (submission_status). Yarışmanın kendisinde yarışan düzenleyici karar veremez. Rota yalnız COMPETITION_SUBMISSIONS on iken var (off iken 404). Yetki: yarışmayı düzenleyebilenler, görevliler dahil.
//	@ID				setCompetitionSubmissionStatus
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id				path		string								true	"Yarışma"	format(uuid)
//	@Param			stageId			path		string								true	"Aşama"	format(uuid)
//	@Param			submissionId	path		string								true	"Teslim sürümü"	format(uuid)
//	@Param			body			body		competition.SubmissionStatusInput	true	"Karar"
//	@Success		200				{object}	competition.StageSubmission
//	@Failure		400				{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz, durum geçersiz ya da neden çok uzun (competition_invalid; reason: submission_status_invalid, reason_too_long), neden yok (reason_required)"
//	@Failure		401				{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403				{object}	openapi.Problem	"Yarışmayı düzenleme yetkisi yok (forbidden) ya da kişi bu yarışmada yarışıyor (competes_here)"
//	@Failure		404				{object}	openapi.Problem	"Yarışma yok, arşivde ya da kişi etkinliği göremiyor (not_found); aşama yok (stage_not_found); teslim yok (submission_not_found)"
//	@Failure		409				{object}	openapi.Problem	"Teslim o arada değişti (submission_changed; lastVersion, lastStatus) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413				{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/stages/{stageId}/submissions/{submissionId}/status [post]
func (h *CompetitionSubmissionHandler) SetStatus(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	submissionID, ok := pathID(c, "submissionId")
	if !ok {
		return badID(c, "submissionId")
	}
	var in competition.SubmissionStatusInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	return h.onStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		submission, err := h.svc.SetStatus(c.Context(), p, id, stageID, submissionID, in)
		return submission, fiber.StatusOK, err
	})
}

// RemoveContent is DELETE
// /v1/competitions/{id}/stages/{stageId}/submissions/{submissionId}/content.
//
//	@Summary		Teslimin içeriğini kaldır
//	@Description	Bir teslim sürümünün bağlantılarını, dosyalarını ve durum nedenini kalıcı olarak siler; son sürüm de olabilir, eskisi de. Sahibi kaldırılmasını isteyince kullanılır: saklama süresinin dolması beklenmez, kulüp arşivinde kalan teslim ve iptal edilmiş yarışma, arşivdeki yarışma ya da etkinlik ve çıkarılmış aşama da olur. Geri alınamaz. Sürümün numarası, durumu ve zamanı kalır, contentRemoved true olur. Aynı dosya başka bir sürümde de varsa orada durur, o sürüm ayrıca kaldırılır; hiçbir sürümde kalmayan dosya 30 gün sonra silinir. Yarışmacı süresi içinde yeniden teslim edebilir. Yarışmanın geçmişine içeriği olmadan yazılır (submission_removed). İçeriği zaten silinmiş sürümde bir şey değişmez, yanıt yine 204. Yarışmacı kendisi kaldıramaz; yarışmanın kendisinde yarışan düzenleyici de kaldıramaz. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_SUBMISSIONS on iken var (off iken 404). Yetki: yarışmayı arşivleyebilenler (yarışmanın can.archive alanı): Lider, Ortak düzenleyici kişi, yönetim; görevliler ve ekip ayarıyla düzenleyen üyeler kaldıramaz.
//	@ID				removeCompetitionSubmissionContent
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Param			id				path	string	true	"Yarışma"	format(uuid)
//	@Param			stageId			path	string	true	"Aşama"	format(uuid)
//	@Param			submissionId	path	string	true	"Teslim sürümü"	format(uuid)
//	@Success		204				"İçerik kaldırıldı"
//	@Failure		400				{object}	openapi.Problem	"id, stageId ya da submissionId geçersiz (invalid_id)"
//	@Failure		401				{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403				{object}	openapi.Problem	"Kaldırma yetkisi yok (forbidden) ya da kişi bu yarışmada yarışıyor (competes_here)"
//	@Failure		404				{object}	openapi.Problem	"Yarışma yok ya da kişi etkinliği göremiyor (not_found); aşamada böyle bir teslim yok (submission_not_found)"
//	@Failure		413				{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/stages/{stageId}/submissions/{submissionId}/content [delete]
func (h *CompetitionSubmissionHandler) RemoveContent(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	submissionID, ok := pathID(c, "submissionId")
	if !ok {
		return badID(c, "submissionId")
	}
	return h.onStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		return nil, fiber.StatusNoContent, h.svc.RemoveContent(c.Context(), p, id, stageID, submissionID)
	})
}
