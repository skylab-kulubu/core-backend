package handlers

import (
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition"
)

// PublicCompetitionsCacheControl is the Cache-Control of the public
// competition and Series reads: any cache keeps an answer a minute and may
// answer with it five more while it reads the next one; the ETag revalidates
// it.
const PublicCompetitionsCacheControl = "public, max-age=60, stale-while-revalidate=300"

// PublicCompetitionHandler serves the published results to anyone
// (docs/public-competitions.md). It never looks at who asks.
type PublicCompetitionHandler struct {
	public *competition.Public
}

// NewPublicCompetitionHandler answers every request 404 on nil
// (PUBLIC_COMPETITIONS off), as for a Competition that may not be shown.
func NewPublicCompetitionHandler(public *competition.Public) *PublicCompetitionHandler {
	return &PublicCompetitionHandler{public: public}
}

// List is GET /v1/public/competitions.
//
//	@Summary		İlan edilmiş yarışmaları herkese açık listele
//	@Description	Sonucu ilan edilmiş ve herkese açık olan yarışmalar, son ilan edilen önce. Yalnız ilan edilen son sürüm: publicResults açık, yarışma arşivde ya da iptal edilmiş değil, etkinliği yayımlanmış ve arşivde değil. Giriş yok; Authorization okunmaz, yanıt herkese aynıdır. Bilinmeyen ekip ya da etkinlik, bilinmeyen, herkese açık olmayan ya da arşivdeki seri boş liste. İstemci adresi başına dakikada 120 istek; ETag ve Cache-Control (public, max-age=60, stale-while-revalidate=300). PUBLIC_COMPETITIONS kapalıyken 404.
//	@ID				listPublicCompetitions
//	@Tags			Yarışmalar
//	@Security
//	@Produce		json
//	@Param			ownerTeam		query		string	false	"Etkinliğin sahip ekibinin kodu"
//	@Param			eventId			query		string	false	"Etkinlik"	format(uuid)
//	@Param			series			query		string	false	"Herkese açık bir serinin adresi"
//	@Param			limit			query		int		false	"Sayfa boyu; 100'den büyüğü 100 sayılır"	minimum(1)	default(20)
//	@Param			cursor			query		string	false	"Önceki sayfanın nextCursor'ı"
//	@Param			If-None-Match	header		string	false	"Önceki yanıtın ETag'i"
//	@Success		200				{object}	competition.PublicPage
//	@Header			200				{string}	ETag	"Yanıtın sürümü"
//	@Success		304				"If-None-Match'teki sürüm değişmedi"
//	@Failure		400				{object}	openapi.Problem	"eventId, limit ya da cursor geçersiz (invalid_query; param)"
//	@Failure		404				{object}	openapi.Problem	"Herkese açık sonuçlar kapalı (not_found)"
//	@Failure		429				{object}	openapi.Problem	"İstemci adresi başına dakikada 120 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Router			/public/competitions [get]
func (h *PublicCompetitionHandler) List(c fiber.Ctx) error {
	if h.public == nil {
		return competitionError(c, competition.ErrNotFound)
	}
	filter := competition.PublicFilter{OwnerTeam: strings.TrimSpace(c.Query("ownerTeam")), Series: strings.TrimSpace(c.Query("series"))}
	if raw := c.Query("eventId"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return badQuery(c, "eventId")
		}
		filter.EventID = &id
	}
	if raw := c.Query("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 {
			return badQuery(c, "limit")
		}
		filter.Limit = limit
	}
	if raw := c.Query("cursor"); raw != "" {
		after, err := competition.ParsePublicCursor(raw)
		if err != nil {
			return badQuery(c, "cursor")
		}
		filter.After = after
	}
	page, err := h.public.List(c.Context(), filter)
	return publicCompetitionAnswer(c, page, err)
}

