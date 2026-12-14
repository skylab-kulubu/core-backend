package handlers

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// organizersBody is the body of PUT /v1/events/{id}/organizers: the whole
// lists (docs/co-organizers.md). A person is an id alone: a person has no
// choices, so an object in people is refused, as is any field not named
// here.
type organizersBody struct {
	Teams []struct {
		Code       string            `json:"code"`
		Management *event.Management `json:"management"`
		Visibility *event.Visibility `json:"visibility"`
	} `json:"teams"`
	People []uuid.UUID `json:"people"`
} //	@name	EventOrganizersRequest

// Organizers is GET /v1/events/{id}/organizers: the Owner team, its rule
// and the Co-organizers, for who may edit the Event.
//
//	@Summary		Düzenleyenleri getir
//	@Description	Etkinliğin Owner team'i ve kuralı (ownerRule: ekipte kim düzenler), Ortak düzenleyici ekipleri (yönetim ve görünürlük seçimleriyle) ve Ortak düzenleyici kişileri (hakların bitişiyle). canManage listeleri değiştirebilip değiştiremeyeceğini söyler; kişilerin e-postasını yalnız değiştirebilen görür. Taslağı göremeyen 404 alır. Yetki: etkinliği düzenleyebilen: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi.
//	@ID				getEventOrganizers
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{object}	event.Organizers
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Router			/events/{id}/organizers [get]
func (h *EventHandler) Organizers(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	organizers, err := h.svc.Organizers(c.Context(), p, id)
	if err != nil {
		return organizersError(c, err)
	}
	return c.JSON(organizers)
}

// SetOrganizers is PUT /v1/events/{id}/organizers: it replaces the
// Co-organizer lists and answers them as GET does.
//
//	@Summary		Düzenleyenleri değiştir
//	@Description	Ortak düzenleyici listelerini gövdedekilerle değiştirir ve GET gibi döner. teams: ekip kodu, management (leaders ya da members) ve visibility; people: kişi kimlikleri (nesne değil). Bilinmeyen alan 400. Reddedilen liste 400 event_organizers_invalid: field (teams ya da people), index (listenin kendisi için yok) ve reason (too_many, duplicate, invalid_code, owner_team, privileged_team, unknown_team, invalid_management, invalid_visibility, invalid_person, inactive_person). Her değişiklik Ekip denetim kaydına yazılır; kayıt açılamazsa hiçbir şey değişmez (503 audit_unavailable). Listeler okunduktan sonra başka istekle değiştiyse 409. EVENT_CO_ORGANIZERS_WRITE kapalıyken 403 co_organizers_disabled. Taslağı göremeyen 404 alır. Yetki: event:manage (ya da ADMIN, YK grubu) ya da Owner team'in Lideri (üstündeki ekibin Lideri de); Ortak düzenleyiciler değiştiremez. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				setEventOrganizers
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		organizersBody	true	"Ortak düzenleyici ekipler ve kişiler, listelerin tamamı"
//	@Success		200	{object}	event.Organizers
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz; liste reddedildi (event_organizers_invalid: field, index, reason)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Listeleri değiştirme yetkisi yok ya da yazımlar kapalı (co_organizers_disabled)"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		409	{object}	openapi.Problem	"Listeler ya da Owner team bu arada değişti (kodsuz)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Ekip denetim kaydı açılamadı, değişiklik yapılmadı (audit_unavailable) ya da ekipler denetlenemedi, Keycloak grupları okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/events/{id}/organizers [put]
func (h *EventHandler) SetOrganizers(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	var body organizersBody
	decoder := json.NewDecoder(bytes.NewReader(c.Body()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	if decoder.More() {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	in := event.OrganizersInput{People: body.People}
	for _, team := range body.Teams {
		in.Teams = append(in.Teams, event.OrganizerTeamInput{Code: team.Code, Management: team.Management, Visibility: team.Visibility})
	}
	// Each change is a row of the Team audit record (docs/co-organizers.md).
	organizers, err := h.svc.SetOrganizers(auditContext(c, p), p, id, in)
	if err != nil {
		return organizersError(c, err)
	}
	return c.JSON(organizers)
}

// organizersError answers a refused list with what to fix: the field, the
// item's index (none for the list itself) and why
// (event_organizers_invalid).
func organizersError(c fiber.Ctx, err error) error {
	if errors.Is(err, event.ErrCoOrganizersDisabled) {
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "co_organizers_disabled")
	}
	if errors.Is(err, teamaudit.ErrUnavailable) {
		// The change's row could not be opened: nothing was changed.
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", auditUnavailableCode)
	}
	var refused *event.OrganizersError
	if !errors.As(err, &refused) {
		return eventError(c, err)
	}
	fields := fiber.Map{"field": refused.Field, "reason": refused.Reason}
	if refused.Index >= 0 {
		fields["index"] = refused.Index
	}
	return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Bad Request", "event_organizers_invalid", fields)
}
