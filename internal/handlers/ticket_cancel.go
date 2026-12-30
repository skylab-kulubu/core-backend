package handlers

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/skykit-go/obs"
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
	// Notify tells the holder (event.ticket-cancelled while
	// TICKET_STATUS_MAIL is on); an operator's choice, off when left out.
	Notify bool `json:"notify"`
} //	@name	TicketCancelRequest

// CancelTicket is POST /v1/tickets/{id}/cancel {reason?, notify?}: the
// Ticket's holder cancels it themselves (until the Event starts, 409
// ticket_cancel_closed after; the body is not read for them), or an
// operator cancels it, telling the holder when notify. A Ticket already
// cancelled answers 200 as it is.
//
//	@Summary		Bileti iptal et
//	@Description	Biletin sahibi kendi biletini iptal eder: etkin bileti etkinlik başlayana dek, bekleme listesindekini etkinlik bitene dek (sonra 409 ticket_cancel_closed); gövde okunmaz; bilet postaları açıksa sahibine söylenir, etkin biletin yeri bekleme listesine geçer. Başkasının biletini işletmeci iptal eder: etkinlik bitene dek (sonra 409 event_ended); reason isteğe bağlı (en çok 500 karakter), notify true sahibine postayla söyler (bilet durum postaları açıkken). Katılmış bilet (yoklaması alınmış; canlı oturumu olmayan etkinlikte mekân girişi olan; ticket_checked_in, önce giriş geri alınır) ve yarışma katılımcısının bileti (ticket_in_competition) iptal edilmez. Zaten iptal edilmiş bilet olduğu gibi 200 döner. İşletmecinin iptali ekip denetim kaydına yazılır; kayıt açılamazsa 503 audit_unavailable. Bileti okuyamayan kişi 404 alır (bilet yokmuş gibi). Yetki: biletin sahibi, ya da etkinliği düzenleyebilen: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) ve servis hesabı yazamaz.
//	@ID				cancelTicket
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string				true	"Bilet kimliği"	format(uuid)
//	@Param			body	body		TicketCancelRequest	false	"İşletmecinin nedeni ve bildirim isteği"
//	@Success		200		{object}	ticket.Ticket
//	@Failure		400		{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz, neden 500 karakterden uzun (cancel_reason_too_long; max)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Bileti okuyabilir ama iptal edemez (ör. Privileged okuyucu)"
//	@Failure		404		{object}	openapi.Problem	"Bilet yok, okunamıyor ya da görülemeyen taslağın"
//	@Failure		409		{object}	openapi.Problem	"Sahibi için iptal süresi geçti (ticket_cancel_closed), etkinlik bitti (event_ended), katılmış (ticket_checked_in) ya da yarışma katılımcısının (ticket_in_competition)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503		{object}	openapi.Problem	"Denetim kaydı açılamadı (audit_unavailable); bilet deposu durum tutmuyor (ticket_status_unavailable)"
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
//	@Description	İptal edilmiş bileti yeniden etkin yapar: yeni bağlantı ve QR, "Biletin hazır" postası yeniden (bilet postaları açıkken). Etkinlik bitene dek (sonra 409 event_ended). Etkin bilet olduğu gibi 200 döner; bekleme listesindeki 409 ticket_waitlisted (öne alınır, geri alınmaz). Ekip denetim kaydına yazılır; kayıt açılamazsa 503 audit_unavailable. Yetki: etkinliği düzenleyebilen: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) ve servis hesabı yazamaz.
//	@ID				restoreTicket
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Bilet kimliği"	format(uuid)
//	@Success		200	{object}	ticket.Ticket
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Bilet yok ya da görülemeyen taslağın"
//	@Failure		409	{object}	openapi.Problem	"Bilet bekleme listesinde (ticket_waitlisted) ya da etkinlik bitti (event_ended)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı (audit_unavailable); bilet deposu durum tutmuyor (ticket_status_unavailable)"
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
//	@Description	Panelin "Öne al"ı: bekleme listesindeki bilet etkin olur, gerekirse kapasite aşılarak (yanıtta overCapacity), postası gider. Etkinlik bitene dek, iptal edilmiş etkinlikte hiç. Etkin bilet olduğu gibi 200 döner; iptal edilmiş bilet 409 ticket_cancelled (onun iptali geri alınır: POST /tickets/{id}/restore). Ekip denetim kaydına yazılır; kayıt açılamazsa 503 audit_unavailable. Yetki: etkinliği düzenleyebilen: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) ve servis hesabı yazamaz.
//	@ID				promoteTicket
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Bilet kimliği"	format(uuid)
//	@Success		200	{object}	ticket.Ticket
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Bilet yok ya da görülemeyen taslağın"
//	@Failure		409	{object}	openapi.Problem	"Bilet iptal (ticket_cancelled), etkinlik iptal edilmiş (event_cancelled) ya da bitti (event_ended)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı (audit_unavailable); bilet deposu durum tutmuyor (ticket_status_unavailable)"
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
	}{name, obs.RequestID(c), t.ID.String(), t.EventID.String()}); err == nil {
		obslog.Print(c.Context(), h.logger, string(line))
	}
}
