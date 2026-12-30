package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/optional"
)

// How a Stage is scored, its Items and the verdicts on them
// (docs/competitions.md "Questions and verdicts").

// stageInputDetails are competitionInputDetails for a Stage, its Items and a
// verdict.
var stageInputDetails = map[competition.InvalidReason]string{
	competition.ErrStrategyUnknown:       "Puanlama yöntemi geçersiz. Listeden birini seçin.",
	competition.ErrStageConfig:           "Puanlama ayarlarını kontrol edin.",
	competition.ErrStageDates:            "Aşamanın bitişi başlangıcından sonra olmalı.",
	competition.ErrStageNeedsStart:       "Bu puanlama kuralı süreyi aşamanın başlangıcından sayar. Önce başlangıç zamanını girin.",
	competition.ErrStageWindow:           "Bu tarihlerin dışında kalan gönderimler var. Tarihleri onları kapsayacak şekilde seçin ya da önce o gönderimleri geri çekin.",
	competition.ErrVisibilityUnknown:     "Puan tablosunu kimin göreceğini listeden seçin.",
	competition.ErrFreezeRequired:        "Tablonun donacağı zamanı girin.",
	competition.ErrFreeze:                "Dondurma zamanı yalnız donan tabloda olur ve aşamanın başlangıcı ile bitişi arasında kalır.",
	competition.ErrJudgedTable:           "Jürinin puanladığı aşamanın tablosu ilana kadar yalnız düzenleyicilere görünür. Görünürlüğü gizli seçin.",
	competition.ErrStageTakesNoItems:     "Bu aşama sorularla puanlanmıyor. Önce aşamanın puanlama yöntemini değiştirin.",
	competition.ErrItemKey:               "Soru kodu harf ya da rakamla başlar; harf (A-Z), rakam, kısa çizgi ve alt çizgi içerir, en fazla 32 karakterdir.",
	competition.ErrItemKeyTaken:          "Bu aşamada aynı kodla başka bir soru var.",
	competition.ErrItemName:              fmt.Sprintf("Soru adını en fazla %d karakter olacak şekilde kısaltın.", competition.MaxItemNameRunes),
	competition.ErrItemConfig:            "Sorunun puanlama ayarlarını kontrol edin.",
	competition.ErrItemPosition:          "Sorunun listedeki sırası geçersiz. Listeyi yenileyin.",
	competition.ErrTooManyItems:          fmt.Sprintf("Bir aşamada arşivdekiler dahil en fazla %d soru olur.", competition.MaxItems),
	competition.ErrUnknownItem:           "Soru bu aşamada yok ya da arşivde. Soru listesini yenileyin.",
	competition.ErrVerdict:               "Gönderimin sonucunu seçin: kabul, ret ya da derleme hatası.",
	competition.ErrVerdictSubtasks:       "Alt görev puanlarını kontrol edin: her alt görev için bir puan girin, en fazla o alt görevin puanı kadar. Hepsi tam puansa sonucu kabul seçin.",
	competition.ErrVerdictTime:           "Gönderim zamanı aşamanın başlangıcı ile bitişi arasında olmalı.",
	competition.ErrVerdictFuture:         "Gönderim zamanı gelecekte. Tarihi ve saati kontrol edin.",
	competition.ErrVerdictUntimed:        "Gönderimin yapıldığı zamanı girin. Aşamanın bitişi yoksa ya da yarışma kapandıysa zaman boş bırakılamaz.",
	competition.ErrTooManyStages:         fmt.Sprintf("Bir yarışmada en fazla %d aşama olur.", competition.MaxStages),
	competition.ErrAdvanceRule:           "Geçiş kuralı geçersiz. İlk dereceler, en az puan ya da elle seçim seçin.",
	competition.ErrAdvanceN:              fmt.Sprintf("Kaçıncı dereceye kadar geçileceğini 1 ile %d arasında girin. Diğer kurallarda derece girilmez.", competition.MaxAwardRank),
	competition.ErrAdvanceThreshold:      "Geçmek için gereken en az puanı girin. Diğer kurallarda puan girilmez.",
	competition.ErrAdvanceNoEntrants:     "En az bir yarışmacı seçin.",
	competition.ErrNotInStage:            "Bu yarışmacı aşamaya geçmedi.",
	competition.ErrCompositeKind:         "Sonuç kuralını listeden seçin.",
	competition.ErrCompositeStages:       "Birleşik puan için yarışmada en az iki aşama olmalı.",
	competition.ErrNormalization:         "Puanların nasıl eşitleneceğini listeden seçin. Yalnız ağırlıklı toplamda seçilir.",
	competition.ErrNormalizationRequired: "Aşamaların puanlama yöntemleri farklı. Puanları olduğu gibi toplamak yerine eşitleme yöntemi seçin.",
	competition.ErrStageWeights:          "Her aşamaya 0 ile 100 arasında bir ağırlık verin; toplamı 100 olmalı. Ağırlık yalnız ağırlıklı toplamda girilir.",
	competition.ErrRankPoints:            fmt.Sprintf("Derece puanlarını sırayla girin: en az bir, en fazla %d puan, hiçbiri sıfırdan küçük değil. Yalnız derece puanında girilir.", competition.MaxRankPoints),
}

