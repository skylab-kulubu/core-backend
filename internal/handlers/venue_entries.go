package handlers

import (
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// The Event's door without a Session: Venue entry (docs/venue-entry.md).
// The scan route is SkyPassHandler.EnterEvent (it reads SkyPass too).

// eventDoorTarget is the desk's body, as check-in/resolve's. For a body it
// cannot read it says why, as the problem code: invalid_body, or
// door_target_invalid for a personId that is not an id.
func eventDoorTarget(c fiber.Ctx) (ticket.DoorCheckInTarget, string) {
	var body resolveCheckInBody
	if err := c.Bind().Body(&body); err != nil {
		return ticket.DoorCheckInTarget{}, "invalid_body"
	}
	target := ticket.DoorCheckInTarget{Query: body.Query}
	if body.PersonID != "" {
		personID, err := uuid.Parse(body.PersonID)
		if err != nil {
			return ticket.DoorCheckInTarget{}, "door_target_invalid"
		}
		target.PersonID = &personID
	}
	return target, ""
}

// ResolveEntry is POST /v1/events/:eventId/entries/resolve: the desk finds
// the person (name, e-mail, person, Ticket code) and writes today's entry.
//
//	@Summary		Kapıda bul ve mekân girişi yaz
//	@Description	Oturum seçmeden etkinliğin kapısında bileti bulur ve günün mekân girişini yazar (source: desk). query bilet kodu, ad soyad ya da e-postadır (önce bilet kodu denenir), personId kişinin kimliğidir; biri gereklidir. Yalnız etkin bilet girer; kapı taslak, iptal edilmiş, arşivlenmiş ya da bitişinden bir gün geçmiş etkinlikte kapalıdır.
//	@Description
//	@Description	Yetki: ticket:validate rolü, ADMIN ya da YK grubu; etkinliğin kapı görevlisi; düzenleyen ekiplerden birinin lideri ya da ortak düzenleyen kişi; kapı taraması açık olan sahip ekibin ya da yönetimi üyelere açık ortak düzenleyen ekibin üyesi.
//	@ID				resolveEventEntry
//	@Tags			Kapı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			eventId	path		string				true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		DoorResolveRequest	true	"Aranan kişi"
//	@Success		201		{object}	ticket.DoorEntry
//	@Failure		400		{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz, personId kimlik değil (door_target_invalid), arama boş (door_query_required)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Kapıda yoklama yetkisi yok ya da kapı kapalı (event_closed; reason: event_not_published, event_cancelled, event_archived, event_ended)"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da bilet yok, ya da etkinlik çağıran kişinin göremediği bir taslak"
//	@Failure		409		{object}	openapi.Problem	"Bugün zaten girmiş (already_entered; name), birden çok eşleşme (ambiguous_match), bilet iptal edilmiş (ticket_cancelled) ya da bekleme listesinde (ticket_waitlisted)"
//	@Router			/events/{eventId}/entries/resolve [post]
func (h *TicketHandler) ResolveEntry(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	target, refused := eventDoorTarget(c)
	if refused != "" {
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", refused)
	}
	entry, err := h.svc.ResolveEntry(c.Context(), p, eventID, target)
	if err != nil {
		return ticketError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(entry)
}

// UndoEntry is DELETE /v1/events/:eventId/entries/:entryId: the desk takes
// back a wrong entry; the day's check-ins stay.
//
//	@Summary		Mekân girişini geri al
//	@Description	Etkinliğin bir mekân girişini geri alır; günün oturum yoklamaları kalır. Başka etkinliğin girişi 404 döner.
//	@Description
//	@Description	Yetki: ticket:validate rolü, ADMIN ya da YK grubu; etkinliğin kapı görevlisi; düzenleyen ekiplerden birinin lideri ya da ortak düzenleyen kişi; kapı taraması açık olan sahip ekibin ya da yönetimi üyelere açık ortak düzenleyen ekibin üyesi.
//	@ID				deleteEventEntry
//	@Tags			Kapı
//	@Security		keycloak
//	@Param			eventId	path	string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			entryId	path	string	true	"Mekân girişi kimliği"	format(uuid)
//	@Success		204		"Geri alındı"
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Kapıda yoklama yetkisi yok ya da kapı kapalı (event_closed; reason: event_not_published, event_cancelled, event_archived, event_ended)"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da giriş yok, ya da etkinlik çağıran kişinin göremediği bir taslak"
//	@Router			/events/{eventId}/entries/{entryId} [delete]
func (h *TicketHandler) UndoEntry(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	entryID, err := uuid.Parse(c.Params("entryId"))
	if err != nil {
		return badID(c, "entryId")
	}
	if err := h.svc.UndoEntry(c.Context(), p, eventID, entryID); err != nil {
		return ticketError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// EntrySummary is GET /v1/events/:eventId/entries/summary.
//
//	@Summary		Mekân girişlerinin özetini al
//	@Description	Etkinliğin mekân girişlerini gün gün sayar: toplam ve kaynağa göre (scan, desk, attendance, walk_in). Yanıt önbelleğe alınmaz.
//	@Description
//	@Description	Yetki: etkinliğin kapısında yoklama alabilen kişi (ticket:validate rolü, ADMIN ya da YK grubu, kapı görevlisi, düzenleyen ekiplerden birinin lideri, ortak düzenleyen kişi, kapı taraması açık olan sahip ekibin ya da yönetimi üyelere açık ortak düzenleyen ekibin üyesi) ya da etkinliğin biletlerini okuyabilen kişi (ticket:manage rolü, DK grubu ya da global:read rolü, düzenleyen ekiplerin certificate:issue rolü olan ya da etkinliği düzenleyebilen üyesi).
//	@ID				getEventEntrySummary
//	@Tags			Kapı
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200		{object}	ticket.EntrySummary
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Kapı ya da bilet okuma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok, arşivlenmiş ya da çağıran kişinin göremediği bir taslak"
//	@Router			/events/{eventId}/entries/summary [get]
func (h *TicketHandler) EntrySummary(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	summary, err := h.svc.EntrySummary(c.Context(), p, eventID)
	if err != nil {
		return ticketError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(summary)
}

// DoorStaffStats is GET /v1/events/:eventId/door-staff/stats
// (docs/door-staff-stats.md).
//
//	@Summary		Kapı görevlisi istatistiklerini al
//	@Description	Etkinliğin kapısında kayıt yazan her kişinin yaptıklarını döner: içeri aldığı kişiler (her biri bir kez; scan, desk, walkIn), mekân girişleri, oturum yoklamaları, kapıda kayıtlar, geri alınanlar ve geri aldıkları, ilk ve son işlem zamanı, saat saat kişi sayısı; others kişilerin kendi girişlerini ve yazanı bilinmeyenleri toplar. Etkinliğin biletlerini okuyabilen kişi bütün satırları (scope: all), yalnız kapıda yoklama alabilen kişi kendi satırını (scope: self) görür. Yanıt önbelleğe alınmaz.
//	@Description
//	@Description	Yetki: etkinliğin biletlerini okuyabilen kişi (ticket:manage rolü, ADMIN ya da YK grubu, DK grubu ya da global:read rolü, düzenleyen ekiplerden birinin lideri, certificate:issue rolü olan ya da etkinliği düzenleyebilen üyesi, ortak düzenleyen kişi; servis hesabı değil) ya da kapıda yoklama alabilen kişi (ticket:validate rolü, kapı görevlisi, kapı taraması açık olan sahip ekibin ya da yönetimi üyelere açık ortak düzenleyen ekibin üyesi).
//	@ID				getDoorStaffStats
//	@Tags			Kapı
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200		{object}	ticket.DoorStaffStats
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Bilet okuma ya da kapı yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da çağıran kişinin göremediği bir taslak"
//	@Failure		503	{object}	openapi.Problem	"Sunucu bilet durumunu tutmuyor (ticket_status_unavailable)"
//	@Router			/events/{eventId}/door-staff/stats [get]
func (h *TicketHandler) DoorStaffStats(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	stats, err := h.svc.DoorStaffStats(c.Context(), p, eventID)
	if err != nil {
		return ticketError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(stats)
}

// ListEntries is GET /v1/events/:eventId/entries?date=YYYY-MM-DD (today
// without one).
//
//	@Summary		Mekân girişlerini listele
//	@Description	Etkinliğin bir günündeki mekân girişlerini en yenisi önce döner: ad, zaman ve kaynak (e-posta gelmez). date verilmezse şu anki kapı günü kullanılır: etkinlik gününün penceresi, kısa etkinlikte başlangıç günü, yoksa bugün (Europe/Istanbul). Yanıt önbelleğe alınmaz.
//	@Description
//	@Description	Yetki: etkinliğin kapısında yoklama alabilen kişi (ticket:validate rolü, ADMIN ya da YK grubu, kapı görevlisi, düzenleyen ekiplerden birinin lideri, ortak düzenleyen kişi, kapı taraması açık olan sahip ekibin ya da yönetimi üyelere açık ortak düzenleyen ekibin üyesi) ya da etkinliğin biletlerini okuyabilen kişi (ticket:manage rolü, DK grubu ya da global:read rolü, düzenleyen ekiplerin certificate:issue rolü olan ya da etkinliği düzenleyebilen üyesi).
//	@ID				listEventEntries
//	@Tags			Kapı
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			date	query		string	false	"Gün, YYYY-MM-DD"	format(date)
//	@Success		200		{array}		ticket.DoorEntry
//	@Failure		400		{object}	openapi.Problem	"Kimlik (invalid_id) ya da gün (entry_date_invalid) geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Kapı ya da bilet okuma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok, arşivlenmiş ya da çağıran kişinin göremediği bir taslak"
//	@Router			/events/{eventId}/entries [get]
func (h *TicketHandler) ListEntries(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	entries, err := h.svc.ListEntries(c.Context(), p, eventID, c.Query("date"))
	if err != nil {
		return ticketError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(entries)
}
