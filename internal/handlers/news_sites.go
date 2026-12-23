package handlers

import (
	"strconv"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// Another Team's site (docs/news-workflow.md "Another Team's site"): its
// Leaders do not read the News itself, so these answer the request and the
// site's list, never a news.View.

// SiteRequests answers GET /v1/news/surface-requests.
//
//	@Summary		Ekip sitelerine gelen haber isteklerini listele
//	@Description	Başka ekiplerin haberlerinin, çağıranın yönettiği sitelerde görünme istekleri; en uzun bekleyen önce, en çok 200. İstek, sürüm YK kararı bekledikçe listelenir; yanıtlanan da (accepted, declined) durur, çünkü yanıt o zamana dek değişebilir. Her öğede sürümün başlığı, özeti, sahibi ekibi, istenen site, haberin yayındaki sürümünün o sitede olup olmadığı (onSite) ve yanıt verilip verilemeyeceği (canAnswer) vardır; haberi yazan ve gönderen kişi yoktur. Site yöneticisi: sitenin ekibinin (config/news-surfaces.json defaultTeams) ve üstündeki ekiplerin Liderleri ve koordinatörleri; news:manage ve news:approve (ADMIN, YK) bütün sitelere bakar ve onların yerine yanıtlar. DK okur, yanıtlamaz. Hiçbir siteyi yönetmeyene boş liste. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				listNewsSurfaceRequests
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Param			surface	query		string	false	"Yalnız bu sitenin istekleri (yayın yeri anahtarı)"
//	@Success		200		{object}	news.SiteRequestList
//	@Failure		400		{object}	openapi.Problem	"surface bir ekibin sitesi değil (invalid_query, param)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabı; ya da surface başka ekibin sitesi (news_site_not_allowed)"
//	@Failure		503		{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/surface-requests [get]
func (h *NewsHandler) SiteRequests(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	list, err := h.svc.SiteRequests(ctx, p, c.Query("surface"))
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(list)
}

// SiteRequestPreview answers GET
// /v1/news/{id}/surface-requests/{surface}/preview.
//
//	@Summary		İstenen haberi önizle
//	@Description	Siteyi isteyen ve YK kararı bekleyen sürümün okurların göreceği hâli (GET /v1/news/{id}/preview ile aynı biçim; kişi adı ve iş akışı alanı yok). Haberin başka sürümü okunmaz. Okuyabilenler: sitenin yöneticileri (GET /v1/news/surface-requests), news:manage, news:approve (ADMIN, YK) ve DK. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				previewNewsSurfaceRequest
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Haber kimliği"	format(uuid)
//	@Param			surface	path		string	true	"Yayın yeri anahtarı"
//	@Success		200		{object}	news.Projection
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Başka ekibin sitesi (news_site_not_allowed)"
//	@Failure		404		{object}	openapi.Problem	"Haberin bu siteyi isteyen ve YK kararı bekleyen sürümü yok; surface bir ekibin sitesi değil"
//	@Failure		503		{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/surface-requests/{surface}/preview [get]
func (h *NewsHandler) SiteRequestPreview(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	out, err := h.svc.SiteRequestPreview(ctx, p, id, c.Params("surface"))
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(out)
}

// AcceptSurface answers POST
// /v1/news/{id}/surface-requests/{surface}/accept.
//
//	@Summary		Haberi ekibin sitesine kabul et
//	@Description	"Kabul et": başka ekibin, YK kararı bekleyen sürümünün sitede görünmesini kabul eder. YK onaylayınca haber sitede yayımlanır; kabul edilmeyen site onaydan düşer. Yanıt YK karar verene dek değiştirilebilir; yeni sürüm yeniden ister. Aynı yanıt yeniden verilirse bir şey yazılmaz. Denetim kaydına surface_accepted satırı düşer; haberi gönderen kendi sitesini kabul ettiyse selfApproved true. Yetki: sitenin yöneticileri (GET /v1/news/surface-requests); news:manage ve news:approve (ADMIN, YK) onların yerine. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				acceptNewsSurface
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string				true	"Haber kimliği"	format(uuid)
//	@Param			surface	path		string				true	"Yayın yeri anahtarı"
//	@Param			body	body		news.DecisionInput	true	"Yanıtlanan sürüm (versionId) ve isteğe bağlı not"
//	@Success		200		{object}	news.SiteRequest
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Başka ekibin sitesi (news_site_not_allowed)"
//	@Failure		404		{object}	openapi.Problem	"Haber bu siteyi istemiyor; surface bir ekibin sitesi değil"
//	@Failure		409		{object}	openapi.Problem	"Sürüm artık YK kararı beklemiyor (news_not_pending) ya da bekleyen başka sürüm (news_version_changed)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max); gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		422		{object}	openapi.Problem	"note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
//	@Failure		503		{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/surface-requests/{surface}/accept [post]
func (h *NewsHandler) AcceptSurface(c fiber.Ctx) error { return h.answerSurface(c, true) }

// DeclineSurface answers POST
// /v1/news/{id}/surface-requests/{surface}/decline.
//
//	@Summary		Haberi ekibin sitesine alma
//	@Description	"Geri çevir": başka ekibin sürümünün sitede görünmesini geri çevirir; gerekçe (note) zorunludur, haberi gönderen okur ve bildirim alır. Haberin öteki yayın yerleri etkilenmez: YK sürümü bu site olmadan onaylar. Yanıt YK karar verene dek değiştirilebilir. Denetim kaydına surface_declined satırı düşer. Yetki accept ile aynı. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				declineNewsSurface
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string				true	"Haber kimliği"	format(uuid)
//	@Param			surface	path		string				true	"Yayın yeri anahtarı"
//	@Param			body	body		news.DecisionInput	true	"Yanıtlanan sürüm (versionId) ve gerekçe"
//	@Success		200		{object}	news.SiteRequest
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Başka ekibin sitesi (news_site_not_allowed)"
//	@Failure		404		{object}	openapi.Problem	"Haber bu siteyi istemiyor; surface bir ekibin sitesi değil"
//	@Failure		409		{object}	openapi.Problem	"Sürüm artık YK kararı beklemiyor (news_not_pending) ya da bekleyen başka sürüm (news_version_changed)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max); gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		422		{object}	openapi.Problem	"Gerekçe yok (news_note_required, field); note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
//	@Failure		503		{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/surface-requests/{surface}/decline [post]
func (h *NewsHandler) DeclineSurface(c fiber.Ctx) error { return h.answerSurface(c, false) }

func (h *NewsHandler) answerSurface(c fiber.Ctx, accept bool) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	if newsBodyTooLarge(c) {
		return tooLarge(c)
	}
	var in news.DecisionInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "invalid_body")
	}
	out, err := h.svc.AnswerSurface(ctx, p, id, c.Params("surface"), accept, in)
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(out)
}

