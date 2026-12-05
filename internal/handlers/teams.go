package handlers

import (
	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

type TeamHandler struct {
	svc identity.Service
}

func NewTeamHandler(svc identity.Service) *TeamHandler {
	return &TeamHandler{svc: svc}
}

// List answers GET /v1/teams: the Teams listed on the public sites.
//
//	@Summary		Herkese açık ekipleri listele
//	@Description	Sitelerde listelenen ekipler (public_listing açık gruplar): kimlik, kod, yol ve görünen ad. Token göndermeden de çağrılabilir; yanıt herkese aynıdır. İstemci adresi başına dakikada 120 istek, üç ekip rotası (bu, üyeler ve Liderler) bir bütçeyi paylaşır.
//	@ID				listPublicTeams
//	@Tags			Ekipler
//	@Security		keycloak
//	@Security
//	@Produce		json
//	@Success		200	{array}	identity.PublicTeam
//	@Failure		401	{object}	openapi.Problem	"Gönderilen token geçersiz"
//	@Failure		429	{object}	openapi.Problem	"İstemci adresi başına dakikada 120 istek aşıldı; üç ekip rotası bir bütçeyi paylaşır (rate_limited; retryAfterSeconds)"
//	@Router			/teams [get]
func (h *TeamHandler) List(c fiber.Ctx) error {
	teams, err := h.svc.ListPublicTeams(c.Context())
	if err != nil {
		return identityError(c, err)
	}
	return c.JSON(teams)
}

// Members answers GET /v1/teams/{team}/members: the public roster of a
// listed Team.
//
//	@Summary		Ekibin herkese açık üye listesini getir
//	@Description	Listelenen (public_listing) ekibin ve altındaki grupların üyeleri. İtiraz etmeyen kişi tam görünür: ad, soyad, fotoğraf, LinkedIn, üniversite, fakülte, bölüm ve leader (ekibin Lideri mi). Ekip sayfasına itiraz eden görünmez ve count onu saymaz; YK listesinde itiraz eden YK üyesi yalnız adıyla görünür. Silinmiş ya da silinmekte olan kişi yoktur. İtiraz bir sonraki yanıtta geçerlidir; yanıt önbelleğe alınmaz. Listelenmeyen ya da bilinmeyen ekip 404. Token göndermeden de çağrılabilir; yanıt herkese aynıdır. İstemci adresi başına dakikada 120 istek, üç ekip rotası bir bütçeyi paylaşır.
//	@ID				listPublicTeamMembers
//	@Tags			Ekipler
//	@Security		keycloak
//	@Security
//	@Produce		json
//	@Param			team	path	string	true	"Ekibin kodu (grubun adı)"
//	@Success		200	{object}	identity.Roster
//	@Failure		401	{object}	openapi.Problem	"Gönderilen token geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Ekip yok ya da listelenmiyor"
//	@Failure		429	{object}	openapi.Problem	"İstemci adresi başına dakikada 120 istek aşıldı; üç ekip rotası bir bütçeyi paylaşır (rate_limited; retryAfterSeconds)"
//	@Router			/teams/{team}/members [get]
func (h *TeamHandler) Members(c fiber.Ctx) error {
	// A person who withdraws their team page consent is gone from the next
	// answer: no cache keeps the roster (docs/team-page-consent.md).
	c.Set(fiber.HeaderCacheControl, "no-store")
	roster, err := h.svc.PublicMembers(c.Context(), c.Params("team"))
	if err != nil {
		return identityError(c, err)
	}
	return c.JSON(roster)
}

// Leaders answers GET /v1/teams/{team}/leaders: the public roster of a
// Team's Leaders.
//
//	@Summary		Ekibin herkese açık Lider listesini getir
//	@Description	Ekibin Liderleri, üye listesindeki kurallarla: itiraz etmeyen tam görünür (ad, soyad, fotoğraf, LinkedIn, okul bilgileri), itiraz eden görünmez (YK listesinde YK üyesi yalnız adıyla). Ekip listelenmiyorsa (public_listing) Liderleri ayrıca açılmış olmalı (public_leaders); değilse ya da ekip bilinmiyorsa 404. İtiraz bir sonraki yanıtta geçerlidir; yanıt önbelleğe alınmaz. Token göndermeden de çağrılabilir; yanıt herkese aynıdır. İstemci adresi başına dakikada 120 istek, üç ekip rotası bir bütçeyi paylaşır.
//	@ID				listPublicTeamLeaders
//	@Tags			Ekipler
//	@Security		keycloak
//	@Security
//	@Produce		json
//	@Param			team	path	string	true	"Ekibin kodu (grubun adı)"
//	@Success		200	{object}	identity.Roster
//	@Failure		401	{object}	openapi.Problem	"Gönderilen token geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Ekip yok ya da Liderleri açık değil"
//	@Failure		429	{object}	openapi.Problem	"İstemci adresi başına dakikada 120 istek aşıldı; üç ekip rotası bir bütçeyi paylaşır (rate_limited; retryAfterSeconds)"
//	@Router			/teams/{team}/leaders [get]
func (h *TeamHandler) Leaders(c fiber.Ctx) error {
	// A person who withdraws their team page consent is gone from the next
	// answer: no cache keeps the roster (docs/team-page-consent.md).
	c.Set(fiber.HeaderCacheControl, "no-store")
	roster, err := h.svc.PublicLeaders(c.Context(), c.Params("team"))
	if err != nil {
		return identityError(c, err)
	}
	return c.JSON(roster)
}
