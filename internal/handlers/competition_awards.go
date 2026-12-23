package handlers

import (
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
)

// withAward is withCompetition for one of its Awards, :awardId.
func (h *CompetitionHandler) withAward(c fiber.Ctx, do func(p authz.Principal, id, awardID uuid.UUID) (any, int, error)) error {
	awardID, ok := pathID(c, "awardId")
	if !ok {
		return badID(c, "awardId")
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) { return do(p, id, awardID) })
}

// awardSettingsBody is PATCH /v1/competitions/{id}/awards/{awardId}'s body.
type awardSettingsBody struct {
	Title    *string `json:"title" example:"Birincilik"`
	RankFrom *int    `json:"rankFrom" example:"1"`
	RankTo   *int    `json:"rankTo" example:"1"`
	// Position moves the Award there in the list, from 1 on.
	Position *int `json:"position" example:"1"`
} //	@name	CompetitionAwardPatchRequest

// awardBody is POST /v1/competitions/{id}/awards's body.
type awardBody struct {
	Title string `json:"title" validate:"required" example:"Birincilik"`
	Kind  string `json:"kind" validate:"required" enums:"rank_range,manual" example:"rank_range"`
	// RankFrom and RankTo are the places of a rank_range Award, both
	// included; RankTo is RankFrom without it.
	RankFrom *int `json:"rankFrom" example:"1"`
	RankTo   *int `json:"rankTo" example:"1"`
	// Position is its place in the list, the last without it.
	Position *int `json:"position" example:"1"`
} //	@name	CompetitionAwardRequest

// awardRecipientBody is POST
// /v1/competitions/{id}/awards/{awardId}/recipients's body.
type awardRecipientBody struct {
	EntrantID uuid.UUID `json:"entrantId" validate:"required"`
} //	@name	CompetitionAwardRecipientRequest

// Awards is GET /v1/competitions/{id}/awards.
//
//	@Summary		Ödülleri listele
//	@Description	Yarışmanın ödülleri kendi sırasıyla, arşivdekiler (archivedAt) dahil. rank_range ödülü rankFrom ile rankTo arasındaki (ikisi de dahil) her derecenindir; eşitlikte dereceyi paylaşan herkes alır. manual ödülü elle verilir (recipients: yarışmacı kimlikleri). published true ise ödül ilan edilmiş bir sürümdedir, silinemez. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				listCompetitionAwards
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Success		200		{array}		competition.Award
//	@Failure		400		{object}	openapi.Problem	"id geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı okuma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Router			/competitions/{id}/awards [get]
func (h *CompetitionHandler) Awards(c fiber.Ctx) error {
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		list, err := h.svc.Awards(c.Context(), p, id)
		return list, fiber.StatusOK, err
	})
}

// CreateAward is POST /v1/competitions/{id}/awards.
//
//	@Summary		Ödül ekle
//	@Description	rank_range ödülü bir derece aralığınındır (rankFrom, rankTo; rankTo verilmezse tek derece), manual ödülü elle verilir ve derece almaz. Aralıklar çakışabilir: yarışmacı ikisini de alır. Ödül sonraki ilanda sayılır; ilan edilmiş sürümler değişmez. position verilmezse listenin sonuna eklenir. Bir yarışmada en çok 100 ödül olur, arşivdekiler dahil. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				createCompetitionAward
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string					true	"Yarışma"	format(uuid)
//	@Param			body	body		CompetitionAwardRequest	true	"Ad, tür ve derece aralığı"
//	@Success		201		{object}	competition.Award
//	@Failure		400		{object}	openapi.Problem	"id geçersiz, gövde okunamadı (invalid_body) ya da girdi hatalı (competition_invalid; reason: award_title_required, award_title_too_long, award_kind_invalid, award_ranks_invalid, award_position_invalid, too_many_awards)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/awards [post]
func (h *CompetitionHandler) CreateAward(c fiber.Ctx) error {
	var body awardBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		award, err := h.svc.CreateAward(c.Context(), p, id, body.Kind, competition.AwardInput{
			Title: &body.Title, RankFrom: body.RankFrom, RankTo: body.RankTo, Position: body.Position,
		})
		return award, fiber.StatusCreated, err
	})
}

