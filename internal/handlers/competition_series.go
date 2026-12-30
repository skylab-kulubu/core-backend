package handlers

import (
	"context"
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

// The Series routes (docs/competitions.md "Series").

// seriesInputDetails are competitionInputDetails for a Series' settings.
var seriesInputDetails = map[competition.InvalidReason]string{
	competition.ErrNameRequired:      "Serinin adını girin.",
	competition.ErrNameTooLong:       fmt.Sprintf("Seri adını en fazla %d karakter olacak şekilde kısaltın.", competition.MaxNameRunes),
	competition.ErrOwnerTeamRequired: "Serinin sahip ekibini seçin.",
	competition.ErrAggregation:       "Toplama kuralı geçersiz.",
	competition.ErrTieRule:           "Eşitlik kuralı geçersiz.",
	competition.ErrBestN:             fmt.Sprintf("Kaç yarışmanın sayılacağını 1 ile %d arasında girin.", competition.MaxSeriesBestN),
	competition.ErrRankPoints:        fmt.Sprintf("Derece puanlarını sırayla girin: en az bir, en fazla %d puan, hiçbiri sıfırdan küçük değil.", competition.MaxSeriesRankPoints),
	competition.ErrScorePresets:      fmt.Sprintf("En fazla %d hazır puan girin.", competition.MaxScorePresets),
	competition.ErrPersonUnknown:     "Bu yarışmacı diğer yarışmalardaki kayıtlarla eşlenemiyor. Adını yarışmanın kendi sonucundan kaldırın.",
	competition.ErrTooManyPeriods:    fmt.Sprintf("Bir seride en fazla %d dönem olur.", competition.MaxSeriesPeriods),
}

// periodInputDetails are a refused period's.
var periodInputDetails = map[competition.InvalidReason]string{
	competition.ErrNameRequired:    "Dönemin adını girin.",
	competition.ErrNameTooLong:     fmt.Sprintf("Dönem adını en fazla %d karakter olacak şekilde kısaltın.", competition.MaxNameRunes),
	competition.ErrPeriodDates:     "Dönemin ilk ve son gününü girin; son gün ilk günden önce olamaz.",
	competition.ErrPeriodOverlap:   "Dönemin tarihleri başka bir dönemle çakışıyor.",
	competition.ErrPeriodSlugTaken: "Bu adresi serinin başka bir dönemi kullanıyor.",
}

// seriesError is competitionError in a Series' words.
func seriesError(c fiber.Ctx, err error) error {
	details, fields := seriesInputDetails, fiber.Map{}
	var period *competition.PeriodError
	if errors.As(err, &period) {
		details, fields["index"] = periodInputDetails, period.Index
	}
	var reason competition.InvalidReason
	if errors.As(err, &reason) {
		detail, ok := details[reason]
		if !ok {
			detail, ok = competitionInputDetails[reason]
		}
		if ok {
			fields["reason"] = string(reason)
			return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", detail, "competition_invalid", fields)
		}
	}
	return competitionError(c, err)
}

// withSeries runs do for the caller and the :id Series.
func (h *CompetitionHandler) withSeries(c fiber.Ctx, do func(p authz.Principal, id uuid.UUID) (any, int, error)) error {
	p, err := caller(c)
	if err != nil {
		return competitionError(c, err)
	}
	id, ok := pathID(c, "id")
	if !ok {
		return badID(c, "id")
	}
	out, status, err := do(p, id)
	if err != nil {
		return seriesError(c, err)
	}
	if out == nil {
		return c.SendStatus(status)
	}
	return c.Status(status).JSON(out)
}

// SeriesSettingsBody is PATCH /v1/series/{id}'s body: what is given changes.
// It is exported for the document, which reads no unexported embedded type.
type SeriesSettingsBody struct {
	Name *string `json:"name" example:"AGC"`
	// Slug is the Series' address; without one a new Series' is made of its
	// name.
	Slug        *string `json:"slug" example:"agc"`
	Aggregation *string `json:"aggregation" enums:"sum,best_n,rank_points,count_awards" example:"sum"`
	// BestN is how many of a person's best scores best_n adds.
	BestN *int `json:"bestN" example:"5"`
	// RankPoints are the points rank_points gives for the first, second, ...
	// place.
	RankPoints *[]scoring.Points `json:"rankPoints"`
	TieRule    *string           `json:"tieRule" enums:"shared,more_rounds" example:"shared"`
	// ScorePresets are the scores a score form offers.
	ScorePresets *[]scoring.Points `json:"scorePresets"`
	Public       *bool             `json:"public"`
} //	@name	SeriesUpdateRequest

func (b SeriesSettingsBody) input() competition.SeriesInput {
	return competition.SeriesInput{Name: b.Name, Slug: b.Slug, Aggregation: b.Aggregation, BestN: b.BestN,
		RankPoints: b.RankPoints, TieRule: b.TieRule, ScorePresets: b.ScorePresets, Public: b.Public}
}

// seriesCreateBody is POST /v1/series's body.
type seriesCreateBody struct {
	OwnerTeam string `json:"ownerTeam" example:"AGC"`
	SeriesSettingsBody
} //	@name	SeriesCreateRequest

// bodyWithPoints reads a body that has points in it.
func bodyWithPoints(c fiber.Ctx, body any) (refused bool, err error) {
	bound := c.Bind().Body(body)
	switch {
	case bound == nil:
		return false, nil
	case errors.Is(bound, scoring.ErrInvalidPoints):
		return true, competitionError(c, scoring.ErrInvalidPoints)
	default:
		return true, badBody(c)
	}
}

// CreateSeries is POST /v1/series.
//
//	@Summary		Seri oluştur
//	@Description	Bir ekibin yarışmalarının ilan edilmiş sonuçlarını toplayan tabloyu kurar. ownerTeam ve name zorunludur; slug verilmezse addan üretilir. aggregation: sum (varsayılan, puanların toplamı), best_n (kişinin en iyi bestN puanı), rank_points (derecenin rankPoints'teki karşılığı) ya da count_awards (ödül sayısı). tieRule: shared (varsayılan, aynı derece) ya da more_rounds (daha çok yarışmaya katılan önde). scorePresets puan girişinde önerilen puanlar. public varsayılan olarak kapalıdır. Dönemler ayrı uçla yazılır. Yetki: competition:manage (ya da ADMIN, YK grubu) ya da serinin sahip ekibinin ya da üstündeki bir ekibin Lideri; 'Yarışmaları kim yönetir' ayarı üyelere seri ayarı açmaz.
//	@ID				createSeries
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		SeriesCreateRequest	true	"Sahip ekip, ad ve ayarlar"
//	@Success		201		{object}	competition.Series
//	@Failure		400		{object}	openapi.Problem	"Gövde okunamadı (invalid_body), puan geçersiz (invalid_points), sahip ekip geçersiz (owner_team_invalid) ya da ayar hatalı (competition_invalid; reason: owner_team_required, name_required, name_too_long, slug_invalid, aggregation_invalid, tie_rule_invalid, best_n_invalid, rank_points_invalid, too_many_score_presets)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Serinin ayarlarını yönetme yetkisi yok"
//	@Failure		409		{object}	openapi.Problem	"Adresi başka bir seri kullanıyor (slug_taken)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503		{object}	openapi.Problem	"Ekip listesi şu an okunamıyor (directory_unavailable)"
//	@Router			/series [post]
func (h *CompetitionHandler) CreateSeries(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitionError(c, err)
	}
	var body seriesCreateBody
	if refused, err := bodyWithPoints(c, &body); refused {
		return err
	}
	in := body.input()
	in.OwnerTeam = body.OwnerTeam
	created, err := h.svc.CreateSeries(c.Context(), p, in)
	if err != nil {
		return seriesError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

// ListSeries is GET /v1/series.
//
//	@Summary		Serileri listele
//	@Description	Kişinin okuyabildiği seriler, ada göre; hiç yoksa boş liste. lifecycle: current (varsayılan) arşivde olmayanlar, inactive yalnız arşivdekiler, all hepsi. Okuma yetkisi: competition:manage (ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), serinin sahip ekibinin ya da üstündeki bir ekibin Lideri ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan sahip ekibin üyesi.
//	@ID				listSeries
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			ownerTeam	query		string	false	"Sahip ekibin kodu"
//	@Param			lifecycle	query		string	false	"Arşiv görünümü"	Enums(current,inactive,all)	default(current)
//	@Success		200		{array}		competition.Series
//	@Failure		400		{object}	openapi.Problem	"lifecycle geçersiz (invalid_query)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Router			/series [get]
func (h *CompetitionHandler) ListSeries(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitionError(c, err)
	}
	visibility, err := lifecycleVisibility(c)
	if err != nil {
		return badQuery(c, "lifecycle")
	}
	list, err := h.svc.ListSeries(c.Context(), p, c.Query("ownerTeam"), visibility)
	if err != nil {
		return seriesError(c, err)
	}
	return c.JSON(list)
}

// GetSeries is GET /v1/series/{id}.
//
//	@Summary		Seriyi al
//	@Description	Serinin ayarları ve dönemleri. publicPage serinin herkese açık sayfada görünüp görünmediğidir: audience everyone ise herkes görür (reason null), nobody ise reason nedenidir: archived (arşivde), not_public (public kapalı), public_pages_off (seri açık ama sitenin yarışma sayfaları kapalı); birden çoğu geçerliyse bu sıradaki ilki. can.manage ayarları, can.attach yarışma bağlamayı ve ayırmayı söyler. Arşivdeki seri 404. Yetki: competition:manage (ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), serinin sahip ekibinin ya da üstündeki bir ekibin Lideri ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan sahip ekibin üyesi.
//	@ID				getSeries
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Seri"	format(uuid)
//	@Success		200		{object}	competition.Series
//	@Failure		400		{object}	openapi.Problem	"id geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Seriyi okuma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Seri yok ya da arşivde"
//	@Router			/series/{id} [get]
func (h *CompetitionHandler) GetSeries(c fiber.Ctx) error {
	return h.withSeries(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		got, err := h.svc.GetSeries(c.Context(), p, id)
		return got, fiber.StatusOK, err
	})
}

