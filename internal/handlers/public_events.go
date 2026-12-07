package handlers

import (
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/event"
)

// The sites' public reads of the Events (docs/public-events.md): the ended
// Events (GET /v1/events?period=past) and the calendar feed (GET
// /v1/public/events.ics). Both answer the same to anyone, signed in or out,
// so a shared cache may keep them.

// PublicEventsCacheControl is both reads' Cache-Control: any cache may keep
// an answer five minutes; the ETag revalidates it after.
const PublicEventsCacheControl = "public, max-age=300"

// PastEventsQuery reports whether the request asks for the ended Events:
// the routes' budget and ETag apply to it alone, not to the panel's and the
// apps' lists on the same path.
func PastEventsQuery(c fiber.Ctx) bool {
	return c.Query("period") == "past"
}

// seasonFilter reads ?season=: a Season's id, none for every Season. An id
// that names no Season is an empty answer, as an unknown team is.
func seasonFilter(c fiber.Ctx) (*uuid.UUID, bool) {
	raw := strings.TrimSpace(c.Query("season"))
	if raw == "" {
		return nil, true
	}
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil {
		return nil, false
	}
	return &id, true
}

// listPast answers GET /v1/events?period=past&team=&season=&before=&limit=:
// {"items": [...], "next": "…" | null}, newest first. limit is 1 to 50 (20
// by default; more is 50); before is the next of the page before.
func (h *EventHandler) listPast(c fiber.Ctx, team string) error {
	q := event.PastQuery{Team: team}
	season, ok := seasonFilter(c)
	if !ok {
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", eventListFilterInvalid)
	}
	q.SeasonID = season
	if raw := c.Query("before"); raw != "" {
		cursor, err := event.ParsePastCursor(raw)
		if err != nil {
			return problemCode(c, fiber.StatusBadRequest, "Bad Request", eventListFilterInvalid)
		}
		q.Before = cursor
	}
	if raw := c.Query("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return problemCode(c, fiber.StatusBadRequest, "Bad Request", eventListFilterInvalid)
		}
		q.Limit = n
	}
	page, err := h.svc.ListPast(c.Context(), q)
	if err != nil {
		return eventError(c, err)
	}
	var next *string
	if page.Next != "" {
		next = &page.Next
	}
	c.Set(fiber.HeaderCacheControl, PublicEventsCacheControl)
	return c.JSON(fiber.Map{"items": page.Items, "next": next})
}

// Calendar answers GET /v1/public/events.ics?team=&season=: the Events
// anyone may see that have not ended or ended within the last 90 days, as
// iCalendar (RFC 5545). An unknown team or Season is a calendar without
// Events.
//
//	@Summary		Etkinlik takvimini iCalendar olarak al
//	@Description	Herkesin görebildiği, bitmemiş ya da son 90 günde bitmiş etkinlikleri (yayımlanmış ve iptal edilmiş; taslak ve silinmiş yok) abone olunabilir iCalendar (RFC 5545) takvimi olarak döner, en çok 1000 etkinlik. team bir ekibin (sahip ekip ya da görünür ortak düzenleyen ekip), season bir dönemin etkinliklerini süzer; bilinmeyen ekip ya da dönem boş takvim döner. Yanıt herkese aynıdır; istemci adresi başına dakikada 120 istek sınırı vardır, yanıt ETag ve Cache-Control (public, max-age=300) taşır ve If-None-Match ile yeniden doğrulanır.
//	@Description
//	@Description	Yetki: gerekmez.
//	@ID				getEventCalendar
//	@Tags			Etkinlikler
//	@Security
//	@Produce		text/calendar
//	@Param			team			query		string	false	"Ekip kodu"
//	@Param			season			query		string	false	"Dönem kimliği"	format(uuid)
//	@Param			If-None-Match	header		string	false	"Önceki yanıtın ETag'i"
//	@Success		200				{string}	string	"iCalendar takvim"
//	@Header			200				{string}	ETag	"Yanıtın sürümü"
//	@Success		304				"If-None-Match'teki sürüm değişmedi"
//	@Failure		400				{object}	openapi.Problem	"season geçersiz (event_list_filter_invalid)"
//	@Failure		429	{object}	openapi.Problem	"İstemci adresi başına dakikada 120 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Router			/public/events.ics [get]
func (h *EventHandler) Calendar(c fiber.Ctx) error {
	season, ok := seasonFilter(c)
	if !ok {
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", eventListFilterInvalid)
	}
	team := strings.TrimSpace(c.Query("team"))
	events, err := h.svc.ListCalendar(c.Context(), event.CalendarQuery{Team: team, SeasonID: season})
	if err != nil {
		return eventError(c, err)
	}
	c.Set(fiber.HeaderContentType, "text/calendar; charset=utf-8")
	c.Set(fiber.HeaderCacheControl, PublicEventsCacheControl)
	return c.Send(event.Calendar(events, event.CalendarName(team, events)))
}
