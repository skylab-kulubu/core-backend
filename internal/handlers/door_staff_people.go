package handlers

import (
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// doorStaffList is GET /v1/events/{eventId}/door-staff's answer.
type doorStaffList struct {
	Items []ticket.DoorStaffMember `json:"items"`
} //	@name	DoorStaffList

// WithMediaAddresses gives the handler the configured Media addresses: the
// door staff's profile pictures are answered at them. Without it, none.
func (h *TicketHandler) WithMediaAddresses(addresses func() media.Addresses) *TicketHandler {
	h.addresses = addresses
	return h
}

// DoorStaff is GET /v1/events/{eventId}/door-staff.
//
//	@Summary		Kapı görevlilerini adlarıyla listele
//	@Description	Etkinliğin kapı görevlileri, etkinlik yanıtındaki doorStaffIds ile aynı sırada (sıra kimliğe göredir, atanma sırası değil; ekranda ada göre sıralamak istemciye kalır): kimlik, ad soyad, e-posta (aynı adlı iki kişi ayırt edilsin diye), hesap durumu ve profil fotoğrafının adresi (yoksa alan yok). Hesabın başka alanı yok; kapı görevlisinin kendisi bu listeyi okuyamaz. Silinmekte olan ya da silinmiş hesap "Silinmiş kullanıcı" adıyla (status deletion_pending ya da deleted), e-postasız ve fotoğrafsız döner; core'da kaydı olmayan kişinin adı boş, e-postası yok. Okuyabilenler, etkinlik yanıtında doorStaffIds'i görenlerdir (viewer.can event.assignDoorStaff): sahip ekibin Liderleri, ADMIN ve YK. Başkasına 403; görülemeyen taslak 404. Kapı görevlilerini değiştirmek PATCH /v1/events/{id} doorStaffIds ile, eklenecek kişiyi bulmak GET /v1/events/{eventId}/assignable-users ile. Yanıt önbelleğe alınmaz.
//	@ID				listEventDoorStaff
//	@Tags			Kapı
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200		{object}	doorStaffList
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Kapı görevlisi atama yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Router			/events/{eventId}/door-staff [get]
func (h *TicketHandler) DoorStaff(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	staff, err := h.svc.ListDoorStaff(c.Context(), p, eventID)
	if err != nil {
		return ticketError(c, err)
	}
	addresses := media.Addresses{}
	if h.addresses != nil {
		addresses = h.addresses()
	}
	for i := range staff {
		if staff[i].ProfilePictureURL != "" {
			staff[i].ProfilePictureURL = addresses.Object(staff[i].ProfilePictureURL)
		}
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(doorStaffList{Items: staff})
}