// UpdateSeries is PATCH /v1/series/{id}.
//
//	@Summary		Serinin ayarlarını değiştir
//	@Description	Gövdede verilen alanları değiştirir; tablo her okumada yeni ayarla hesaplanır. best_n bestN ister, rank_points rankPoints ister. Serideki bir yarışmanın sonucu jürinin z-puanından ya da hata ölçülü (rmse, mae) tahminden geliyorsa puanlar sıfırın altına inebilir; o seride sum ve best_n seçilmez (series_needs_rank_points). Sahip ekip değişmez. Yetki: competition:manage (ya da ADMIN, YK grubu) ya da serinin sahip ekibinin ya da üstündeki bir ekibin Lideri; 'Yarışmaları kim yönetir' ayarı üyelere seri ayarı açmaz.
//	@ID				updateSeries
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string	true	"Seri"	format(uuid)
//	@Param			body	body		SeriesUpdateRequest	true	"Değişecek alanlar"
//	@Success		200		{object}	competition.Series
//	@Failure		400		{object}	openapi.Problem	"id (invalid_id) ya da gövde (invalid_body) geçersiz, puan geçersiz (invalid_points) ya da ayar hatalı (competition_invalid; reason: name_required, name_too_long, slug_invalid, aggregation_invalid, tie_rule_invalid, best_n_invalid, rank_points_invalid, too_many_score_presets, series_needs_rank_points)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Serinin ayarlarını yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Seri yok ya da arşivde"
//	@Failure		409		{object}	openapi.Problem	"Adresi başka bir seri kullanıyor (slug_taken)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/series/{id} [patch]
func (h *CompetitionHandler) UpdateSeries(c fiber.Ctx) error {
	var body SeriesSettingsBody
	if refused, err := bodyWithPoints(c, &body); refused {
		return err
	}
	return h.withSeries(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		got, err := h.svc.UpdateSeries(c.Context(), p, id, body.input())
		return got, fiber.StatusOK, err
	})
}

