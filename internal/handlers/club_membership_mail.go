package handlers

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/membership"
)

// ClubMembershipMails sends the mail of a club membership again
// (membership.PostgresStore).
type ClubMembershipMails interface {
	ResendMail(ctx context.Context, id, by uuid.UUID) (membership.Membership, error)
}

// ClubMembershipMailHandler serves the route that sends a club membership's
// mail again (docs/club-membership.md "Mails").
type ClubMembershipMailHandler struct {
	mails ClubMembershipMails
	authz authz.Authorizer
}

func NewClubMembershipMailHandler(mails ClubMembershipMails, az authz.Authorizer) *ClubMembershipMailHandler {
	return &ClubMembershipMailHandler{mails: mails, authz: az}
}

// mayResendMembershipMail is whether p may send a membership's mail again,
// and their account: a person who may record a membership (mayRecord, the
// authorizer's answer), never a service account. The route and the
// membership.mail capability both ask it.
func mayResendMembershipMail(p authz.Principal, mayRecord bool) (uuid.UUID, bool) {
	by, err := uuid.Parse(p.ID)
	if err != nil || p.ServiceAccount || !mayRecord {
		return uuid.Nil, false
	}
	return by, true
}

type clubMembershipMailAnswer struct {
	ID uuid.UUID `json:"id"`
	// MailSends counts the first mail too: 3 at most.
	MailSends  int        `json:"mailSends" example:"2"`
	MailLastAt *time.Time `json:"mailLastAt"`
} //	@name	ClubMembershipMail

// Resend answers POST /v1/memberships/{id}/resend-mail.
//
//	@Summary		Üyelik postasını yeniden gönder
//	@Description	Hesaba bağlanmamış, iptal edilmemiş bir kaydın "hesabını aç" postasını yeniden sıraya koyar: ilk postadan sonra en çok iki kez, son postadan en az 24 saat sonra. Posta kaydın adresine gider; adres yanıtta yoktur. Yetki: üyelik kaydedebilen kişi; servis hesabı kullanamaz.
//	@ID				resendMembershipMail
//	@Tags			Kulüp üyeliği
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Üyelik kaydının kimliği"	format(uuid)
//	@Success		202	{object}	clubMembershipMailAnswer
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id, param)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Üyelik kaydetme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Kayıt yok ya da üyelik postaları kapalı"
//	@Failure		409	{object}	openapi.Problem	"Kayıt iptal edilmiş (membership_already_cancelled), hesaba bağlı ya da adresi yok (membership_not_unlinked), ya da postaları bitti (membership_mail_limit)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"Son postadan 24 saat geçmedi (membership_mail_too_soon)"
//	@Router			/memberships/{id}/resend-mail [post]
func (h *ClubMembershipMailHandler) Resend(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	}
	by, ok := mayResendMembershipMail(p, h.authz.Allow(p, authz.Resource{Type: authz.TypeMembership}, authz.Create))
	if !ok {
		return problem(c, fiber.StatusForbidden, "Forbidden")
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Bad Request", "invalid_id", fiber.Map{"param": "id"})
	}
	m, err := h.mails.ResendMail(c.Context(), id, by)
	var refused *membership.RefusalError
	switch {
	case errors.Is(err, membership.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, membership.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.As(err, &refused):
		return problemCode(c, refused.Status, http.StatusText(refused.Status), refused.Code)
	case err != nil:
		return err
	}
	return c.Status(fiber.StatusAccepted).JSON(clubMembershipMailAnswer{ID: m.ID, MailSends: m.MailSends, MailLastAt: m.MailLastAt})
}
