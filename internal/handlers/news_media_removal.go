package handlers

import (
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// RemoveMedia answers POST /v1/news/{id}/media/{mediaId}/remove.
//
//	@Summary		Haberden görseli kaldır
//	@Description	"Görseli kaldır": Medyayı (kapak, galeri fotoğrafı, gövde görseli, paylaşım görseli ya da dosya) haberin bütün sürümlerinden onaysız ve hemen kaldırır. Sunulmuş sürümlerin içeriği değişmez; kaldırma ayrı kaydedilir ve haber bundan sonra her sürümüyle bu Medya olmadan okunur (gövdede o görselin img'i okurlara gitmez). Medyanın bu haberdeki bağları silinir; başka haber bağlamıyorsa 7 gün içinde silinir. Kaldırılan Medya bu habere bir daha eklenemez (yükleyen kişi de ekleyemez; news_media_invalid). Yayındaki haber inscribed'a yeniden yazılır. Denetim kaydına media_removed satırı düşer (note gerekçedir). Yetki: news:approve ya da news:manage (YK, ADMIN); başkasına 403 news_media_remove_not_allowed. Haberin hiçbir sürümü bu Medyayı bağlamıyorsa 404 news_media_not_found, zaten kaldırılmışsa 409 news_media_removed. Çöpteki haberde 409 news_trashed; arşivdeki haberde de çalışır. If-Match isteğe bağlı. Yanıt GET /v1/news/{id} gibidir, yeni ETag'iyle. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				removeNewsMedia
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id			path	string	true	"Haber kimliği"	format(uuid)
//	@Param			mediaId		path	string	true	"Medya kimliği"	format(uuid)
//	@Param			If-Match	header	string	false	"Okunan ETag (tırnaklı sürüm); verilirse haberin sürümü tutmalı"
//	@Param			body		body	news.RemoveMediaInput	false	"İsteğe bağlı gerekçe"
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Görsel kaldıramaz (news_media_remove_not_allowed)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor; haberin hiçbir sürümü bu Medyayı bağlamıyor (news_media_not_found)"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed) ya da Medya zaten kaldırılmış (news_media_removed)"
//	@Failure		412	{object}	openapi.Problem	"Haber okunduktan sonra değişti ya da If-Match bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max); gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		422	{object}	openapi.Problem	"note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
//	@Failure		428	{object}	openapi.Problem	"If-Match zayıf etiket ya da * (news_if_match_required)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/media/{mediaId}/remove [post]
func (h *NewsHandler) RemoveMedia(c fiber.Ctx) error {
	mediaID, err := uuid.Parse(c.Params("mediaId"))
	if err != nil {
		if _, _, cerr := newsCaller(c); cerr != nil {
			return cerr
		}
		return newsError(c, &news.ProblemError{Status: fiber.StatusBadRequest, Code: "invalid_id", Detail: "mediaId is not a UUID",
			Field: "mediaId"})
	}
	return newsTransition(c, false, func(x newsCall, revision *int64, in news.RemoveMediaInput) (news.View, error) {
		return h.svc.RemoveMedia(x.ctx, x.p, x.id, mediaID, revision, in)
	})
}

// NewsPublicCacheControl is the public featured list's Cache-Control: any
// cache may keep an answer five minutes, as the sites' public Event reads;
// the ETag revalidates it after.
const NewsPublicCacheControl = "public, max-age=300"

// PublicFeaturedQuery reports whether the request asks for a surface's
// featured News (?surface=): the public read, with a budget per client and
// an ETag; YK's list on the same path keeps neither.
func PublicFeaturedQuery(c fiber.Ctx) bool {
	return c.Query("surface") != ""
}

// Featured answers GET /v1/news/featured.
//
//	@Summary		Öne çıkarılan haberleri listele
//	@Description	İki okuma, aynı biçimde. surface verilirse (ör. surface=uygulama, SkyApp): o yayın yerinde şu an öne çıkan haberler; girişsiz de okunur ve yanıt herkese aynıdır. Yalnız yayında olanlar gelir (arşivdeki, çöpteki, yayından kaldırılmış, süresi dolmuş, öne çıkarması bitmiş ya da zamanını bekleyen haber yok): her biri bir kez, bitişi en yakın olan önce, en çok limit (5); publication hep live, slug yayın yerindeki kaydın adresidir. Haberin geri kalanı (özet, kapak, gövde) yayın yerindeki kayıttan slug ile okunur. İstemci adresi başına dakikada 120 istek; Cache-Control public, max-age=300 ve ETag. Kayıtta olmayan surface 400 invalid_query (param surface). surface verilmezse YK'nın karar ekranı listesi: şu an öne çıkan ya da öne çıkarılarak zamanını bekleyen onaylı haberler, aynı anda en çok limit (5) kuralının saydıkları ("5'ten 3'ü dolu"); publication live (yüzeylerde) ya da scheduled (onaylı, zamanını bekliyor). Bu listeyi bütün haberleri okuyanlar (news:approve, news:manage: YK, ADMIN; Privileged okuyucu: DK, global:read) okur; başkasına ve servis hesabına 403 news_view_not_allowed, tokensiz 401. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				listFeaturedNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Security
//	@Produce		json
//	@Param			surface	query		string	false	"Yayın yeri anahtarı (GET /v1/news/surfaces); verilirse girişsiz okunan herkese açık liste"
//	@Success		200		{object}	news.FeaturedList
//	@Header			200		{string}	ETag	"surface verilince: yanıtın etiketi"
//	@Failure		400		{object}	openapi.Problem	"surface kayıtta yok (invalid_query, param)"
//	@Failure		401		{object}	openapi.Problem	"surface verilmedi ve token yok; gönderilen token geçersiz (surface verilse de)"
//	@Failure		403		{object}	openapi.Problem	"surface yok ve bütün haberleri okuyamaz (news_view_not_allowed)"
//	@Failure		429		{object}	openapi.Problem	"surface verilince istemci adresinin bütçesi bitti (rate_limited; Retry-After)"
//	@Router			/news/featured [get]
func (h *NewsHandler) Featured(c fiber.Ctx) error {
	if PublicFeaturedQuery(c) {
		list, err := h.svc.PublicFeatured(c.Context(), c.Query("surface"))
		if err != nil {
			return newsError(c, err)
		}
		c.Set(fiber.HeaderCacheControl, NewsPublicCacheControl)
		return c.JSON(list)
	}
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	list, err := h.svc.Featured(ctx, p)
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(list)
}

// Surfaces answers GET /v1/news/surfaces.
//
//	@Summary		Yayın yerlerini listele
//	@Description	Yayın yeri kaydı (config/news-surfaces.json) sırasıyla: anahtar, panelde gösterilen ad ve sitenin kökü (haber sayfası olan yerde; NEWS_SURFACE_ROOTS ortama göre taşır). Kişinin hedefleyemediği yer de listelenir: panel her anahtarı adıyla gösterir. Kimin hangi yeri seçebileceği capabilities'in news.surfaces alanıdır. Girişli her çağıran okur. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				listNewsSurfaces
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{object}	news.SurfaceList
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Router			/news/surfaces [get]
func (h *NewsHandler) Surfaces(c fiber.Ctx) error {
	if _, _, err := newsCaller(c); err != nil {
		return err
	}
	c.Set(fiber.HeaderCacheControl, "private, max-age=300")
	return c.JSON(h.svc.SurfaceRegister())
}