// seriesPeriodsBody is PUT /v1/series/{id}/periods's body.
type seriesPeriodsBody struct {
	Periods *[]competition.SeriesPeriod `json:"periods"`
	// BasedOn is the updatedAt of the Series the list was made from; the
	// write is refused when it is another by now. Without it nothing is
	// checked.
	BasedOn *time.Time `json:"basedOn" format:"date-time"`
} //	@name	SeriesPeriodsRequest

// SetSeriesPeriods is PUT /v1/series/{id}/periods.
//
//	@Summary		Serinin dönemlerini yaz
//	@Description	Gönderilen liste serinin bütün dönemleridir, eskisinin yerine geçer. Dönem adlandırılmış bir gün aralığıdır, iki ucu da dahildir; dönemler çakışmaz. slug verilmezse addan üretilir ve seri içinde tektir. Yarışma, etkinliğinin başladığı güne göre (Europe/Istanbul) döneme düşer. Yetki: competition:manage (ya da ADMIN, YK grubu) ya da serinin sahip ekibinin ya da üstündeki bir ekibin Lideri; 'Yarışmaları kim yönetir' ayarı üyelere seri ayarı açmaz.
//	@ID				setSeriesPeriods
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string	true	"Seri"	format(uuid)
//	@Param			body	body		SeriesPeriodsRequest	true	"Dönemlerin bütün listesi"
//	@Success		200		{object}	competition.Series
//	@Failure		400		{object}	openapi.Problem	"id (invalid_id) ya da gövde (invalid_body) geçersiz, liste uzun ya da bir dönem hatalı (competition_invalid; index: listedeki yeri; reason: too_many_periods, name_required, name_too_long, slug_invalid, period_slug_taken, period_dates_invalid, period_overlap)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Serinin ayarlarını yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Seri yok ya da arşivde"
//	@Failure		409		{object}	openapi.Problem	"Seri basedOn okunduktan sonra değişti (series_changed); hiçbir şey yazılmadı"
//	@Failure		413		{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Router			/series/{id}/periods [put]
func (h *CompetitionHandler) SetSeriesPeriods(c fiber.Ctx) error {
	var body seriesPeriodsBody
	if err := c.Bind().Body(&body); err != nil || body.Periods == nil {
		return badBody(c)
	}
	return h.withSeries(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		got, err := h.svc.SetSeriesPeriods(c.Context(), p, id, *body.Periods, body.BasedOn)
		return got, fiber.StatusOK, err
	})
}

