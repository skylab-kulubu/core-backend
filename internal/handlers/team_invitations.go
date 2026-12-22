package handlers

import (
	"context"
	"errors"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/teaminvite"
)

// TeamInvitations are the team invitations (docs/team-invitations.md).
type TeamInvitations interface {
	Create(ctx context.Context, p authz.Principal, groupRef, address string) (teaminvite.Receipt, error)
	List(ctx context.Context, p authz.Principal, groupRef string) ([]teaminvite.Item, error)
	Resend(ctx context.Context, p authz.Principal, id uuid.UUID) (teaminvite.Receipt, error)
	Revoke(ctx context.Context, p authz.Principal, id uuid.UUID) error
}

// TeamInvitationsHandler serves the routes of those who invite.
type TeamInvitationsHandler struct {
	svc TeamInvitations
}

func NewTeamInvitationsHandler(svc TeamInvitations) *TeamInvitationsHandler {
	return &TeamInvitationsHandler{svc: svc}
}

type teamInvitationBody struct {
	Email string `json:"email" validate:"required" example:"ada@example.com"`
} //	@name	TeamInvitationRequest

// Create answers POST /v1/groups/{groupId}/invitations.
//
//	@Summary		Ekibe e-postayla davet et
//	@Description	Adres için bekleyen bir davet açar ve davet postasını sıraya koyar; hesap açılmaz. Yanıt, adresin bir hesabı olsa da olmasa da aynıdır. Aynı ekip ve adres için bekleyen davet varsa o döner, yeni posta gitmez. Davet, expiresAt gününün sonuna kadar (İstanbul) geçerlidir. Hedef yalnız bir ekip ya da alt ekibin kendisidir. Yetki: grubun üyeliğini değiştirebilen: groups:manage (ya da ADMIN, YK grubu); TEAM_DELEGATION açıksa ekibin Lideri de. Privileged okuyucu (DK, global:read) davet edemez.
//	@Description	Sınırlar: kişi başına 24 saatte 20 davet, ekip başına 50 bekleyen davet, adres başına bütün kulüpte 30 günde 3 davet. 429 hangi sınırın dolduğunu söylemez.
//	@ID				createTeamInvitation
//	@Tags			Gruplar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path		string					true	"Ekibin grup kimliği"
//	@Param			body	body		TeamInvitationRequest	true	"Davet edilecek adres"
//	@Success		202		{object}	teaminvite.Receipt
//	@Failure		400		{object}	openapi.Problem	"Gövde ya da adres geçersiz (invalid_body, invitation_email) ya da grup bir ekip değil ya da korumalı (invitation_target)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Grubun üyeliğini değiştirme yetkisi yok ya da korumalı grup"
//	@Failure		404		{object}	openapi.Problem	"Grup yok ya da TEAM_INVITATIONS kapalı"
//	@Failure		409		{object}	openapi.Problem	"Ekipte 50 bekleyen davet var (invitation_team_full) ya da grup ağacı uyuşmuyor (group_tree_mismatch)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429		{object}	openapi.Problem	"Davet sınırı doldu (invitation_rate)"
//	@Failure		503		{object}	openapi.Problem	"Grup koruması doğrulanamadı (protection_unverified)"
//	@Router			/groups/{groupId}/invitations [post]
func (h *TeamInvitationsHandler) Create(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return teamInvitationError(c, err)
	}
	var body teamInvitationBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	out, err := h.svc.Create(c.Context(), p, c.Params("groupId"), body.Email)
	if err != nil {
		return teamInvitationError(c, err)
	}
	return c.Status(fiber.StatusAccepted).JSON(out)
}