// Get is GET /v1/public/competitions/{slug}.
//
//	@Summary		İlan edilmiş bir sonucu herkese açık al
//	@Description	Yarışmanın ilan edilen son sürümü ve satırları: sıra, gösterim adı, puan, ödüllerin adları (ödül yoksa boş dizi) ve yalnız takımda takım adı ile üyelerin adları. Soruyla puanlanan yarışmada satır ayrıca çözülen soru sayısını (solved), kuralda varsa ceza süresini (dakika olarak penaltyTime ya da saniye olarak penaltySeconds) ve sorulardan hangilerinin çözüldüğünü (items) verir; deneme sayısı, denenip çözülemeyen soru, gönderim zamanı ve soru başına puan için alan yoktur, bir kısmı puandan ve ceza süresinden çıkarılabilir. Gösterim adı ilan anındaki addır; hesabı silinen 'Silinmiş kullanıcı', itirazı üzerine (bu sonuçta ya da bütün seride) gizlenen 'Gizli yarışmacı'; bu satırlarda items yoktur. Kimlik, e-posta, okul, puanı giren, ilan eden, ilan gerekçesi ve ilan edilmemiş puan yanıtta yoktur. Giriş yok; Authorization okunmaz, yanıt herkese aynıdır. İstemci adresi başına dakikada 120 istek; ETag ve Cache-Control (public, max-age=60, stale-while-revalidate=300).
//	@ID				getPublicCompetition
//	@Tags			Yarışmalar
//	@Security
//	@Produce		json
//	@Param			slug			path		string	true	"Yarışmanın adresi"
//	@Param			If-None-Match	header		string	false	"Önceki yanıtın ETag'i"
//	@Success		200				{object}	competition.PublicResult
//	@Header			200				{string}	ETag	"Yanıtın sürümü"
//	@Success		304				"If-None-Match'teki sürüm değişmedi"
//	@Failure		404				{object}	openapi.Problem	"Böyle bir yarışma yok, sonucu ilan edilmemiş ya da herkese açık değil; hangisi olduğu söylenmez (not_found)"
//	@Failure		429				{object}	openapi.Problem	"İstemci adresi başına dakikada 120 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Router			/public/competitions/{slug} [get]
func (h *PublicCompetitionHandler) Get(c fiber.Ctx) error {
	if h.public == nil {
		return competitionError(c, competition.ErrNotFound)
	}
	result, err := h.public.Result(c.Context(), c.Params("slug"))
	return publicCompetitionAnswer(c, result, err)
}

func publicCompetitionAnswer(c fiber.Ctx, body any, err error) error {
	if err != nil {
		return competitionError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, PublicCompetitionsCacheControl)
	return c.JSON(body)
}

// LiveTableCacheControl is the Cache-Control of a live table: a copy is as old
// as core's own at most, twice that while a cache reads the next one. An ended
// one has it too: the result that takes its place is awaited, and reopening
// makes it live again.
const LiveTableCacheControl = "public, max-age=10, stale-while-revalidate=10"

// PublicTablesPerClientMinute is the leaderboard's budget a minute per client
// address: a page open in a contest hall reads it every ten seconds or so,
// and the hall is behind one address. An answer from memory costs little.
const PublicTablesPerClientMinute = 1200

