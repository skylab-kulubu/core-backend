package handlers

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// A Competition's Stages, who goes from one to the next and how the result is
// made of them (docs/competitions.md "Several Stages").

// severalStagesProblem answers the errors only a Competition with several
// Stages has; false for any other.
func severalStagesProblem(c fiber.Ctx, err error) (bool, error) {
	conflicts := []struct {
		err          error
		detail, code string
	}{
		{competition.ErrStageOverlap, "Aşamaların tarihleri çakışıyor. Bir aşama, öncekinin bitişinden önce başlayamaz.", "stage_overlap"},
		{competition.ErrFirstStage, "Yarışmanın ilk aşaması kaldırılmaz.", "first_stage"},
		{competition.ErrStageHasWeight, "Bu aşama sonuca katılıyor. Önce ağırlığını sıfırlayın.", "stage_has_weight"},
		{competition.ErrLastStage, "Bu aşamadan sonra aşama yok. Önce yeni bir aşama ekleyin.", "no_next_stage"},
		{competition.ErrAdvanced, "Bu aşamada geri alınmamış bir geçiş var. Önce onu geri alın.", "stage_advanced"},
		{competition.ErrNobodyAdvances, "Bu kurala uyan yarışmacı yok.", "nobody_advances"},
	}
	for _, known := range conflicts {
		if errors.Is(err, known.err) {
			return true, problemDetailCode(c, fiber.StatusConflict, "Conflict", known.detail, known.code)
		}
	}
	var changed *competition.AdvanceChangedError
	switch {
	case errors.As(err, &changed):
		return true, problemWithFields(c, fiber.StatusConflict, "Conflict",
			"Kurala uyan yarışmacılar listeniz açıldıktan sonra değişti. Yeni listeyi kontrol edip yeniden deneyin.", "advance_changed", fiber.Map{"entrantIds": changed.EntrantIDs})
	case errors.Is(err, competition.ErrDuplicateEntrant):
		return true, problemDetailCode(c, fiber.StatusBadRequest, "Bad Request", "the entrant is named twice", "duplicate_entrant")
	}
	return false, nil
}

// stageAddBody is POST /v1/competitions/{id}/stages's body.
type stageAddBody struct {
	// ID is the new Stage's id, which the client may make: a retried request
	// adds no second Stage.
	ID   *uuid.UUID `json:"id" format:"uuid"`
	Name string     `json:"name" validate:"required" maxLength:"200" example:"Final"`
	// Strategy and Config are as CompetitionStageRequest's; manual without
	// one.
	Strategy string          `json:"strategy" example:"manual"`
	Config   json.RawMessage `json:"config" swaggertype:"object"`
	StartsAt *time.Time      `json:"startsAt" format:"date-time"`
	EndsAt   *time.Time      `json:"endsAt" format:"date-time"`
} //	@name	CompetitionStageCreateRequest

