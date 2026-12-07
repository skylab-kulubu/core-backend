package handlers

import (
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// RemoveMedia answers POST /v1/news/{id}/media/{mediaId}/remove.
//
//	@Summary		Haberden medyayı kaldır
//	@Description	Medyayı (kapak, galeri fotoğrafı, gövde görseli, paylaşım görseli ya da dosya) haberin bütün sürümlerinden onaysız ve hemen kaldırır. Sürümlerin kaydı değişmez, ama haber bundan sonra her sürümüyle bu medya olmadan okunur; gövdedeki img okurlara gitmez. Medyanın bu haberdeki bağları silinir; başka haber bağlamıyorsa medya 7 gün içinde silinir.
//	@Description
//	@Description	Kaldırılan medya bu habere bir daha eklenemez, yükleyen kişi tarafından da. Yayındaki haber sitelerde de güncellenir. note isteğe bağlı gerekçedir ve haberin denetim kaydına yazılır. Arşivdeki haberde de çalışır. If-Match isteğe bağlıdır. Yanıt GET /news/{id} ile aynı biçimdedir ve yeni ETag'i taşır.
//	@Description
//	@Description	Yetki: news:approve ya da news:manage rolü, ADMIN ya da YK grubu.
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
//	@Failure		403	{object}	openapi.Problem	"Medya kaldırma yetkisi yok (news_media_remove_not_allowed)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor; haberin hiçbir sürümü bu medyayı bağlamıyor (news_media_not_found)"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed) ya da medya zaten kaldırılmış (news_media_removed)"
//	@Failure		412	{object}	openapi.Problem	"Haber okunduktan sonra değişti ya da If-Match bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max)"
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

// Featured answers GET /v1/news/featured.
//
//	@Summary		Öne çıkarılan haberleri listele
//	@Description	Şu an öne çıkan ya da öne çıkarılmış olarak yayın zamanını bekleyen onaylı haberleri verir; aynı anda en çok 5 haber sınırının saydıkları bunlardır. Her haber bir kez gelir, öne çıkarmanın bitişi (featuredUntil) en yakın olan önce; publication live (yayında) ya da scheduled (onaylı, zamanını bekliyor) olur. Arşivdeki, çöpteki, yayından kaldırılmış, süresi dolmuş ya da öne çıkarması bitmiş haber sayılmaz.
//	@Description
//	@Description	Yetki: news:manage ya da news:approve rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur). Servis hesabı 403 alır.
//	@ID				listFeaturedNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{object}	news.FeaturedList
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Bütün haberleri okuyamaz (news_view_not_allowed)"
//	@Router			/news/featured [get]
func (h *NewsHandler) Featured(c fiber.Ctx) error {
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
//	@Summary		Haber yüzeylerini listele
//	@Description	Haberin yayımlanabileceği yüzeyleri sabit sırayla verir: anahtar, görünen ad ve haber sayfası olan yüzeyde sitenin kök adresi. Çağıranın seçemediği yüzeyler de listelenir; çağıranın hangilerini seçebileceği GET /users/me/capabilities yanıtının news.surfaces alanındadır.
//	@Description
//	@Description	Yetki: geçerli bir token yeterlidir.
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
