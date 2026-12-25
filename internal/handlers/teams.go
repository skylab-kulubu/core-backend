package handlers

import (
	"errors"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/ownerteam"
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
//	@Description	Sitelerde listelenen ekipler (public_listing açık gruplar): kimlik, kod, yol, görünen ad ve varsa logo (logoUrl, logoSizes; logosu olmayan ekipte yoktur). Token göndermeden de çağrılabilir; yanıt herkese aynıdır. İstemci adresi başına dakikada 120 istek, üç ekip rotası (bu, üyeler ve Liderler) bir bütçeyi paylaşır.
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

// OwnerTeams answers GET /v1/owner-teams: the Teams a record may name as its
// Owner team or as a Co-organizer, for the panel's pickers.
//
//	@Summary		Sahip olabilecek ekipleri listele
//	@Description	Etkinliğin, sertifikanın, sertifika şablonunun ya da yazı tipinin sahip ekibi ya da etkinliğin ortak düzenleyeni olabilecek bütün ekipler: kimlik, kod (team; kayıtlara yazılan değer), yol ve görünen ad. Sitelerde listelenme ayarından (public_listing) bağımsızdır. Ekip, /UYELER altında en az üç derinlikte ve yönetim kökü (ADMIN, YK, DK) altında olmayan gruptur; lider grupları (LIDERLER, KOORDINATORLER), alanlar, yönetim kökleri ve altlarındaki gruplar (ör. BASKAN) listede yoktur, birden çok grubun taşıdığı kod da yoktur. Sıra yola göredir: alt ekip üst ekibinden sonra gelir. Yetki: herhangi bir ekipte etkinlik oluşturabilen (event:manage ya da ADMIN, YK grubu; ekibin Lideri; etkinlik izin tablosu üyelere açık ekipte üye) ya da grupları okuyabilen (groups:manage ya da Privileged okuyucu: DK, global:read); başkasına 403. Karar token'dan, Keycloak okunmadan verilir. Gruplar sahip ekip ağacından (bir dakika tutulur, her core'un grup yazımında unutulur) okunur; okunamazsa 503 directory_unavailable. Liste yalnız seçim içindir; her yazma kendi rotasında yeniden karar verilir.
//	@ID				listOwnerTeams
//	@Tags			Ekipler
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}		identity.OwnerTeam
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Hiçbir ekipte etkinlik oluşturma yetkisi yok ve Privileged okuyucu değil"
//	@Failure		503	{object}	openapi.Problem	"Keycloak grupları okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/owner-teams [get]
func (h *TeamHandler) OwnerTeams(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	teams, err := h.svc.OwnerTeams(c.Context(), p)
	if errors.Is(err, ownerteam.ErrUnavailable) {
		return directoryUnavailable(c)
	}
	if err != nil {
		return identityError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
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
