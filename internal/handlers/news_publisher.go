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
//	@Description	inscribed'daki bütün haber kayıtlarını (arşivdekiler dahil) core'un beklediğiyle karşılaştırır: slug, yayında ya da arşivde olma, coreId, coreVersion ve verinin özeti. Rapor sayılar, haber kimlikleri ve slug'lardır; kişi ve metin yoktur. Kendiliğinden düzelen farklar (stale, not_written) hemen işe alınır (refreshed). reapply true ise core'un bildiği her fark için core'un durumu inscribed'a yeniden yazılır (reapplied), her biri isteyeni adlandıran denetim kaydıyla; core'un bilmediği kayıt yalnız raporlanır, silinmez. Gövde isteğe bağlı. Yetki: yalnız news:manage (ADMIN, YK); kişi değilse 403. Yayıncı kurulmamışsa 503 news_publisher_off; inscribed sonuna kadar okunamadıysa 503 news_inscribed_unavailable, o ana kadarki rapor report alanında, Retry-After 60. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				runNewsConsistencyCheck
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		news.ConsistencyInput	false	"reapply: farkları core'un durumuyla yeniden yaz"
//	@Success		200		{object}	news.ConsistencyReport
//	@Failure		400		{object}	openapi.Problem	"Gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Kişi değil ya da news:manage yok (news_not_manager)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max); gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		503		{object}	openapi.Problem	"Yayıncı kurulmamış (news_publisher_off) ya da inscribed okunamadı (news_inscribed_unavailable; report, Retry-After 60)"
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
	if bodyLen(c) > 0 {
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
//	@Description	En son tutarlılık denetiminin raporu (gece ya da elle çalıştırılmış); ilk denetimden önce 404. Yetki: news:manage, news:approve (ADMIN, YK) ve Privileged okuyucu (DK, global:read); kişi değilse 403. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				getNewsConsistencyCheck
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{object}	news.ConsistencyReport
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kişi değil ya da bütün haberleri okuyamaz (news_not_manager)"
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
