package handlers

import (
	"errors"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticketimage"
)

// TicketImageHandler answers /v1/events/{id}/ticket-image
// (docs/ticket-image.md): the image the PDF ticket shows in its band.
type TicketImageHandler struct {
	svc *ticketimage.Service
}

func NewTicketImageHandler(svc *ticketimage.Service) *TicketImageHandler {
	return &TicketImageHandler{svc: svc}
}

// ticketImageError answers a refusal. A missing Event says event_not_found,
// so the panel tells it (a new Event not saved yet) from an older core
// without the route (a 404 without a code).
func ticketImageError(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, ticketimage.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "ticket_image_invalid")
	case errors.Is(err, event.ErrNotFound):
		return problemCode(c, fiber.StatusNotFound, "Not Found", "event_not_found")
	}
	return eventError(c, err)
}

// Get is GET /v1/events/{id}/ticket-image.
//
//	@Summary		Bilet görselini getir
//	@Description	PDF biletin üst bandındaki görselin seçimi: source auto (kapağın ortası), cover (kapaktan bir bölge) ya da upload (biletin kendi görselinden bir bölge); crop bölge (0–1 arası x, y, w, h), band bandın ölçüsü (182 × 24 mm). coverChanged true: kaydedilen kapak bölgesi artık geçmiyor (kapak değişti, bant yeni kapağın ortasını gösterir). Etkinlik yoksa 404 event_not_found (kodsuz 404 bu ucu bilmeyen eski core'dur). Yetki: etkinliği düzenleyebilen: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi.
//	@ID				getEventTicketImage
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{object}	ticketimage.View
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da kişi taslağı göremiyor (event_not_found)"
//	@Router			/events/{id}/ticket-image [get]
func (h *TicketImageHandler) Get(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketImageError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	view, err := h.svc.Get(c.Context(), p, id)
	if err != nil {
		return ticketImageError(c, err)
	}
	return c.JSON(view)
}

// Put is PUT /v1/events/{id}/ticket-image with {source, mediaId,
// coverMediaId, crop: {x, y, w, h}}.
//
//	@Summary		Bilet görselini seç
//	@Description	Bilet bandının görselini seçer ve GET gibi döner. auto seçimi unutur; cover kayıtlı kapaktan bir bölge alır (coverMediaId gönderilirse kayıtlı kapak olmalı); upload, etkinlik amacıyla yüklenmiş ve ekibin kitaplığına uyan bir görselden (mediaId) bölge alır; yalnız yeni görsel denetlenir. Bölge görselin içinde olmalı. Etkinlik yoksa 404 event_not_found. Yetki: etkinliği düzenleyebilen: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				setEventTicketImage
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		ticketimage.Input	true	"Kaynak, görsel ve bölge"
//	@Success		200	{object}	ticketimage.View
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz; gövde, kaynak ya da bölge geçersiz, kapaksız kapak bölgesi, görselsiz upload (ticket_image_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok; görsel başka Owner team'in etkinliğinde kullanılıyor (media_team_mismatch)"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da kişi taslağı göremiyor (event_not_found)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Media bu rol için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Router			/events/{id}/ticket-image [put]
func (h *TicketImageHandler) Put(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketImageError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	var body ticketimage.Input
	if err := c.Bind().Body(&body); err != nil {
		return ticketImageError(c, ticketimage.ErrInvalid)
	}
	view, err := h.svc.Set(c.Context(), p, id, body)
	if err != nil {
		return ticketImageError(c, err)
	}
	return c.JSON(view)
}