// ArchiveSeries is POST /v1/series/{id}/archive.
//
//	@Summary		Seriyi arşivle
//	@Description	Seri okunmaz olur; yarışmaları ve bağları yerinde kalır, geri getirilince tablo da gelir. Arşivdeki seride bir şey değişmez. Yetki: competition:manage (ya da ADMIN, YK grubu) ya da serinin sahip ekibinin ya da üstündeki bir ekibin Lideri; 'Yarışmaları kim yönetir' ayarı üyelere seri ayarı açmaz.
//	@ID				archiveSeries
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Seri"	format(uuid)
//	@Success		204
//	@Failure		400		{object}	openapi.Problem	"id geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Serinin ayarlarını yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Seri yok"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/series/{id}/archive [post]
func (h *CompetitionHandler) ArchiveSeries(c fiber.Ctx) error {
	return h.withSeries(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		return nil, fiber.StatusNoContent, h.svc.ArchiveSeries(c.Context(), p, id)
	})
}

// RestoreSeries is POST /v1/series/{id}/restore.
//
//	@Summary		Seriyi arşivden geri getir
//	@Description	Arşivde değilse bir şey değişmez. Yetki: competition:manage (ya da ADMIN, YK grubu) ya da serinin sahip ekibinin ya da üstündeki bir ekibin Lideri; 'Yarışmaları kim yönetir' ayarı üyelere seri ayarı açmaz.
//	@ID				restoreSeries
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Seri"	format(uuid)
//	@Success		200		{object}	competition.Series
//	@Failure		400		{object}	openapi.Problem	"id geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Serinin ayarlarını yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Seri yok"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/series/{id}/restore [post]
func (h *CompetitionHandler) RestoreSeries(c fiber.Ctx) error {
	return h.withSeries(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		got, err := h.svc.RestoreSeries(c.Context(), p, id)
		return got, fiber.StatusOK, err
	})
}

// seriesNameBody is the body of POST /v1/series/{id}/names/{entrantId}/hide
// and /show, which may be left out.
type seriesNameBody struct {
	// TicketID is the member of a team whose name it is; without it the
	// Entrant's own person's.
	TicketID *uuid.UUID `json:"ticketId"`
} //	@name	SeriesNameRequest

