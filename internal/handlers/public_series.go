package handlers

import (
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition"
)

// Series is GET /v1/public/series/{slug}.
//
//	@Summary		Bir seriyi herkese açık al
//	@Description	Serinin adı, sahip ekibi, dönemleri, sezonları ve güncel dönemi (currentPeriod: bugünü kapsayan, yoksa son biten dönemin slug'ı; başlamış dönem yoksa null). Seri herkese açık olmalı, arşivde olmamalı. seasons yalnız herkese açık sonucu olan sezonlardır. Giriş yok; Authorization okunmaz, yanıt herkese aynıdır. Herkese açık yarışma uçlarıyla ortak, istemci adresi başına dakikada 120 istek; ETag ve Cache-Control (public, max-age=60, stale-while-revalidate=300). PUBLIC_COMPETITIONS kapalıyken 404.
//	@ID				getPublicSeries
//	@Tags			Yarışmalar
//	@Security
//	@Produce		json
//	@Param			slug			path		string	true	"Serinin adresi"
//	@Param			If-None-Match	header		string	false	"Önceki yanıtın ETag'i"
//	@Success		200				{object}	competition.PublicSeries
//	@Header			200				{string}	ETag	"Yanıtın sürümü"
//	@Success		304				"If-None-Match'teki sürüm değişmedi"
//	@Failure		404				{object}	openapi.Problem	"Böyle bir seri yok, herkese açık değil ya da arşivde; hangisi olduğu söylenmez (not_found)"
//	@Failure		429				{object}	openapi.Problem	"İstemci adresi başına dakikada 120 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Router			/public/series/{slug} [get]
func (h *PublicCompetitionHandler) Series(c fiber.Ctx) error {
	if h.public == nil {
		return competitionError(c, competition.ErrNotFound)
	}
	series, err := h.public.Series(c.Context(), c.Params("slug"))
	return publicCompetitionAnswer(c, series, err)
}

// SeriesLeaderboard is GET /v1/public/series/{slug}/leaderboard.
//
//	@Summary		Serinin herkese açık sıralaması
//	@Description	Kişi başına toplam, yalnız herkese açık yarışma uçlarının gösterdiği sonuçlardan. Toplam, sıra ve rounds yalnız bunları sayar; düzenleyicinin tablosundan farklı olabilir. period dönemin slug'ı, season sezonun kimliğidir; ikisi birlikte verilmez. Hiçbiri verilmezse güncel dönem, başlamış dönem yoksa bütün sonuçlar. Bilinmeyen sezon boş tablo. Satırda sıra, gösterim adı, toplam ve katıldığı yarışma sayısı vardır; kimlik ve e-posta yoktur. Hesabı silinen 'Silinmiş kullanıcı', itirazı üzerine gizlenen 'Gizli yarışmacı'. Giriş yok; Authorization okunmaz, yanıt herkese aynıdır. Herkese açık yarışma uçlarıyla ortak, istemci adresi başına dakikada 120 istek; ETag ve Cache-Control (public, max-age=60, stale-while-revalidate=300). PUBLIC_COMPETITIONS kapalıyken 404.
//	@ID				getPublicSeriesLeaderboard
//	@Tags			Yarışmalar
//	@Security
//	@Produce		json
//	@Param			slug			path		string	true	"Serinin adresi"
//	@Param			period			query		string	false	"Dönemin slug'ı"
//	@Param			season			query		string	false	"Sezon"	format(uuid)
//	@Param			If-None-Match	header		string	false	"Önceki yanıtın ETag'i"
//	@Success		200				{object}	competition.PublicSeriesLeaderboard
//	@Header			200				{string}	ETag	"Yanıtın sürümü"
//	@Success		304				"If-None-Match'teki sürüm değişmedi"
//	@Failure		400				{object}	openapi.Problem	"season kimlik değil ya da period ile birlikte (invalid_query; param)"
//	@Failure		404				{object}	openapi.Problem	"Böyle bir seri yok, herkese açık değil ya da arşivde (not_found) ya da seride böyle bir dönem yok (period_not_found)"
//	@Failure		429				{object}	openapi.Problem	"İstemci adresi başına dakikada 120 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Router			/public/series/{slug}/leaderboard [get]
func (h *PublicCompetitionHandler) SeriesLeaderboard(c fiber.Ctx) error {
	if h.public == nil {
		return competitionError(c, competition.ErrNotFound)
	}
	filter := competition.LeaderboardFilter{Period: c.Query("period")}
	if raw := c.Query("season"); raw != "" {
		season, err := uuid.Parse(raw)
		if err != nil {
			return badQuery(c, "season")
		}
		filter.SeasonID = &season
	}
	board, err := h.public.SeriesLeaderboard(c.Context(), c.Params("slug"), filter)
	return publicCompetitionAnswer(c, board, err)
}

// SeriesCompetitions is GET /v1/public/series/{slug}/competitions.
//
//	@Summary		Serinin bir dönemindeki yarışmaları herkese açık listele
//	@Description	Dönemin herkese açık sonucu olan yarışmaları, etkinliği en erken başlayan önce, tarihsiz olan sonda: slug (sonucu GET /public/competitions/{slug}), ad ve etkinliğin başlangıcı. period verilmezse güncel dönem, başlamış dönem yoksa hepsi. Giriş yok; Authorization okunmaz, yanıt herkese aynıdır. Herkese açık yarışma uçlarıyla ortak, istemci adresi başına dakikada 120 istek; ETag ve Cache-Control (public, max-age=60, stale-while-revalidate=300). PUBLIC_COMPETITIONS kapalıyken 404.
//	@ID				listPublicSeriesCompetitions
//	@Tags			Yarışmalar
//	@Security
//	@Produce		json
//	@Param			slug			path		string	true	"Serinin adresi"
//	@Param			period			query		string	false	"Dönemin slug'ı"
//	@Param			If-None-Match	header		string	false	"Önceki yanıtın ETag'i"
//	@Success		200				{object}	competition.PublicSeriesCompetitions
//	@Header			200				{string}	ETag	"Yanıtın sürümü"
//	@Success		304				"If-None-Match'teki sürüm değişmedi"
//	@Failure		404				{object}	openapi.Problem	"Böyle bir seri yok, herkese açık değil ya da arşivde (not_found) ya da seride böyle bir dönem yok (period_not_found)"
//	@Failure		429				{object}	openapi.Problem	"İstemci adresi başına dakikada 120 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Router			/public/series/{slug}/competitions [get]
func (h *PublicCompetitionHandler) SeriesCompetitions(c fiber.Ctx) error {
	if h.public == nil {
		return competitionError(c, competition.ErrNotFound)
	}
	list, err := h.public.SeriesCompetitions(c.Context(), c.Params("slug"), c.Query("period"))
	return publicCompetitionAnswer(c, list, err)
}
