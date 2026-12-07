package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/doorqr"
	"github.com/skylab-kulubu/core-backend/internal/qr"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

type TicketHandler struct {
	svc    ticket.Service
	logger *log.Logger
}

func NewTicketHandler(svc ticket.Service) *TicketHandler {
	return &TicketHandler{svc: svc, logger: log.Default()}
}

type guestBody struct {
	FirstName   string `json:"firstName"`
	LastName    string `json:"lastName"`
	Email       string `json:"email"`
	PhoneNumber string `json:"phoneNumber"`
	// JoinWaitlist puts the guest on the waiting list when the Event is
	// full; without it a full Event answers 409 event_full.
	JoinWaitlist bool `json:"joinWaitlist"`
}

// guestApplyRequest is POST /v1/events/{eventId}/applications/guest's body,
// for the document: guestBody and the consents field GuestApplyConsents
// reads.
type guestApplyRequest struct {
	guestBody
	// Consents are the contact consents the guest ticked: each a purpose
	// name (event_invitations, promotional) or an object with the text
	// version shown.
	Consents []guestApplyConsent `json:"consents"`
} //	@name	GuestApplyRequest

// guestApplyConsent is one entry of Guest apply's consents, for the
// document: the entry may also be the purpose name alone, a string.
type guestApplyConsent struct {
	Purpose     string `json:"purpose" example:"event_invitations"`
	TextVersion string `json:"textVersion"`
} //	@name	GuestApplyConsent

// applyBody is Member apply's optional body: joinWaitlist as Guest apply's.
// A client that sends none (sky-app before the waiting list) is refused a
// full Event, never put on its list unasked.
type applyBody struct {
	JoinWaitlist bool `json:"joinWaitlist"`
} //	@name	MemberApplyRequest

// ticketStatusUnavailableCode is a Ticket store without cancellation,
// waiting list or status reads (ticket.ErrStatusUnavailable): 503.
const ticketStatusUnavailableCode = "ticket_status_unavailable"

func ticketError(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, ticket.ErrStatusUnavailable):
		// A Ticket store that keeps no status (the memory store): the
		// server's setup, not the request.
		c.Set(fiber.HeaderCacheControl, "no-store")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", ticketStatusUnavailableCode)
	case errors.Is(err, fiber.ErrUnauthorized):
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	case errors.Is(err, ticket.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, ticket.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, ticket.ErrTicketCancelled):
		return problemCode(c, fiber.StatusConflict, "Conflict", "ticket_cancelled")
	case errors.Is(err, ticket.ErrTicketWaitlisted):
		return problemCode(c, fiber.StatusConflict, "Conflict", "ticket_waitlisted")
	case errors.Is(err, ticket.ErrEventClosed):
		// The Event's door (docs/venue-entry.md): reason says why.
		var closed *ticket.EventClosedError
		var fields fiber.Map
		if errors.As(err, &closed) {
			fields = fiber.Map{"reason": closed.Reason}
		}
		return problemWithFields(c, fiber.StatusForbidden, "Event Closed", "Event Closed", "event_closed", fields)
	case errors.Is(err, ticket.ErrEventFull):
		// The Event is full (docs/event-capacity.md): waitlistEnabled tells
		// the client whether it may offer the waiting list.
		var full *ticket.EventFullError
		enabled := errors.As(err, &full) && full.WaitlistEnabled
		return problemWithFields(c, fiber.StatusConflict, "Conflict", "Conflict", "event_full",
			fiber.Map{"waitlistEnabled": enabled})
	case errors.As(err, new(*ticket.EntryConflictError)):
		// A second Venue entry the same day: who is already in, when the
		// door asked by the Event (docs/venue-entry.md).
		var entered *ticket.EntryConflictError
		errors.As(err, &entered)
		var fields fiber.Map
		if entered.Name != "" {
			fields = fiber.Map{"name": entered.Name}
		}
		return problemWithFields(c, fiber.StatusConflict, "Conflict", "Bugün zaten girdi.", "already_entered", fields)
	case errors.Is(err, ticket.ErrAlreadyCheckedIn):
		// The Ticket already has this Session's Check-in.
		return problemCode(c, fiber.StatusConflict, "Conflict", "already_checked_in")
	case errors.Is(err, ticket.ErrConflict):
		return problemCode(c, fiber.StatusConflict, "Conflict", eventStatusCode(err))
	case errors.Is(err, ticket.ErrAmbiguous):
		return problemCode(c, fiber.StatusConflict, "Ambiguous Match", "ambiguous_match")
	case errors.As(err, new(*ticket.InvalidError)):
		// A field of the request core cannot use, and which
		// (docs/problem-codes.md).
		var refused *ticket.InvalidError
		errors.As(err, &refused)
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Bad Request", refused.Code, fiber.Map(refused.Fields))
	case errors.Is(err, ticket.ErrInvalid):
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	case errors.Is(err, ticket.ErrDoorQRRequired):
		return problemCode(c, fiber.StatusForbidden, "Door QR Required", "door_qr_required")
	case errors.Is(err, ticket.ErrDoorQRInvalid):
		return problemCode(c, fiber.StatusForbidden, "Door QR Invalid", "door_qr_invalid")
	case errors.Is(err, ticket.ErrDoorQRExpired):
		return problemCode(c, fiber.StatusForbidden, "Door QR Expired", "door_qr_expired")
	case errors.Is(err, ticket.ErrDoorQRUsedUp):
		return problemCode(c, fiber.StatusForbidden, "Door QR Used Up", "door_qr_used_up")
	case errors.Is(err, ticket.ErrSessionClosed):
		// The door's "session not open"; reason says why when the Event's
		// status is (event_not_published), for a client that knows it.
		var fields fiber.Map
		if reason := eventStatusCode(err); reason != "" {
			fields = fiber.Map{"reason": reason}
		}
		return problemWithFields(c, fiber.StatusForbidden, "Session Not Open", "Session Not Open", "session_closed", fields)
	default:
		return err
	}
}