// HideSeriesName is POST /v1/series/{id}/names/{entrantId}/hide.
//
//	@Summary		Kişinin adını seride gizle
//	@Description	Yarışmacının kişisinin adını, itirazı üzerine, serinin herkese açık bütün sonuçlarında ve tablosunda gizler: ilan edilmiş ve ilan edilecek yarışmalarda, kendi başına da takımda da, yerine 'Gizli yarışmacı' görünür. Takım üyesi ticketId ile verilir; takımın adı ve öteki üyeler durur. Gövde isteğe bağlıdır, bireysel yarışmacıda gerekmez. Kişi, biletinin sahibi hesaptır; misafirse biletindeki e-posta. Tabloda tek satırda ve kendi toplamıyla kalır. Düzenleyiciler gerçek adı görmeye devam eder; nameHiddenInSeries adın gizli olduğunu söyler, takımda üyenin kendi satırında. Yarışma seriden çıksa da ad orada gizli kalır. Geri alınabilir (show). Kişinin serideki bütün biletleri zaten işaretliyse değişiklik olmadan 204; işaretsiz bileti varsa, adı başka bir biletinin işaretiyle zaten gizli görünse bile, o bilet de işaretlenir. Her işaretlemede serinin geçmişine name_hidden yazılır (data.entrantId, takım üyesinde data.ticketId de); neden istenmez. Arşivdeki seride ve arşivdeki yarışmanın yarışmacısıyla da çalışır. Yetki: competition:manage (ya da ADMIN, YK grubu) ya da serinin sahip ekibinin veya üstündeki bir ekibin Lideri (seride can.hideNames); 'Yarışmaları kim yönetir' ayarı üyelere bu yetkiyi vermez.
//	@ID				hideSeriesName
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Param			id			path	string	true	"Seri"	format(uuid)
//	@Param			entrantId	path	string				true	"Kişinin ya da takımının serideki bir yarışmacı kaydı"	format(uuid)
//	@Param			body		body	SeriesNameRequest	false	"Takım üyesinde bileti"
//	@Success		204	"Ad gizlendi"
//	@Failure		400	{object}	openapi.Problem	"id ya da entrantId (invalid_id) ya da gövde (invalid_body) geçersiz ya da kişi başka kayıtlarla eşlenemiyor: ticketId verilmeyen takım, ya da ne hesabı ne e-postası olan bilet (competition_invalid; reason: entrant_person_unknown)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Seride ad gizleme yetkisi yok: yalnız Lider ve yönetim (forbidden)"
//	@Failure		404	{object}	openapi.Problem	"Seri yok, yarışmacı serinin bir yarışmasında değil ya da ticketId o yarışmacının bileti değil (not_found)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/series/{id}/names/{entrantId}/hide [post]
func (h *CompetitionHandler) HideSeriesName(c fiber.Ctx) error {
	return h.withSeriesEntrant(c, h.svc.HideSeriesName)
}

// ShowSeriesName is POST /v1/series/{id}/names/{entrantId}/show.
//
//	@Summary		Kişinin seride gizlenen adını yeniden göster
//	@Description	hide ucunun geri alınışı: kişinin adı serinin herkese açık sonuçlarında ve tablosunda yeniden görünür. Takım üyesi ticketId ile verilir; ticketId verilmeyen takımda değişiklik olmadan 204. Tek yarışmanın sonucundan kaldırılmış ad geri gelmez. Ad gizli değilse değişiklik olmadan 204. Serinin geçmişine name_shown yazılır (data.entrantId, takım üyesinde data.ticketId de). Yetki: hide ile aynı.
//	@ID				showSeriesName
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Param			id			path	string	true	"Seri"	format(uuid)
//	@Param			entrantId	path	string				true	"Kişinin ya da takımının serideki bir yarışmacı kaydı"	format(uuid)
//	@Param			body		body	SeriesNameRequest	false	"Takım üyesinde bileti"
//	@Success		204	"Ad yeniden görünüyor"
//	@Failure		400	{object}	openapi.Problem	"id ya da entrantId (invalid_id) ya da gövde (invalid_body) geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Seride ad gizleme yetkisi yok: yalnız Lider ve yönetim (forbidden)"
//	@Failure		404	{object}	openapi.Problem	"Seri yok, yarışmacı serinin bir yarışmasında değil ya da ticketId o yarışmacının bileti değil (not_found)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/series/{id}/names/{entrantId}/show [post]
func (h *CompetitionHandler) ShowSeriesName(c fiber.Ctx) error {
	return h.withSeriesEntrant(c, h.svc.ShowSeriesName)
}