// stageProblem answers the errors only a Stage, its Items and a verdict have;
// false for any other.
func stageProblem(c fiber.Ctx, err error) (bool, error) {
	switch {
	case errors.Is(err, competition.ErrStageNotFound):
		return true, problemDetailCode(c, fiber.StatusNotFound, "Not Found", "Yarışmada böyle bir aşama yok.", "stage_not_found")
	case errors.Is(err, competition.ErrItemNotFound):
		return true, problemDetailCode(c, fiber.StatusNotFound, "Not Found", "Soru bulunamadı ya da arşivde.", "item_not_found")
	}
	if ours, err := severalStagesProblem(c, err); ours {
		return true, err
	}
	var reason competition.InvalidReason
	if !errors.As(err, &reason) {
		return false, nil
	}
	detail, ok := stageInputDetails[reason]
	if !ok {
		return false, nil
	}
	switch {
	case errors.Is(err, competition.ErrErrorsNeedMinMax):
		detail = "Hata ölçüsüyle (rmse, mae) puanlanan bir aşama var. Ağırlıklı toplamda en düşüğü 0, en yükseği 1 yapan eşitlemeyi (minmax) seçin."
	case errors.Is(err, competition.ErrZScoresNeedMinMax):
		detail = "Jüri puanı z-puanına çevrilen bir aşama var. Ağırlıklı toplamda en düşüğü 0, en yükseği 1 yapan eşitlemeyi (minmax) seçin."
	}
	fields := fiber.Map{"reason": string(reason)}
	var setting *competition.SettingError
	if errors.As(err, &setting) {
		fields["fields"] = setting.Fields
	}
	return true, problemWithFields(c, fiber.StatusBadRequest, "Bad Request", detail, "competition_invalid", fields)
}

// withStage is withCompetition for one of its Stages, :stageId.
func (h *CompetitionHandler) withStage(c fiber.Ctx, do func(p authz.Principal, id, stageID uuid.UUID) (any, int, error)) error {
	stageID, ok := pathID(c, "stageId")
	if !ok {
		return badID(c, "stageId")
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) { return do(p, id, stageID) })
}

// competitionStrategy is a Scoring strategy for a form that sets a Stage up.
type competitionStrategy struct {
	Key   string `json:"key" example:"problems"`
	Title string `json:"title" example:"Sorular"`
	// Presets are the strategy's ready settings; empty without any.
	Presets []competitionPreset `json:"presets"`
	// ConfigSchema is the JSON Schema (2020-12) of a Stage's config, its
	// titles in Turkish.
	ConfigSchema json.RawMessage `json:"configSchema" swaggertype:"object"`
	// ItemSchema is an Item's config's, with what any preset takes; absent
	// when the strategy has no Items. A preset's own says what it takes.
	ItemSchema json.RawMessage `json:"itemSchema,omitempty" swaggertype:"object"`
} //	@name	CompetitionStrategy

