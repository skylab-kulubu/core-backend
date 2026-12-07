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
//	@Description	Etkinliğin sahip ekibini ve kuralını (ownerRule: ekipte kim düzenler), ortak düzenleyen ekipleri yönetim ve görünürlük seçimleriyle, ortak düzenleyen kişileri haklarının bitişiyle döner. canManage çağıran kişinin listeleri değiştirip değiştiremeyeceğini söyler; kişilerin e-posta adresini yalnız değiştirebilen görür.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi.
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
//	@Description	Ortak düzenleyen listelerini gövdedekilerle değiştirir ve GET gibi döner. teams her ekip için code, management (leaders ya da members) ve visibility taşır; people kişi kimliklerinin dizisidir (nesne değil). Bilinmeyen alan reddedilir; her değişiklik ekip denetim kaydına yazılır.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da üst ekibinin lideri. Ortak düzenleyenler listeleri değiştiremez.
//	@ID				setEventOrganizers
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		organizersBody	true	"Ortak düzenleyen ekipler ve kişiler, listelerin tamamı"
//	@Success		200	{object}	event.Organizers
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz ya da bilinmeyen alan; liste reddedildi (event_organizers_invalid: field teams ya da people; index, listenin kendisi için yok; reason too_many, duplicate, invalid_code, owner_team, privileged_team, unknown_team, invalid_management, invalid_visibility, invalid_person ya da inactive_person)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Listeleri değiştirme yetkisi yok ya da ortak düzenleyen yazımı bu ortamda kapalı (co_organizers_disabled)"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		409	{object}	openapi.Problem	"Listeler ya da sahip ekip bu arada değişti (kodsuz)"
//	@Failure		503	{object}	openapi.Problem	"Ekip denetim kaydı açılamadı, değişiklik yapılmadı (audit_unavailable)"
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
