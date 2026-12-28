package handlers

import (
	"strconv"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
)

// PreviewResult is GET /v1/competitions/{id}/results/preview.
//
//	@Summary		Sonucu önizle
//	@Description	Sonuç şimdi ilan edilse ne yazılacağı: puanı olan etkin yarışmacılar sırayla (sıralama ucuyla aynı hesap: cezalar, ek puanlar ve eşitlik kararları dahil). Birden çok aşamalı yarışmada sonuç bütün yarışmanındır: son aşamadakiler, seçilen birleşik puan kuralıyla (PUT /competitions/{id}/composite) sıralanır; composite kuralı ve aşamaları, satırın stages alanı her aşamadan gelen puanı taşır. basedOn bu sonucun dayandığı her şeyin özetidir (puan defteri, düzeltmeler, eşitlik kararları, yarışmacıların durumu, takımların üyeleri, ödüller ve son ilan edilen sürüm); ilan isteği onu geri gönderir. version ilanın alacağı sürüm; 2 ve sonrasında gerekçe zorunlu. nothingToPublish true ise ilan 409 nothing_to_publish ya da last_stage_empty alır. warnings (last_stage_empty dışında) ilanı engellemez: unscored_entrants (sonuca girmeyecek puansız yarışmacılar), shared_ranks (derecesini paylaşanlar), team_too_small ve team_too_large (üye sayısı teamMin altında ya da teamMax üstünde olan takımlar), ranks_without_award (son ödüllü dereceden önce olup hiçbir derece aralığına girmeyenler), awards_without_entrant (kimsenin almadığı ödüller; awardIds), recipients_not_in_result (elle ödül verilmiş ama sonuçta olmayanlar), organizer_awards (ödül alan ve üyelerinden biri yarışmayı yürütenlerden, yani burada puan yazan ya da değişiklik yapanlardan, yarışmanın görevlilerinden veya etkinliğin Ortak düzenleyici kişilerinden olanlar), missing_stage_scores (birleşik puana giren bir aşamada puanı olmayan ve oradan 0 alanlar), partially_judged (aşamanın istediğinden az jürinin ya da eksik kriterle puanladıkları), last_stage_empty (son aşamaya geçen yok; ilan 409 last_stage_empty alır). Satırın awards alanı aldığı ödüllerdir. Yarışmanın durumu ne olursa olsun okunur. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				previewCompetitionResult
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Success		200		{object}	competition.ResultPreview
//	@Failure		400		{object}	openapi.Problem	"id geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı okuma yetkisi yok (forbidden) ya da sonuca giren bir aşamayı jüri puanlıyor ve çağıran bu yarışmada yarışıyor (competes_here; ilk sonuç ilan edilene kadar) ya da o aşamanın jürisinde ve puanlamadığı teslim var (judges_here)"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Router			/competitions/{id}/results/preview [get]
func (h *CompetitionHandler) PreviewResult(c fiber.Ctx) error {
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		preview, err := h.svc.PreviewResult(c.Context(), p, id)
		return preview, fiber.StatusOK, err
	})
}

// publishResultBody is POST /v1/competitions/{id}/results's body.
type publishResultBody struct {
	// BasedOn is the preview's.
	BasedOn string `json:"basedOn" validate:"required"`
	// Reason is why the result is corrected: required from the second
	// version on.
	Reason string `json:"reason" example:"Ceza işlendi"`
} //	@name	CompetitionPublishResultRequest

// PublishResult is POST /v1/competitions/{id}/results.
//
//	@Summary		Sonucu ilan et
//	@Description	Önizlenen sonucu yarışmanın yeni sürümü olarak yazar: sıra, puan, ödüller ve o anki adlar. Yazılan sürüm değişmez; düzeltme, gerekçesiyle yeni bir sürümdür. basedOn önizlemenin verdiği özettir: o günden beri puan, düzeltme, eşitlik kararı, ödül ya da yarışmacı durumu değiştiyse ya da başka bir sürüm ilan edildiyse hiçbir şey yazılmaz (409 result_changed); önizleme yenilenir. Yarışma running ya da closed olmalı; running ise aynı işlemde closed olur. Taslak, açık, iptal edilmiş ya da arşivdeki yarışma 409 competition_status. İlk sürümde reason isteğe bağlı, sonrakilerde zorunlu (400 reason_required), en çok 1000 karakter; gerekçeye kişi adı yazılmaz: sürümle birlikte değişmeden kalır. Sıra, puan, ödüller ve adlar son sürümle aynıysa (silinen ve gizlenen ad fark sayılmaz) ya da ilk ilanda puanı olan yarışmacı yoksa 409 nothing_to_publish. Birden çok aşama varken son aşamaya kimse geçmediyse 409 last_stage_empty: sonradan eklenen aşama, ilan edilmiş sonucu boşaltmaz. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				publishCompetitionResult
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string							true	"Yarışma"	format(uuid)
//	@Param			body	body		CompetitionPublishResultRequest	true	"Önizlemenin özeti ve gerekçe"
//	@Success		201		{object}	competition.Result
//	@Failure		400		{object}	openapi.Problem	"id (invalid_id) ya da gövde (invalid_body) geçersiz, basedOn yok (missing_field), gerekçe yok (reason_required) ya da çok uzun (competition_invalid; reason: reason_too_long)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Sonucu ilan etme yetkisi yok (forbidden)"
//	@Failure		404		{object}	openapi.Problem	"Yarışma yok, etkinliği arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Failure		409		{object}	openapi.Problem	"Sonuç önizlemeden beri değişti (result_changed), ilan edilecek değişiklik yok (nothing_to_publish), son aşamaya geçen yok (last_stage_empty) ya da yarışmanın durumu izin vermiyor (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/results [post]
func (h *CompetitionHandler) PublishResult(c fiber.Ctx) error {
	var body publishResultBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	if body.BasedOn == "" {
		return problemDetailCode(c, fiber.StatusBadRequest, "Bad Request", "basedOn is required", "missing_field")
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		result, err := h.svc.PublishResult(c.Context(), p, id, competition.PublishInput{BasedOn: body.BasedOn, Reason: body.Reason})
		return result, fiber.StatusCreated, err
	})
}

