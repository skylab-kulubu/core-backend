package handlers

import (
	"errors"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competitor"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
)

// CompetitorHandler serves the old competitor routes: one row per person and
// Event with a score and a win.
type CompetitorHandler struct {
	svc competitor.Service
}

func NewCompetitorHandler(svc competitor.Service) *CompetitorHandler {
	return &CompetitorHandler{svc: svc}
}

// competitorBody is POST /v1/competitors's and PUT /v1/competitors/{id}'s
// body.
type competitorBody struct {
	UserID   uuid.UUID `json:"userId"`
	EventID  uuid.UUID `json:"eventId"`
	Score    *float64  `json:"score" example:"42.5"`
	IsWinner bool      `json:"isWinner"`
} //	@name	CompetitorRequest

func competitorError(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, fiber.ErrUnauthorized):
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	case errors.Is(err, competitor.ErrOwnCompetitor):
		return problemDetailCode(c, fiber.StatusForbidden, "Forbidden", "nobody writes the score of their own competitor", "own_competitor")
	case errors.Is(err, competitor.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, competitor.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, competitor.ErrCompetitorExists):
		return problemCode(c, fiber.StatusConflict, "Conflict", "competitor_exists")
	case errors.Is(err, competitor.ErrAccountNotActive):
		return problemCode(c, fiber.StatusConflict, "Conflict", "account_not_active")
	case errors.Is(err, competitor.ErrEventArchived):
		return problemCode(c, fiber.StatusConflict, "Conflict", "event_archived")
	case errors.Is(err, competitor.ErrConflict):
		return problemCode(c, fiber.StatusConflict, "Conflict", eventStatusCode(err))
	case errors.Is(err, competitor.ErrCreateFieldsRequired):
		return badBody(c)
	case errors.Is(err, competitor.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", eventStatusCode(err))
	default:
		return err
	}
}

// List is GET /v1/competitors.
//
//	@Summary		Yarışmacı kayıtlarını listele
//	@Description	Bütün yarışmacı kayıtları, etkinlikleriyle; kişinin göremediği (taslak) etkinliğin kayıtları çıkarılır. lifecycle current (varsayılan) için yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de); yoksa 403. inactive (yalnız geri çekilenler) ve all için 403 yok: yalnız kişinin geri çekip geri alabileceği kayıtlar döner (kendi çektiği kendi kaydı ya da etkinliğin yarışmalarını yöneten).
//	@ID				listCompetitors
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Produce		json
//	@Param			lifecycle	query		string	false	"Geri çekilme görünümü"	Enums(current,inactive,all)	default(current)
//	@Success		200			{array}		competitor.Competitor
//	@Failure		400			{object}	openapi.Problem	"lifecycle geçersiz"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"lifecycle current ve okuma yetkisi yok"
//	@Router			/competitors [get]
func (h *CompetitorHandler) List(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	visibility, err := lifecycleVisibility(c)
	if err != nil {
		return badQuery(c, "lifecycle")
	}
	var comps []competitor.Competitor
	if visibility == lifecycle.CurrentOnly {
		comps, err = h.svc.List(c.Context(), p)
	} else {
		comps, err = h.svc.ListLifecycle(c.Context(), p, visibility)
	}
	if err != nil {
		return competitorError(c, err)
	}
	return c.JSON(comps)
}

// Reinstate is POST /v1/competitors/{id}/reinstate.
//
//	@Summary		Yarışmacı kaydını geri al
//	@Description	Geri çekilmiş kaydı geri getirir; çekilmemişse de 200. Kişi yalnız kendi çektiği kendi kaydını geri alır; düzenleyicinin çektiğini düzenleyici geri alır. Etkinlik arşivde, yayımlanmamış (event_not_published) ya da iptal edilmişse (event_cancelled) 409; kaydın kişisi yoksa ya da hesabı silinmekteyse 409. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu) ya da etkinliğin yarışmalarını yöneten: düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				reinstateCompetitor
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Yarışmacı kaydı"	format(uuid)
//	@Success		200	{object}	competitor.Competitor
//	@Failure		400	{object}	openapi.Problem	"id geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Geri alma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Kayıt ya da etkinliği yok, ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409	{object}	openapi.Problem	"Etkinlik arşivde (event_archived), yayımlanmamış (event_not_published) ya da iptal edilmiş (event_cancelled); kişinin etkin hesabı yok (account_not_active); kaydın kişisi yok (kodsuz)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitors/{id}/reinstate [post]
func (h *CompetitorHandler) Reinstate(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	reinstated, err := h.svc.Reinstate(c.Context(), p, id)
	if err != nil {
		return competitorError(c, err)
	}
	return c.JSON(reinstated)
}