// AddStage is POST /v1/competitions/{id}/stages.
//
//	@Summary		Aşama ekle
//	@Description	Yarışmanın sonuna yeni bir aşama ekler; en çok 10 aşama olur. Yeni aşamada kimse yoktur: yarışmacılar önceki aşamadan geçişle (POST …/stages/{stageId}/advance) girer. Tablosu gizli (hidden) başlar. Tarihleri öncekilerle çakışamaz (409 stage_overlap): bir aşama, öncekinin bitişinden önce başlamaz. Etkinliğin tarihlerinin dışına taşan aşama eklenir, yanıtta outsideEvent true olur. Sonuç bundan sonra son aşamanın sıralamasıdır; değiştirmek için PUT /competitions/{id}/composite. Ağırlıklı toplam seçiliyse yeni aşamanın ağırlığı 0'dır. İlan edilmiş sürümler değişmez. Yeni aşamanın id'sini istemci üretebilir: aynı id ile ikinci istek yeni aşama eklemez, yarışmayı şimdiki hâliyle döner. Yarışma draft, open ya da running olmalı. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				addCompetitionStage
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string							true	"Yarışma"	format(uuid)
//	@Param			body	body		CompetitionStageCreateRequest	true	"Ad, puanlama ve tarihler"
//	@Success		201		{object}	Competition
//	@Failure		400		{object}	openapi.Problem	"id geçersiz, gövde okunamadı (invalid_body) ya da girdi hatalı (competition_invalid; reason: name_required, name_too_long, strategy_unknown, stage_config_invalid, stage_dates_invalid, stage_start_required, too_many_stages, normalization_required, series_needs_rank_points; ayar hatasında fields)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Tarihler başka bir aşamayla çakışıyor (stage_overlap), id başka bir yarışmanın ya da kaldırılmış bir aşamanın (competition_conflict) ya da yarışma kapalı ya da iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/stages [post]
func (h *CompetitionHandler) AddStage(c fiber.Ctx) error {
	var body stageAddBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		got, err := h.svc.AddStage(c.Context(), p, id, competition.AddStageInput{
			ID: body.ID, Name: body.Name, Strategy: body.Strategy, Config: body.Config, StartsAt: body.StartsAt, EndsAt: body.EndsAt,
		})
		return got, fiber.StatusCreated, err
	})
}

// stageArchiveBody is POST
// /v1/competitions/{id}/stages/{stageId}/archive's body.
type stageArchiveBody struct {
	// Reason is required once the Competition runs or is closed, or the Stage
	// has a live row in its ledger.
	Reason string `json:"reason" maxLength:"1000" example:"Final yapılmayacak"`
} //	@name	CompetitionStageArchiveRequest

// ArchiveStage is POST /v1/competitions/{id}/stages/{stageId}/archive.
//
//	@Summary		Aşamayı kaldır
//	@Description	Aşamayı yarışmadan çıkarır; puan satırları ve geri alınmış geçişleri defterde durur, aşama geri gelmez. İlk aşama kaldırılmaz (409 first_stage). Aşamaya ya da aşamadan geri alınmamış bir geçiş varsa önce o geri alınır (409 stage_advanced). İkiden çok aşama varken ağırlığı olan aşama önce sıfırlanır (409 stage_has_weight). Tek aşama kalınca sonuç kuralı ve ağırlıklar silinir. Yarışma başladıktan sonra ya da aşamada canlı bir puan ya da gönderim varken reason zorunludur (reason_required). İlan edilmiş sürümler değişmez. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				archiveCompetitionStage
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string							true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string							true	"Aşama"		format(uuid)
//	@Param			body	body		CompetitionStageArchiveRequest	true	"Kaldırma nedeni"
//	@Success		200		{object}	Competition
//	@Failure		400		{object}	openapi.Problem	"id ya da stageId geçersiz, gövde okunamadı (invalid_body), neden yok (reason_required), çok uzun ya da kalan aşamanın puanları yarışmanın serisinde toplanamaz (competition_invalid; reason: reason_too_long, series_needs_rank_points)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Aşama bu yarışmanın değil ya da kaldırılmış (stage_not_found); etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Failure		409		{object}	openapi.Problem	"İlk aşama (first_stage), geri alınmamış geçiş var (stage_advanced), aşamanın ağırlığı var (stage_has_weight) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/stages/{stageId}/archive [post]
func (h *CompetitionHandler) ArchiveStage(c fiber.Ctx) error {
	var body stageArchiveBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	return h.withStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		got, err := h.svc.ArchiveStage(c.Context(), p, id, stageID, body.Reason)
		return got, fiber.StatusOK, err
	})
}

