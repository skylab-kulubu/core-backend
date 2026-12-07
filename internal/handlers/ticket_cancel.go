package handlers

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/requestid"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// An operator cancelling a Ticket and taking it back
// (docs/ticket-cancellation.md).

// statusList reads a comma-separated list of the statuses other than
// active (GET /v1/tickets/me?include=waitlisted,cancelled): false for an
// unknown one.
func statusList(raw string) ([]ticket.Status, bool) {
	out := []ticket.Status{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		status := ticket.Status(part)
		if !ticket.ValidStatus(status) {
			return nil, false
		}
		out = append(out, status)
	}
	return out, true
}

// cancelError answers a refused cancellation or restoration.
func cancelError(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, ticket.ErrTicketCheckedIn):
		return problemCode(c, fiber.StatusConflict, "Conflict", "ticket_checked_in")
	case errors.Is(err, ticket.ErrTicketInCompetition):
		return problemCode(c, fiber.StatusConflict, "Conflict", "ticket_in_competition")
	case errors.Is(err, ticket.ErrCancelClosed):
		return problemCode(c, fiber.StatusConflict, "Conflict", "ticket_cancel_closed")
	default:
		return resendError(c, err)
	}
}

type ticketCancelBody struct {
	Reason string `json:"reason"`
	// Notify e-mails the holder about the cancellation when ticket status
	// e-mails are on. Read only when someone other than the holder cancels;
	// off when left out.
	Notify bool `json:"notify"`
} //	@name	TicketCancelRequest

// CancelTicket is POST /v1/tickets/{id}/cancel {reason?, notify?}: the
// Ticket's holder cancels it themselves (until the Event starts, 409
// ticket_cancel_closed after; the body is not read for them), or an
// operator cancels it, telling the holder when notify. A Ticket already
// cancelled answers 200 as it is.
//
//	@Summary		Bileti iptal et
//	@Description	Bilet sahibi kendi biletini iptal eder: etkin bileti etkinlik başlayana kadar, bekleme listesindekini etkinlik bitene kadar; gövde okunmaz, etkin biletin yeri bekleme listesine açılır. Yetkili kişi başkasının biletini etkinlik bitene kadar iptal eder; reason isteğe bağlıdır (en çok 500 karakter), notify true bilet durum e-postaları açıksa sahibine e-posta gönderir. Yoklaması alınmış bilet ve yarışma katılımcısının bileti iptal edilemez; zaten iptal edilmiş bilet olduğu gibi döner, bileti göremeyen kişi 404 alır.
//	@Description
//	@Description	Yetki: biletin sahibi; ya da event:manage rolü, ADMIN ya da YK grubu; düzenleyen ekiplerden birinin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekibin ya da yönetimi üyelere açık ortak düzenleyen ekibin üyesi; ortak düzenleyen kişi. Servis hesabı çağıramaz.
//	@ID				cancelTicket
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string				true	"Bilet kimliği"	format(uuid)
//	@Param			body	body		TicketCancelRequest	false	"Yetkili kişinin nedeni ve bildirim isteği"
//	@Success		200		{object}	ticket.Ticket
//	@Failure		400		{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz, neden 500 karakterden uzun (cancel_reason_too_long; max)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Bileti görebilir ama iptal edemez (ör. DK grubu ya da global:read rolü)"
//	@Failure		404		{object}	openapi.Problem	"Bilet yok, çağıran kişi bileti göremiyor ya da etkinlik onun göremediği bir taslak"
//	@Failure		409		{object}	openapi.Problem	"Sahibi için iptal süresi geçti (ticket_cancel_closed), etkinlik bitti (event_ended), yoklaması alınmış (ticket_checked_in) ya da yarışma katılımcısının bileti (ticket_in_competition)"
//	@Failure		503		{object}	openapi.Problem	"Denetim kaydı açılamadı (audit_unavailable) ya da sunucu bilet durumunu tutmuyor (ticket_status_unavailable)"
//	@Router			/tickets/{id}/cancel [post]
func (h *TicketHandler) CancelTicket(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	var body ticketCancelBody
	if raw := c.Body(); len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			return badBody(c)
		}
	}
	cancelled, err := h.svc.CancelTicketTelling(auditContext(c, p), p, id, body.Reason, body.Notify)
	if err != nil {
		return cancelError(c, err)
	}
	name := "ticket_cancelled"
	if cancelled.OwnerID != nil && cancelled.OwnerID.String() == p.ID {
		name = "ticket_cancelled_by_holder"
	}
	h.logStatus(c, name, cancelled)
	return c.JSON(cancelled)
}

