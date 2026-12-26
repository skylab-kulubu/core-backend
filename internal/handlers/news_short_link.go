package handlers

import (
	"github.com/gofiber/fiber/v3"
)

// ShortLink answers GET /v1/news/{id}/short-link.
//
//	@Summary		Haberin ortak kısa bağlantısını getir
//	@Description	Haberin sayfasına giden, paylaşan herkesin kullandığı tek kısa bağlantı. Kanal bağlantının sonuna eklenen kodla ayrılır: shortUrl + "/" + channels[].code (ig, wa, in, yt, ma); channels hep aynı sıradadır. Kimin açtığına bakılmaz; haberi okuyabilen herkes görür. Bağlantı açmaz: yoksa 404 news_no_short_link. Bağlantıyı haber yönetir: /urls listelerinde newsId taşır, açan kişi onu değiştiremez ve kapatamaz (409 managed). Kişilerin kendi açtığı bağlantılar burada dönmez ama tıklamaları haberin ölçümüne girer.
//	@ID				getNewsShortLink
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Haber kimliği"	format(uuid)
//	@Success		200	{object}	news.ShortLink
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor; haberin ortak bağlantısı yok (news_no_short_link)"
//	@Failure		409	{object}	openapi.Problem	"Haber hiç yayımlanmadı (news_not_published) ya da hiçbir sitede sayfası yok (news_no_page)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable); Retry-After 30"
//	@Router			/news/{id}/short-link [get]
func (h *NewsHandler) ShortLink(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	link, err := h.svc.ShortLink(ctx, p, id)
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(link)
}

// EnsureShortLink answers PUT /v1/news/{id}/short-link.
//
//	@Summary		Haberin ortak kısa bağlantısını al, yoksa aç
//	@Description	Bağlantı varsa onu döner (200), yoksa açar (201). Ad haberin slug'ıdır, alınmışsa -2, -3 … eklenir. Hedef haberin sayfası ve yalnız utm_campaign'dir; kanal bağlantının sonuna eklenen kodla gelir (/ig, /wa, /in, /yt, /ma). Aynı anda gelen iki istek tek bağlantı açar. Kapatılmış bağlantı dönmez, yenisi açılır. Gövde yok. Var olanı haberi okuyabilen herkes alır; açmak için ayrıca kısa bağlantı oluşturma yetkisi (url:create, url:access, ADMIN ya da YK grubu) ve haberin yayında olması gerekir.
//	@ID				ensureNewsShortLink
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Haber kimliği"	format(uuid)
//	@Success		200	{object}	news.ShortLink
//	@Success		201	{object}	news.ShortLink
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Bağlantı yok ve çağıran kısa bağlantı açamaz (news_short_link_not_allowed)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Haber yayında değil (news_not_published) ya da hiçbir sitede sayfası yok (news_no_page)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable); Retry-After 30"
//	@Router			/news/{id}/short-link [put]
func (h *NewsHandler) EnsureShortLink(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	link, opened, err := h.svc.EnsureShortLink(ctx, p, id)
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	if opened {
		c.Status(fiber.StatusCreated)
	}
	return c.JSON(link)
}