// advanceBody is POST /v1/competitions/{id}/stages/{stageId}/advance's body.
type advanceBody struct {
	Rule string `json:"rule" validate:"required" enums:"top_n,threshold,manual" example:"top_n"`
	// N is top_n's last place, Threshold threshold's lowest score; left out of
	// the other rules.
	N         *int            `json:"n" minimum:"1" maximum:"10000" example:"10"`
	Threshold *scoring.Points `json:"threshold" swaggertype:"number" example:"200"`
	// EntrantIDs are who a manual rule takes. In the other two they are who
	// the caller saw meet the rule: 409 advance_changed when others do now.
	// Without them nothing is checked.
	EntrantIDs []uuid.UUID `json:"entrantIds"`
	Reason     string      `json:"reason" validate:"required" maxLength:"1000" example:"İlk 10 finale kaldı"`
} //	@name	CompetitionAdvanceRequest

// Advance is POST /v1/competitions/{id}/stages/{stageId}/advance.
//
//	@Summary		Sonraki aşamaya geçir
//	@Description	Aşamadan bir sonrakine geçenleri belirler ve yazar. rule top_n ilk n dereceyi alır, n. dereceyi paylaşanların hepsi geçer; threshold puanı threshold ve üstü olanları; manual entrantIds'te sayılanları (puanı olmayan da olur, kimse üyesi olduğu yarışmacıyı sayamaz: 403 own_entrant). top_n ve threshold'da entrantIds isteğe bağlıdır: ekranda görülen listedir, kurala uyanlar artık başkaysa hiçbir şey yazılmaz ve 409 advance_changed yeni listeyi entrantIds'te döner. Geçenler o anda kaydedilir: önceki aşamada sonradan değişen puan onları değiştirmez, geçişin outdated'i true olur. Geçmeyen yarışmacı sonraki aşamada görünmez, orada puan alamaz; önceki aşamanın sıralamasında kalır. Herkese açık tablo ve yarışmacının kendi görünümü artık sonraki aşamanındır; o tablo zaten durmuşsa (freezeAt geçmiş ya da yarışma kapanmış) önceki aşamanınki kalır. Bir aşamadan geri alınmamış tek geçiş olur (409 stage_advanced). Kimse uymuyorsa 409 nobody_advances. İlan edilmiş sürümler değişmez. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				advanceCompetitionStage
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Yarışma"				format(uuid)
//	@Param			stageId	path		string						true	"Geçişin yapıldığı aşama"	format(uuid)
//	@Param			body	body		CompetitionAdvanceRequest	true	"Kural ve nedeni"
//	@Success		201		{object}	competition.Advancement
//	@Failure		400		{object}	openapi.Problem	"id ya da stageId geçersiz, gövde okunamadı (invalid_body), puan geçersiz (invalid_points), neden yok (reason_required), manual'da sayılan yarışmacı etkin değil (unknown_entrant) ya da iki kez sayılmış (duplicate_entrant) ya da girdi hatalı (competition_invalid; reason: advance_rule_invalid, advance_n_invalid, advance_threshold_invalid, advance_entrants_required, entrant_not_in_stage, reason_too_long)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok ya da manual'da sayılan bir yarışmacının üyesi (own_entrant), ya da top_n ve threshold'da aşamayı jüri puanlıyor ve çağıran bu yarışmada yarışıyor (competes_here; ilk sonuç ilan edilene kadar) ya da aşamanın jürisinde ve puanlamadığı teslim var (judges_here)"
//	@Failure		404		{object}	openapi.Problem	"Aşama bu yarışmanın değil ya da kaldırılmış (stage_not_found); etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Failure		409		{object}	openapi.Problem	"Sonraki aşama yok (no_next_stage), geri alınmamış geçiş var (stage_advanced), kurala uyan yok (nobody_advances), uyanlar değişmiş (advance_changed; entrantIds) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/stages/{stageId}/advance [post]
func (h *CompetitionHandler) Advance(c fiber.Ctx) error {
	var body advanceBody
	if refused, err := bodyWithPoints(c, &body); refused {
		return err
	}
	return h.withStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		made, err := h.svc.Advance(c.Context(), p, id, stageID, competition.AdvanceInput{
			Rule: body.Rule, N: body.N, Threshold: body.Threshold, EntrantIDs: body.EntrantIDs, Reason: body.Reason,
		})
		return made, fiber.StatusCreated, err
	})
}