// List answers GET /v1/groups/{groupId}/invitations.
//
//	@Summary		Ekibin davetlerini listele
//	@Description	Bekleyen davetler ve son 90 günde bitenler, yeniden eskiye. Adres maskelidir (a***@example.com) ve davet bitince hiç gelmez. Yetki davet etmeyle aynıdır.
//	@ID				listTeamInvitations
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path		string	true	"Ekibin grup kimliği"
//	@Success		200		{array}		teaminvite.Item
//	@Failure		400		{object}	openapi.Problem	"Grup bir ekip değil (invitation_target)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Grubun üyeliğini değiştirme yetkisi yok ya da korumalı grup"
//	@Failure		404		{object}	openapi.Problem	"Grup yok ya da TEAM_INVITATIONS kapalı"
//	@Failure		409		{object}	openapi.Problem	"Grup ağacı uyuşmuyor (group_tree_mismatch)"
//	@Failure		503		{object}	openapi.Problem	"Grup koruması doğrulanamadı (protection_unverified)"
//	@Router			/groups/{groupId}/invitations [get]
func (h *TeamInvitationsHandler) List(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return teamInvitationError(c, err)
	}
	items, err := h.svc.List(c.Context(), p, c.Params("groupId"))
	if err != nil {
		return teamInvitationError(c, err)
	}
	return c.JSON(items)
}

// Resend answers POST /v1/invitations/{id}/resend.
//
//	@Summary		Davet postasını yeniden gönder
//	@Description	Bekleyen davetin postasını yeniden sıraya koyar: son postadan en az 24 saat sonra, toplam en çok iki kez; önceki posta hâlâ sıradaysa da 429. Davetin süresi yenilenmez. Eski postaların ret bağlantıları da çalışmaya devam eder. Yetki: ekibin üyeliğini şu an değiştirebilen.
//	@ID				resendTeamInvitation
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Davet kimliği"	format(uuid)
//	@Success		202	{object}	teaminvite.Receipt
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id, param) ya da grup artık bir ekip değil ya da korumalı (invitation_target)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Grubun üyeliğini değiştirme yetkisi yok ya da korumalı grup"
//	@Failure		404	{object}	openapi.Problem	"Davet ya da grup yok, ya da TEAM_INVITATIONS kapalı"
//	@Failure		409	{object}	openapi.Problem	"Davet bitmiş (invitation_closed) ya da grup ağacı uyuşmuyor (group_tree_mismatch)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"Yeniden gönderme sınırı doldu (invitation_rate)"
//	@Failure		503	{object}	openapi.Problem	"Grup koruması doğrulanamadı (protection_unverified)"
//	@Router			/invitations/{id}/resend [post]
func (h *TeamInvitationsHandler) Resend(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return teamInvitationError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	out, err := h.svc.Resend(c.Context(), p, id)
	if err != nil {
		return teamInvitationError(c, err)
	}
	return c.Status(fiber.StatusAccepted).JSON(out)
}

// Revoke answers DELETE /v1/invitations/{id}.
//
//	@Summary		Daveti geri çek
//	@Description	Bekleyen daveti bitirir ve adresi siler. Zaten geri çekilmiş davette bir şey değişmez. Yetki: davet eden ya da ekibin üyeliğini değiştirebilen.
//	@ID				revokeTeamInvitation
//	@Tags			Gruplar
//	@Security		keycloak
//	@Param			id	path	string	true	"Davet kimliği"	format(uuid)
//	@Success		204	"Geri çekildi"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id, param) ya da grup artık bir ekip değil (invitation_target)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Daveti geri çekme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Davet yok ya da TEAM_INVITATIONS kapalı"
//	@Failure		409	{object}	openapi.Problem	"Davet başka türlü bitmiş (invitation_closed) ya da grup ağacı uyuşmuyor (group_tree_mismatch)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Grup koruması doğrulanamadı (protection_unverified)"
//	@Router			/invitations/{id} [delete]
func (h *TeamInvitationsHandler) Revoke(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return teamInvitationError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	if err := h.svc.Revoke(c.Context(), p, id); err != nil {
		return teamInvitationError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func teamInvitationError(c fiber.Ctx, err error) error {
	var refused *teaminvite.RefusalError
	switch {
	case errors.As(err, &refused):
		title := "Bad Request"
		switch refused.Status {
		case fiber.StatusConflict:
			title = "Conflict"
		case fiber.StatusTooManyRequests:
			title = "Too Many Requests"
		}
		return problemCode(c, refused.Status, title, refused.Code)
	case errors.Is(err, teaminvite.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	}
	return identityError(c, err)
}
