package handlers

import (
	"errors"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/season"
)

type SeasonHandler struct {
	seasons season.Service
	events  event.Service
}

func NewSeasonHandler(seasons season.Service, events event.Service) *SeasonHandler {
	return &SeasonHandler{seasons: seasons, events: events}
}

type seasonBody struct {
	Name      string     `json:"name"`
	StartDate *time.Time `json:"startDate"`
	EndDate   *time.Time `json:"endDate"`
	Active    bool       `json:"active"`
} //	@name	SeasonCreate

// seasonPatchBody is PUT and PATCH /v1/seasons/{id}'s body (season.Patch),
// for the document: a field left out keeps its value, a null date clears it.
type seasonPatchBody struct {
	Name      *string    `json:"name" example:"2026-2027"`
	StartDate *time.Time `json:"startDate"`
	EndDate   *time.Time `json:"endDate"`
	Active    *bool      `json:"active"`
} //	@name	SeasonPatch

func seasonError(c fiber.Ctx, err error) error {
	var invalid *season.InvalidError
	switch {
	case errors.Is(err, fiber.ErrUnauthorized):
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	case errors.Is(err, season.ErrForbidden), errors.Is(err, event.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, season.ErrNotFound), errors.Is(err, event.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.As(err, &invalid):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Bad Request", "season_invalid", fiber.Map{"reason": invalid.Reason})
	case errors.Is(err, season.ErrInvalid), errors.Is(err, event.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "season_invalid")
	case errors.Is(err, season.ErrHasMemberships):
		return problemCode(c, fiber.StatusConflict, "Conflict", "season_has_memberships")
	case errors.Is(err, season.ErrMembershipOverlap):
		return problemCode(c, fiber.StatusConflict, "Conflict", "membership_year_overlap")
	default:
		return err
	}
}

// List is GET /v1/seasons: the current Seasons, or the archive with
// ?lifecycle=.
//
//	@Summary		Dönemleri listele
//	@Description	Arşivde olmayan dönemler, başlangıç tarihine göre (tarihsizler sonda), sonra ada göre. Token göndermeden de çağrılabilir. active=true yalnız etkin dönemleri verir. lifecycle=inactive (yalnız arşivdekiler) ya da all (hepsi) girişli ve season:manage (ya da ADMIN, YK grubu) ister; o zaman active okunmaz.
//	@ID				listSeasons
//	@Tags			Dönemler
//	@Security		keycloak
//	@Security
//	@Produce		json
//	@Param			active		query		string	false	"true: yalnız etkin dönemler"	Enums(true)
//	@Param			lifecycle	query		string	false	"current: arşivde olmayanlar, inactive: arşivdekiler, all: hepsi"	Enums(current,inactive,all)	default(current)
//	@Success		200			{array}		season.Season
//	@Failure		400			{object}	openapi.Problem	"lifecycle geçersiz"
//	@Failure		401			{object}	openapi.Problem	"Gönderilen token geçersiz ya da arşiv token'sız istendi"
//	@Failure		403			{object}	openapi.Problem	"Arşivi görme yetkisi yok"
//	@Router			/seasons [get]
func (h *SeasonHandler) List(c fiber.Ctx) error {
	visibility, err := lifecycleVisibility(c)
	if err != nil {
		return badQuery(c, "lifecycle")
	}
	activeOnly := c.Query("active") == "true"
	var items []season.Season
	if visibility == lifecycle.CurrentOnly {
		items, err = h.seasons.List(c.Context(), activeOnly)
	} else {
		p, callerErr := caller(c)
		if callerErr != nil {
			return seasonError(c, callerErr)
		}
		items, err = h.seasons.ListLifecycle(c.Context(), p, visibility)
	}
	if err != nil {
		return seasonError(c, err)
	}
	return c.JSON(items)
}

// Restore is POST /v1/seasons/{id}/restore: it brings back an archived
// Season.
//
//	@Summary		Dönemi arşivden geri al
//	@Description	Arşivlenmiş dönemi geri alır; arşivde değilse olduğu gibi döner. Dönemin üyelik yılı arşivde olmayan başka bir dönemin üyelik yılıyla çakışıyorsa geri alınmaz (409). Yetki: season:manage (ya da ADMIN, YK grubu); Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				restoreSeason
//	@Tags			Dönemler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Dönem kimliği"	format(uuid)
//	@Success		200	{object}	season.Season
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"season:manage yok"
//	@Failure		404	{object}	openapi.Problem	"Dönem yok"
//	@Failure		409	{object}	openapi.Problem	"Üyelik yılı başka bir dönemin üyelik yılıyla çakışıyor (membership_year_overlap)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/seasons/{id}/restore [post]
func (h *SeasonHandler) Restore(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return seasonError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	restored, err := h.seasons.Restore(c.Context(), p, id)
	if err != nil {
		return seasonError(c, err)
	}
	return c.JSON(restored)
}

// Get is GET /v1/seasons/{id}.
//
//	@Summary		Dönemi getir
//	@Description	Arşivde olmayan dönemi döner; arşivdeki 404. Token göndermeden de çağrılabilir.
//	@ID				getSeason
//	@Tags			Dönemler
//	@Security		keycloak
//	@Security
//	@Produce		json
//	@Param			id	path		string	true	"Dönem kimliği"	format(uuid)
//	@Success		200	{object}	season.Season
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Gönderilen token geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Dönem yok ya da arşivde"
//	@Router			/seasons/{id} [get]
func (h *SeasonHandler) Get(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	item, err := h.seasons.Get(c.Context(), id)
	if err != nil {
		return seasonError(c, err)
	}
	return c.JSON(item)
}

// Create is POST /v1/seasons.
//
//	@Summary		Dönem oluştur
//	@Description	Yeni dönem; name zorunlu. active dönemin elle verilen "şu anki dönem" işaretidir, başka dönemleri değiştirmez. Yetki: season:manage (ya da ADMIN, YK grubu); Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				createSeason
//	@Tags			Dönemler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		seasonBody	true	"Dönem"
//	@Success		201		{object}	season.Season
//	@Failure		400		{object}	openapi.Problem	"Gövde okunamadı ya da name boş"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"season:manage yok"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/seasons [post]
func (h *SeasonHandler) Create(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return seasonError(c, err)
	}
	var body seasonBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	created, err := h.seasons.Create(c.Context(), p, season.Season{
		Name: body.Name, StartDate: body.StartDate, EndDate: body.EndDate, Active: body.Active,
	})
	if err != nil {
		return seasonError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

// Update is PUT /v1/seasons/{id}: it writes the fields the body sends.
//
//	@Summary		Dönemi güncelle
//	@Description	Yalnız gövdede gönderilen alanları yazar; gönderilmeyen alan kalır, tarihe null onu temizler. name boş olamaz, active null olamaz (400). PUT ve PATCH aynı işi yapar. Yetki: season:manage (ya da ADMIN, YK grubu); Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				replaceSeason
//	@Tags			Dönemler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string			true	"Dönem kimliği"	format(uuid)
//	@Param			body	body		seasonPatchBody	true	"Değişecek alanlar"
//	@Success		200		{object}	season.Season
//	@Failure		400		{object}	openapi.Problem	"Kimlik ya da gövde geçersiz, name boş ya da active null"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"season:manage yok"
//	@Failure		404		{object}	openapi.Problem	"Dönem yok ya da arşivde"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/seasons/{id} [put]
func (h *SeasonHandler) Update(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return seasonError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	// PUT and PATCH alike write only the fields the body sends (ticket 13).
	var body season.Patch
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	updated, err := h.seasons.Patch(c.Context(), p, id, body)
	if err != nil {
		return seasonError(c, err)
	}
	return c.JSON(updated)
}

// Patch is Update under its other name, PATCH /v1/seasons/{id}.
//
//	@Summary		Dönemin alanlarını değiştir
//	@Description	Yalnız gövdede gönderilen alanları yazar; gönderilmeyen alan kalır, tarihe null onu temizler. name boş olamaz, active null olamaz (400). PUT ve PATCH aynı işi yapar. Yetki: season:manage (ya da ADMIN, YK grubu); Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				updateSeason
//	@Tags			Dönemler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string			true	"Dönem kimliği"	format(uuid)
//	@Param			body	body		seasonPatchBody	true	"Değişecek alanlar"
//	@Success		200		{object}	season.Season
//	@Failure		400		{object}	openapi.Problem	"Kimlik ya da gövde geçersiz, name boş ya da active null"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"season:manage yok"
//	@Failure		404		{object}	openapi.Problem	"Dönem yok ya da arşivde"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/seasons/{id} [patch]
func (h *SeasonHandler) Patch(c fiber.Ctx) error { return h.Update(c) }

// Delete is DELETE /v1/seasons/{id}: it archives the Season.
//
//	@Summary		Dönemi arşivle
//	@Description	Dönemi arşivler (geri alınabilir: POST /seasons/{id}/restore); arşivdeyse bir şey değişmez. Etkinliklerin dönem bağı kalır. Üyelik kaydı olan dönem arşivlenmez (409). Yetki: season:manage (ya da ADMIN, YK grubu); Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				deleteSeason
//	@Tags			Dönemler
//	@Security		keycloak
//	@Param			id	path	string	true	"Dönem kimliği"	format(uuid)
//	@Success		204	"Arşivlendi"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"season:manage yok"
//	@Failure		404	{object}	openapi.Problem	"Dönem yok"
//	@Failure		409	{object}	openapi.Problem	"Dönemde üyelik kaydı var (season_has_memberships)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/seasons/{id} [delete]
func (h *SeasonHandler) Delete(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return seasonError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	if err := h.seasons.Delete(c.Context(), p, id); err != nil {
		return seasonError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// ListEvents is GET /v1/seasons/{id}/events: the Season's published Events.
//
//	@Summary		Dönemin etkinliklerini listele
//	@Description	Döneme bağlı, arşivde olmayan yayımlanmış etkinlikler (taslaklar yok), başlangıç tarihine göre. Token göndermeden de çağrılabilir; her etkinlik çağıranın görebileceği alanlarla döner.
//	@ID				listSeasonEvents
//	@Tags			Dönemler
//	@Security		keycloak
//	@Security
//	@Produce		json
//	@Param			id	path		string	true	"Dönem kimliği"	format(uuid)
//	@Success		200	{array}		event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Gönderilen token geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Dönem yok ya da arşivde"
//	@Router			/seasons/{id}/events [get]
func (h *SeasonHandler) ListEvents(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	if _, err := h.seasons.Get(c.Context(), id); err != nil {
		return seasonError(c, err)
	}
	events, err := h.events.ListBySeason(c.Context(), id)
	if err != nil {
		return seasonError(c, err)
	}
	p, callerErr := caller(c)
	if callerErr != nil {
		return c.JSON(h.events.ProjectAllFor(nil, events))
	}
	return c.JSON(h.events.ProjectAllFor(&p, events))
}

// AssignEvent is POST /v1/seasons/{id}/events/{eventId}: the Event joins
// the Season.
//
//	@Summary		Etkinliği döneme bağla
//	@Description	Etkinliği döneme bağlar; başka döneme bağlıysa bu döneme taşınır. Gövde yok. Arşivdeki dönem ya da etkinlik 404. Yetki: etkinliği düzenleyebilen: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi; season:manage gerekmez. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				assignEventToSeason
//	@Tags			Dönemler
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Dönem kimliği"		format(uuid)
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200		{object}	event.Event
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Dönem ya da etkinlik yok; kişinin göremediği taslak etkinlik de 404"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/seasons/{id}/events/{eventId} [post]
func (h *SeasonHandler) AssignEvent(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return seasonError(c, err)
	}
	seasonID, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	if _, err := h.seasons.Get(c.Context(), seasonID); err != nil {
		return seasonError(c, err)
	}
	updated, err := h.events.AssignSeason(c.Context(), p, eventID, &seasonID)
	if err != nil {
		return seasonError(c, err)
	}
	return c.JSON(h.events.ProjectFor(&p, updated))
}

// UnassignEvent is DELETE /v1/events/{eventId}/season: the Event leaves
// its Season.
//
//	@Summary		Etkinliğin dönem bağını kaldır
//	@Description	Etkinliği döneminden çıkarır (dönemsiz kalır); dönemi yoksa da aynı yanıt. Yanıt etkinliğin kendisidir. Yetki: etkinliği düzenleyebilen: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi; season:manage gerekmez. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				removeEventFromSeason
//	@Tags			Dönemler
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200		{object}	event.Event
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da arşivde; kişinin göremediği taslak etkinlik de 404"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/events/{eventId}/season [delete]
func (h *SeasonHandler) UnassignEvent(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return seasonError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	updated, err := h.events.AssignSeason(c.Context(), p, eventID, nil)
	if err != nil {
		return seasonError(c, err)
	}
	return c.JSON(h.events.ProjectFor(&p, updated))
}