// Advancements is GET /v1/competitions/{id}/advancements.
//
//	@Summary		Aşama geçişlerini listele
//	@Description	Yarışmanın aşamalar arası geçişleri, en yenisi önce, geri alınanlar (revokedAt) dahil. outdated true ise kurala şimdi başkaları uyuyor: geçiş geri alınıp yeniden yapılmadıkça geçenler değişmez. Jürinin puanladığı aşamanın tablosu çağırana kapalıysa (competes_here, judges_here) o aşamadan geçişte outdated yoktur, entrantIds ada göre sıralıdır. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				listCompetitionAdvancements
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Success		200		{array}		competition.Advancement
//	@Failure		400		{object}	openapi.Problem	"id geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı okuma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Router			/competitions/{id}/advancements [get]
func (h *CompetitionHandler) Advancements(c fiber.Ctx) error {
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		list, err := h.svc.Advancements(c.Context(), p, id)
		return list, fiber.StatusOK, err
	})
}

// RevokeAdvancement is POST
// /v1/competitions/{id}/advancements/{advancementId}/revoke.
//
//	@Summary		Aşama geçişini geri al
//	@Description	Geçişi nedeniyle geri alır (silinmez; revokedAt, revokeReason dolar): sonraki aşamada kimse kalmaz, herkese açık tablo yeniden önceki aşamanındır. Sonraki aşamada yazılmış puanlar defterde durur, sayılmaz; aynı yarışmacı yeniden geçerse yine sayılır. Sonraki aşamadan da geçiş yapıldıysa önce o geri alınır (409 stage_advanced). Neden zorunlu (reason_required), en çok 1000 karakter. İlan edilmiş sürümler değişmez. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				revokeCompetitionAdvancement
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id				path		string						true	"Yarışma"	format(uuid)
//	@Param			advancementId	path		string						true	"Geçiş"		format(uuid)
//	@Param			body			body		CompetitionReasonRequest	true	"Geri alma nedeni"
//	@Success		200				{object}	competition.Advancement
//	@Failure		400				{object}	openapi.Problem	"id, advancementId ya da gövde geçersiz, neden yok (reason_required) ya da çok uzun (competition_invalid; reason: reason_too_long)"
//	@Failure		401				{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403				{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404				{object}	openapi.Problem	"Geçiş, yarışma ya da etkinliği yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409				{object}	openapi.Problem	"Geçiş zaten geri alınmış (competition_conflict), sonraki aşamadan da geçiş yapılmış (stage_advanced) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413				{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/advancements/{advancementId}/revoke [post]
func (h *CompetitionHandler) RevokeAdvancement(c fiber.Ctx) error {
	var body reasonBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	advancementID, ok := pathID(c, "advancementId")
	if !ok {
		return badID(c, "advancementId")
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		got, err := h.svc.RevokeAdvancement(c.Context(), p, id, advancementID, body.Reason)
		return got, fiber.StatusOK, err
	})
}

// compositeBody is PUT /v1/competitions/{id}/composite's body.
type compositeBody struct {
	Kind string `json:"kind" validate:"required" enums:"last_stage,weighted_sum,rank_points" example:"weighted_sum"`
	// Normalization is weighted_sum's only: none takes the scores as they
	// are, max divides them by the Stage's highest, minmax puts its lowest at
	// 0 and its highest at 1.
	Normalization string `json:"normalization" enums:"none,max,minmax" example:"max"`
	// RankPoints are rank_points' for each place, the first one first; 0 past
	// its end.
	RankPoints []scoring.Points `json:"rankPoints" maxItems:"100"`
	// Weights are weighted_sum's, in percent: one for each Stage, 100
	// together.
	Weights []stageWeightBody `json:"weights"`
	// Reason is required once the Competition runs or is closed, or a Stage
	// has a live row in its ledger.
	Reason string `json:"reason" maxLength:"1000" example:"Duyurudaki oranlar"`
} //	@name	CompetitionCompositeRequest

