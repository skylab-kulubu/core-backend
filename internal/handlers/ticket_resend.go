package handlers

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// resendRetryAfter sets Retry-After to the seconds until a resend refused for
// its limits may go (a Ticket's, a certificate's).
func resendRetryAfter(c fiber.Ctx, err error) {
	var refused *ticket.ResendRefusedError
	if errors.As(err, &refused) {
		c.Set(fiber.HeaderRetryAfter, strconv.Itoa(int(math.Ceil(refused.RetryAfter.Seconds()))))
	}
}

// resendError answers a refused resend or renewal (docs/ticket-resend.md).
func resendError(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, ticket.ErrResendLimited):
		resendRetryAfter(c, err)
		return problemDetailCode(c, fiber.StatusTooManyRequests, "Too Many Requests",
			"Bu bilet son bir saatte 3 kez gönderildi.", "ticket_resend_rate_limited")
	case errors.Is(err, ticket.ErrResendDailyLimited):
		resendRetryAfter(c, err)
		return problemDetailCode(c, fiber.StatusTooManyRequests, "Too Many Requests",
			"Bu bilet son 24 saatte 6 kez gönderildi.", "ticket_resend_rate_limited")
	case errors.Is(err, teamaudit.ErrUnavailable):
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", auditUnavailableCode)
	case errors.Is(err, ticket.ErrNotificationOff):
		return problemCode(c, fiber.StatusConflict, "Conflict", "ticket_notification_off")
	case errors.Is(err, ticket.ErrHolderErased):
		return problemCode(c, fiber.StatusConflict, "Conflict", "ticket_holder_erased")
	case errors.Is(err, ticket.ErrEventEnded):
		return problemCode(c, fiber.StatusConflict, "Conflict", "event_ended")
	default:
		return ticketError(c, err)
	}
}

// ResendTicket is POST /v1/tickets/{id}/notification: the Ticket's mail
// queued again. An Idempotency-Key header makes a repeated request answer
// as the first, with nothing written again.
//
//	@Summary		Bileti yeniden gönder
//	@Description	Panelin "Bileti yeniden gönder"i: biletin "Biletin hazır" postası yeniden kuyruğa girer (resend: kaçıncı gönderim). Yalnız yayımlanmış, bitmemiş etkinliğin etkin bileti, bilet postaları açıkken. Idempotency-Key başlığı (en çok 128 karakter) aynı isteğin tekrarını ilk yanıtla karşılar, yeniden yazmaz (replayed true). Bilet başına saatte 3, günde 6 gönderim; aşılınca 429 ticket_resend_rate_limited (Retry-After: yeniden gönderilebileceği ana kadar saniye). Ekip denetim kaydına yazılır; kayıt açılamazsa 503 audit_unavailable ve posta gitmez. Yetki: ticket:manage (ya da ADMIN, YK grubu), düzenleyici ekiplerden birinin Lideri ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				resendTicket
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Produce		json
//	@Param			id				path		string	true	"Bilet kimliği"	format(uuid)
//	@Param			Idempotency-Key	header		string	false	"İsteğin tekrar anahtarı, en çok 128 karakter"
//	@Success		202				{object}	ticket.Resend
//	@Failure		400				{object}	openapi.Problem	"Kimlik geçersiz (invalid_id) ya da Idempotency-Key 128 karakterden uzun (request_key_too_long)"
//	@Failure		401				{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403				{object}	openapi.Problem	"Biletleri yönetme yetkisi yok"
//	@Failure		404				{object}	openapi.Problem	"Bilet yok ya da görülemeyen taslağın"
//	@Failure		409				{object}	openapi.Problem	"Bilet iptal (ticket_cancelled) ya da bekleme listesinde (ticket_waitlisted), sahibi silinmiş (ticket_holder_erased), etkinlik taslak (event_not_published), iptal edilmiş (event_cancelled) ya da bitmiş (event_ended), bilet postaları kapalı (ticket_notification_off)"
//	@Failure		413				{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429				{object}	openapi.Problem	"Biletin gönderim sınırı aşıldı (ticket_resend_rate_limited)"
//	@Failure		503				{object}	openapi.Problem	"Denetim kaydı açılamadı (audit_unavailable)"
//	@Router			/tickets/{id}/notification [post]
func (h *TicketHandler) ResendTicket(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	sent, err := h.svc.ResendTicket(auditContext(c, p), p, id, c.Get("Idempotency-Key"))
	if err != nil {
		return resendError(c, err)
	}
	// One line per resend: the request, the Ticket and the resend's number,
	// never who did it (the Team audit record keeps that) or whose Ticket.
	if h.logger != nil && !sent.Replayed {
		if line, err := json.Marshal(struct {
			Event         string `json:"event"`
			CorrelationID string `json:"correlation_id"`
			TicketID      string `json:"ticket_id"`
			Resend        int    `json:"resend"`
		}{"ticket_resent", obs.RequestID(c), id.String(), sent.N}); err == nil {
			obslog.Print(c.Context(), h.logger, string(line))
		}
	}
	return c.Status(fiber.StatusAccepted).JSON(sent)
}

