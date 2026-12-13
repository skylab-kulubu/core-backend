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
//	@Summary		Kapı masasında bul ve mekân girişi yaz
//	@Description	Oturum seçmeden etkinliğin kapısı (mekân girişi): masa bileti bulur ve günün mekân girişini yazar (source desk). query bilet kodu, ad soyad ya da e-posta (önce bilet kodu denenir); personId kişinin kimliği; biri gerekli. Birden çok bilet eşleşirse 409 ambiguous_match; kişi bugün zaten girdiyse 409 already_entered (name: içerideki kişi). Yalnız etkin bilet girer. Kapı taslak, iptal edilmiş, arşivlenmiş ya da bitişinden bir gün geçmiş etkinlikte kapalıdır (403 event_closed, reason). Yetki: etkinliğin kapısında yoklama alabilen: ticket:validate (ya da ADMIN, YK grubu), etkinliğin kapı görevlileri, düzenleyici ekiplerden birinin Lideri ya da Ortak düzenleyici kişi; ekibin kapı taraması (Team door scan) açıksa o ekibin üyeleri.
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
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da bilet yok, ya da görülemeyen taslak"
//	@Failure		409		{object}	openapi.Problem	"Bugün zaten girmiş (already_entered; name), birden çok eşleşme (ambiguous_match), bilet iptal (ticket_cancelled) ya da bekleme listesinde (ticket_waitlisted)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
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
//	@Description	Kapı masası etkinliğin yanlış mekân girişini geri alır; günün oturum yoklamaları kalır. Başka etkinliğin girişi 404. Yetki: etkinliğin kapısında yoklama alabilen: ticket:validate (ya da ADMIN, YK grubu), etkinliğin kapı görevlileri, düzenleyici ekiplerden birinin Lideri ya da Ortak düzenleyici kişi; ekibin kapı taraması (Team door scan) açıksa o ekibin üyeleri.
//	@ID				deleteEventEntry
//	@Tags			Kapı
//	@Security		keycloak
//	@Param			eventId	path	string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			entryId	path	string	true	"Mekân girişi kimliği"	format(uuid)
//	@Success		204		"Geri alındı"
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Kapıda yoklama yetkisi yok ya da kapı kapalı (event_closed; reason: event_not_published, event_cancelled, event_archived, event_ended)"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da giriş yok, ya da görülemeyen taslak"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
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
//	@Description	Etkinliğin mekân girişleri gün gün sayılı: toplam ve kaynağa göre (scan, desk, attendance, walk_in). Yanıt önbelleğe alınmaz. Yetki: etkinliğin kapısında yoklama alabilen (ticket:validate ya da ADMIN, YK grubu, kapı görevlileri, düzenleyici ekip Lideri, Ortak düzenleyici kişi, kapı taraması açık ekibin üyeleri) ya da etkinliğin biletlerini okuyabilen (ticket:manage, Privileged okuyucu DK ve global:read, düzenleyici ekip Lideri, certificate:issue taşıyan ya da etkinliği düzenleyebilen üye, Ortak düzenleyici kişi).
//	@ID				getEventEntrySummary
//	@Tags			Kapı
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200		{object}	ticket.EntrySummary
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Kapı ya da bilet okuma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok, arşivlenmiş ya da görülemeyen taslak"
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
//	@Description	Etkinliğin kapısında yazan her kişinin adıyla yaptıkları: içeri aldığı kişiler (her biri bir kez; scan, desk, walkIn), mekân girişleri, oturum yoklamaları, kapıda kayıtlar, geri alınanlar ve geri aldıkları, ilk ve son anı, saat saat kişi sayısı; others kişilerin kendi girişleri ve yazanı bilinmeyenler. Etkinliğin biletlerini okuyabilen (ticket:manage ya da ADMIN, YK grubu, Privileged okuyucu DK, global:read, düzenleyici ekip Lideri, certificate:issue taşıyan ya da etkinliği düzenleyebilen üye, Ortak düzenleyici kişi; servis hesabı değil) bütün satırları okur (scope all); yalnız kapıda yoklama alabilen (ticket:validate, kapı görevlisi, kapı taraması açık ekibin üyesi) kendi satırını (scope self). Yanıt önbelleğe alınmaz.
//	@ID				getDoorStaffStats
//	@Tags			Kapı
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200		{object}	ticket.DoorStaffStats
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Ne bilet okuma ne kapı yetkisi var"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		503	{object}	openapi.Problem	"Bilet deposu durum tutmuyor (ticket_status_unavailable)"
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
//	@Description	Etkinliğin bir günündeki mekân girişleri, en yenisi önce: ad, an, kaynak (e-posta yok). date verilmezse şimdinin düştüğü kapı günü (etkinlik gününün penceresi, kısa etkinlikte başlangıç günü, yoksa bugün; Europe/Istanbul). Yanıt önbelleğe alınmaz. Yetki: etkinliğin kapısında yoklama alabilen (ticket:validate ya da ADMIN, YK grubu, kapı görevlileri, düzenleyici ekip Lideri, Ortak düzenleyici kişi, kapı taraması açık ekibin üyeleri) ya da etkinliğin biletlerini okuyabilen (ticket:manage, Privileged okuyucu DK ve global:read, düzenleyici ekip Lideri, certificate:issue taşıyan ya da etkinliği düzenleyebilen üye, Ortak düzenleyici kişi).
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
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok, arşivlenmiş ya da görülemeyen taslak"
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
