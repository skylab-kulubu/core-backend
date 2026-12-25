package handlers

import (
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// Measures answers GET /v1/news/{id}/measures.
//
//	@Summary		Haberin ölçümü
//	@Description	Haber yayından sonra ne oldu: e-postası kaç kişiye gitti, kaçı açtı, kaçı bağlantıya tıkladı. Yalnız sayı döner, kişi dönmez. Kaynağı olmayan ya da daha hiç okunmamış bölüm null'dır. Bölümün içinde: alan null ve smallGroup false ise bilinmiyor, null ve smallGroup true ise az olduğu için verilmiyor (email'de takip edilen alıcı, links'te o sayı ya da toplamın kalanı 10'dan az), 0 ise gerçekten sıfır. Takip edilen 10 ve üstüyse küçük sayı da verilir (41 alıcıdan 6'sı açtı). undelivered null her zaman bilinmiyor demektir; kaç kişiye gittiği (recipients, sent) hep verilir. email bütün gönderimlerin toplamıdır (SkyNotify ekranından yapılanlar da), her adres bir kez sayılır; readAt sayının SkyNotify'dan okunduğu andır: yayından sonraki iki gün ve postanın açılma ve tıklamaları sayıldığı sürece saatte bir, onun dışında yayından sonra bir yıl günde bir okunur; son sayı durur. links haberin sayfasına giden bütün kısa bağlantıların tıklamalarıdır, haberin hiç bağlantısı yoksa null: kişi değil tıklama sayılır, önizleme ve robotlar total'a girmez, automated'dadır. sources içinde 10'dan az tıklamalı kanallar other satırında toplanır, etiketsizler "" satırındadır; daily içinde sayısı 10'dan az olan gün null'dır (ilk tıklama gününden başlayarak en çok 90 gün, tıklanmayan gün 0; sonrası yalnız total'dadır). Gösterince az sayı ortaya çıkacaksa daily ya da sources'ın kendisi null olur. views ve conversion bugün hep null. Haberi okuyabilen herkes okur. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				getNewsMeasures
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Haber kimliği"	format(uuid)
//	@Success		200	{object}	news.Measures
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable); Retry-After 30"
//	@Router			/news/{id}/measures [get]
func (h *NewsHandler) Measures(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	out, err := h.svc.MeasuresOf(ctx, p, id)
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(out)
}

// ListMeasures answers GET /v1/news/measures.
//
//	@Summary		Birden çok haberin ölçümü
//	@Description	Haber listesinin yanına konacak sayılar: her haber için GET /v1/news/{id}/measures yanıtı, istenen sırada, tekrarlanan kimlik bir kez. Kırılımlar (links.daily, links.sources) yalnız tek haberin yanıtındadır. Olmayan ya da okunamayan haber yanıtta yer almaz. Null, smallGroup ve 0'ın anlamı tek haberdekiyle aynıdır. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				listNewsMeasures
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Param			ids	query		string	true	"Haber kimlikleri, virgülle ayrılmış, en çok 100"
//	@Success		200	{object}	news.MeasuresPage
//	@Failure		400	{object}	openapi.Problem	"ids boş, 100'den çok ya da kimlik değil (invalid_query, param: ids)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Token bir kişinin değil"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable); Retry-After 30"
//	@Router			/news/measures [get]
func (h *NewsHandler) ListMeasures(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	var ids []uuid.UUID
	if raw := c.Query("ids"); raw != "" {
		for _, one := range strings.Split(raw, ",") {
			id, err := uuid.Parse(strings.TrimSpace(one))
			if err != nil {
				return newsError(c, &news.ProblemError{Status: fiber.StatusBadRequest, Code: "invalid_query", Field: "ids",
					Detail: "ids are News ids, separated by commas"})
			}
			ids = append(ids, id)
		}
	}
	out, err := h.svc.Measures(ctx, p, ids)
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(out)
}

// MeasuresSummary answers GET /v1/news/measures/summary.
//
//	@Summary		Bir yılın haberlerinin toplamı
//	@Description	Bir yılda ilk kez yayımlanan haberlerin toplamı, ekiplere ve aylara göre kırılımı ve en çok tıklanan 10 haber. Yıl, haberin ilk yayımlandığı günün (İstanbul) hangi yılın başlangıcıyla bitişi arasına düştüğüdür; haberde seçilen ilgili yıl okunmaz, iki yıla düşen haber başlangıcı geç olandadır. Sonradan yeniden yayımlanan haber ilk yılında kalır, kaldırılmış haber sayılmayı sürdürür. season verilmezse içinde olunan yıl, yoksa en son biten; none hiçbir yıla düşmeyenler (yanıtta season null, byMonth boş). Sayılar haberlerin bugünkü sonucudur: sent giden e-posta, clickers tracked içinden postadaki bağlantıya tıklayan, linkClicks kısa bağlantı tıklaması. sent, tracked ve clickers kişi sayısı değildir: aynı kişi her haberde yeniden sayılır. Bazı haberlerin postası daha okunmadıysa sent yalnız okunanların toplamıdır. Oran clickers / tracked'dır. Takip edilen alıcısı 10'dan az olan haber tracked ve clickers'a girmez, excluded'da sayılır. tracked ve clickers null: orana giren haber yok; sent null: hiçbirinin postası daha okunmadı. previous başlangıcı ondan önce olan en yakın yıldır: yıl sürerken onun aynı sayıda günü, değilse tamamı; through sayılan son gün. byTeam haberin sahip ekibidir, alt ekip üste toplanmaz; ownerTeamId null ekipsiz haberlerdir. byMonth haberin ilk yayımlandığı aydır. views ve applications bugün hep null. YK, ADMIN, DK bütün haberleri, Leader kendi ve alt ekiplerininkini görür. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				getNewsMeasuresSummary
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Param			season	query		string	false	"Yılın kimliği ya da none; boşsa içinde olunan yıl"
//	@Success		200	{object}	news.MeasuresSummary
//	@Failure		400	{object}	openapi.Problem	"season kimlik değil (invalid_query, param: season)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çağıran ne bütün haberleri okuyor ne de bir ekibin Leader'ı (news_view_not_allowed); token bir kişinin değil"
//	@Failure		404	{object}	openapi.Problem	"Böyle bir yıl yok ya da arşivde (news_season_not_found)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable); Retry-After 30"
//	@Router			/news/measures/summary [get]
func (h *NewsHandler) MeasuresSummary(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	var params news.SummaryParams
	switch raw := c.Query("season"); raw {
	case "":
	case news.SeasonNone:
		params.None = true
	default:
		id, err := uuid.Parse(raw)
		if err != nil {
			return newsError(c, &news.ProblemError{Status: fiber.StatusBadRequest, Code: "invalid_query", Field: "season",
				Detail: "season is a Season's id, or none"})
		}
		params.SeasonID = &id
	}
	out, err := h.svc.MeasuresSummary(ctx, p, params)
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(out)
}