// renewedTicket is the renewed Ticket (its code, never its key) and whether
// its mail was queued.
type renewedTicket struct {
	ticket.Ticket
	NotificationQueued bool `json:"notificationQueued"`
	Resend             int  `json:"resend,omitempty"`
} //	@name	RenewedTicket

// RenewTicketLink is POST /v1/tickets/{id}/access-key/rotate: a new link
// and QR, and the mail with them unless ?notify=false.
//
//	@Summary		Biletin bağlantısını yenile
//	@Description	Panelin "Bağlantıyı yenile"si: bilete yeni erişim anahtarı (bilet sayfası bağlantısı) ve yeni QR sürümü verir; eski bağlantı ve QR çalışmaz. notify varsayılan true: yeni bağlantılı posta kuyruğa girer (yalnız yayımlanmış, bitmemiş etkinlikte, bilet postaları açıkken; gönderim sınırı yeniden göndermeyle ortak: saatte 3, günde 6, aşılınca 429 ticket_resend_rate_limited). notify=false yalnız bağlantıyı yeniler, her etkinlikte: sızmış bağlantıyı hemen kapatmak için. Yanıt bilettir (kodu, anahtarı değil), notificationQueued ve resend ile. Idempotency-Key aynı isteğin tekrarını ilk yanıtla karşılar. Ekip denetim kaydına yazılır; kayıt açılamazsa 503 audit_unavailable. Yetki: ticket:manage (ya da ADMIN, YK grubu), düzenleyici ekiplerden birinin Lideri ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				rotateTicketAccessKey
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Produce		json
//	@Param			id				path		string	true	"Bilet kimliği"	format(uuid)
//	@Param			notify			query		string	false	"false ya da 0: posta gönderme"	Enums(true,false,1,0)	default(true)
//	@Param			Idempotency-Key	header		string	false	"İsteğin tekrar anahtarı, en çok 128 karakter"
//	@Success		200				{object}	RenewedTicket
//	@Failure		400				{object}	openapi.Problem	"Kimlik (invalid_id) ya da notify (invalid_query) geçersiz, Idempotency-Key 128 karakterden uzun (request_key_too_long)"
//	@Failure		401				{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403				{object}	openapi.Problem	"Biletleri yönetme yetkisi yok"
//	@Failure		404				{object}	openapi.Problem	"Bilet yok ya da görülemeyen taslağın"
//	@Failure		409				{object}	openapi.Problem	"Bilet iptal (ticket_cancelled) ya da bekleme listesinde (ticket_waitlisted), sahibi silinmiş (ticket_holder_erased); notify ile etkinlik taslak (event_not_published), iptal edilmiş (event_cancelled) ya da bitmiş (event_ended), bilet postaları kapalı (ticket_notification_off)"
//	@Failure		413				{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429				{object}	openapi.Problem	"Biletin gönderim sınırı aşıldı (ticket_resend_rate_limited)"
//	@Failure		503				{object}	openapi.Problem	"Denetim kaydı açılamadı (audit_unavailable)"
//	@Router			/tickets/{id}/access-key/rotate [post]
func (h *TicketHandler) RenewTicketLink(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	notify := true
	switch c.Query("notify") {
	case "", "true", "1":
	case "false", "0":
		notify = false
	default:
		return badQuery(c, "notify")
	}
	renewed, sent, err := h.svc.RenewTicketLink(auditContext(c, p), p, id, notify, c.Get("Idempotency-Key"))
	if err != nil {
		return resendError(c, err)
	}
	// One line per renewal: the request, the Ticket and its Event, never
	// who did it (the Team audit record keeps that) or whose Ticket it is.
	if h.logger != nil && !sent.Replayed {
		if line, err := json.Marshal(struct {
			Event         string `json:"event"`
			CorrelationID string `json:"correlation_id"`
			TicketID      string `json:"ticket_id"`
			EventID       string `json:"event_id"`
			Notified      bool   `json:"notified"`
		}{"ticket_link_renewed", obs.RequestID(c), renewed.ID.String(), renewed.EventID.String(), sent.Queued}); err == nil {
			obslog.Print(c.Context(), h.logger, string(line))
		}
	}
	return c.JSON(renewedTicket{Ticket: renewed, NotificationQueued: sent.Queued, Resend: sent.N})
}