// competitionPreset is a ready setting of a strategy.
type competitionPreset struct {
	Key    string          `json:"key" example:"fixed"`
	Title  string          `json:"title" example:"Sabit puan"`
	Config json.RawMessage `json:"config" swaggertype:"object"`
	// ItemSchema is the JSON Schema of an Item's config by this preset:
	// without properties when an Item takes none. Absent when the strategy
	// has no Items.
	ItemSchema json.RawMessage `json:"itemSchema,omitempty" swaggertype:"object"`
	// NeedsStart is whether the Stage must have a startsAt by it.
	NeedsStart bool `json:"needsStart" example:"true"`
} //	@name	CompetitionStrategyPreset

// Strategies is GET /v1/competition-strategies.
//
//	@Summary		Puanlama yöntemlerini listele
//	@Description	Bir aşamanın puanlama yöntemleri, ayar formunu kurmak için: presets hazır ayarlardır, configSchema aşama ayarının (config), itemSchema soru ayarının JSON Schema'sıdır (2020-12). manual elle girilen puandır, sorusu yoktur (itemSchema gelmez). problems sorulara verilen gönderim sonuçlarını puanlar: fixed'te her sorunun puanı vardır, icpc'de çözülen her soru 1 sayılır ve eşitlikte ceza süresine bakılır. rubric jürinin puanladığı aşamadır, kriterleri sorularla aynı uçlardadır; jürilik açıkken gelir. Bir hazır ayarın config'inde, aldığı bütün ayarlar varsayılan değerleriyle durur; itemSchema'sı o kuralda sorunun aldığı ayardır (puan, alt görev puanları ya da hiçbiri: properties boş), needsStart aşamanın startsAt'inin zorunlu olduğunu söyler. Yetki: giriş yapmış herkes.
//	@ID				listCompetitionStrategies
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Success		200		{array}		CompetitionStrategy
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Router			/competition-strategies [get]
func (h *CompetitionHandler) Strategies(c fiber.Ctx) error {
	if _, err := caller(c); err != nil {
		return competitionError(c, err)
	}
	out := []competitionStrategy{}
	for _, key := range h.svc.Strategies() {
		strategy, _ := scoring.Lookup(key)
		d := strategy.Describe()
		answer := competitionStrategy{
			Key: key, Title: d.Title, Presets: []competitionPreset{}, ConfigSchema: d.ConfigSchema, ItemSchema: d.ItemSchema,
		}
		for _, p := range d.Presets {
			answer.Presets = append(answer.Presets, competitionPreset(p))
		}
		out = append(out, answer)
	}
	return c.JSON(out)
}

// stageBody is PATCH /v1/competitions/{id}/stages/{stageId}'s body.
type stageBody struct {
	// Name is the Stage's, shown where the Competition has several.
	Name     *string `json:"name" maxLength:"200" example:"Ön eleme"`
	Strategy *string `json:"strategy" example:"problems"`
	// Config is the whole setting (configSchema), not a part of it. A new
	// strategy without one starts from {}.
	Config json.RawMessage `json:"config" swaggertype:"object"`
	// ClearItemConfigs empties the config of every question that is not
	// archived in the same write, for a preset that takes another one.
	ClearItemConfigs bool `json:"clearItemConfigs" example:"false"`
	// StartsAt and EndsAt are the contest's time; null takes one off.
	StartsAt optional.Field[time.Time] `json:"startsAt" swaggertype:"string" format:"date-time"`
	EndsAt   optional.Field[time.Time] `json:"endsAt" swaggertype:"string" format:"date-time"`
	// ConfigVersion is the stage's the change was made on: another one now is
	// 409 stage_changed. Without it nothing is checked.
	ConfigVersion *int `json:"configVersion" example:"4"`
	// BasedOn is the updatedAt of the stage the change was made on, checked
	// as configVersion is; it sees a change of visibility and freezeAt too.
	BasedOn *time.Time `json:"basedOn" format:"date-time"`
	// Visibility is who sees the table before the result is published. Any
	// but frozen drops freezeAt.
	Visibility *string `json:"visibility" enums:"hidden,live,frozen,participants" example:"frozen"`
	// FreezeAt is when a frozen table freezes, within the Stage's dates.
	FreezeAt optional.Field[time.Time] `json:"freezeAt" swaggertype:"string" format:"date-time"`
	// Reason is required once the Competition runs or is closed, or the
	// Stage has a live row in its ledger and the change is one of how it is
	// scored.
	Reason string `json:"reason" maxLength:"1000" example:"Kural duyurudaki gibi düzeltildi"`
} //	@name	CompetitionStageRequest