// UpdateAward is PATCH /v1/competitions/{id}/awards/{awardId}.
//
//	@Summary		Ödülü düzenle
//	@Description	Verilen alanlar değişir; tür değişmez. position ödülü listede o sıraya taşır, ötekiler kayar. İlan edilmiş sürümlerde ödül ilan anındaki adıyla kalır, değişiklik yeni sürümle ilan edilir. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				updateCompetitionAward
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string							true	"Yarışma"	format(uuid)
//	@Param			awardId	path		string							true	"Ödül"		format(uuid)
//	@Param			body	body		CompetitionAwardPatchRequest	true	"Değişen alanlar"
//	@Success		200		{object}	competition.Award
//	@Failure		400		{object}	openapi.Problem	"id ya da awardId geçersiz, gövde okunamadı (invalid_body) ya da girdi hatalı (competition_invalid; reason: award_title_required, award_title_too_long, award_ranks_invalid, award_position_invalid)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Ödül yok ya da arşivde (award_not_found); etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Failure		409		{object}	openapi.Problem	"Yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/awards/{awardId} [patch]
func (h *CompetitionHandler) UpdateAward(c fiber.Ctx) error {
	var body awardSettingsBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	return h.withAward(c, func(p authz.Principal, id, awardID uuid.UUID) (any, int, error) {
		award, err := h.svc.UpdateAward(c.Context(), p, id, awardID, competition.AwardInput{
			Title: body.Title, RankFrom: body.RankFrom, RankTo: body.RankTo, Position: body.Position,
		})
		return award, fiber.StatusOK, err
	})
}

// DeleteAward is DELETE /v1/competitions/{id}/awards/{awardId}.
//
//	@Summary		Ödülü sil
//	@Description	Yalnız ilan edilmiş hiçbir sürümde olmayan ödül silinir, elle verildiği yarışmacılarla birlikte. İlan edilmiş ödül 409 award_published alır; arşivlenir. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				deleteCompetitionAward
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path	string	true	"Yarışma"	format(uuid)
//	@Param			awardId	path	string	true	"Ödül"		format(uuid)
//	@Success		204
//	@Failure		400	{object}	openapi.Problem	"id ya da awardId geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Ödül yok (award_not_found); etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Failure		409	{object}	openapi.Problem	"Ödül ilan edilmiş bir sürümde (award_published) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/awards/{awardId} [delete]
func (h *CompetitionHandler) DeleteAward(c fiber.Ctx) error {
	return h.withAward(c, func(p authz.Principal, id, awardID uuid.UUID) (any, int, error) {
		return nil, fiber.StatusNoContent, h.svc.DeleteAward(c.Context(), p, id, awardID)
	})
}

// ArchiveAward is POST /v1/competitions/{id}/awards/{awardId}/archive.
//
//	@Summary		Ödülü arşivle
//	@Description	Ödül sonraki ilanlarda sayılmaz; ilan edilmiş sürümlerde kalır. Zaten arşivdeyse değişmez. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				archiveCompetitionAward
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Param			awardId	path		string	true	"Ödül"		format(uuid)
//	@Success		200		{object}	competition.Award
//	@Failure		400		{object}	openapi.Problem	"id ya da awardId geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Ödül yok (award_not_found); etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Failure		409		{object}	openapi.Problem	"Yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/awards/{awardId}/archive [post]
func (h *CompetitionHandler) ArchiveAward(c fiber.Ctx) error {
	return h.withAward(c, func(p authz.Principal, id, awardID uuid.UUID) (any, int, error) {
		award, err := h.svc.ArchiveAward(c.Context(), p, id, awardID)
		return award, fiber.StatusOK, err
	})
}

// RestoreAward is POST /v1/competitions/{id}/awards/{awardId}/restore.
//
//	@Summary		Ödülü arşivden çıkar
//	@Description	Ödül, elle verildiği yarışmacılarla birlikte sonraki ilanda yeniden sayılır. Arşivde değilse değişmez. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				restoreCompetitionAward
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Param			awardId	path		string	true	"Ödül"		format(uuid)
//	@Success		200		{object}	competition.Award
//	@Failure		400		{object}	openapi.Problem	"id ya da awardId geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Ödül yok (award_not_found); etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Failure		409		{object}	openapi.Problem	"Yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/awards/{awardId}/restore [post]
func (h *CompetitionHandler) RestoreAward(c fiber.Ctx) error {
	return h.withAward(c, func(p authz.Principal, id, awardID uuid.UUID) (any, int, error) {
		award, err := h.svc.RestoreAward(c.Context(), p, id, awardID)
		return award, fiber.StatusOK, err
	})
}

