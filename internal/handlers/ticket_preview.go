package handlers

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/limiter"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/core-backend/internal/ticketpage"
)

// TicketPreviewsPerMinute is how many sample tickets one person may have
// drawn in a minute: the previews share the renderer with the holders' PDFs.
const TicketPreviewsPerMinute = 10

// TicketPreviewLimit budgets the preview route by the caller's token
// subject. Requests without an identity pass through to the handler, which
// answers 401.
func TicketPreviewLimit() fiber.Handler {
	return limiter.New(limiter.Config{
		Max:        TicketPreviewsPerMinute,
		Expiration: time.Minute,
		Next: func(c fiber.Ctx) bool {
			_, ok := c.Locals(authn.LocalsIdentity).(authn.Identity)
			return !ok
		},
		KeyGenerator: func(c fiber.Ctx) string {
			ident, _ := c.Locals(authn.LocalsIdentity).(authn.Identity)
			return ident.ID.String()
		},
		LimitReached: func(c fiber.Ctx) error {
			c.Set(fiber.HeaderCacheControl, "no-store")
			// The limiter has set Retry-After already.
			seconds, _ := strconv.Atoi(string(c.Response().Header.Peek(fiber.HeaderRetryAfter)))
			return problemWithFields(c, fiber.StatusTooManyRequests, "Too Many Requests",
				"Too many ticket previews; retry after the given seconds.", "ticket_preview_rate_limited",
				fiber.Map{"retryAfterSeconds": seconds})
		},
	})
}

// Preview is POST /v1/events/{id}/ticket-preview: the Event's PDF ticket
// with a sample holder.
//
//	@Summary		Etkinliğin biletini önizle
//	@Description	Etkinliğin PDF biletini örnek bir kişiyle (Ad Soyad, kod XXXX-XXXX) çizer: tema, renk, bilet görseli, program, bilet notu ve yer kayıtlı hâliyle, gerçek bilettekiyle aynı. QR örnektir: düz metindir, hiçbir kapıda geçmez. Gövde okunmaz, bilet açılmaz, PDF saklanmaz. Taslak ve iptal edilmiş etkinlikte de çalışır. Etkinlik yoksa 404 event_not_found (route_not_found bu ucu bilmeyen eski core'dur). Çizici yoksa, meşgulse ya da cevap vermiyorsa 503 ticket_pdf_unavailable (Retry-After 30). Kişi başına dakikada 10 önizleme (aşılınca 429 ticket_preview_rate_limited, Retry-After). Yanıt önbelleğe alınmaz (no-store). Yetki: etkinliği düzenleyebilen: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) önizleyemez.
//	@ID				previewEventTicket
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Produce		application/pdf
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{file}		binary			"Örnek PDF bilet"
//	@Header			200	{string}	Content-Disposition	"inline; filename=…"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da kişi taslağı göremiyor (event_not_found)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"Kişi başına dakikada 10 önizleme aşıldı (ticket_preview_rate_limited; retryAfterSeconds)"
//	@Failure		503	{object}	openapi.Problem	"PDF şimdi çizilemiyor (ticket_pdf_unavailable; Retry-After 30)"
//	@Router			/events/{id}/ticket-preview [post]
func (h *TicketPageHandler) Preview(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	name, pdf, err := h.svc.Preview(c.Context(), p, id)
	switch {
	case errors.Is(err, event.ErrNotFound):
		return problemCode(c, fiber.StatusNotFound, "Not Found", "event_not_found")
	case errors.Is(err, ticketpage.ErrUnavailable):
		if !errors.Is(err, context.Canceled) {
			obslog.Printf(c.Context(), h.logger, "ticket preview: event %s: %v", id, err)
		}
		c.Set(fiber.HeaderRetryAfter, "30")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "ticket_pdf_unavailable")
	case err != nil:
		return eventError(c, err)
	}
	c.Set(fiber.HeaderContentType, "application/pdf")
	c.Set(fiber.HeaderContentDisposition, `inline; filename="`+name+`"`)
	return c.Send(pdf)
}