// UpdateStage is PATCH /v1/competitions/{id}/stages/{stageId}.
//
//	@Summary		Aşamanın puanlamasını düzenle
//	@Description	Verilen alanlar değişir. config bütün olarak yazılır ve yöntemin şemasına uymalıdır (GET /competition-strategies); uymayan ayarlar fields'ta sayılır (config.preset gibi). Yöntem değişirse ayar, config verilmezse boş başlar. Soruların ayarı yeni kurala uymuyorsa (item_config_invalid) clearItemConfigs: true arşivde olmayan bütün soruların config'ini aynı işlemde boşaltır; ya hepsi yazılır ya hiçbiri. configVersion verilirse aşamanın o anki sürümü olmalıdır: aşama ya da bir sorusu arada değiştiyse 409 stage_changed döner, hiçbir şey yazılmaz. basedOn (aşamanın okunan updatedAt'i, metni değiştirilmeden) aynı denetimi yapar ve configVersion'ı artırmayan visibility ile freezeAt değişikliğini de yakalar. Sorular ve defter satırları silinmez: yeni yöntemin okumadığı satırlar sayılmaz, eski yönteme dönülünce yeniden sayılır. startsAt ve endsAt yarışma saatidir, null kaldırır; canlı gönderimler bu tarihlerin dışında kalamaz; ceza süresi başlangıçtan sayıldığından icpc startsAt ister. Yarışma başladıktan sonra ya da aşamada canlı bir puan ya da gönderim varken değişiklik yeniden puanlamadır: reason zorunludur (reason_required). Her puanlama değişikliği configVersion'ı artırır, sıralama hemen yeni ayarla hesaplanır, ilan edilmiş sürümler değişmez. visibility, sonuç ilan edilene kadar tabloyu kimin gördüğüdür: hidden kimse (varsayılan), live herkes canlı, frozen herkes ama freezeAt'ten sonraki kayıtlar, düzeltmeler ve durum değişiklikleri olmadan, participants yalnız giriş yapmış yarışmacılar canlı. frozen freezeAt ister, başka bir seçim onu siler. Yarışma başladıktan sonra visibility ve freezeAt değişikliği de reason ister, puanlamayı değiştirmez. freezeAt'i geriye almak tabloyu o ana döndürür; görülmüş satırları görülmemiş yapmaz. İleri almak ya da visibility'yi live yapmak dondurmadan sonraki kayıtları gösterir. Birden çok aşama varsa tarihler başka bir aşamayla çakışamaz (409 stage_overlap) ve ağırlıklı toplam puanları olduğu gibi topluyorsa (none) aşamaların yöntemi ve hazır kuralı (preset) aynı kalır (normalization_required); hata ölçüsü (rmse, mae) ya da z-puanı (zscore) yalnız minmax ile toplanır. Yarışma iptal edilmişse 409 competition_status. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				updateCompetitionStage
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string					true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string					true	"Aşama"		format(uuid)
//	@Param			body	body		CompetitionStageRequest	true	"Değişen alanlar ve nedeni"
//	@Success		200		{object}	Competition
//	@Failure		400		{object}	openapi.Problem	"id ya da stageId geçersiz, gövde okunamadı (invalid_body), neden yok (reason_required) ya da girdi hatalı (competition_invalid; reason: strategy_unknown, stage_config_invalid, item_config_invalid, stage_dates_invalid, stage_start_required, stage_dates_exclude_verdicts, stage_visibility_unknown, stage_visibility_judged, stage_freeze_required, stage_freeze_invalid, normalization_required, series_needs_rank_points, name_required, name_too_long, reason_too_long; ayar hatasında fields)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Aşama bu yarışmanın değil (stage_not_found); etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Failure		409		{object}	openapi.Problem	"Aşama ya da bir sorusu, gönderilen configVersion ya da basedOn okunduktan sonra değişmiş (stage_changed), tarihler başka bir aşamayla çakışıyor (stage_overlap), puanlanmış ya da bekleyen tahmini olan aşamanın puanlama yöntemi, ölçüsü ya da herkese açık puan oranı değişmez (predictions_exist) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/stages/{stageId} [patch]
func (h *CompetitionHandler) UpdateStage(c fiber.Ctx) error {
	var body stageBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	return h.withStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		got, err := h.svc.UpdateStage(c.Context(), p, id, stageID, competition.StageInput{
			Name: body.Name, Strategy: body.Strategy, Config: body.Config, ClearItemConfigs: body.ClearItemConfigs, StartsAt: body.StartsAt, EndsAt: body.EndsAt,
			Visibility: body.Visibility, FreezeAt: body.FreezeAt, ConfigVersion: body.ConfigVersion, BasedOn: body.BasedOn, Reason: body.Reason,
		})
		return got, fiber.StatusOK, err
	})
}

