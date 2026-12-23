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