// SiteNews answers GET /v1/news/sites/{surface}.
//
//	@Summary		Ekip sitesindeki haberleri listele
//	@Description	Sitede yayında olan ve yayımlanmak üzere onaylanmış haberler, hangi ekibin olursa olsun; en son değişen önce, sayfa doluysa nextCursor sonraki sayfanın cursor'ıdır. live sitede şu an yayında, scheduledAt onaylı sürümün siteye çıkacağı zaman. canManage: çağıran haberi siteden kaldırabilir. Okuyabilenler: sitenin yöneticileri (GET /v1/news/surface-requests), news:manage, news:approve (ADMIN, YK) ve DK. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				listSiteNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Param			surface	path		string	true	"Yayın yeri anahtarı"
//	@Param			limit	query		int		false	"Sayfa boyu, 1–100"	minimum(1)	maximum(100)	default(50)
//	@Param			cursor	query		string	false	"Önceki sayfanın nextCursor'ı"
//	@Success		200		{object}	news.SiteNewsPage
//	@Failure		400		{object}	openapi.Problem	"Sorgu geçersiz (invalid_query, param)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabı; ya da başka ekibin sitesi (news_site_not_allowed)"
//	@Failure		404		{object}	openapi.Problem	"surface bir ekibin sitesi değil"
//	@Failure		503		{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/sites/{surface} [get]
func (h *NewsHandler) SiteNews(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	limit := 0
	if raw := c.Query("limit"); raw != "" {
		if limit, err = strconv.Atoi(raw); err != nil || limit < 1 || limit > news.MaxPage {
			return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "limit is 1 to 100", "invalid_query", fiber.Map{"param": "limit"})
		}
	}
	page, err := h.svc.SiteNews(ctx, p, c.Params("surface"), limit, c.Query("cursor"))
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(page)
}

// RemoveFromSite answers POST /v1/news/{id}/surfaces/{surface}/remove.
//
//	@Summary		Haberi ekibin sitesinden kaldır
//	@Description	Haberi yalnız bu siteden, onaysız ve hemen kaldırır; öteki yayın yerleri, haberin sahibi ve zamanını bekleyen onayı durur. Yayındaki sürüm bu site olmadan yeniden yayımlanır (kısıtlayan değişiklik); onaylı, zamanını bekleyen sürüm bu site olmadan yayına girer. Haber yalnız bu sitedeyse yayından kaldırılır, zamanını bekleyen sürüm taslağa döner. Denetim kaydına surface_removed satırı düşer; gönderene bildirim, YK'ya günlük özet gider. Yetki: sitenin yöneticileri (GET /v1/news/surface-requests); news:manage ve news:approve (ADMIN, YK) onların yerine. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				removeNewsFromSite
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path	string			true	"Haber kimliği"	format(uuid)
//	@Param			surface	path	string			true	"Yayın yeri anahtarı"
//	@Param			body	body	news.OffInput	false	"İsteğe bağlı not"
//	@Success		204		"Kaldırıldı"
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Başka ekibin sitesi (news_site_not_allowed)"
//	@Failure		404		{object}	openapi.Problem	"Haber bu sitede değil; surface bir ekibin sitesi değil"
//	@Failure		413		{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max); gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		422		{object}	openapi.Problem	"note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
//	@Failure		503		{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/surfaces/{surface}/remove [post]
func (h *NewsHandler) RemoveFromSite(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	if newsBodyTooLarge(c) {
		return tooLarge(c)
	}
	var in news.OffInput
	if bodyLen(c) > 0 {
		if err := decodeStrict(c.Body(), &in); err != nil {
			return problemCode(c, fiber.StatusBadRequest, "Bad Request", "invalid_body")
		}
	}
	if err := h.svc.RemoveFromSite(ctx, p, id, c.Params("surface"), in); err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.SendStatus(fiber.StatusNoContent)
}