// Items is GET /v1/competitions/{id}/stages/{stageId}/items.
//
//	@Summary		Aşamanın sorularını listele
//	@Description	Aşamanın soruları kendi sırasıyla, arşivdekiler (archivedAt) dahil. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				listCompetitionItems
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string	true	"Aşama"		format(uuid)
//	@Success		200		{array}		competition.Item
//	@Failure		400		{object}	openapi.Problem	"id ya da stageId geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı okuma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Aşama bu yarışmanın değil (stage_not_found); etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Router			/competitions/{id}/stages/{stageId}/items [get]
func (h *CompetitionHandler) Items(c fiber.Ctx) error {
	return h.withStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		list, err := h.svc.Items(c.Context(), p, id, stageID)
		return list, fiber.StatusOK, err
	})
}

// itemBody is POST /v1/competitions/{id}/stages/{stageId}/items's body.
type itemBody struct {
	Key  string `json:"key" validate:"required" maxLength:"32" example:"A"`
	Name string `json:"name" maxLength:"200" example:"Köprüler"`
	// Config is the Item's setting (itemSchema); {} without one.
	Config json.RawMessage `json:"config" swaggertype:"object"`
	// Position is its place in the list, the last without it.
	Position *int `json:"position" example:"1"`
} //	@name	CompetitionItemRequest

// CreateItem is POST /v1/competitions/{id}/stages/{stageId}/items.
//
//	@Summary		Soru ekle
//	@Description	Sorularla puanlanan aşamaya (problems) bir soru ekler. key tablodaki kodudur (A, B, C); büyük küçük harf ayırmadan arşivde olmayan sorular arasında tektir. config soru ayarıdır (GET /competition-strategies, itemSchema): puan verilmezse soru 1 puandır, icpc'de puan verilmez. position verilmezse listenin sonuna eklenir. Bir aşamada en çok 100 soru olur, arşivdekiler dahil. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				createCompetitionItem
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string					true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string					true	"Aşama"		format(uuid)
//	@Param			body	body		CompetitionItemRequest	true	"Kod, ad ve puan ayarı"
//	@Success		201		{object}	competition.Item
//	@Failure		400		{object}	openapi.Problem	"id ya da stageId geçersiz, gövde okunamadı (invalid_body) ya da girdi hatalı (competition_invalid; reason: stage_takes_no_items, item_key_invalid, item_key_taken, item_name_invalid, item_config_invalid, item_position_invalid, too_many_items; ayar hatasında fields)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Aşama bu yarışmanın değil (stage_not_found); etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Failure		409		{object}	openapi.Problem	"Yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/stages/{stageId}/items [post]
func (h *CompetitionHandler) CreateItem(c fiber.Ctx) error {
	var body itemBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	return h.withStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		item, err := h.svc.CreateItem(c.Context(), p, id, stageID, competition.ItemInput{
			Key: &body.Key, Name: &body.Name, Config: body.Config, Position: body.Position,
		})
		return item, fiber.StatusCreated, err
	})
}

