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
	case errors.Is(err, competitor.ErrConflict):
		return problemCode(c, fiber.StatusConflict, "Conflict", eventStatusCode(err))
	case errors.Is(err, competitor.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", eventStatusCode(err))
	default:
		return err
	}
}

// List is GET /v1/competitors.
//
//	@Summary		Yarışmacı kayıtlarını listele
//	@Description	Bütün yarışmacı kayıtlarını etkinlikleriyle döner; çağıranın göremediği taslak etkinliklerin kayıtları çıkarılır. lifecycle=current (varsayılan) okuma yetkisi ister; inactive (yalnız geri çekilenler) ve all için yetki gerekmez, ama yalnız çağıranın geri alabileceği kayıtlar döner: kendi çektiği kendi kaydı ya da yarışmalarını yönettiği etkinliklerin kayıtları.
//	@Description
//	@Description	Yetki: lifecycle=current için competition:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur). inactive ve all için giriş yapmış her kişi.
//	@ID				listCompetitors
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Produce		json
//	@Param			lifecycle	query		string	false	"Geri çekilme görünümü"	Enums(current,inactive,all)	default(current)
//	@Success		200			{array}		competitor.Competitor
//	@Failure		400			{object}	openapi.Problem	"lifecycle geçersiz"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"lifecycle=current ve okuma yetkisi yok"
//	@Router			/competitors [get]
func (h *CompetitorHandler) List(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	visibility, err := lifecycleVisibility(c)
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Geri çekilmiş kaydı geri getirir; çekilmemişse de 200 döner. Kişi yalnız kendi çektiği kendi kaydını geri alabilir; yetkilinin çektiği kaydı yetkili geri alır. Etkinlik arşivde, yayımlanmamış ya da iptal edilmişse, kaydın kişisi yoksa ya da hesabı silinmekteyse kayıt geri alınamaz.
//	@Description
//	@Description	Yetki: kendi kaydı için kişinin kendisi; ya da competition:manage rolü, ADMIN ya da YK grubu ya da etkinliğin yarışmalarını yöneten kişi: düzenleyen ekiplerden birinin ya da üst ekibinin lideri, ortak düzenleyen kişi, competitionManagers ayarı members olan düzenleyen ekibin üyesi.
//	@ID				reinstateCompetitor
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Yarışmacı kaydı kimliği"	format(uuid)
//	@Success		200	{object}	competitor.Competitor
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Geri alma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Kayıt ya da etkinliği yok, ya da etkinlik çağıran kişinin göremediği bir taslak"
//	@Failure		409	{object}	openapi.Problem	"Etkinlik arşivde, yayımlanmamış (event_not_published) ya da iptal edilmiş (event_cancelled), ya da kaydın kişisi yok veya hesabı silinmekte"
//	@Router			/competitors/{id}/reinstate [post]
func (h *CompetitorHandler) Reinstate(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Geri çekilmemiş bir yarışmacı kaydını etkinliğiyle döner.
//	@Description
//	@Description	Yetki: kişinin kendi kaydı; etkinliğin düzenleyen ekiplerinden birinin üyesi ya da lideri, ortak düzenleyen kişi; competition:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur).
//	@ID				getCompetitor
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Yarışmacı kaydı kimliği"	format(uuid)
//	@Success		200	{object}	competitor.Competitor
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kaydı okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Kayıt yok ya da geri çekilmiş, etkinliği yok ya da etkinlik çağıran kişinin göremediği bir taslak"
//	@Router			/competitors/{id} [get]
func (h *CompetitorHandler) Get(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Bir kişiyi bir etkinliğe yarışmacı olarak ekler; userId ve eventId zorunludur. Etkinlik yayımlanmış olmalıdır, bitmiş olabilir; kişi aynı etkinlikte yalnız bir kez yarışmacı olur. Kişi kendini ekleyebilir; bu durumda score ve isWinner yok sayılır.
//	@Description
//	@Description	Yetki: kendini eklemek için giriş yapmış her kişi. Başkasını eklemek için competition:manage rolü, ADMIN ya da YK grubu ya da etkinliğin yarışmalarını yöneten kişi: düzenleyen ekiplerden birinin ya da üst ekibinin lideri, ortak düzenleyen kişi, competitionManagers ayarı members olan düzenleyen ekibin üyesi.
//	@ID				createCompetitor
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		CompetitorRequest	true	"Kişi, etkinlik, puan ve kazanma"
//	@Success		201		{object}	competitor.Competitor
//	@Failure		400		{object}	openapi.Problem	"Gövde geçersiz, userId ya da eventId yok, etkinlik yayımlanmamış (event_not_published) ya da iptal edilmiş (event_cancelled)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Başkasını ekleme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da çağıran kişinin göremediği bir taslak"
//	@Failure		409		{object}	openapi.Problem	"Kişi bu etkinlikte zaten yarışmacı"
//	@Router			/competitors [post]
func (h *CompetitorHandler) Create(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	var body competitorBody
	if err := c.Bind().Body(&body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Kaydın kişisini, etkinliğini, puanını ve kazanan bilgisini yazar: score ve isWinner gönderilen değerle değişir, boş userId ya da eventId olduğu gibi kalır. Başka etkinliğe taşımak iki etkinlikte de yetki ister ve hedef etkinlik yayımlanmış olmalıdır; iptal edilmiş etkinlikte kişi değiştirilemez. Kimse kendi kaydının puanını ya da kazanan bilgisini yazamaz, puanı olan bir kaydı kendine geçiremez.
//	@Description
//	@Description	Yetki: competition:manage rolü, ADMIN ya da YK grubu ya da etkinliğin yarışmalarını yöneten kişi: düzenleyen ekiplerden birinin ya da üst ekibinin lideri, ortak düzenleyen kişi, competitionManagers ayarı members olan düzenleyen ekibin üyesi.
//	@ID				updateCompetitor
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string				true	"Yarışmacı kaydı kimliği"	format(uuid)
//	@Param			body	body		CompetitorRequest	true	"Kişi, etkinlik, puan ve kazanma"
//	@Success		200		{object}	competitor.Competitor
//	@Failure		400		{object}	openapi.Problem	"id ya da gövde geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Düzenleme yetkisi yok ya da çağıranın kendi sonucu (own_competitor)"
//	@Failure		404		{object}	openapi.Problem	"Kayıt ya da etkinlik yok, ya da etkinlik çağıran kişinin göremediği bir taslak"
//	@Failure		409		{object}	openapi.Problem	"Kişi hedef etkinlikte zaten yarışmacı, hedef etkinlik yayımlanmamış (event_not_published) ya da iptal edilmiş (event_cancelled)"
//	@Router			/competitors/{id} [put]
func (h *CompetitorHandler) Update(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	var body competitorBody
	if err := c.Bind().Body(&body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Kaydı geri çeker; kayıt silinmez, POST /competitors/{id}/reinstate ile geri gelir. Zaten çekilmişse de 204 döner.
//	@Description
//	@Description	Yetki: kendi kaydı için kişinin kendisi. Başkasının kaydı için competition:manage rolü, ADMIN ya da YK grubu ya da etkinliğin yarışmalarını yöneten kişi: düzenleyen ekiplerden birinin ya da üst ekibinin lideri, ortak düzenleyen kişi, competitionManagers ayarı members olan düzenleyen ekibin üyesi.
//	@ID				deleteCompetitor
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Param			id	path		string	true	"Yarışmacı kaydı kimliği"	format(uuid)
//	@Success		204	"Geri çekildi"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Geri çekme yetkisi yok ya da çağıranın hesabı silinmekte"
//	@Failure		404	{object}	openapi.Problem	"Kayıt ya da etkinliği yok, ya da etkinlik çağıran kişinin göremediği bir taslak"
//	@Router			/competitors/{id} [delete]
func (h *CompetitorHandler) Delete(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	if err := h.svc.Delete(c.Context(), p, id); err != nil {
		return competitorError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// Mine is GET /v1/competitors/me.
//
//	@Summary		Kendi yarışmacı kayıtlarını listele
//	@Description	Çağıran kişinin geri çekilmemiş yarışmacı kayıtlarını etkinlikleriyle döner; göremediği taslak etkinliklerin kayıtları çıkarılır.
//	@Description
//	@Description	Yetki: giriş yapmış her kişi.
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
//	@Description	Etkinliğin geri çekilmemiş yarışmacı kayıtlarını döner. Etkinliğin düzenleyen ekiplerinden birinin üyesi ya da lideri, ortak düzenleyen kişi, competition:manage rolü, ADMIN, YK ya da DK grubu ve global:read rolü bütün kayıtları görür; başka kişi yalnız kendi kaydını görür, kaydı yoksa 403 alır.
//	@Description
//	@Description	Yetki: giriş yapmış her kişi; liste yukarıdaki gibi süzülür.
//	@ID				listEventCompetitors
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200		{array}		competitor.Competitor
//	@Failure		400		{object}	openapi.Problem	"eventId geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Okuma yetkisi ve kendi kaydı yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da çağıran kişinin göremediği bir taslak"
//	@Router			/events/{eventId}/competitors [get]
func (h *CompetitorHandler) ListByEvent(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Etkinliğin kazanan (isWinner) yarışmacı kaydını döner.
//	@Description
//	@Description	Yetki: etkinliğin düzenleyen ekiplerinden birinin üyesi ya da lideri, ortak düzenleyen kişi; competition:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur).
//	@ID				getEventCompetitorWinner
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200		{object}	competitor.Competitor
//	@Failure		400		{object}	openapi.Problem	"eventId geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Okuma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da kazanan yok, ya da etkinlik çağıran kişinin göremediği bir taslak"
//	@Router			/events/{eventId}/competitors/winner [get]
func (h *CompetitorHandler) Winner(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitorError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Bir kişinin geri çekilmemiş yarışmacı kayıtlarını etkinlikleriyle döner; çağıranın göremediği taslak etkinliklerin kayıtları çıkarılır.
//	@Description
//	@Description	Yetki: kişinin kendisi; competition:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur).
//	@ID				listUserCompetitors
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Produce		json
//	@Param			userId	path		string	true	"Kişi kimliği"	format(uuid)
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
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Sahip ekibi bu ekip olan etkinliklerin geri çekilmemiş yarışmacı kayıtlarını döner. Ekibin üyeleri, competition:manage rolü, ADMIN, YK ya da DK grubu ve global:read rolü bütün kayıtları görür; başka kişi yalnız ortak düzenleyen kişi olduğu ya da ortak düzenleyen ekibinde bulunduğu etkinliklerin kayıtlarını görür, hiçbiri yoksa 403 alır.
//	@Description
//	@Description	Yetki: giriş yapmış her kişi; liste yukarıdaki gibi süzülür.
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
//	@Description	Ekibin bütün etkinliklerindeki puanların kişi başına toplamını döner; çağıranın göremediği taslak etkinlikler sayılmaz. Toplam puana göre azalan sıradadır; eşit puanlılar aynı sırayı alır.
//	@Description
//	@Description	Yetki: ekibin üyeleri; competition:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur). Yalnız ortak düzenleyen olmak yetmez.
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
//	@Description	Ekibin sıralamasını yalnız bu döneme bağlı etkinliklerden hesaplar: puanların kişi başına toplamı, toplam puana göre azalan. Eşit puanlılar aynı sırayı alır; çağıranın göremediği taslak etkinlikler sayılmaz.
//	@Description
//	@Description	Yetki: ekibin üyeleri; competition:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur). Yalnız ortak düzenleyen olmak yetmez.
//	@ID				getSeasonTeamCompetitorLeaderboard
//	@Tags			Yarışmacılar
//	@Security		keycloak
//	@Produce		json
//	@Param			seasonId	path		string	true	"Dönem kimliği"	format(uuid)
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
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	board, err := h.svc.Leaderboard(c.Context(), p, c.Params("ownerTeam"), &seasonID)
	if err != nil {
		return competitorError(c, err)
	}
	return c.JSON(board)
}