// Results is GET /v1/competitions/{id}/results.
//
//	@Summary		İlan edilen sürümleri listele
//	@Description	Yarışmanın ilan edilen sonuç sürümleri, en yenisi önce, satırları olmadan: kim, hangi yetkiyle (basis), ne zaman, hangi gerekçeyle ilan etti ve kaç yarışmacı sıralandı. publishedByName kişinin bugünkü adıdır; hesabı silinmişse 'Silinmiş kullanıcı' ve publishedBy gelmez. İlan edilmemişse boş liste. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				listCompetitionResults
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Success		200		{array}		competition.ResultVersion
//	@Failure		400		{object}	openapi.Problem	"id geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı okuma yetkisi yok (forbidden)"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Router			/competitions/{id}/results [get]
func (h *CompetitionHandler) Results(c fiber.Ctx) error {
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		list, err := h.svc.Results(c.Context(), p, id)
		return list, fiber.StatusOK, err
	})
}

// Result is GET /v1/competitions/{id}/results/{version}.
//
//	@Summary		İlan edilen bir sürümü al
//	@Description	Sürüm, satırlarıyla: ilan anındaki sıra, puan, düzeltmeler ve ad. Hesabı silinen kişinin adı bütün sürümlerde 'Silinmiş kullanıcı' (nameState erased), itirazıyla adı kaldırılanın 'Gizli yarışmacı' (hidden) olur; sırası ve puanı durur. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				getCompetitionResult
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Param			version	path		int		true	"Sürüm"	minimum(1)
//	@Success		200		{object}	competition.Result
//	@Failure		400		{object}	openapi.Problem	"id ya da version geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı okuma yetkisi yok (forbidden)"
//	@Failure		404		{object}	openapi.Problem	"Sürüm, etkinlik ya da yarışma yok, yarışma arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Router			/competitions/{id}/results/{version} [get]
func (h *CompetitionHandler) Result(c fiber.Ctx) error {
	version, err := strconv.ParseInt(c.Params("version"), 10, 32)
	if err != nil || version < 1 {
		return badID(c, "version")
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		result, err := h.svc.Result(c.Context(), p, id, int(version))
		return result, fiber.StatusOK, err
	})
}

// nameHideBody is POST
// /v1/competitions/{id}/results/names/{entrantId}/hide's body.
type nameHideBody struct {
	Reason string `json:"reason" example:"Kişinin itirazı"`
	// TicketID is the member of a team whose name goes; without it the
	// Entrant's own name does.
	TicketID *uuid.UUID `json:"ticketId"`
} //	@name	CompetitionNameHideRequest

// HideResultName is POST
// /v1/competitions/{id}/results/names/{entrantId}/hide.
//
//	@Summary		İlan edilen sonuçtan adı kaldır
//	@Description	Yarışmacının adını itirazı üzerine ilan edilen sonuçlarda göstermez: ilan edilmiş bütün sürümlerden kalkar, sonrakilere girmez, yerine 'Gizli yarışmacı' görünür. Takımda ticketId verilirse yalnız o üyenin adı kalkar, takımın adı durur; verilmezse takımın adı kalkar, üyelerinki durur. İlandan önce de yazılır; ilk ilan adı hiç göstermez. Sırası ve puanı durur; adı kalkan satırın hangi soruları çözdüğü herkese açık sayfadan da kalkar. Geri alınmaz. Neden zorunlu (reason_required), en çok 1000 karakter; geçmişe yazılır (name_hidden) ve orada kalır: gerekçeye kişi adı yazılmaz. Ad zaten gizliyse değişiklik olmadan 204. Yarışma iptal edilmiş, kendisi ya da etkinliği arşivde olsa da çalışır. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil) ya da Ortak düzenleyici kişi; üyelere açık ekip ayarı yetmez.
//	@ID				hideCompetitionResultName
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Param			id			path	string						true	"Yarışma"	format(uuid)
//	@Param			entrantId	path	string						true	"Yarışmacı"	format(uuid)
//	@Param			body		body	CompetitionNameHideRequest	true	"Kaldırma nedeni, takım üyesinde bileti"
//	@Success		204	"Ad kaldırıldı"
//	@Failure		400	{object}	openapi.Problem	"id, entrantId (invalid_id) ya da gövde (invalid_body) geçersiz, neden yok (reason_required) ya da çok uzun (competition_invalid; reason: reason_too_long)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Ad kaldırma yetkisi yok (forbidden)"
//	@Failure		404	{object}	openapi.Problem	"Yarışma yok, yarışmacı yarışmanın değil, ticketId takımın üyesi değil ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/results/names/{entrantId}/hide [post]
func (h *CompetitionHandler) HideResultName(c fiber.Ctx) error {
	entrantID, ok := pathID(c, "entrantId")
	if !ok {
		return badID(c, "entrantId")
	}
	var body nameHideBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		if body.TicketID != nil {
			return nil, fiber.StatusNoContent, h.svc.HideMemberName(c.Context(), p, id, entrantID, *body.TicketID, body.Reason)
		}
		return nil, fiber.StatusNoContent, h.svc.HideName(c.Context(), p, id, entrantID, body.Reason)
	})
}