// itemPatchBody is PATCH
// /v1/competitions/{id}/stages/{stageId}/items/{itemId}'s body.
type itemPatchBody struct {
	Key  *string `json:"key" maxLength:"32" example:"A"`
	Name *string `json:"name" maxLength:"200" example:"Köprüler"`
	// Config is the whole setting (itemSchema), not a part of it.
	Config json.RawMessage `json:"config" swaggertype:"object"`
	// Position moves the Item there in the list, from 1 on.
	Position *int `json:"position" example:"1"`
	// Archived takes the Item out of the scoring, or brings it back.
	Archived *bool `json:"archived" example:"false"`
	// Reason is required for a change of config or archived once the
	// Competition runs or is closed, or the Stage has a live row in its
	// ledger.
	Reason string `json:"reason" maxLength:"1000" example:"Sorunun testleri hatalıydı"`
} //	@name	CompetitionItemPatchRequest

// UpdateItem is PATCH /v1/competitions/{id}/stages/{stageId}/items/{itemId}.
//
//	@Summary		Soruyu düzenle ya da arşivle
//	@Description	Verilen alanlar değişir. position soruyu listede o sıraya taşır, ötekiler kayar. archived true soruyu puanlamadan çıkarır; gönderimleri silinmez, false onu geri getirir. Arşivdeki sorunun başka alanı ancak geri getirilirken değişir. Yarışma başladıktan sonra ya da aşamada canlı bir puan ya da gönderim varken config ve archived değişikliği yeniden puanlamadır: reason zorunludur (reason_required). İlan edilmiş sürümler değişmez. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				updateCompetitionItem
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string						true	"Aşama"		format(uuid)
//	@Param			itemId	path		string						true	"Soru"		format(uuid)
//	@Param			body	body		CompetitionItemPatchRequest	true	"Değişen alanlar ve nedeni"
//	@Success		200		{object}	competition.Item
//	@Failure		400		{object}	openapi.Problem	"id, stageId ya da itemId geçersiz, gövde okunamadı (invalid_body), neden yok (reason_required) ya da girdi hatalı (competition_invalid; reason: stage_takes_no_items, item_key_invalid, item_key_taken, item_name_invalid, item_config_invalid, item_position_invalid, reason_too_long; ayar hatasında fields)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Soru aşamada yok ya da arşivde (item_not_found), aşama bu yarışmanın değil (stage_not_found); etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Failure		409		{object}	openapi.Problem	"Yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/stages/{stageId}/items/{itemId} [patch]
func (h *CompetitionHandler) UpdateItem(c fiber.Ctx) error {
	itemID, ok := pathID(c, "itemId")
	if !ok {
		return badID(c, "itemId")
	}
	var body itemPatchBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	return h.withStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		item, err := h.svc.UpdateItem(c.Context(), p, id, stageID, itemID, competition.ItemInput{
			Key: body.Key, Name: body.Name, Config: body.Config, Position: body.Position, Archived: body.Archived, Reason: body.Reason,
		})
		return item, fiber.StatusOK, err
	})
}