// stageWeightBody is a Stage's part in CompetitionCompositeRequest.
type stageWeightBody struct {
	StageID uuid.UUID      `json:"stageId" validate:"required"`
	Weight  scoring.Points `json:"weight" validate:"required" swaggertype:"number" minimum:"0" maximum:"100" example:"70"`
} //	@name	CompetitionStageWeight

// SetComposite is PUT /v1/competitions/{id}/composite.
//
//	@Summary		Birleşik puan kuralını seç
//	@Description	Birden çok aşamalı yarışmanın sonucunun nasıl hesaplanacağını ve aşama ağırlıklarını birlikte yazar; kural bütündür, verilmeyen alan eskisinden kalmaz. last_stage (varsayılan) son aşamanın sıralamasıdır. weighted_sum aşama puanlarını ağırlıklarıyla toplar: weights her aşama için bir yüzdedir (0-100) ve toplamı 100'dür; normalization max puanı aşamanın en yükseğine böler (eksi puan 0 alır; en yükseği sıfırın üstünde değilse herkes 0 alır), minmax en düşüğü 0, en yükseği 1 yapar (hepsi eşitse 1), none puanı olduğu gibi alır ve yalnız bütün aşamalar aynı yöntem ve aynı hazır kuralla (preset) puanlanıyorsa seçilir (normalization_required). Hata ölçüsüyle (rmse, mae) puanlanan ya da jüri puanı z-puanına (zscore) çevrilen bir aşama varsa yalnız minmax seçilir (normalization_required). rank_points her aşamadaki dereceye rankPoints'teki puanı verir. En yüksek puan ve dereceler, geçemeyenler dahil o aşamadaki herkese göredir. Sonuçta yalnız son aşamadakiler sıralanır; bir aşamada puanı olmayan orada 0 alır. Eşit toplamda son aşamadaki derece ayırır, o da eşitse derece paylaşılır. Yarışma başladıktan sonra ya da aşamalarda canlı bir puan ya da gönderim varken reason zorunludur (reason_required). Aşama sıralamaları ve ilan edilmiş sürümler değişmez. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				setCompetitionComposite
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Yarışma"	format(uuid)
//	@Param			body	body		CompetitionCompositeRequest	true	"Kural, ağırlıklar ve nedeni"
//	@Success		200		{object}	Competition
//	@Failure		400		{object}	openapi.Problem	"id geçersiz, gövde okunamadı (invalid_body), puan ya da ağırlık geçersiz (invalid_points), ağırlık verilen aşama bu yarışmanın değil (unknown_stage), neden yok (reason_required) ya da girdi hatalı (competition_invalid; reason: composite_kind_invalid, composite_needs_stages, normalization_invalid, normalization_required, stage_weights_invalid, rank_points_invalid, series_needs_rank_points, reason_too_long)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/composite [put]
func (h *CompetitionHandler) SetComposite(c fiber.Ctx) error {
	var body compositeBody
	if refused, err := bodyWithPoints(c, &body); refused {
		return err
	}
	in := competition.CompositeInput{
		Composite: competition.Composite{Kind: body.Kind, Normalization: body.Normalization, RankPoints: body.RankPoints}, Reason: body.Reason,
	}
	for _, w := range body.Weights {
		in.Weights = append(in.Weights, competition.StageWeight(w))
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		got, err := h.svc.SetComposite(c.Context(), p, id, in)
		return got, fiber.StatusOK, err
	})
}

// queryStage is the optional stageId query parameter; false when it is no id.
func queryStage(c fiber.Ctx) (*uuid.UUID, bool) {
	raw := c.Query("stageId")
	if raw == "" {
		return nil, true
	}
	id, err := uuid.Parse(raw)
	return &id, err == nil
}