// GiveAward is POST /v1/competitions/{id}/awards/{awardId}/recipients.
//
//	@Summary		Ödülü elle ver
//	@Description	manual ödülünü etkin bir yarışmacıya verir; takım yarışmacısı da olur. Ödülü birden çok yarışmacı alabilir. Zaten verilmişse değişmez. Puanı olmayan yarışmacı sonuçta yer almaz, ödülü de ilan edilmez (önizlemede recipients_not_in_result). Kimse üyesi olduğu yarışmacıya ödül veremez (403 own_entrant). Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				giveCompetitionAward
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string								true	"Yarışma"	format(uuid)
//	@Param			awardId	path		string								true	"Ödül"		format(uuid)
//	@Param			body	body		CompetitionAwardRecipientRequest	true	"Yarışmacı"
//	@Success		200		{object}	competition.Award
//	@Failure		400		{object}	openapi.Problem	"id ya da awardId geçersiz, gövde okunamadı (invalid_body), entrantId yok (missing_field), yarışmacı yarışmanın etkin yarışmacısı değil (unknown_entrant) ya da ödül elle verilmiyor (competition_invalid; reason: award_not_manual)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok ya da kişi yarışmacının üyesi (own_entrant)"
//	@Failure		404		{object}	openapi.Problem	"Ödül yok ya da arşivde (award_not_found); etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Failure		409		{object}	openapi.Problem	"Yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/awards/{awardId}/recipients [post]
func (h *CompetitionHandler) GiveAward(c fiber.Ctx) error {
	var body awardRecipientBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	if body.EntrantID == uuid.Nil {
		return problemDetailCode(c, fiber.StatusBadRequest, "Bad Request", "entrantId is required", "missing_field")
	}
	return h.withAward(c, func(p authz.Principal, id, awardID uuid.UUID) (any, int, error) {
		award, err := h.svc.GiveAward(c.Context(), p, id, awardID, body.EntrantID)
		return award, fiber.StatusOK, err
	})
}

// TakeAward is DELETE
// /v1/competitions/{id}/awards/{awardId}/recipients/{entrantId}.
//
//	@Summary		Elle verilen ödülü geri al
//	@Description	manual ödülünü yarışmacıdan geri alır; ilan edilmiş sürümler değişmez. Verilmemişse değişmez. Kimse üyesi olduğu yarışmacının ödülünü geri alamaz (403 own_entrant). Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				takeCompetitionAward
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id			path		string	true	"Yarışma"	format(uuid)
//	@Param			awardId		path		string	true	"Ödül"		format(uuid)
//	@Param			entrantId	path		string	true	"Yarışmacı"	format(uuid)
//	@Success		200			{object}	competition.Award
//	@Failure		400			{object}	openapi.Problem	"id, awardId ya da entrantId geçersiz, yarışmacı yarışmanın değil (unknown_entrant) ya da ödül elle verilmiyor (competition_invalid; reason: award_not_manual)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok ya da kişi yarışmacının üyesi (own_entrant)"
//	@Failure		404			{object}	openapi.Problem	"Ödül yok ya da arşivde (award_not_found); etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Failure		409			{object}	openapi.Problem	"Yarışma iptal edilmiş (competition_status)"
//	@Failure		413			{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/awards/{awardId}/recipients/{entrantId} [delete]
func (h *CompetitionHandler) TakeAward(c fiber.Ctx) error {
	entrantID, ok := pathID(c, "entrantId")
	if !ok {
		return badID(c, "entrantId")
	}
	return h.withAward(c, func(p authz.Principal, id, awardID uuid.UUID) (any, int, error) {
		award, err := h.svc.TakeAward(c.Context(), p, id, awardID, entrantID)
		return award, fiber.StatusOK, err
	})
}
