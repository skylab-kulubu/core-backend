package handlers

import (
	"errors"
	"fmt"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/eventmail"
	"github.com/skylab-kulubu/core-backend/internal/mail"
)

type EventMailHandler struct {
	svc eventmail.Service
}

func NewEventMailHandler(svc eventmail.Service) *EventMailHandler {
	return &EventMailHandler{svc: svc}
}

// eventMailListRequest is POST /v1/events/{eventId}/mail-list's optional
// body, for the document: the selected Tickets, 1 to 1000.
type eventMailListRequest struct {
	TicketIDs []uuid.UUID `json:"ticketIds"`
} //	@name	EventMailListRequest

// Sync is POST /v1/events/{eventId}/mail-list: the Event's SkyNotify mail list,
// or a new list of the selected Tickets.
//
//	@Summary		E-posta listesini eşitle
//	@Description	Gövdesiz istek etkinliğin SkyNotify e-posta listesini (yoksa oluşturur) biletlilerle eşitler: eksik alıcıyı ekler, bilet sahibi olmayanı çıkarır. Oluşturulmuş listeyi core bundan sonra etkinlik bitene kadar kendisi güncel tutar (yaklaşık bir dakika içinde); ileri saate kurulan gönderim o anki biletlilere gider. ticketIds gönderilirse (1–1000) yalnız o biletlerin sahipleriyle yeni bir anlık liste ("Seçili") oluşturulur; sonradan değişmez, 31 gün sonra kaldırılır; alıcısı yoksa 422. Yanıt listenin kimliği, adı ve alıcı sayısıdır. Taslağı göremeyen 404 alır. Yetki: etkinliğin biletlerini okuyabilen ve etkinliği düzenleyebilen ya da biletlerini atayabilen kişi (event:manage ya da ticket:manage, ya da ADMIN, YK grubu; düzenleyici ekiplerden birinin Lideri; etkinliği düzenleyebilen ekip üyesi; Ortak düzenleyici kişi). Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				syncEventMailList
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		eventMailListRequest	false	"İsteğe bağlı: seçili biletler (1–1000)"
//	@Success		200	{object}	eventmail.Result
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz (invalid_id); gövde geçersiz, ticketIds boş ya da 1000'den çok (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Yetki yok; ya da SkyNotify core'un listeye yazmasına izin vermiyor (skynotify:lists:write)"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Seçili biletlerin alıcısı yok (no_mail_recipients)"
//	@Failure		502	{object}	openapi.Problem	"SkyNotify beklenmeyen bir HTTP durumu döndü (mail_upstream_refused)"
//	@Failure		503	{object}	openapi.Problem	"SkyNotify ya da seçili liste kaydı ayarlı değil (mail_unavailable)"
//	@Router			/events/{eventId}/mail-list [post]
func (h *EventMailHandler) Sync(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventMailError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	var body struct {
		TicketIDs []uuid.UUID `json:"ticketIds"`
	}
	if bodyLen(c) > 0 {
		if err := c.Bind().Body(&body); err != nil || body.TicketIDs == nil || len(body.TicketIDs) == 0 || len(body.TicketIDs) > 1000 {
			return badBody(c)
		}
	}
	result, err := h.svc.Sync(c.Context(), p, eventID, body.TicketIDs)
	if err != nil {
		return eventMailError(c, err)
	}
	return c.JSON(result)
}

func eventMailError(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, fiber.ErrUnauthorized):
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	case errors.Is(err, eventmail.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, eventmail.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, eventmail.ErrNoRecipients):
		return problemCode(c, fiber.StatusUnprocessableEntity, "No mail recipients", "no_mail_recipients")
	case errors.Is(err, eventmail.ErrUnavailable):
		return problemCode(c, fiber.StatusServiceUnavailable, "SkyNotify is not configured", "mail_unavailable")
	case errors.Is(err, mail.ErrForbidden):
		return problemDetail(c, fiber.StatusForbidden, "Forbidden", mail.ErrForbidden.Error()+" / SkyNotify listesi yasak — core servis hesabına skynotify:lists:write ver")
	default:
		var status *mail.StatusError
		if errors.As(err, &status) {
			// StatusError has no verified application code. Its path may contain list or recipient IDs.
			return problemDetailCode(c, fiber.StatusBadGateway, "Bad Gateway",
				fmt.Sprintf("SkyNotify status %d", status.Status), "mail_upstream_refused")
		}
		return err
	}
}