// Get is GET /v1/competitors/{id}.
//
//	@Summary		Yarışmacı kaydını al
//	@Description	Geri çekilmemiş bir kayıt, etkinliğiyle. Yetki: kişinin kendi kaydı, etkinliğin düzenleyici ekiplerinden birinde yeri olan (ekip üyesi, Lider ya da Ortak düzenleyici kişi) ya da competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de).
//	@ID				getCompetitor
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Yarışmacı kaydı"	format(uuid)
//	@Success		200	{object}	competitor.Competitor
//	@Failure		400	{object}	openapi.Problem	"id geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kaydı okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Kayıt yok, geri çekilmiş, etkinliği yok ya da kişi etkinliği göremiyor (taslak)"
//	@Router			/competitors/{id} [get]
func (h *CompetitorHandler) Get(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	got, err := h.svc.Get(c.Context(), p, id)
	if err != nil {
		return competitorError(c, err)
	}
	return c.JSON(got)
}

// Create is POST /v1/competitors.
//
//	@Summary		Yarışmacı kaydı ekle
//	@Description	Bir kişiyi bir etkinliğe yarışmacı olarak ekler; userId ve eventId zorunlu. Etkinlik yayımlanmış olmalı, bitmiş olabilir (yoksa 400 event_not_published ya da event_cancelled). Kişi aynı etkinlikte zaten yarışmacıysa 409. Kişi kendini ekleyebilir; kendini ekleyen puan ve kazanma yazamaz (score ve isWinner yok sayılır). Başkasını eklemek için yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu) ya da etkinliğin yarışmalarını yöneten: düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				createCompetitor
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		CompetitorRequest	true	"Kişi, etkinlik, puan ve kazanma"
//	@Success		201		{object}	competitor.Competitor
//	@Failure		400		{object}	openapi.Problem	"Gövde geçersiz ya da userId veya eventId yok (invalid_body), etkinlik yayımlanmamış (event_not_published) ya da iptal edilmiş (event_cancelled)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Başkasını ekleme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Kişi bu etkinlikte zaten yarışmacı, geri çekilmiş kaydı dahil (competitor_exists) ya da kişinin etkin hesabı yok (account_not_active)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitors [post]
func (h *CompetitorHandler) Create(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	var body competitorBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	created, err := h.svc.Create(c.Context(), p, competitor.CreateInput{
		UserID: body.UserID, EventID: body.EventID, Score: body.Score, IsWinner: body.IsWinner,
	})
	if err != nil {
		return competitorError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

// Update is PUT /v1/competitors/{id}.
//
//	@Summary		Yarışmacı kaydını düzenle
//	@Description	Kaydın kişisini, etkinliğini, puanını ve kazanmasını yazar (score ve isWinner verilen değerle değişir; boş userId/eventId olduğu gibi kalır). Başka etkinliğe taşımak iki etkinlikte de yetki ister ve hedef yayımlanmış olmalı (409 event_not_published ya da event_cancelled); iptal edilmiş etkinlikte kişi değişmez (409 event_cancelled); kişi hedef etkinlikte zaten yarışmacıysa 409. Kimse kendi kaydının puanını ya da kazanmasını yazamaz, puanlı başkasının kaydını kendine geçiremez (403 own_competitor). Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu) ya da etkinliğin yarışmalarını yöneten: düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				updateCompetitor
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string				true	"Yarışmacı kaydı"	format(uuid)
//	@Param			body	body		CompetitorRequest	true	"Kişi, etkinlik, puan ve kazanma"
//	@Success		200		{object}	competitor.Competitor
//	@Failure		400		{object}	openapi.Problem	"id (invalid_id) ya da gövde (invalid_body) geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Düzenleme yetkisi yok ya da kişinin kendi sonucu (own_competitor)"
//	@Failure		404		{object}	openapi.Problem	"Kayıt ya da etkinlik yok, ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Kişi hedef etkinlikte zaten yarışmacı (competitor_exists), kaydın kişisinin etkin hesabı yok; silinmekte olan kişinin kaydına puan yazmak dahil (account_not_active), hedef etkinlik yayımlanmamış (event_not_published) ya da iptal edilmiş (event_cancelled)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitors/{id} [put]
func (h *CompetitorHandler) Update(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	var body competitorBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	updated, err := h.svc.Update(c.Context(), p, id, competitor.UpdateInput{
		UserID: body.UserID, EventID: body.EventID, Score: body.Score, IsWinner: body.IsWinner,
	})
	if err != nil {
		return competitorError(c, err)
	}
	return c.JSON(updated)
}

// Delete is DELETE /v1/competitors/{id}.
//
//	@Summary		Yarışmacı kaydını geri çek
//	@Description	Kaydı geri çeker (silmez; reinstate ile geri gelir); zaten çekilmişse de 204. Kişi kendi kaydını çekebilir. Başkasınınki için yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu) ya da etkinliğin yarışmalarını yöneten: düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				deleteCompetitor
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Param			id	path		string	true	"Yarışmacı kaydı"	format(uuid)
//	@Success		204	"Geri çekildi"
//	@Failure		400	{object}	openapi.Problem	"id geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Geri çekme yetkisi yok ya da çağıranın hesabı silinmekte"
//	@Failure		404	{object}	openapi.Problem	"Kayıt ya da etkinliği yok, ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitors/{id} [delete]
func (h *CompetitorHandler) Delete(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	if err := h.svc.Delete(c.Context(), p, id); err != nil {
		return competitorError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// Mine is GET /v1/competitors/me.
//
//	@Summary		Kendi yarışmacı kayıtlarımı listele
//	@Description	Girişli kişinin geri çekilmemiş yarışmacı kayıtları, etkinlikleriyle, ilk giren önce; göremediği (taslak) etkinliğinki çıkarılır. Yarışmalarının (/competitions) ilan edilen son sonucu da aynı biçimde birer kayıttır: id yarışmacının (entrant) kimliği, score ilan edilen puan, isWinner birincilik (eşitlikte hepsi), createdAt yarışmaya eklendiği, updatedAt sonucun ilan edildiği an. İlan edilmemiş, iptal edilmiş ya da arşivdeki yarışma, çekilen ve diskalifiye edilen kişi yoktur. Etkinliğin taslaktan çıkmış, iptal edilmemiş bir yarışması varsa eski kaydı gösterilmez. Yeni istemci GET /competitions/me okur. Yetki: girişli her kişi.
//	@ID				listMyCompetitors
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}		competitor.Competitor
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Router			/competitors/me [get]
func (h *CompetitorHandler) Mine(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	comps, err := h.svc.Mine(c.Context(), p)
	if err != nil {
		return competitorError(c, err)
	}
	return c.JSON(comps)
}

// ListByEvent is GET /v1/events/{eventId}/competitors.
//
//	@Summary		Etkinliğin yarışmacılarını listele
//	@Description	Etkinliğin geri çekilmemiş yarışmacı kayıtları. Etkinliğin düzenleyici ekiplerinden birinde yeri olan (ekip üyesi, Lider ya da Ortak düzenleyici kişi) ya da competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de) hepsini görür; öteki kişi yalnız kendi kaydını, kaydı yoksa 403.
//	@ID				listEventCompetitors
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik"	format(uuid)
//	@Success		200		{array}		competitor.Competitor
//	@Failure		400		{object}	openapi.Problem	"eventId geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Okuma yetkisi ve kendi kaydı yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da kişi etkinliği göremiyor (taslak)"
//	@Router			/events/{eventId}/competitors [get]
func (h *CompetitorHandler) ListByEvent(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	comps, err := h.svc.ListByEvent(c.Context(), p, eventID)
	if err != nil {
		return competitorError(c, err)
	}
	return c.JSON(comps)
}

// Winner is GET /v1/events/{eventId}/competitors/winner.
//
//	@Summary		Etkinliğin kazananını al
//	@Description	Etkinliğin kazanan (isWinner) yarışmacı kaydı. Yetki: etkinliğin düzenleyici ekiplerinden birinde yeri olan (ekip üyesi, Lider ya da Ortak düzenleyici kişi) ya da competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de).
//	@ID				getEventCompetitorWinner
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik"	format(uuid)
//	@Success		200		{object}	competitor.Competitor
//	@Failure		400		{object}	openapi.Problem	"eventId geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Okuma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da kazanan yok, ya da kişi etkinliği göremiyor (taslak)"
//	@Router			/events/{eventId}/competitors/winner [get]
func (h *CompetitorHandler) Winner(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	got, err := h.svc.Winner(c.Context(), p, eventID)
	if err != nil {
		return competitorError(c, err)
	}
	return c.JSON(got)
}

// ListByUser is GET /v1/competitors/user/{userId}.
//
//	@Summary		Kişinin yarışmacı kayıtlarını listele
//	@Description	Bir kişinin geri çekilmemiş yarışmacı kayıtları, etkinlikleriyle; çağıranın göremediği (taslak) etkinliğinki çıkarılır. Yetki: kişinin kendisi ya da competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de).
//	@ID				listUserCompetitors
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Produce		json
//	@Param			userId	path		string	true	"Kişi"	format(uuid)
//	@Success		200		{array}		competitor.Competitor
//	@Failure		400		{object}	openapi.Problem	"userId geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Başkasının kayıtlarını okuma yetkisi yok"
//	@Router			/competitors/user/{userId} [get]
func (h *CompetitorHandler) ListByUser(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	userID, err := uuid.Parse(c.Params("userId"))
	if err != nil {
		return badID(c, "userId")
	}
	comps, err := h.svc.ListByUser(c.Context(), p, userID)
	if err != nil {
		return competitorError(c, err)
	}
	return c.JSON(comps)
}

// ListByOwnerTeam is GET /v1/competitors/team/{ownerTeam}.
//
//	@Summary		Ekibin yarışmacı kayıtlarını listele
//	@Description	Owner team'i bu ekip olan etkinliklerin geri çekilmemiş yarışmacı kayıtları. Ekibin üyeleri ve competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de) hepsini görür; öteki kişi yalnız Ortak düzenleyici olduğu (ya da Ortak düzenleyici ekibinde yeri olduğu) etkinliklerinkini, hiçbiri yoksa 403.
//	@ID				listTeamCompetitors
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Produce		json
//	@Param			ownerTeam	path		string	true	"Ekip kodu"
//	@Success		200			{array}		competitor.Competitor
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Ekibin kayıtlarını okuma yetkisi yok"
//	@Router			/competitors/team/{ownerTeam} [get]
func (h *CompetitorHandler) ListByOwnerTeam(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	comps, err := h.svc.ListByOwnerTeam(c.Context(), p, c.Params("ownerTeam"))
	if err != nil {
		return competitorError(c, err)
	}
	return c.JSON(comps)
}

// LeaderboardByTeam is GET /v1/competitors/leaderboard/team/{ownerTeam}.
//
//	@Summary		Ekibin sıralamasını al
//	@Description	Ekibin bütün etkinliklerindeki (kişinin göremediği taslaklar hariç) puanların kişi başına toplamı; toplam puana göre azalan, eşitler aynı sırada. Yetki: ekibin üyeleri ya da competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de); yalnız Ortak düzenleyici olan okumaz.
//	@ID				getTeamCompetitorLeaderboard
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Produce		json
//	@Param			ownerTeam	path		string	true	"Ekip kodu"
//	@Success		200			{array}		competitor.LeaderboardEntry
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Ekibin sıralamasını okuma yetkisi yok"
//	@Router			/competitors/leaderboard/team/{ownerTeam} [get]
func (h *CompetitorHandler) LeaderboardByTeam(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	board, err := h.svc.Leaderboard(c.Context(), p, c.Params("ownerTeam"), nil)
	if err != nil {
		return competitorError(c, err)
	}
	return c.JSON(board)
}

// LeaderboardBySeason is GET
// /v1/competitors/leaderboard/season/{seasonId}/team/{ownerTeam}.
//
//	@Summary		Ekibin dönem sıralamasını al
//	@Description	Ekibin sıralaması, yalnız bu döneme bağlı etkinliklerden. Ekibin bütün etkinliklerindeki (kişinin göremediği taslaklar hariç) puanların kişi başına toplamı; toplam puana göre azalan, eşitler aynı sırada. Yetki: ekibin üyeleri ya da competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de); yalnız Ortak düzenleyici olan okumaz.
//	@ID				getSeasonTeamCompetitorLeaderboard
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Produce		json
//	@Param			seasonId	path		string	true	"Dönem"	format(uuid)
//	@Param			ownerTeam	path		string	true	"Ekip kodu"
//	@Success		200			{array}		competitor.LeaderboardEntry
//	@Failure		400			{object}	openapi.Problem	"seasonId geçersiz"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Ekibin sıralamasını okuma yetkisi yok"
//	@Router			/competitors/leaderboard/season/{seasonId}/team/{ownerTeam} [get]
func (h *CompetitorHandler) LeaderboardBySeason(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	seasonID, err := uuid.Parse(c.Params("seasonId"))
	if err != nil {
		return badID(c, "seasonId")
	}
	board, err := h.svc.Leaderboard(c.Context(), p, c.Params("ownerTeam"), &seasonID)
	if err != nil {
		return competitorError(c, err)
	}
	return c.JSON(board)
}