// Leaderboard is GET /v1/public/competitions/{slug}/leaderboard.
//
//	@Summary		Yarışmanın puan tablosunu herkese açık al
//	@Description	Sonuç ilan edilene kadar düzenleyicinin seçtiği tablo, ilandan sonra yalnız ilan edilen son sürüm (GET /public/competitions/{slug} ile aynı satırlar). state: live canlı tablo; frozen dondurulmuş tablo, freezeAt'ten sonra yazılan hiçbir kayıt, düzeltme, geri alma ya da durum değişikliği yanıtta yoktur; ended yarışma bitti, sonuç ilan edilmedi, tablo son görünen hâlindedir; published ilan edilmiş sonuç. Dondurma anını sunucu bilir, istekteki hiçbir parametre tabloyu değiştirmez. Birden çok aşamalı yarışmada tablo, geçiş yapılan son aşamanındır (stage: aşamanın adı) ve yalnız oraya geçenleri taşır. Tabloda yalnız puanı olanlar vardır; gösterim adı ilana kadar kişinin bugünkü adıdır, hesabı silinen 'Silinmiş kullanıcı', itirazı üzerine gizlenen 'Gizli yarışmacı'. Tablo gizliyse ya da yalnız yarışmacılara açıksa 404. Giriş yok; Authorization okunmaz, yanıt herkese aynıdır. İstemci adresi başına dakikada 1200 istek; ETag ve Cache-Control (live ve ended tabloda public, max-age=10, stale-while-revalidate=10; ötekilerde max-age=60, stale-while-revalidate=300). PUBLIC_COMPETITIONS kapalıyken 404.
//	@ID				getPublicCompetitionLeaderboard
//	@Tags			Yarışmalar
//	@Security
//	@Produce		json
//	@Param			slug			path		string	true	"Yarışmanın adresi"
//	@Param			If-None-Match	header		string	false	"Önceki yanıtın ETag'i"
//	@Success		200				{object}	competition.PublicLeaderboard
//	@Header			200				{string}	ETag	"Yanıtın sürümü"
//	@Success		304				"If-None-Match'teki sürüm değişmedi"
//	@Failure		404				{object}	openapi.Problem	"Böyle bir yarışma yok ya da tablosu herkese açık değil; hangisi olduğu söylenmez (not_found)"
//	@Failure		429				{object}	openapi.Problem	"İstemci adresi başına dakikada 1200 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Router			/public/competitions/{slug}/leaderboard [get]
func (h *PublicCompetitionHandler) Leaderboard(c fiber.Ctx) error {
	if h.public == nil {
		return competitionError(c, competition.ErrNotFound)
	}
	table, err := h.public.Leaderboard(c.Context(), c.Params("slug"))
	if err != nil || table.State != competition.TableLive && table.State != competition.TableEnded {
		return publicCompetitionAnswer(c, table, err)
	}
	c.Set(fiber.HeaderCacheControl, LiveTableCacheControl)
	return c.JSON(table)
}

// MyLeaderboard is GET /v1/competitions/{id}/me/leaderboard.
//
//	@Summary		Katıldığım yarışmanın puan tablosunu al
//	@Description	Yarışmacının görebildiği tablo: tablo yarışmacılara açıksa canlı, herkese açıksa herkesin gördüğü, sonuç ilan edildiyse ilan edilen son sürüm. Alanlar ve state GET /public/competitions/{slug}/leaderboard ile aynıdır; yanıtta kişinin kendi satırını gösteren bir işaret yoktur. Tablo gizliyse, kişinin etkin bileti bu yarışmanın etkin bir yarışmacısında değilse ya da PUBLIC_COMPETITIONS kapalıysa 404; hangisi olduğu söylenmez. Yanıt saklanmaz (no-store); canlı tablo sunucuda 10 saniyede bir hesaplanır. Yetki: girişli yarışmacı; servis hesabı 403 alır.
//	@ID				getMyCompetitionLeaderboard
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Success		200		{object}	competition.PublicLeaderboard
//	@Failure		400		{object}	openapi.Problem	"id geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabı"
//	@Failure		404		{object}	openapi.Problem	"Kişinin görebileceği bir tablo yok (not_found)"
//	@Router			/competitions/{id}/me/leaderboard [get]
func (h *PublicCompetitionHandler) MyLeaderboard(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitionError(c, err)
	}
	id, ok := pathID(c, "id")
	if !ok {
		return badID(c, "id")
	}
	if h.public == nil {
		return competitionError(c, competition.ErrNotFound)
	}
	table, err := h.public.MyLeaderboard(c.Context(), p, id)
	if err != nil {
		return competitionError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(table)
}