// verdictBody is POST /v1/competitions/{id}/stages/{stageId}/verdicts's body.
type verdictBody struct {
	EntrantID uuid.UUID `json:"entrantId" validate:"required"`
	ItemID    uuid.UUID `json:"itemId" validate:"required"`
	Verdict   string    `json:"verdict" validate:"required" enums:"accepted,rejected,compile_error" example:"accepted"`
	// Subtasks is what a rejected submission got from each subtask of the
	// question, in their order, where the Stage's rules have them (ioi);
	// without it the submission got nothing.
	Subtasks []scoring.Points `json:"subtasks"`
	// OccurredAt is when the submission was made, now without it. It is
	// required in a Stage without an endsAt and once the Competition is
	// closed.
	OccurredAt *time.Time `json:"occurredAt"`
} //	@name	CompetitionVerdictRequest

// AddVerdict is POST /v1/competitions/{id}/stages/{stageId}/verdicts.
//
//	@Summary		Gönderim sonucu yaz
//	@Description	Bir yarışmacının bir soruya yaptığı gönderimin sonucunu deftere ekler: accepted, rejected ya da compile_error. IOI kuralında kısmi puan alan gönderim rejected yazılır ve subtasks her alt görevden aldığı puanı sırasıyla taşır; hepsinden tam puan alan accepted'dır. occurredAt gönderimin yapıldığı andır (verilmezse şimdi) ve aşamanın startsAt ile endsAt'i arasında olmalıdır, ikisi de dahil. Aşamanın endsAt'i yoksa ya da yarışma kapandıysa zorunludur; 5 dakikadan ileri bir zaman kabul edilmez. Satırlar hangi sırayla yazılırsa yazılsın sıralama aynıdır; sıra occurredAt'ten okunur. Yanlış satır düzenlenmez, geri çekilir (POST …/entries/{entryId}/revoke) ve doğrusu yazılır. Aynı Idempotency-Key ve içerikle ikinci istek yeni satır yazmaz, ilk satırı döner; içerik farklıysa 409 idempotency_conflict. Kimse üyesi olduğu yarışmacının gönderimini yazamaz (403 own_entrant). Yarışma iptal edilmişse 409 competition_status; kapalı yarışmaya yazılır. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				addCompetitionVerdict
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id				path		string						true	"Yarışma"	format(uuid)
//	@Param			stageId			path		string						true	"Aşama"		format(uuid)
//	@Param			Idempotency-Key	header		string						false	"İsteğin tekrar anahtarı: yazan kişiye ve yarışmaya özel, en çok 128 karakter"
//	@Param			body			body		CompetitionVerdictRequest	true	"Yarışmacı, soru ve sonuç"
//	@Success		201		{object}	CompetitionEntry
//	@Failure		400		{object}	openapi.Problem	"id ya da stageId geçersiz, gövde okunamadı (invalid_body), entrantId ya da itemId yok (missing_field), Idempotency-Key 128 karakterden uzun (request_key_too_long), yarışmacı etkin değil (unknown_entrant) ya da girdi hatalı (competition_invalid; reason: stage_takes_no_items, unknown_item, verdict_invalid, verdict_subtasks_invalid, verdict_outside_stage, verdict_in_future, verdict_time_required, stage_start_required, entrant_not_in_stage)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok ya da kişi yarışmacının üyesi (own_entrant)"
//	@Failure		404		{object}	openapi.Problem	"Aşama bu yarışmanın değil (stage_not_found); etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Failure		409		{object}	openapi.Problem	"Anahtar başka bir istekte kullanılmış (idempotency_conflict) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/stages/{stageId}/verdicts [post]
func (h *CompetitionHandler) AddVerdict(c fiber.Ctx) error {
	var body verdictBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	if body.EntrantID == uuid.Nil || body.ItemID == uuid.Nil {
		return problemDetailCode(c, fiber.StatusBadRequest, "Bad Request", "entrantId and itemId are required", "missing_field")
	}
	return h.withStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		entry, err := h.svc.AddVerdict(c.Context(), p, id, stageID, competition.VerdictInput{
			EntrantID: body.EntrantID, ItemID: body.ItemID, Verdict: scoring.Verdict(body.Verdict), Subtasks: body.Subtasks, OccurredAt: body.OccurredAt,
			RequestKey: c.Get("Idempotency-Key"),
		})
		return entry, fiber.StatusCreated, err
	})
}
