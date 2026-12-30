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
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/qr"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

type TicketHandler struct {
	svc    ticket.Service
	logger *log.Logger
	// addresses are the Media addresses (WithMediaAddresses).
	addresses func() media.Addresses
}

func NewTicketHandler(svc ticket.Service) *TicketHandler {
	return &TicketHandler{svc: svc, logger: log.Default()}
}

type guestBody struct {
	FirstName   string `json:"firstName"`
	LastName    string `json:"lastName"`
	Email       string `json:"email"`
	PhoneNumber string `json:"phoneNumber"`
	// JoinWaitlist asks for the waiting list of a full Event
	// (docs/event-capacity.md); without it a full Event is 409 event_full.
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
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "ticket_request_invalid")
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
//	@Description	Girişli kişi kendi adına etkinliğe kaydolur; bilet yayımlanmış ve başvurusu açık etkinlikte yazılır. Gövde isteğe bağlı: joinWaitlist true dolu etkinlikte bekleme listesine yazar; gönderilmezse dolu etkinlik 409 event_full (waitlistEnabled istemciye bekleme listesini önerip öneremeyeceğini söyler). Kişinin iptal edilmiş bileti yeniden açılır (yeni bağlantı ve QR, posta yeniden). Bilet zaten varsa kodsuz 409 (yayımlanmış sky-app bunu "zaten kayıtlı" okur), bekleme listesindeyse 409 ticket_waitlisted. Etkinliğin formu (formUrl, extraFormUrls) ya da dış kayıt bağlantısı bu ucu kapatmaz: formlu etkinlikte de bilet hemen, formun yanıtı ve incelemesi beklenmeden yazılır; aynı kişinin girişli gönderdiği ve sonradan kabul edilen form yanıtı yeni bilet yazmaz, bu bileti de üstlenmez; formu girişsiz (misafir) doldurursa yazdığı e-postaya ikinci, misafir bileti yazılır. İstemci tek kayıt yolu gösterir: externalRegistrationUrl doluysa o bağlantı; değilse formUrl doluysa form; ikisi de boşsa "Katıl" (extraFormUrls tek başına "Katıl"ı gizlemez). Yetki: girişli her kişi.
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
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		409		{object}	openapi.Problem	"Bilet zaten var (kodsuz), bekleme listesinde (ticket_waitlisted), etkinlik dolu (event_full; waitlistEnabled), taslak (event_not_published), iptal edilmiş (event_cancelled) ya da başvuru kapalı (registration_closed)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503		{object}	openapi.Problem	"Bilet deposu durum tutmuyor (ticket_status_unavailable)"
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
//	@Description	Yönetim panelinin "Katılımcı ekle"si: kişiye etkinlikte bilet yazar; taslak etkinlikte de çalışır (görebilene), iptal edilmiş etkinlikte 409 event_cancelled. Kapasite aşılabilir: yanıttaki overCapacity paneli uyarır. Kişinin bekleme listesindeki bileti öne alınır, iptal edilmişi yeniden açılır; etkin bileti varsa kodsuz 409. Kişi core'da yoksa dizinden okunup kaydı açılır; dizinde de yoksa 404. Yetki: ticket:manage (ya da ADMIN, YK grubu), düzenleyici ekiplerden birinin Lideri ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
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
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da kişi yok, ya da görülemeyen taslak"
//	@Failure		409		{object}	openapi.Problem	"Kişinin etkin bileti zaten var (kodsuz) ya da etkinlik iptal edilmiş (event_cancelled)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503		{object}	openapi.Problem	"Bilet deposu durum tutmuyor (ticket_status_unavailable)"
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
//	@Description	"Katılımcı ekle" için kişi arar: adında, soyadında, ad soyadında ya da e-postasında q geçen kişiler (kulüp dizini ve core'un kayıtları; Türkçe harf ayrımı yok), soyada göre sıralı, en çok 20. q iki karakterden kısaysa boş liste. Yetki: ticket:manage (ya da ADMIN, YK grubu), düzenleyici ekiplerden birinin Lideri ya da Ortak düzenleyici kişi.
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
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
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
//	@Summary		Kapısında çalışılabilen etkinlikleri listele
//	@Description	Kişinin kapısında yoklama alabildiği yayımlanmış etkinlikler (taslak ve iptal edilmiş olanlar gelmez); kapı uygulamaları buradan etkinlik seçer. Yetki: girişli her kişi; liste, etkinliğin kapısında yoklama alabilenin etkinlikleridir: ticket:validate (ya da ADMIN, YK grubu) hepsini görür, kapı görevlisi, düzenleyici ekiplerden birinin Lideri ya da Ortak düzenleyici kişi kendi etkinliklerini; ekibin kapı taraması (Team door scan) açıksa o ekibin üyeleri ekibin etkinliklerini.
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
//	@Description	Kapı masası etkinliğin etkin biletlerinin sahiplerini arar: q bilet kodu (XXXX-XXXX) ise yalnız o bilet, değilse adında ya da e-postasında q geçenler; bulunamazsa kulüp dizininde eşleşen kişilerin biletleri. Ada göre sıralı, en çok 20; q iki karakterden kısaysa boş liste. Yetki: etkinliğin kapısında yoklama alabilen: ticket:validate (ya da ADMIN, YK grubu), etkinliğin kapı görevlileri, düzenleyici ekiplerden birinin Lideri ya da Ortak düzenleyici kişi; ekibin kapı taraması (Team door scan) açıksa o ekibin üyeleri. Etkinliğin ve iptal edilmemiş son oturumun bitişinden (geç olanı) bir gün sonra kapı görevlisine, ekip taramasıyla gelene ve yalnız ticket:validate taşıyana kapanır (reason event_ended); etkinliği düzenleyebilen ya da bilet verebilen kişi kullanmayı sürdürür.
//	@ID				searchDoorAttendees
//	@Tags			Kapı
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			q		query		string	false	"Bilet kodu, ad ya da e-posta; en az 2 karakter"
//	@Success		200		{array}		ticket.DoorAttendee
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Kapıda yoklama yetkisi yok ya da kapı kapalı (event_closed; reason: event_ended)"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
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
//	@Description	Etkinliğe misafir (hesabı olmayan kişi) bileti yazar; o e-postanın bileti zaten varsa onu bulur (ad ya da telefon güncellenebilir), iptal edilmişse yeniden açar. firstName, lastName ve email zorunlu. Rota Bearer'dan önce kayıtlıdır ve token'ı isteğe bağlı okur, ama yanıt yalnız token'lı çağırana gider: token'sız istek gövdesiz 404 alır (rota yokmuş gibi), doğrulanamayan token 401. Geçerli token'la kişi etkinliğin işletmecisi olmalıdır: event:manage ya da ticket:manage (ya da ADMIN, YK grubu), düzenleyici ekiplerden birinin Lideri, etkinliği düzenleyebilen üye ya da Ortak düzenleyici kişi; başka kişi ve her servis hesabı 403 alır. İşletmeci taslağa da ekler, başvurusu kapanmış etkinliğe de; kapasite aşılabilir (overCapacity). İptal edilmiş etkinlik 409 event_cancelled. consents alanı misafirin işaretlediği iletişim izinleridir: her biri amaç adı ya da {purpose, textVersion}; kaydedilemeyen alan 400 ve bilet yazılmaz, bilet yazıldıktan sonra izin geçici bir nedenle kaydedilemezse 503 consent_not_recorded (istek yeniden gönderilir, bileti bulur). Token öznesi başına bütçe: 10 dakikada 60 istek ve günde 300 yanıtlanmış başvuru; aşılınca 429 (guest_apply_rate_limited, retryAfterSeconds).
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
//	@Failure		403		{object}	openapi.Problem	"Etkinliğin işletmecisi değil ya da servis hesabı"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak; token'sız istek gövdesiz 404 alır"
//	@Failure		409		{object}	openapi.Problem	"Etkinlik iptal edilmiş (event_cancelled)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429		{object}	openapi.Problem	"Token öznesinin bütçesi aşıldı (guest_apply_rate_limited)"
//	@Failure		503		{object}	openapi.Problem	"Bilet yazıldı ama iletişim izni kaydedilemedi (consent_not_recorded); bilet deposu durum tutmuyor (ticket_status_unavailable)"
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
//	@Summary		Form yanıtını bildir (eski)
//	@Description	Forms servisinin eski HTTP yanıt bildirimi. Biletleri artık Forms'un core.forms olayları yazar; bu rota yalnız Forms'un eski göndericisini susturmak için kalır ve Forms onu bırakınca ticket:forms ile birlikte kalkar. Çağıran eskisi gibi denetlenir (401, 403); istek okunmaz, saklanmaz, günlüğe yazılmaz ve yanıt her zaman 204. Yalnız Forms'un servis hesabı (ticket:forms) çağırır; başka ürünün servis hesabı da 403. Kişinin token'ı rolü taşısa da 403 alır.
//	@ID				recordFormResponse
//	@Tags			Etkinlik formları
//	@Security		keycloakApp[ticket:forms]
//	@x-badges		[{"name":"Uygulama izni (yalnız servis hesabı)"}]
//	@Deprecated
//	@Produce		json
//	@Param			formId	path	string	true	"Formun kimliği; okunmaz"
//	@Success		204	"Bildirim alındı (okunmadan)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Forms'un servis hesabı değil ya da ticket:forms yok"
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
//	@Description	Girişli kişinin biletleri, etkinlikleriyle: varsayılan yalnız etkinler; include=waitlisted,cancelled bekleme listesindekileri ve iptal edilmişleri de ekler (eski istemci iptal edilmiş bilet görmez). Her bilette ticketUrl (bilet sayfası), qrToken (bilet QR'ı), cancellable (kişi şimdi iptal edebilir mi) ve varsa geri bildirim bağlantıları gelir. Yetki: girişli her kişi, yalnız kendi biletleri.
//	@ID				listMyTickets
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Produce		json
//	@Param			include	query		string	false	"Virgülle ayrılmış ek durumlar: waitlisted, cancelled (active hep gelir)"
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
//	@Description	Etkinliğin biletleri, sahipleriyle (hesabı olanın adı ve e-postası; misafirin kendi alanları). status varsayılan active; waitlisted, cancelled ya da hepsi için all. Yetki: etkinliğin biletlerini okuyabilen: ticket:manage (ya da ADMIN, YK grubu; Privileged okuyucu DK, global:read de), düzenleyici ekiplerden birinin Lideri, certificate:issue taşıyan üyesi ya da etkinliği düzenleyebilen üyesi, Ortak düzenleyici kişi.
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
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		503	{object}	openapi.Problem	"Bilet deposu durum tutmuyor (ticket_status_unavailable)"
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
//	@Description	Kapı masası seçtiği biletin oturumdaki yoklamasını alır; biletin o gün mekân girişi yoksa o da yazılır. Yalnız etkin bilet girer. Yetki: etkinliğin kapısında yoklama alabilen: ticket:validate (ya da ADMIN, YK grubu), etkinliğin kapı görevlileri, düzenleyici ekiplerden birinin Lideri ya da Ortak düzenleyici kişi; ekibin kapı taraması (Team door scan) açıksa o ekibin üyeleri. Etkinliğin ve oturumun bitişinden (geç olanı) bir gün sonra kapı görevlisine, ekip taramasıyla gelene ve yalnız ticket:validate taşıyana kapanır (reason event_ended); etkinliği düzenleyebilen ya da bilet verebilen kişi kullanmayı sürdürür.
//	@ID				checkInTicket
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Produce		json
//	@Param			ticketId	path		string	true	"Bilet kimliği"	format(uuid)
//	@Param			sessionId	path		string	true	"Oturum kimliği"	format(uuid)
//	@Success		201			{object}	ticket.CheckIn
//	@Failure		400			{object}	openapi.Problem	"Kimlik geçersiz (invalid_id) ya da oturum biletin etkinliğinde değil (session_not_in_event)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Kapıda yoklama yetkisi yok ya da oturum açık değil (session_closed; reason: event_not_published, event_cancelled, event_ended)"
//	@Failure		404			{object}	openapi.Problem	"Bilet ya da oturum yok, ya da görülemeyen taslak"
//	@Failure		409			{object}	openapi.Problem	"Zaten yoklama alınmış (already_checked_in), bilet iptal (ticket_cancelled) ya da bekleme listesinde (ticket_waitlisted)"
//	@Failure		413			{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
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
//	@Description	Kapı masası biletin oturumdaki yanlış yoklamasını geri alır; biletin o oturumda yoklaması yoksa 404. Yetki: etkinliğin kapısında yoklama alabilen: ticket:validate (ya da ADMIN, YK grubu), etkinliğin kapı görevlileri, düzenleyici ekiplerden birinin Lideri ya da Ortak düzenleyici kişi; ekibin kapı taraması (Team door scan) açıksa o ekibin üyeleri. Etkinliğin ve oturumun bitişinden (geç olanı) bir gün sonra kapı görevlisine, ekip taramasıyla gelene ve yalnız ticket:validate taşıyana kapanır (reason event_ended); etkinliği düzenleyebilen ya da bilet verebilen kişi kullanmayı sürdürür.
//	@ID				undoTicketCheckIn
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Param			ticketId	path	string	true	"Bilet kimliği"	format(uuid)
//	@Param			sessionId	path	string	true	"Oturum kimliği"	format(uuid)
//	@Success		204			"Geri alındı"
//	@Failure		400			{object}	openapi.Problem	"Kimlik geçersiz (invalid_id) ya da oturum biletin etkinliğinde değil (session_not_in_event)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Kapıda yoklama yetkisi yok ya da kapı kapalı (session_closed; reason: event_not_published, event_cancelled, event_ended)"
//	@Failure		404			{object}	openapi.Problem	"Bilet, oturum ya da yoklama yok, ya da görülemeyen taslak"
//	@Failure		413			{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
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
//	@Description	Kapıda alınmış bir yoklamayı kendi kimliğiyle geri alır (kapı etkinliği, resolve ve scan yanıtlarındaki id). Mekân girişi kipinde (venue) aynı id günün mekân girişini (kind entry) geri alır. Başka oturumun yoklaması 404. Yetki: etkinliğin kapısında yoklama alabilen: ticket:validate (ya da ADMIN, YK grubu), etkinliğin kapı görevlileri, düzenleyici ekiplerden birinin Lideri ya da Ortak düzenleyici kişi; ekibin kapı taraması (Team door scan) açıksa o ekibin üyeleri. Etkinliğin ve oturumun bitişinden (geç olanı) bir gün sonra kapı görevlisine, ekip taramasıyla gelene ve yalnız ticket:validate taşıyana kapanır (reason event_ended); etkinliği düzenleyebilen ya da bilet verebilen kişi kullanmayı sürdürür.
//	@ID				deleteSessionCheckIn
//	@Tags			Oturumlar
//	@Security		keycloak
//	@Param			sessionId	path	string	true	"Oturum kimliği"	format(uuid)
//	@Param			checkInId	path	string	true	"Yoklama (ya da mekân girişi) kimliği"	format(uuid)
//	@Success		204			"Geri alındı"
//	@Failure		400			{object}	openapi.Problem	"Kimlik geçersiz (invalid_id) ya da oturum biletin etkinliğinde değil (session_not_in_event)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Kapıda yoklama yetkisi yok ya da kapı kapalı (session_closed; reason: event_not_published, event_cancelled, event_ended)"
//	@Failure		404			{object}	openapi.Problem	"Oturum, yoklama ya da bilet yok"
//	@Failure		413			{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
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
//	@Summary		Kendi yoklamanı al
//	@Description	Girişli kişi oturumda kendi biletiyle yoklama alır (oturum QR'ı). Gövde isteğe bağlı: doorToken okutulan kapı ya da yoklama QR'ının dq değeridir; SESSION_QR_MODE=qr iken zorunlu. Token gönderilince (ya da qr kipinde) oturumun zaman penceresi de denetlenir. Yetki: etkinlikte etkin bileti olan herkes.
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
//	@Failure		404			{object}	openapi.Problem	"Oturum ya da bilet yok, ya da görülemeyen taslağın"
//	@Failure		409			{object}	openapi.Problem	"Zaten yoklama alınmış (already_checked_in), bilet iptal (ticket_cancelled) ya da bekleme listesinde (ticket_waitlisted)"
//	@Failure		413			{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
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
//	@Description	Kapı ya da yoklama QR'ının açtığı sayfada kişi kendi yoklamasını alır: biletinin yazıldığı e-postayla (misafirin e-postası ya da hesabın e-postası: birincil, okul) ya da biletinin erişim anahtarıyla (ticketKey). Giriş gerekmez; token gönderilmesi gerekmez, gönderilirse geçerli olmalı. GUEST_SELF_CHECKIN_MODE=qr iken doorToken zorunlu; ticketKey ve hesabın e-postası her kipte doorToken ister. Bilet bulunamazsa 404 guest_ticket_not_found, etkinlik kayıt alıyorsa registrationUrl ile. Başarısız istekler bütçelidir: istemci adresi ve e-posta (ya da anahtar) başına, sonra istemci adresi başına; aşılınca 429 (guest_check_in_rate_limited, retryAfterSeconds).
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
//	@Failure		404			{object}	openapi.Problem	"Oturum yok ya da bilet bulunamadı (guest_ticket_not_found)"
//	@Failure		409			{object}	openapi.Problem	"Zaten yoklama alınmış (already_checked_in), bilet iptal (ticket_cancelled) ya da bekleme listesinde (ticket_waitlisted)"
//	@Failure		413			{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large)"
//	@Failure		429			{object}	openapi.Problem	"Başarısız deneme bütçesi aşıldı (guest_check_in_rate_limited)"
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
//	@Description	Kapıdaki ekran için imzalı, kısa ömürlü kapı QR'ı (use=door, varsayılan), projeksiyon için yoklama QR'ı (use=display, kendi kullanım sınırıyla) ya da basılabilir sabit QR (use=static; DOOR_QR_STATIC=off değilse ve oturumun başlangıç ve bitişi varsa, validFrom ile validUntil arasında geçerli). Ekran refreshAfterSeconds sonra yenisini ister. svg=1 ile QR'ın SVG çizimi de svg alanında gelir. Kişi başına dakikada 30 üretim; aşılınca 429 (door_qr_rate_limited). Yetki: etkinliğin kapısında yoklama alabilen: ticket:validate (ya da ADMIN, YK grubu), etkinliğin kapı görevlileri, düzenleyici ekiplerden birinin Lideri ya da Ortak düzenleyici kişi; ekibin kapı taraması (Team door scan) açıksa o ekibin üyeleri. Etkinliğin ve oturumun bitişinden (geç olanı) bir gün sonra kapı görevlisine, ekip taramasıyla gelene ve yalnız ticket:validate taşıyana kapanır (reason event_ended); etkinliği düzenleyebilen ya da bilet verebilen kişi kullanmayı sürdürür.
//	@ID				mintDoorQR
//	@Tags			Oturumlar
//	@Security		keycloak
//	@Produce		json
//	@Param			sessionId	path		string	true	"Oturum kimliği"	format(uuid)
//	@Param			use			query		string	false	"QR türü"	Enums(door,display,static)	default(door)
//	@Param			svg			query		string	false	"1, true ya da yes: svg alanı da gelir"
//	@Success		201			{object}	DoorQRWithSVG	"svg alanı yalnız svg=1 ile"
//	@Failure		400			{object}	openapi.Problem	"Kimlik (invalid_id) ya da use (invalid_query) geçersiz, sabit QR kapalı (door_qr_static_off) ya da oturumun saatleri yok (session_times_required)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Kapıda yoklama yetkisi yok ya da oturum açık değil (session_closed; reason: event_not_published, event_cancelled, event_ended)"
//	@Failure		404			{object}	openapi.Problem	"Oturum yok ya da görülemeyen taslağın"
//	@Failure		413			{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429			{object}	openapi.Problem	"Üretim bütçesi aşıldı (door_qr_rate_limited)"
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
//	@Summary		Kapı masasında bul ve yoklama al
//	@Description	Kapı masası bileti bulur ve yoklamasını alır: query bilet kodu, ad soyad ya da e-posta (önce bilet kodu denenir); personId kişinin kimliği. Biri gerekli. Birden çok bilet eşleşirse 409 ambiguous_match. Yetki: etkinliğin kapısında yoklama alabilen: ticket:validate (ya da ADMIN, YK grubu), etkinliğin kapı görevlileri, düzenleyici ekiplerden birinin Lideri ya da Ortak düzenleyici kişi; ekibin kapı taraması (Team door scan) açıksa o ekibin üyeleri. Etkinliğin ve oturumun bitişinden (geç olanı) bir gün sonra kapı görevlisine, ekip taramasıyla gelene ve yalnız ticket:validate taşıyana kapanır (reason event_ended); etkinliği düzenleyebilen ya da bilet verebilen kişi kullanmayı sürdürür.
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
//	@Failure		403			{object}	openapi.Problem	"Kapıda yoklama yetkisi yok ya da oturum açık değil (session_closed; reason: event_not_published, event_cancelled, event_ended)"
//	@Failure		404			{object}	openapi.Problem	"Oturum ya da bilet yok, ya da görülemeyen taslağın"
//	@Failure		409			{object}	openapi.Problem	"Zaten yoklama alınmış (already_checked_in), birden çok eşleşme (ambiguous_match), bilet iptal (ticket_cancelled) ya da bekleme listesinde (ticket_waitlisted)"
//	@Failure		413			{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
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
//	@Summary		Kapı etkinliğini listele
//	@Description	Oturumun son 20 yoklaması (en yenisi önce) ve toplamı. Mekân girişi kipinde (venue) günün mekân girişleri de kind entry ile gelir; kind=check_in yalnız oturumun yoklamalarını verir. Yetki: etkinliğin kapısında yoklama alabilen: ticket:validate (ya da ADMIN, YK grubu), etkinliğin kapı görevlileri, düzenleyici ekiplerden birinin Lideri ya da Ortak düzenleyici kişi; ekibin kapı taraması (Team door scan) açıksa o ekibin üyeleri. Etkinliğin ve oturumun bitişinden (geç olanı) bir gün sonra kapı görevlisine, ekip taramasıyla gelene ve yalnız ticket:validate taşıyana kapanır (reason event_ended); etkinliği düzenleyebilen ya da bilet verebilen kişi kullanmayı sürdürür.
//	@ID				listSessionCheckIns
//	@Tags			Oturumlar
//	@Security		keycloak
//	@Produce		json
//	@Param			sessionId	path		string	true	"Oturum kimliği"	format(uuid)
//	@Param			kind		query		string	false	"check_in: mekân girişleri olmadan"	Enums(check_in)
//	@Success		200			{object}	ticket.DoorActivity
//	@Failure		400			{object}	openapi.Problem	"Kimlik (invalid_id) ya da kind (invalid_query) geçersiz"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Kapıda yoklama yetkisi yok ya da kapı kapalı (session_closed; reason: event_ended)"
//	@Failure		404			{object}	openapi.Problem	"Oturum yok ya da görülemeyen taslağın"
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
//	@Description	Bileti etkinliğiyle döner. Yetki: biletin sahibi (taslak etkinlikteki kendi bileti de), ya da etkinliğin biletlerini okuyabilen: ticket:manage (ya da ADMIN, YK grubu; Privileged okuyucu DK, global:read de), düzenleyici ekiplerden birinin Lideri, certificate:issue taşıyan üyesi ya da etkinliği düzenleyebilen üyesi, Ortak düzenleyici kişi.
//	@ID				getTicket
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Bilet kimliği"	format(uuid)
//	@Success		200	{object}	ticket.Ticket
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Bileti okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Bilet yok ya da görülemeyen taslağın"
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
//	@Description	Kişinin etkinlikteki etkin biletini döner; iptal edilmiş ya da bekleme listesindeki bilet 404 (sky-app 200'ü "Kayıtlısın" okur, kişi yeniden kaydolabilsin). Yetki: kişinin kendisi, ya da etkinliğin biletlerini okuyabilen: ticket:manage (ya da ADMIN, YK grubu; Privileged okuyucu DK, global:read de), düzenleyici ekiplerden birinin Lideri, certificate:issue taşıyan üyesi ya da etkinliği düzenleyebilen üyesi, Ortak düzenleyici kişi.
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
//	@Failure		404		{object}	openapi.Problem	"Etkin bilet yok ya da görülemeyen taslak"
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
//	@Description	userId'nin (kişi kimliği) etkin biletleri; email ile o adresin biletleri (hesabının ve misafir olarak yazılanlar), ikisi birlikteyse kesişimleri. email bu yolda eskidir (adres erişim kayıtlarına düşer): yanıtı Deprecation ve Link (successor-version: POST /tickets/search) başlıklarıyla gelir; yeni istemci POST /tickets/search kullanır. Biri gerekli (ticket_query_required). Kendi biletlerini herkes görür; başkasınınkilerden yalnız okuyabildikleri gelir (ticket:manage ya da ADMIN, YK grubu, Privileged okuyucu DK, global:read hepsini; düzenleyici ekip Lideri, certificate:issue taşıyan ya da etkinliği düzenleyebilen üye, Ortak düzenleyici kişi kendi etkinliklerininkini). Görülebilen bilet yoksa ve kişi ne bilet okuyucu ne bir ekibin Lideri ise 403. Panel kişinin biletlerini POST /tickets/search ile okur.
//	@ID				listTickets
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Produce		json
//	@Param			userId	query		string	false	"Bilet sahibinin kimliği"	format(uuid)
//	@Param			email	query		string	false	"Eski: bilet sahibinin e-postası; POST /tickets/search gövdesinde gönderin"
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
//	@Description	GET /tickets'ın gövdeli biçimi (e-posta adres çubuğuna ve erişim kayıtlarına düşmesin): userId'nin etkin biletleri; email ile o adresin biletleri (hesabının ve misafir olarak yazılanlar), ikisi birlikteyse kesişimleri. Biri gerekli (ticket_query_required). Kendi biletlerini herkes görür; başkasınınkilerden yalnız okuyabildikleri gelir (ticket:manage ya da ADMIN, YK grubu, Privileged okuyucu DK, global:read hepsini; düzenleyici ekip Lideri, certificate:issue taşıyan ya da etkinliği düzenleyebilen üye, Ortak düzenleyici kişi kendi etkinliklerininkini). Görülebilen bilet yoksa ve kişi ne bilet okuyucu ne bir ekibin Lideri ise 403.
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
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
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