func (h *CompetitionHandler) withSeriesEntrant(c fiber.Ctx, do func(ctx context.Context, p authz.Principal, seriesID, entrantID uuid.UUID, ticketID *uuid.UUID) error) error {
	entrantID, ok := pathID(c, "entrantId")
	if !ok {
		return badID(c, "entrantId")
	}
	var body seriesNameBody
	if len(c.Body()) > 0 {
		if err := c.Bind().Body(&body); err != nil {
			return badBody(c)
		}
	}
	return h.withSeries(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		return nil, fiber.StatusNoContent, do(c.Context(), p, id, entrantID, body.TicketID)
	})
}

// SeriesHistory is GET /v1/series/{id}/history.
//
//	@Summary		Serinin geçmişini listele
//	@Description	Serinin ayarlarını kim, ne zaman ve hangi yetkiyle (basis) değiştirdi; en yenisi önce. kind: created, updated (data.fields değişen alanların adları; dönemler periods), archived, restored, name_hidden ve name_shown (bir kişinin adı seride gizlendi ya da yeniden gösterildi; data.entrantId). Yarışmanın bağlanması ve ayrılması yarışmanın geçmişindedir. Yetki: competition:manage (ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), serinin sahip ekibinin ya da üstündeki bir ekibin Lideri ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan sahip ekibin üyesi.
//	@ID				listSeriesHistory
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Seri"	format(uuid)
//	@Success		200		{array}		competition.HistoryEvent
//	@Failure		400		{object}	openapi.Problem	"id geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Seriyi okuma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Seri yok ya da arşivde"
//	@Router			/series/{id}/history [get]
func (h *CompetitionHandler) SeriesHistory(c fiber.Ctx) error {
	return h.withSeries(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		list, err := h.svc.SeriesHistory(c.Context(), p, id)
		return list, fiber.StatusOK, err
	})
}

// SeriesLeaderboard is GET /v1/series/{id}/leaderboard.
//
//	@Summary		Serinin sıralaması
//	@Description	Kişi başına toplam: yalnız ilan edilmiş son sürümler, arşivde ya da iptal edilmiş olmayan yarışmalar ve yayımlanmış etkinlikler. publicResults kapalı yarışma da sayılır (competitions[].publicResults). period dönemin slug'ı, season yılın kimliğidir; ikisi birlikte verilmez. Hiçbiri verilmezse bugünü kapsayan dönem, yoksa son başlayan dönem, o da yoksa bütün yarışmalar. Hesabıyla katılan kişi hesabıyla, misafir e-postasıyla haftalar arasında eşleşir; e-posta yanıtta yoktur. Adı silinmiş ya da gizlenmiş satır kimseyle eşleşmez, kendi satırıdır. Yetki: competition:manage (ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), serinin sahip ekibinin ya da üstündeki bir ekibin Lideri ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan sahip ekibin üyesi.
//	@ID				getSeriesLeaderboard
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Seri"	format(uuid)
//	@Param			period	query		string	false	"Dönemin slug'ı"
//	@Param			season	query		string	false	"Yıl"	format(uuid)
//	@Success		200		{object}	competition.SeriesLeaderboard
//	@Failure		400		{object}	openapi.Problem	"id geçersiz, season kimlik değil ya da period ile birlikte (invalid_query)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Seriyi okuma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Seri yok ya da arşivde (not_found) ya da seride böyle bir dönem yok (period_not_found)"
//	@Router			/series/{id}/leaderboard [get]
func (h *CompetitionHandler) SeriesLeaderboard(c fiber.Ctx) error {
	f := competition.LeaderboardFilter{Period: c.Query("period")}
	if raw := c.Query("season"); raw != "" {
		season, err := uuid.Parse(raw)
		if err != nil {
			return badQuery(c, "season")
		}
		f.SeasonID = &season
	}
	return h.withSeries(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		board, err := h.svc.SeriesLeaderboard(c.Context(), p, id, f)
		return board, fiber.StatusOK, err
	})
}

// seriesCompetitionBody is POST /v1/series/{id}/competitions's body.
type seriesCompetitionBody struct {
	EventID uuid.UUID `json:"eventId"`
	// Name is the Event's without one.
	Name string `json:"name" example:"AGC Hafta 1"`
} //	@name	SeriesCompetitionRequest