// Apply is Member apply: the caller registers on the Event themselves.
//
//	@Summary		Etkinliğe başvur
//	@Description	Çağıran kişi kendi adına etkinliğe kaydolur; bilet yayımlanmış ve başvuruya açık etkinlikte yazılır. Gövde isteğe bağlıdır: etkinlik doluysa joinWaitlist true kişiyi bekleme listesine yazar, gönderilmezse başvuru reddedilir (problemdeki waitlistEnabled bekleme listesinin açık olup olmadığını söyler). Kişinin iptal edilmiş bileti varsa yeniden açılır: yeni bağlantı, yeni QR ve bilet e-postası.
//	@Description
//	@Description	Yetki: kişi token'ı; ek rol gerekmez.
//	@ID				applyToEvent
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			eventId	path		string				true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		MemberApplyRequest	false	"Bekleme listesi isteği"
//	@Success		201		{object}	ticket.Ticket
//	@Failure		400		{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz, token'ın öznesi kimlik değil (token_subject_invalid)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da çağıran kişinin göremediği bir taslak"
//	@Failure		409		{object}	openapi.Problem	"Bilet zaten var (code alanı yok), bilet bekleme listesinde (ticket_waitlisted), etkinlik dolu (event_full; waitlistEnabled), taslak (event_not_published), iptal edilmiş (event_cancelled) ya da başvuruya kapalı (registration_closed)"
//	@Failure		503		{object}	openapi.Problem	"Sunucu bilet durumunu tutmuyor (ticket_status_unavailable)"
//	@Router			/events/{eventId}/applications/me [post]
func (h *TicketHandler) Apply(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	var body applyBody
	if raw := c.Body(); len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			return badBody(c)
		}
	}
	created, err := h.svc.ApplyJoining(c.Context(), p, eventID, body.JoinWaitlist)
	if err != nil {
		return ticketError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

// ApplyForOther is the panel's "Katılımcı ekle": an operator registers a
// person on the Event.
//
//	@Summary		Kişiyi etkinliğe ekle
//	@Description	Kişiye etkinlikte bilet yazar; taslak etkinlikte de çalışır. Kapasite aşılabilir; aşıldığında yanıttaki overCapacity true olur. Kişinin bekleme listesindeki bileti öne alınır, iptal edilmiş bileti yeniden açılır; kişinin core kaydı yoksa kulüp dizininden okunup açılır.
//	@Description
//	@Description	Yetki: ticket:manage rolü, ADMIN ya da YK grubu; etkinliğin düzenleyen ekiplerinden birinin lideri ya da ortak düzenleyen kişi.
//	@ID				applyForUser
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			userId	path		string	true	"Eklenen kişinin kimliği"	format(uuid)
//	@Success		201		{object}	ticket.Ticket
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id) ya da sıfır kişi kimliği (user_id_invalid)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Etkinliğe kişi ekleme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da kişi yok, ya da etkinlik çağıran kişinin göremediği bir taslak"
//	@Failure		409		{object}	openapi.Problem	"Kişinin etkin bileti zaten var (code alanı yok) ya da etkinlik iptal edilmiş (event_cancelled)"
//	@Failure		503		{object}	openapi.Problem	"Sunucu bilet durumunu tutmuyor (ticket_status_unavailable)"
//	@Router			/events/{eventId}/applications/users/{userId} [post]
func (h *TicketHandler) ApplyForOther(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	userID, err := uuid.Parse(c.Params("userId"))
	if err != nil {
		return badID(c, "userId")
	}
	created, err := h.svc.ApplyForOther(c.Context(), p, eventID, userID)
	if err != nil {
		return ticketError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

// ListAssignableUsers finds the people "Katılımcı ekle" may add.
//
//	@Summary		Eklenebilecek kişileri ara
//	@Description	Etkinliğe eklenebilecek kişileri arar: adında, soyadında ya da e-postasında q geçen kişiler (kulüp dizini ve core kayıtları), soyada göre sıralı, en çok 20 sonuç. q iki karakterden kısaysa boş liste döner.
//	@Description
//	@Description	Yetki: ticket:manage rolü, ADMIN ya da YK grubu; etkinliğin düzenleyen ekiplerinden birinin lideri ya da ortak düzenleyen kişi.
//	@ID				listAssignableUsers
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			q		query		string	false	"Aranan ad, soyad ya da e-posta; en az 2 karakter"
//	@Success		200		{array}		ticket.PersonSummary
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Etkinliğe kişi ekleme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da çağıran kişinin göremediği bir taslak"
//	@Router			/events/{eventId}/assignable-users [get]
func (h *TicketHandler) ListAssignableUsers(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	people, err := h.svc.ListAssignableUsers(c.Context(), p, eventID, c.Query("q"))
	if err != nil {
		return ticketError(c, err)
	}
	return c.JSON(people)
}

// ListDoorEvents lists the Events whose door the caller may work.
//
//	@Summary		Kapıda çalışılabilen etkinlikleri listele
//	@Description	Çağıran kişinin kapısında yoklama alabildiği yayımlanmış etkinlikleri listeler; taslak ve iptal edilmiş etkinlikler gelmez. ticket:validate rolü, ADMIN ya da YK grubu bütün etkinlikleri görür; kapı görevlisi, düzenleyen ekiplerden birinin lideri ve ortak düzenleyen kişi kendi etkinliklerini; kapı taraması açık olan sahip ekibin ya da yönetimi üyelere açık ortak düzenleyen ekibin üyeleri o ekibin etkinliklerini.
//	@Description
//	@Description	Yetki: kişi token'ı; ek rol gerekmez.
//	@ID				listDoorEvents
//	@Tags			Kapı
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}		event.Resource
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Router			/door/events [get]
func (h *TicketHandler) ListDoorEvents(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	events, err := h.svc.ListDoorEvents(c.Context(), p)
	if err != nil {
		return ticketError(c, err)
	}
	return c.JSON(events)
}

// SearchDoorAttendees finds the Event's attendees at the door desk.
//
//	@Summary		Kapıda katılımcı ara
//	@Description	Etkinliğin etkin biletlerinin sahiplerini arar: q bilet koduysa (XXXX-XXXX) yalnız o bilet, değilse adında ya da e-postasında q geçenler; sonuç yoksa kulüp dizininde eşleşen üyelerin biletleri gelir. Ada göre sıralı, en çok 20 sonuç; q iki karakterden kısaysa boş liste döner.
//	@Description
//	@Description	Yetki: ticket:validate rolü, ADMIN ya da YK grubu; etkinliğin kapı görevlisi; düzenleyen ekiplerden birinin lideri ya da ortak düzenleyen kişi; kapı taraması açık olan sahip ekibin ya da yönetimi üyelere açık ortak düzenleyen ekibin üyesi.
//	@ID				searchDoorAttendees
//	@Tags			Kapı
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			q		query		string	false	"Bilet kodu, ad ya da e-posta; en az 2 karakter"
//	@Success		200		{array}		ticket.DoorAttendee
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Kapıda yoklama yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da çağıran kişinin göremediği bir taslak"
//	@Router			/events/{eventId}/door-attendees [get]
func (h *TicketHandler) SearchDoorAttendees(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	attendees, err := h.svc.SearchDoorAttendees(c.Context(), p, eventID, c.Query("q"))
	if err != nil {
		return ticketError(c, err)
	}
	return c.JSON(attendees)
}

// guestApplied is Guest apply's answer to a caller who may not see the
// Ticket. It is the same for a new guest and for one already registered, so
// the answer does not tell whether the e-mail had applied.
type guestApplied struct {
	Status string `json:"status"`
}

// ApplyGuest is Guest apply (docs/guest-apply.md). A token holder reaches it
// only as an operator of the Event (anybody else is refused by the service)
// and gets the Ticket. A request without a usable token never reaches it,
// from the edge or from inside (GuestApply.HideFromEdge); guestApplied was
// the old token-less internal hop's answer, off since 2026-12-03.
//
//	@Summary		Misafir ekle
//	@Description	Etkinliğe misafir (hesabı olmayan kişi) bileti yazar; firstName, lastName ve email zorunludur. O e-postanın bileti zaten varsa onu döndürür (ad ya da telefon güncellenebilir), iptal edilmişse yeniden açar; taslak ya da başvuruya kapalı etkinlikte de çalışır ve kapasite aşılabilir (overCapacity). consents misafirin işaretlediği iletişim izinleridir (amaç adı ya da {purpose, textVersion}); izin alanı geçersizse istek 400 alır ve bilet yazılmaz, bilet yazıldıktan sonra izin kaydedilemezse aynı istek yeniden gönderilebilir, var olan bilet bulunur. Token'sız istek gövdesiz 404 alır; kişi başına 10 dakikada 60 istek ve günde 300 yanıtlanan başvuru yapılabilir.
//	@Description
//	@Description	Yetki: event:manage ya da ticket:manage rolü, ADMIN ya da YK grubu; düzenleyen ekiplerden birinin lideri, etkinliği düzenleyebilen üye ya da ortak düzenleyen kişi. Servis hesabı çağıramaz.
//	@ID				applyGuest
//	@Tags			Başvurular ve biletler
//	@Security
//	@Accept			json
//	@Produce		json
//	@Param			eventId	path		string				true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		GuestApplyRequest	true	"Misafirin adı, e-postası, isteğe bağlı telefonu ve izinleri"
//	@Success		201		{object}	ticket.Ticket
//	@Failure		400		{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz, eksik alan (guest_fields_required; fields), izin alanı geçersiz (consent_invalid), metin sürümü bilinmiyor (consent_text_unknown) ya da amaç alınmıyor (purpose_not_enabled)"
//	@Failure		401		{object}	openapi.Problem	"Gönderilen token doğrulanamadı"
//	@Failure		403		{object}	openapi.Problem	"Etkinliği yürütme yetkisi yok ya da servis hesabı"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da çağıran kişinin göremediği bir taslak; token'sız istek gövdesiz 404 alır"
//	@Failure		409		{object}	openapi.Problem	"Etkinlik iptal edilmiş (event_cancelled)"
//	@Failure		429		{object}	openapi.Problem	"Kişi başına sınır aşıldı (guest_apply_rate_limited; retryAfterSeconds)"
//	@Failure		503		{object}	openapi.Problem	"Bilet yazıldı ama iletişim izni kaydedilemedi (consent_not_recorded) ya da sunucu bilet durumunu tutmuyor (ticket_status_unavailable)"
//	@Router			/events/{eventId}/applications/guest [post]
func (h *TicketHandler) ApplyGuest(c fiber.Ctx) error {
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	var body guestBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	applied, err := h.svc.ApplyGuestJoining(c.Context(), optionalCaller(c), eventID, ticket.GuestInfo{
		FirstName: body.FirstName, LastName: body.LastName, Email: body.Email, PhoneNumber: body.PhoneNumber,
	}, body.JoinWaitlist)
	if err != nil {
		return ticketError(c, err)
	}
	c.Locals(localsGuestApplyResult, applied.Result)
	if !applied.Trusted {
		// "waitlisted" on a full Event's waiting list, from the Event, never
		// from a Ticket already there (docs/event-capacity.md).
		status := "applied"
		if applied.Waitlisted {
			status = "waitlisted"
		}
		return c.Status(fiber.StatusCreated).JSON(guestApplied{Status: status})
	}
	return c.Status(fiber.StatusCreated).JSON(applied.Ticket)
}

// RecordFormResponse is the forms service's old HTTP report of an answer
// (docs/form-response-tickets.md). Deprecated: Forms' core.forms events
// write the Tickets (ADR-0071); this route only keeps the forms service's
// old sender quiet until Forms drops it, then it goes with ticket:forms. The
// caller is checked as before (401, 403); the request is never read, kept
// or logged, and the answer is 204.
//
//	@Summary		Form yanıtını bildir (kullanımdan kalktı)
//	@Description	Kullanımdan kalktı: biletler artık bu uçla yazılmaz. İstek okunmaz ve saklanmaz; yetkili çağrı her zaman 204 alır.
//	@Description
//	@Description	Yetki: ticket:forms rolü olan Forms servis hesabı; başka ürünün servis hesabı 403 alır. Kişinin token'ı rolü taşısa da 403 alır.
//	@ID				recordFormResponse
//	@Tags			Etkinlik formları
//	@Security		keycloakApp[ticket:forms]
//	@x-badges		[{"name":"Uygulama izni (yalnız servis hesabı)"}]
//	@Deprecated
//	@Produce		json
//	@Param			formId	path	string	true	"Form kimliği; okunmaz"
//	@Success		204	"Bildirim alındı (okunmadan)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Forms servis hesabı değil ya da ticket:forms rolü yok"
//	@Router			/forms/{formId}/responses [post]
func (h *TicketHandler) RecordFormResponse(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	if !h.svc.CanRecordFormResponse(p) {
		return ticketError(c, ticket.ErrForbidden)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// Mine is GET /v1/tickets/me: the caller's own Tickets.
//
//	@Summary		Kendi biletlerini listele
//	@Description	Çağıran kişinin biletlerini etkinlikleriyle döner; varsayılan olarak yalnız etkin biletler gelir, include=waitlisted,cancelled bekleme listesindeki ve iptal edilmiş biletleri de ekler. Her bilette bilet sayfası bağlantısı (ticketUrl), bilet QR'ı (qrToken), kişinin bileti şimdi iptal edip edemeyeceği (cancellable) ve varsa geri bildirim bağlantıları gelir.
//	@Description
//	@Description	Yetki: kişi token'ı; ek rol gerekmez, yalnız kendi biletleri için.
//	@ID				listMyTickets
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Produce		json
//	@Param			include	query		string	false	"Virgülle ayrılmış ek durumlar: waitlisted, cancelled; etkin biletler her zaman gelir"
//	@Success		200		{array}		ticket.Ticket
//	@Failure		400		{object}	openapi.Problem	"include geçersiz (invalid_query) ya da token'ın öznesi kimlik değil (token_subject_invalid)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Router			/tickets/me [get]
func (h *TicketHandler) Mine(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	include, ok := statusList(c.Query("include"))
	if !ok {
		return badQuery(c, "include")
	}
	tickets, err := h.svc.MineIncluding(c.Context(), p, include)
	if err != nil {
		return ticketError(c, err)
	}
	return c.JSON(tickets)
}

// ListByEvent is GET /v1/events/{eventId}/tickets: the Event's Tickets of
// a status.
//
//	@Summary		Etkinliğin biletlerini listele
//	@Description	Etkinliğin biletlerini sahipleriyle döner: üyenin adı ve e-postası, misafirin girdiği bilgiler. status varsayılan olarak active; waitlisted, cancelled ya da hepsi için all.
//	@Description
//	@Description	Yetki: ticket:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur); düzenleyen ekiplerden birinin lideri, certificate:issue rolü olan ya da etkinliği düzenleyebilen üyesi; ortak düzenleyen kişi.
//	@ID				listEventTickets
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			status	query		string	false	"Bilet durumu"	Enums(active,waitlisted,cancelled,all)	default(active)
//	@Success		200		{array}		ticket.Ticket
//	@Failure		400		{object}	openapi.Problem	"Kimlik (invalid_id) ya da status (invalid_query) geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Etkinliğin biletlerini okuma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da çağıran kişinin göremediği bir taslak"
//	@Failure		503	{object}	openapi.Problem	"Sunucu bilet durumunu tutmuyor (ticket_status_unavailable)"
//	@Router			/events/{eventId}/tickets [get]
func (h *TicketHandler) ListByEvent(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	// ?status=active (the default), waitlisted, cancelled or all.
	var statuses []ticket.Status
	switch raw := strings.TrimSpace(c.Query("status")); raw {
	case "", string(ticket.StatusActive):
		statuses = []ticket.Status{ticket.StatusActive}
	case "all":
	default:
		if !ticket.ValidStatus(ticket.Status(raw)) {
			return badQuery(c, "status")
		}
		statuses = []ticket.Status{ticket.Status(raw)}
	}
	tickets, err := h.svc.ListByEventStatus(c.Context(), p, eventID, statuses)
	if err != nil {
		return ticketError(c, err)
	}
	return c.JSON(tickets)
}

// CheckIn is POST /v1/tickets/{ticketId}/sessions/{sessionId}/check-in:
// the door desk checks in a Ticket it picked.
//
//	@Summary		Bileti oturumda yoklamaya al
//	@Description	Seçilen biletin oturumdaki yoklamasını alır; biletin o gün mekân girişi yoksa o da yazılır. Yalnız etkin bilet yoklamaya alınır.
//	@Description
//	@Description	Yetki: ticket:validate rolü, ADMIN ya da YK grubu; etkinliğin kapı görevlisi; düzenleyen ekiplerden birinin lideri ya da ortak düzenleyen kişi; kapı taraması açık olan sahip ekibin ya da yönetimi üyelere açık ortak düzenleyen ekibin üyesi.
//	@ID				checkInTicket
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Produce		json
//	@Param			ticketId	path		string	true	"Bilet kimliği"	format(uuid)
//	@Param			sessionId	path		string	true	"Oturum kimliği"	format(uuid)
//	@Success		201			{object}	ticket.CheckIn
//	@Failure		400			{object}	openapi.Problem	"Kimlik geçersiz (invalid_id) ya da oturum biletin etkinliğinde değil (session_not_in_event)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Kapıda yoklama yetkisi yok ya da oturum açık değil (session_closed; reason: event_not_published, event_cancelled)"
//	@Failure		404			{object}	openapi.Problem	"Bilet ya da oturum yok, ya da etkinlik çağıran kişinin göremediği bir taslak"
//	@Failure		409			{object}	openapi.Problem	"Zaten yoklama alınmış (already_checked_in), bilet iptal edilmiş (ticket_cancelled) ya da bekleme listesinde (ticket_waitlisted)"
//	@Router			/tickets/{ticketId}/sessions/{sessionId}/check-in [post]
func (h *TicketHandler) CheckIn(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	ticketID, err := uuid.Parse(c.Params("ticketId"))
	if err != nil {
		return badID(c, "ticketId")
	}
	sessionID, err := uuid.Parse(c.Params("sessionId"))
	if err != nil {
		return badID(c, "sessionId")
	}
	ci, err := h.svc.CheckIn(c.Context(), p, ticketID, sessionID)
	if err != nil {
		return ticketError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(ci)
}

// UndoCheckIn answers DELETE /v1/tickets/:ticketId/sessions/:sessionId/check-in:
// the door desk takes back a wrong check-in. 204 when it is gone, 404 when
// the Ticket had none at the Session; the rest as CheckIn.
//
//	@Summary		Biletin yoklamasını geri al
//	@Description	Biletin oturumdaki yoklamasını geri alır; biletin o oturumda yoklaması yoksa 404 döner.
//	@Description
//	@Description	Yetki: ticket:validate rolü, ADMIN ya da YK grubu; etkinliğin kapı görevlisi; düzenleyen ekiplerden birinin lideri ya da ortak düzenleyen kişi; kapı taraması açık olan sahip ekibin ya da yönetimi üyelere açık ortak düzenleyen ekibin üyesi.
//	@ID				undoTicketCheckIn
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Param			ticketId	path	string	true	"Bilet kimliği"	format(uuid)
//	@Param			sessionId	path	string	true	"Oturum kimliği"	format(uuid)
//	@Success		204			"Geri alındı"
//	@Failure		400			{object}	openapi.Problem	"Kimlik geçersiz (invalid_id) ya da oturum biletin etkinliğinde değil (session_not_in_event)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Kapıda yoklama yetkisi yok ya da etkinlik taslak veya iptal edilmiş (session_closed)"
//	@Failure		404			{object}	openapi.Problem	"Bilet, oturum ya da yoklama yok, ya da etkinlik çağıran kişinin göremediği bir taslak"
//	@Router			/tickets/{ticketId}/sessions/{sessionId}/check-in [delete]
func (h *TicketHandler) UndoCheckIn(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	ticketID, err := uuid.Parse(c.Params("ticketId"))
	if err != nil {
		return badID(c, "ticketId")
	}
	sessionID, err := uuid.Parse(c.Params("sessionId"))
	if err != nil {
		return badID(c, "sessionId")
	}
	if err := h.svc.UndoCheckIn(c.Context(), p, ticketID, sessionID); err != nil {
		return ticketError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// UndoCheckInByID answers DELETE /v1/sessions/:sessionId/check-ins/:checkInId:
// UndoCheckIn by the check-in's own id, the one the door activity and the
// resolve and scan answers carry. 404 for a check-in of another Session.
//
//	@Summary		Yoklamayı geri al
//	@Description	Bir yoklamayı kendi kimliğiyle geri alır: oturumun yoklama listesindeki, kapıda bulma ve tarama yanıtlarındaki id. Etkinlik mekân girişi kipindeyse kind: entry satırının id'si günün mekân girişini geri alır. Başka oturumun yoklaması 404 döner.
//	@Description
//	@Description	Yetki: ticket:validate rolü, ADMIN ya da YK grubu; etkinliğin kapı görevlisi; düzenleyen ekiplerden birinin lideri ya da ortak düzenleyen kişi; kapı taraması açık olan sahip ekibin ya da yönetimi üyelere açık ortak düzenleyen ekibin üyesi.
//	@ID				deleteSessionCheckIn
//	@Tags			Oturumlar
//	@Security		keycloak
//	@Param			sessionId	path	string	true	"Oturum kimliği"	format(uuid)
//	@Param			checkInId	path	string	true	"Yoklama ya da mekân girişi kimliği"	format(uuid)
//	@Success		204			"Geri alındı"
//	@Failure		400			{object}	openapi.Problem	"Kimlik geçersiz (invalid_id) ya da oturum biletin etkinliğinde değil (session_not_in_event)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Kapıda yoklama yetkisi yok ya da etkinlik taslak veya iptal edilmiş (session_closed)"
//	@Failure		404			{object}	openapi.Problem	"Oturum, yoklama ya da bilet yok"
//	@Router			/sessions/{sessionId}/check-ins/{checkInId} [delete]
func (h *TicketHandler) UndoCheckInByID(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	sessionID, err := uuid.Parse(c.Params("sessionId"))
	if err != nil {
		return badID(c, "sessionId")
	}
	checkInID, err := uuid.Parse(c.Params("checkInId"))
	if err != nil {
		return badID(c, "checkInId")
	}
	if err := h.svc.UndoCheckInByID(c.Context(), p, sessionID, checkInID); err != nil {
		return ticketError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

type guestCheckInBody struct {
	Email     string `json:"email"`
	TicketKey string `json:"ticketKey"`
	DoorToken string `json:"doorToken"`
} //	@name	GuestCheckInRequest

// selfCheckInBody is check-in/me's optional body. sky-app's versions that
// read only the static Session QR send none.
type selfCheckInBody struct {
	DoorToken string `json:"doorToken"`
} //	@name	SelfCheckInRequest

type resolveCheckInBody struct {
	PersonID string `json:"personId"`
	Query    string `json:"query"`
} //	@name	DoorResolveRequest

// CheckInMe is POST /v1/sessions/{sessionId}/check-in/me: the caller's own
// check-in by the Session QR.
//
//	@Summary		Kendi biletiyle yoklama al
//	@Description	Çağıran kişi oturumda kendi biletiyle yoklama alır. Gövde isteğe bağlıdır: doorToken okutulan kapı ya da yoklama QR'ının dq değeridir ve sunucu QR zorunlu kipteyse gereklidir. doorToken gönderildiğinde oturumun zaman penceresi de denetlenir.
//	@Description
//	@Description	Yetki: etkinlikte etkin bileti olan kişi.
//	@ID				checkInSelf
//	@Tags			Oturumlar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			sessionId	path		string				true	"Oturum kimliği"	format(uuid)
//	@Param			body		body		SelfCheckInRequest	false	"Kapı ya da yoklama QR'ının değeri"
//	@Success		201			{object}	ticket.CheckIn
//	@Failure		400			{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz, token'ın öznesi kimlik değil (token_subject_invalid)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Oturum açık değil (session_closed; reason: event_not_published, event_cancelled) ya da QR gerekli, geçersiz, süresi dolmuş, kullanım hakkı bitmiş (door_qr_required, door_qr_invalid, door_qr_expired, door_qr_used_up)"
//	@Failure		404			{object}	openapi.Problem	"Oturum ya da bilet yok, ya da etkinlik çağıran kişinin göremediği bir taslak"
//	@Failure		409			{object}	openapi.Problem	"Zaten yoklama alınmış (already_checked_in), bilet iptal edilmiş (ticket_cancelled) ya da bekleme listesinde (ticket_waitlisted)"
//	@Router			/sessions/{sessionId}/check-in/me [post]
func (h *TicketHandler) CheckInMe(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	sessionID, err := uuid.Parse(c.Params("sessionId"))
	if err != nil {
		return badID(c, "sessionId")
	}
	var body selfCheckInBody
	if raw := bytes.TrimSpace(c.Body()); len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			return badBody(c)
		}
	}
	ci, err := h.svc.CheckInMe(c.Context(), p, sessionID, body.DoorToken)
	if err != nil {
		return ticketError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(ci)
}

// CheckInGuest is POST /v1/sessions/{sessionId}/check-in/guest: a self
// check-in on the page the door or attendance QR opens.
//
//	@Summary		Misafir yoklaması al
//	@Description	Kapı ya da yoklama QR'ının açtığı sayfada kişi kendi yoklamasını alır: biletin yazıldığı e-postayla (misafirin e-postası ya da üyenin birincil veya okul e-postası) ya da biletin erişim anahtarıyla (ticketKey). Sunucu QR zorunlu kipteyse doorToken gerekir; ticketKey ve üye e-postası her durumda doorToken ister. Bilet bulunamazsa, etkinlik kayıt alıyorsa problem registrationUrl taşır; başarısız denemeler istemci adresi ve e-posta (ya da anahtar) başına, sonra istemci adresi başına sınırlıdır.
//	@Description
//	@Description	Yetki: gerekmez. Token gönderilirse geçerli olmalıdır.
//	@ID				checkInGuest
//	@Tags			Oturumlar
//	@Security		keycloak
//	@Security
//	@Accept			json
//	@Produce		json
//	@Param			sessionId	path		string				true	"Oturum kimliği"	format(uuid)
//	@Param			body		body		GuestCheckInRequest	true	"E-posta ya da bilet anahtarı, QR değeri"
//	@Success		201			{object}	ticket.CheckIn
//	@Failure		400			{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz, e-posta ya da anahtar yok (email_or_ticket_key_required)"
//	@Failure		401			{object}	openapi.Problem	"Gönderilen token geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Oturum açık değil (session_closed) ya da QR gerekli, geçersiz, süresi dolmuş, kullanım hakkı bitmiş (door_qr_required, door_qr_invalid, door_qr_expired, door_qr_used_up)"
//	@Failure		404			{object}	openapi.Problem	"Oturum yok ya da bilet bulunamadı (guest_ticket_not_found; registrationUrl)"
//	@Failure		409			{object}	openapi.Problem	"Zaten yoklama alınmış (already_checked_in), bilet iptal edilmiş (ticket_cancelled) ya da bekleme listesinde (ticket_waitlisted)"
//	@Failure		429			{object}	openapi.Problem	"Başarısız deneme sınırı aşıldı (guest_check_in_rate_limited; retryAfterSeconds)"
//	@Router			/sessions/{sessionId}/check-in/guest [post]
func (h *TicketHandler) CheckInGuest(c fiber.Ctx) error {
	sessionID, err := uuid.Parse(c.Params("sessionId"))
	if err != nil {
		return badID(c, "sessionId")
	}
	var body guestCheckInBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	ci, err := h.svc.CheckInGuest(c.Context(), sessionID, ticket.GuestCheckIn{Email: body.Email, TicketKey: body.TicketKey, DoorToken: body.DoorToken})
	var missing *ticket.GuestNotFoundError
	if errors.As(err, &missing) {
		// No Ticket for the e-mail or key: where to register, while the
		// Event takes them.
		var fields fiber.Map
		if missing.RegistrationURL != "" {
			fields = fiber.Map{"registrationUrl": missing.RegistrationURL}
		}
		return problemWithFields(c, fiber.StatusNotFound, "Not Found", "Not Found", "guest_ticket_not_found", fields)
	}
	if err != nil {
		return ticketError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(ci)
}

// MintDoorQR answers the door screen: a fresh signed door QR for the Session
// (docs/guest-self-check-in.md). ?use=display mints the attendance QR for a
// projection screen instead, with its own use cap.
//
//	@Summary		Kapı QR'ı üret
//	@Description	Kapı ekranı için imzalı, kısa ömürlü kapı QR'ı (use=door, varsayılan), projeksiyon için kendi kullanım sınırı olan yoklama QR'ı (use=display) ya da basılabilir sabit QR (use=static) üretir. Sabit QR, bu ortamda açıksa ve oturumun başlangıç ve bitiş saati varsa üretilir ve validFrom ile validUntil arasında geçerlidir; ekran refreshAfterSeconds sonra yenisini ister. svg=1 ile QR'ın SVG çizimi svg alanında gelir; kişi başına dakikada 30 QR üretilebilir.
//	@Description
//	@Description	Yetki: ticket:validate rolü, ADMIN ya da YK grubu; etkinliğin kapı görevlisi; düzenleyen ekiplerden birinin lideri ya da ortak düzenleyen kişi; kapı taraması açık olan sahip ekibin ya da yönetimi üyelere açık ortak düzenleyen ekibin üyesi.
//	@ID				mintDoorQR
//	@Tags			Oturumlar
//	@Security		keycloak
//	@Produce		json
//	@Param			sessionId	path		string	true	"Oturum kimliği"	format(uuid)
//	@Param			use			query		string	false	"QR türü"	Enums(door,display,static)	default(door)
//	@Param			svg			query		string	false	"1, true ya da yes: svg alanı da gelir"
//	@Success		201			{object}	DoorQRWithSVG	"svg alanı yalnız svg=1 ile"
//	@Failure		400			{object}	openapi.Problem	"Kimlik (invalid_id) ya da use (invalid_query) geçersiz, sabit QR bu ortamda kapalı (door_qr_static_off) ya da oturumun saatleri yok (session_times_required)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Kapıda yoklama yetkisi yok ya da oturum açık değil (session_closed)"
//	@Failure		404			{object}	openapi.Problem	"Oturum yok ya da etkinlik çağıran kişinin göremediği bir taslak"
//	@Failure		429			{object}	openapi.Problem	"Üretim sınırı aşıldı (door_qr_rate_limited)"
//	@Router			/sessions/{sessionId}/door-qr [post]
func (h *TicketHandler) MintDoorQR(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	sessionID, err := uuid.Parse(c.Params("sessionId"))
	if err != nil {
		return badID(c, "sessionId")
	}
	class, ok := doorqr.ParseClass(c.Query("use"))
	if !ok {
		return badQuery(c, "use")
	}
	pass, err := h.svc.MintDoorQR(c.Context(), p, sessionID, class)
	if err != nil {
		return ticketError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	if !queryFlag(c.Query("svg")) {
		return c.Status(fiber.StatusCreated).JSON(pass)
	}
	// ?svg=1: the QR itself, drawn from pass.URL, for a screen that has no QR
	// library. Square modules, no logo: it is redrawn every few seconds and
	// scanned from further away than a poster.
	svg, err := qr.PlainSVG(pass.URL)
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(doorQRWithSVG{DoorQR: pass, SVG: string(svg)})
}

// queryFlag reads a yes/no query parameter: 1, true or yes is yes.
func queryFlag(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

type doorQRWithSVG struct {
	ticket.DoorQR
	SVG string `json:"svg"`
} //	@name	DoorQRWithSVG

// ResolveAndCheckIn is POST /v1/sessions/{sessionId}/check-in/resolve: the
// door desk finds a Ticket by its code, its holder or a name or e-mail and
// checks it in.
//
//	@Summary		Kapıda bul ve yoklama al
//	@Description	Bileti bulur ve oturum yoklamasını alır: query bilet kodu, ad soyad ya da e-postadır (önce bilet kodu denenir), personId kişinin kimliğidir; biri gereklidir. Birden çok bilet eşleşirse yoklama alınmaz.
//	@Description
//	@Description	Yetki: ticket:validate rolü, ADMIN ya da YK grubu; etkinliğin kapı görevlisi; düzenleyen ekiplerden birinin lideri ya da ortak düzenleyen kişi; kapı taraması açık olan sahip ekibin ya da yönetimi üyelere açık ortak düzenleyen ekibin üyesi.
//	@ID				resolveDoorCheckIn
//	@Tags			Oturumlar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			sessionId	path		string				true	"Oturum kimliği"	format(uuid)
//	@Param			body		body		DoorResolveRequest	true	"Aranan kişi"
//	@Success		201			{object}	ticket.DoorCheckIn
//	@Failure		400			{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz, personId kimlik değil (door_target_invalid), arama boş (door_query_required)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Kapıda yoklama yetkisi yok ya da oturum açık değil (session_closed)"
//	@Failure		404			{object}	openapi.Problem	"Oturum ya da bilet yok, ya da etkinlik çağıran kişinin göremediği bir taslak"
//	@Failure		409			{object}	openapi.Problem	"Zaten yoklama alınmış (already_checked_in), birden çok eşleşme (ambiguous_match), bilet iptal edilmiş (ticket_cancelled) ya da bekleme listesinde (ticket_waitlisted)"
//	@Router			/sessions/{sessionId}/check-in/resolve [post]
func (h *TicketHandler) ResolveAndCheckIn(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	sessionID, err := uuid.Parse(c.Params("sessionId"))
	if err != nil {
		return badID(c, "sessionId")
	}
	var body resolveCheckInBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	target := ticket.DoorCheckInTarget{Query: body.Query}
	if body.PersonID != "" {
		personID, err := uuid.Parse(body.PersonID)
		if err != nil {
			return problemCode(c, fiber.StatusBadRequest, "Bad Request", "door_target_invalid")
		}
		target.PersonID = &personID
	}
	created, err := h.svc.ResolveAndCheckIn(c.Context(), p, sessionID, target)
	if err != nil {
		return ticketError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

// DoorActivity is GET /v1/sessions/{sessionId}/check-ins: the door's latest
// check-ins at the Session and how many it has.
//
//	@Summary		Oturumun son yoklamalarını listele
//	@Description	Oturumun son 20 yoklamasını (en yenisi önce) ve toplam sayısını döner. Etkinlik mekân girişi kipindeyse günün mekân girişleri de kind: entry ile gelir; kind=check_in yalnız oturum yoklamalarını verir.
//	@Description
//	@Description	Yetki: ticket:validate rolü, ADMIN ya da YK grubu; etkinliğin kapı görevlisi; düzenleyen ekiplerden birinin lideri ya da ortak düzenleyen kişi; kapı taraması açık olan sahip ekibin ya da yönetimi üyelere açık ortak düzenleyen ekibin üyesi.
//	@ID				listSessionCheckIns
//	@Tags			Oturumlar
//	@Security		keycloak
//	@Produce		json
//	@Param			sessionId	path		string	true	"Oturum kimliği"	format(uuid)
//	@Param			kind		query		string	false	"check_in: mekân girişleri olmadan"	Enums(check_in)
//	@Success		200			{object}	ticket.DoorActivity
//	@Failure		400			{object}	openapi.Problem	"Kimlik (invalid_id) ya da kind (invalid_query) geçersiz"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Kapıda yoklama yetkisi yok"
//	@Failure		404			{object}	openapi.Problem	"Oturum yok ya da etkinlik çağıran kişinin göremediği bir taslak"
//	@Router			/sessions/{sessionId}/check-ins [get]
func (h *TicketHandler) DoorActivity(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	sessionID, err := uuid.Parse(c.Params("sessionId"))
	if err != nil {
		return badID(c, "sessionId")
	}
	// ?kind=check_in: the Session's Check-ins alone, without the day's
	// Venue entries the venue mode lists (docs/venue-entry.md).
	read := h.svc.DoorActivity
	switch c.Query("kind") {
	case "":
	case ticket.KindCheckIn:
		read = h.svc.SessionCheckIns
	default:
		return badQuery(c, "kind")
	}
	activity, err := read(c.Context(), p, sessionID)
	if err != nil {
		return ticketError(c, err)
	}
	return c.JSON(activity)
}

// Get is GET /v1/tickets/{id}.
//
//	@Summary		Bileti al
//	@Description	Bileti etkinliğiyle döner.
//	@Description
//	@Description	Yetki: biletin sahibi (taslak etkinlikte de); ya da ticket:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur); düzenleyen ekiplerden birinin lideri, certificate:issue rolü olan ya da etkinliği düzenleyebilen üyesi; ortak düzenleyen kişi.
//	@ID				getTicket
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Bilet kimliği"	format(uuid)
//	@Success		200	{object}	ticket.Ticket
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Bileti okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Bilet yok ya da etkinlik çağıran kişinin göremediği bir taslak"
//	@Router			/tickets/{id} [get]
func (h *TicketHandler) Get(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	got, err := h.svc.Get(c.Context(), p, id)
	if err != nil {
		return ticketError(c, err)
	}
	return c.JSON(got)
}

// ByUserEvent is GET /v1/tickets/user/{userId}/event/{eventId}: "is this
// person registered?".
//
//	@Summary		Kişinin etkinlikteki biletini al
//	@Description	Kişinin etkinlikteki etkin biletini döner; bilet iptal edilmişse ya da bekleme listesindeyse 404 döner.
//	@Description
//	@Description	Yetki: kişinin kendisi; ya da ticket:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur); düzenleyen ekiplerden birinin lideri, certificate:issue rolü olan ya da etkinliği düzenleyebilen üyesi; ortak düzenleyen kişi.
//	@ID				getUserEventTicket
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Produce		json
//	@Param			userId	path		string	true	"Kişinin kimliği"	format(uuid)
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200		{object}	ticket.Ticket
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Bileti okuma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkin bilet yok ya da etkinlik çağıran kişinin göremediği bir taslak"
//	@Router			/tickets/user/{userId}/event/{eventId} [get]
func (h *TicketHandler) ByUserEvent(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	userID, err := uuid.Parse(c.Params("userId"))
	if err != nil {
		return badID(c, "userId")
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	got, err := h.svc.GetByUserEvent(c.Context(), p, userID, eventID)
	if err != nil {
		return ticketError(c, err)
	}
	return c.JSON(got)
}

// TicketSearchPath is the search that carries the e-mail in its body
// (docs/ticket-search.md): an address in the query string ends up in access
// logs and browser history.
const TicketSearchPath = "/v1/tickets/search"

// ticketSearchDeprecation is the Deprecation header of GET /v1/tickets?email=
// (RFC 9745): deprecated since 2026-11-24 00:00 UTC, kept for a while for a
// client that still sends it.
const ticketSearchDeprecation = "@1795478400"

// List is GET /v1/tickets?userId=…; its ?email= is the old form of
// TicketSearchPath, still answered.
//
//	@Summary		Bilet sahibine göre biletleri listele
//	@Description	userId verilirse kişinin etkin biletlerini, email verilirse o adresin biletlerini (hesabın biletleri ve misafir biletleri), ikisi birlikteyse kesişimini döner; biri gereklidir. email ile sorgu kullanımdan kalktı: yanıtta Deprecation ve Link başlıkları gelir, yerine POST /tickets/search kullanılır. Başkasının biletlerinden yalnız çağıranın okuyabildikleri gelir; görülebilen bilet yoksa ve çağıran ne bilet okuyabilir ne de bir ekibin lideriyse 403 döner.
//	@Description
//	@Description	Yetki: kendi biletleri için kişi token'ı; ek rol gerekmez. Başkasının biletlerini ticket:manage rolü, ADMIN ya da YK grubu, DK grubu ya da global:read rolü hepsinde; düzenleyen ekiplerden birinin lideri, certificate:issue rolü olan ya da etkinliği düzenleyebilen üyesi ve ortak düzenleyen kişi kendi etkinliklerinde okur.
//	@ID				listTickets
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Produce		json
//	@Param			userId	query		string	false	"Bilet sahibinin kimliği"	format(uuid)
//	@Param			email	query		string	false	"Bilet sahibinin e-postası; kullanımdan kalktı, POST /tickets/search gövdesinde gönderilir"
//	@Success		200		{array}		ticket.Ticket
//	@Header			200		{string}	Deprecation	"email ile: @1795478400 (RFC 9745)"
//	@Header			200		{string}	Link		"email ile: POST /v1/tickets/search, rel successor-version"
//	@Failure		400		{object}	openapi.Problem	"userId kimlik değil (user_id_invalid) ya da ikisi de yok (ticket_query_required)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Görülebilen bilet yok ve bilet okuma yetkisi yok"
//	@Router			/tickets [get]
func (h *TicketHandler) List(c fiber.Ctx) error {
	email := c.Query("email")
	if email != "" {
		c.Set("Deprecation", ticketSearchDeprecation)
		c.Set(fiber.HeaderLink, "<"+TicketSearchPath+`>; rel="successor-version"`)
	}
	return h.listQuery(c, email, c.Query("userId"))
}

type ticketSearchBody struct {
	Email  string `json:"email" example:"ayse@example.com"`
	UserID string `json:"userId" format:"uuid"`
} //	@name	TicketSearchRequest

// Search is POST /v1/tickets/search {"email", "userId"}: List's query in a
// body.
//
//	@Summary		Bilet sahibine göre biletleri ara
//	@Description	GET /tickets ile aynı sorguyu gövdeyle yapar: userId verilirse kişinin etkin biletlerini, email verilirse o adresin biletlerini (hesabın biletleri ve misafir biletleri), ikisi birlikteyse kesişimini döner; biri gereklidir. Başkasının biletlerinden yalnız çağıranın okuyabildikleri gelir; görülebilen bilet yoksa ve çağıran ne bilet okuyabilir ne de bir ekibin lideriyse 403 döner.
//	@Description
//	@Description	Yetki: kendi biletleri için kişi token'ı; ek rol gerekmez. Başkasının biletlerini ticket:manage rolü, ADMIN ya da YK grubu, DK grubu ya da global:read rolü hepsinde; düzenleyen ekiplerden birinin lideri, certificate:issue rolü olan ya da etkinliği düzenleyebilen üyesi ve ortak düzenleyen kişi kendi etkinliklerinde okur.
//	@ID				searchTickets
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		TicketSearchRequest	true	"E-posta, kişi kimliği ya da ikisi"
//	@Success		200		{array}		ticket.Ticket
//	@Failure		400		{object}	openapi.Problem	"Gövde geçersiz (invalid_body), userId kimlik değil (user_id_invalid) ya da ikisi de yok (ticket_query_required)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Görülebilen bilet yok ve bilet okuma yetkisi yok"
//	@Router			/tickets/search [post]
func (h *TicketHandler) Search(c fiber.Ctx) error {
	var body ticketSearchBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	return h.listQuery(c, body.Email, body.UserID)
}

func (h *TicketHandler) listQuery(c fiber.Ctx, email, rawUserID string) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	var userID *uuid.UUID
	if rawUserID != "" {
		id, err := uuid.Parse(rawUserID)
		if err != nil {
			return problemCode(c, fiber.StatusBadRequest, "Bad Request", ticket.CodeUserIDInvalid)
		}
		userID = &id
	}
	tickets, err := h.svc.ListQuery(c.Context(), p, email, userID)
	if err != nil {
		return ticketError(c, err)
	}
	return c.JSON(tickets)
}