// RestoreTicket is POST /v1/tickets/{id}/restore: an operator takes a
// cancellation back (a new link and QR, the mail again). An active Ticket
// answers 200 as it is.
//
//	@Summary		Bilet iptalini geri al
//	@Description	İptal edilmiş bileti yeniden etkin yapar: yeni bağlantı ve yeni QR verilir, bilet e-postaları açıksa bilet e-postası yeniden gider. Etkinlik bitene kadar çalışır; etkin bilet olduğu gibi döner, bekleme listesindeki bilet geri alınmaz, öne alınır (POST /tickets/{id}/promote).
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; düzenleyen ekiplerden birinin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekibin ya da yönetimi üyelere açık ortak düzenleyen ekibin üyesi; ortak düzenleyen kişi. Servis hesabı çağıramaz.
//	@ID				restoreTicket
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Bilet kimliği"	format(uuid)
//	@Success		200	{object}	ticket.Ticket
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Bilet yok ya da etkinlik çağıran kişinin göremediği bir taslak"
//	@Failure		409	{object}	openapi.Problem	"Bilet bekleme listesinde (ticket_waitlisted) ya da etkinlik bitti (event_ended)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı (audit_unavailable) ya da sunucu bilet durumunu tutmuyor (ticket_status_unavailable)"
//	@Router			/tickets/{id}/restore [post]
func (h *TicketHandler) RestoreTicket(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	restored, err := h.svc.RestoreTicket(auditContext(c, p), p, id)
	if err != nil {
		return cancelError(c, err)
	}
	h.logStatus(c, "ticket_restored", restored)
	return c.JSON(restored)
}

// PromoteTicket is POST /v1/tickets/{id}/promote: an operator moves a
// waitlisted Ticket to active ("Öne al", docs/event-capacity.md), past the
// capacity if it must (overCapacity in the answer). An active Ticket
// answers 200 as it is; a cancelled one is 409 ticket_cancelled.
//
//	@Summary		Bekleme listesindeki bileti öne al
//	@Description	Bekleme listesindeki bileti etkin yapar ve bilet e-postasını gönderir; gerekirse kapasite aşılır (yanıtta overCapacity). Etkinlik bitene kadar çalışır, iptal edilmiş etkinlikte çalışmaz. Etkin bilet olduğu gibi döner; iptal edilmiş bileti POST /tickets/{id}/restore geri getirir.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; düzenleyen ekiplerden birinin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekibin ya da yönetimi üyelere açık ortak düzenleyen ekibin üyesi; ortak düzenleyen kişi. Servis hesabı çağıramaz.
//	@ID				promoteTicket
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Bilet kimliği"	format(uuid)
//	@Success		200	{object}	ticket.Ticket
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Bilet yok ya da etkinlik çağıran kişinin göremediği bir taslak"
//	@Failure		409	{object}	openapi.Problem	"Bilet iptal edilmiş (ticket_cancelled), etkinlik iptal edilmiş (event_cancelled) ya da bitti (event_ended)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı (audit_unavailable) ya da sunucu bilet durumunu tutmuyor (ticket_status_unavailable)"
//	@Router			/tickets/{id}/promote [post]
func (h *TicketHandler) PromoteTicket(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	promoted, err := h.svc.PromoteTicket(auditContext(c, p), p, id)
	if err != nil {
		return cancelError(c, err)
	}
	h.logStatus(c, "ticket_promoted", promoted)
	return c.JSON(promoted)
}

// logStatus writes one line per cancellation or restoration: the request,
// the Ticket and its Event, never who did it (the Team audit record keeps
// that), whose Ticket it is or the reason.
func (h *TicketHandler) logStatus(c fiber.Ctx, name string, t ticket.Ticket) {
	if h.logger == nil {
		return
	}
	if line, err := json.Marshal(struct {
		Event         string `json:"event"`
		CorrelationID string `json:"correlation_id"`
		TicketID      string `json:"ticket_id"`
		EventID       string `json:"event_id"`
	}{name, requestid.FromContext(c), t.ID.String(), t.EventID.String()}); err == nil {
		h.logger.Print(string(line))
	}
}