// CreateInSeries is POST /v1/series/{id}/competitions.
//
//	@Summary		Seriye bağlı yarışma aç
//	@Description	Etkinliğe tek aşamalı, el ile puanlı (manual) taslak bir yarışma ekler ve seriye bağlar. name verilmezse etkinliğin adıdır. Yanıttaki scorePresets serinin hazır puanlarıdır. Etkinlik serinin sahip ekibinin ya da alt ekiplerinden birinin olmalıdır. Yetki: hem etkinliğin yarışmalarını hem serinin sahip ekibinin yarışmalarını yönetmek (competition:manage, Lider ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan ekibin üyesi).
//	@ID				createSeriesCompetition
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string	true	"Seri"	format(uuid)
//	@Param			body	body		SeriesCompetitionRequest	true	"Etkinlik ve yarışmanın adı"
//	@Success		201		{object}	Competition
//	@Failure		400		{object}	openapi.Problem	"id (invalid_id) ya da gövde (invalid_body) geçersiz, eventId yok (missing_field) ya da ad çok uzun (competition_invalid; reason: name_too_long)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Etkinliğin ya da serinin yarışmalarını yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Seri ya da etkinlik yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Etkinlik serinin sahip ekibinin değil (series_owner_mismatch)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503		{object}	openapi.Problem	"Ekip listesi şu an okunamıyor (directory_unavailable)"
//	@Router			/series/{id}/competitions [post]
func (h *CompetitionHandler) CreateInSeries(c fiber.Ctx) error {
	var body seriesCompetitionBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	if body.EventID == uuid.Nil {
		return problemDetailCode(c, fiber.StatusBadRequest, "Bad Request", "eventId is required", "missing_field")
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		created, err := h.svc.CreateInSeries(c.Context(), p, id, body.EventID, body.Name)
		return created, fiber.StatusCreated, err
	})
}

// competitionSeriesBody is PUT /v1/competitions/{id}/series's body.
type competitionSeriesBody struct {
	// SeriesID is null to take the Competition out of its Series.
	SeriesID optional.Field[uuid.UUID] `json:"seriesId" swaggertype:"string" format:"uuid"`
} //	@name	CompetitionSeriesRequest

// SetSeries is PUT /v1/competitions/{id}/series.
//
//	@Summary		Yarışmayı seriye bağla ya da ayır
//	@Description	seriesId verilen seriye bağlar (başka serideyse ondan ayırır), null seriden ayırır. Seri yarışmanın yalnız ilan edilmiş sonucunu sayar. Etkinlik serinin sahip ekibinin ya da alt ekiplerinden birinin olmalıdır. Sonucu jürinin z-puanından ya da hata ölçülü (rmse, mae) tahminden gelen yarışma, puanları toplayan (sum, best_n) seriye bağlanmaz (series_needs_rank_points). İptal edilmiş yarışma değişmez. Yetki: hem etkinliğin yarışmalarını hem serinin sahip ekibinin yarışmalarını yönetmek (competition:manage, Lider ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan ekibin üyesi). Seriden ayırırken o serinin sahip ekibi için de aranır.
//	@ID				setCompetitionSeries
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Param			body	body		CompetitionSeriesRequest	true	"Seri ya da null"
//	@Success		200		{object}	Competition
//	@Failure		400		{object}	openapi.Problem	"id (invalid_id) ya da gövde (invalid_body) geçersiz ya da yarışmanın puanları sıfırın altına inebilir ve seri puanları topluyor (competition_invalid; reason: series_needs_rank_points)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Etkinliğin ya da serinin yarışmalarını yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Yarışma ya da etkinlik yok, arşivde ya da kişi göremiyor (not_found) ya da seri yok ya da arşivde (series_not_found)"
//	@Failure		409		{object}	openapi.Problem	"Etkinlik serinin sahip ekibinin değil (series_owner_mismatch) ya da yarışma iptal edilmiş (competition_status) ya da yarışma o sırada başka bir seriye taşındı (competition_conflict)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503		{object}	openapi.Problem	"Ekip listesi şu an okunamıyor (directory_unavailable)"
//	@Router			/competitions/{id}/series [put]
func (h *CompetitionHandler) SetSeries(c fiber.Ctx) error {
	var body competitionSeriesBody
	if err := c.Bind().Body(&body); err != nil || !body.SeriesID.Set {
		return badBody(c)
	}
	var series *uuid.UUID
	if !body.SeriesID.Null {
		series = &body.SeriesID.Value
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		got, err := h.svc.SetSeries(c.Context(), p, id, series)
		return got, fiber.StatusOK, err
	})
}
