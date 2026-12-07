package handlers

import (
	"errors"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// The publisher's routes (docs/news-workflow.md "Consistency"): the
// consistency check of inscribed against core.

// ConsistencyCheck answers POST /v1/news/consistency-check
// ({reapply?}): the report; 503 news_inscribed_unavailable (with the
// report so far) when inscribed could not be read to its end.
//
//	@Summary		Tutarlılık denetimini çalıştır
//	@Description	Sitelerin okuduğu yayın deposundaki bütün haber kayıtlarını (arşivdekiler dahil) core'daki durumla karşılaştırır: slug, yayında ya da arşivde olma, coreId, coreVersion ve verinin özeti. Rapor yalnız sayılardan, haber kimliklerinden ve slug'lardan oluşur; kişi ve metin içermez. Kendiliğinden düzelen farklar (stale, not_written) hemen yeniden yazılmak üzere sıraya alınır (refreshed); reapply true ise core'un bildiği her fark için core'daki durum depoya yeniden yazılır (reapplied). Core'un bilmediği kayıt yalnız raporlanır, silinmez. Gövde isteğe bağlıdır.
//	@Description
//	@Description	Yetki: news:manage rolü, ADMIN ya da YK grubu; yalnız kişi token'ı.
//	@ID				runNewsConsistencyCheck
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		news.ConsistencyInput	false	"reapply: farkları core'daki durumla yeniden yaz"
//	@Success		200		{object}	news.ConsistencyReport
//	@Failure		400		{object}	openapi.Problem	"Gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabı ya da news:manage rolü yok (news_not_manager)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max)"
//	@Failure		503		{object}	openapi.Problem	"Yayın deposu bu ortamda bağlı değil (news_publisher_off) ya da sonuna kadar okunamadı (news_inscribed_unavailable; o ana kadarki rapor report alanında, Retry-After 60)"
//	@Router			/news/consistency-check [post]
func (h *NewsHandler) ConsistencyCheck(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	var in news.ConsistencyInput
	if newsBodyTooLarge(c) {
		return tooLarge(c)
	}
	if len(c.Body()) > 0 {
		if err := decodeStrict(c.Body(), &in); err != nil {
			return problemCode(c, fiber.StatusBadRequest, "Bad Request", "invalid_body")
		}
	}
	report, err := h.svc.ConsistencyCheck(ctx, p, in)
	c.Set(fiber.HeaderCacheControl, "no-store")
	var refused *news.ProblemError
	if errors.As(err, &refused) && refused.Code == news.CodeInscribedUnavailable {
		c.Set(fiber.HeaderRetryAfter, "60")
		return problemWithFields(c, refused.Status, "Service Unavailable", refused.Detail, refused.Code, fiber.Map{"report": report})
	}
	if err != nil {
		return newsError(c, err)
	}
	return c.JSON(report)
}

// LastConsistencyCheck answers GET /v1/news/consistency-check: the latest
// report, 404 before the first.
//
//	@Summary		Son tutarlılık raporunu getir
//	@Description	En son tutarlılık denetiminin raporunu verir; denetim her gece kendiliğinden ya da istendiğinde elle çalışır.
//	@Description
//	@Description	Yetki: news:manage ya da news:approve rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur). Yalnız kişi token'ı.
//	@ID				getNewsConsistencyCheck
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{object}	news.ConsistencyReport
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Servis hesabı ya da bütün haberleri okuyamaz (news_not_manager)"
//	@Failure		404	{object}	openapi.Problem	"Henüz denetim yapılmadı"
//	@Router			/news/consistency-check [get]
func (h *NewsHandler) LastConsistencyCheck(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	report, err := h.svc.LastConsistencyCheck(ctx, p)
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(report)
}
