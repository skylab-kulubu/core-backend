package handlers

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/membershipterm"
)

// ManagementTerms are the management membership terms' routes
// (docs/management-membership-terms.md): the panel's handover and extend
// screen (grup-yonetimi 12).
type ManagementTerms interface {
	List(ctx context.Context, p authz.Principal, f membershipterm.Filter) ([]membershipterm.Item, error)
	Extend(ctx context.Context, p authz.Principal, id uuid.UUID, endsAt time.Time) (membershipterm.Item, error)
	Handover(ctx context.Context, p authz.Principal, id uuid.UUID, in membershipterm.HandoverInput) (membershipterm.Item, error)
	Remove(ctx context.Context, p authz.Principal, id uuid.UUID) error
}

// ManagementTermsHandler serves the term routes.
type ManagementTermsHandler struct {
	svc ManagementTerms
}

func NewManagementTermsHandler(svc ManagementTerms) *ManagementTermsHandler {
	return &ManagementTermsHandler{svc: svc}
}

// List answers GET /v1/management-memberships?season=&role=&status=.
//
//	@Summary		Yönetim üyeliği dönemlerini listele
//	@Description	Yönetim gruplarındaki açık üyelik dönemleri, bitişe sonra yola göre. Grupları okuyabilen (groups:manage ya da ADMIN, YK, DK grubu, global:read) hepsini görür; başkası yalnız üyeliğini değiştirebildiği grupların dönemlerini. Silinmiş ya da silinmekte olan kişinin adı boş gelir. Rotalar yalnız MANAGEMENT_TERMS_MODE=apply iken vardır.
//	@ID				listManagementMemberships
//	@Tags			Yönetim üyelikleri
//	@Security		keycloak
//	@Produce		json
//	@Param			season	query		string	false	"Sezon kimliği"	format(uuid)
//	@Param			role	query		string	false	"Grubun kökü: YK (board), DK (audit), öteki Privileged (privileged), ekip Liderleri (team-leaders)"	Enums(board,audit,privileged,team-leaders)
//	@Param			status	query		string	false	"Dönemin durumu"	Enums(active,expiring,expired)
//	@Success		200		{array}		membershipterm.Item
//	@Failure		400		{object}	openapi.Problem	"season, role ya da status geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404		{object}	openapi.Problem	"Dönemler sunulmuyor"
//	@Router			/management-memberships [get]
func (h *ManagementTermsHandler) List(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var f membershipterm.Filter
	if raw := strings.TrimSpace(c.Query("season")); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return badQuery(c, "season")
		}
		f.SeasonID = &id
	}
	if f.Role = strings.TrimSpace(c.Query("role")); f.Role != "" && !membershipterm.ValidRole(f.Role) {
		return badQuery(c, "role")
	}
	if f.Status = membershipterm.Status(strings.TrimSpace(c.Query("status"))); f.Status != "" && !membershipterm.ValidStatus(f.Status) {
		return badQuery(c, "status")
	}
	items, err := h.svc.List(c.Context(), p, f)
	if err != nil {
		return termError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(items)
}

type extendTermBody struct {
	// EndsAt is a day, "2027-09-30": the term ends at its end in
	// Istanbul.
	EndsAt string `json:"endsAt" example:"2027-09-30"`
} //	@name	ManagementTermExtendRequest

// Extend answers POST /v1/management-memberships/{termId}/extend.
//
//	@Summary		Dönemi uzat
//	@Description	Açık dönemin bitişini endsAt gününün sonuna (İstanbul) taşır; süre dolmuş işareti ve uyarılar silinir, yeni bitiş yeniden uyarılır. endsAt bugünden sonra olmalı; en geç bir sonraki sezonun sonu (tanımlı değilse bir yıl sonra), ötesi 422 term_too_long. Kimse kendi dönemini uzatamaz (403 self_extension). Yetki: grubun üyeliğini değiştirebilen: groups:manage (ya da ADMIN, YK grubu); TEAM_DELEGATION açıksa ekibin Lideri de. Privileged okuyucu (DK, global:read) değiştiremez.
//	@ID				extendManagementMembership
//	@Tags			Yönetim üyelikleri
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			termId	path		string						true	"Dönem kimliği"	format(uuid)
//	@Param			body	body		ManagementTermExtendRequest	true	"Yeni bitiş günü"
//	@Success		200		{object}	membershipterm.Item
//	@Failure		400		{object}	openapi.Problem	"Kimlik, gövde ya da gün geçersiz, ya da bitiş geçmişte"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Grubun üyeliğini değiştirme yetkisi yok ya da kendi dönemi (self_extension)"
//	@Failure		404		{object}	openapi.Problem	"Dönem yok, kapanmış ya da grup yok"
//	@Failure		409		{object}	openapi.Problem	"Grup ağacı uyuşmuyor (group_tree_mismatch)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422		{object}	openapi.Problem	"Bitiş izin verilenden sonra (term_too_long)"
//	@Failure		429		{object}	openapi.Problem	"Lider yazma bütçesi aşıldı (rate_limited)"
//	@Failure		503		{object}	openapi.Problem	"Değişikliğin denetim kaydı açılamadı (audit_unavailable) ya da grup koruması doğrulanamadı (protection_unverified)"
//	@Router			/management-memberships/{termId}/extend [post]
func (h *ManagementTermsHandler) Extend(c fiber.Ctx) error {
	p, id, ok, err := termRequest(c)
	if !ok {
		return err
	}
	var body extendTermBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	endsAt, err := membershipterm.ParseDay(body.EndsAt)
	if err != nil {
		return termError(c, err)
	}
	item, err := h.svc.Extend(auditContext(c, p), p, id, endsAt)
	if err != nil {
		return termError(c, err)
	}
	return c.JSON(item)
}

type handoverTermBody struct {
	UserID uuid.UUID `json:"userId"`
	// Mode is "immediate" or "at_term_end".
	Mode   string `json:"mode"`
	EndsAt string `json:"endsAt"`
	// UnverifiedAck confirms the warning of adding someone not YTÜ-linked
	// to a Privileged Group, as the member route's does.
	UnverifiedAck bool `json:"unverifiedAck"`
} //	@name	ManagementTermHandoverRequest

// Handover answers POST /v1/management-memberships/{termId}/handover with
// the successor's term.
//
//	@Summary		Dönemi devret
//	@Description	userId'deki kişiyi dönemin grubuna üye ekleme yoluyla ekler ve ona bir dönem verir; yanıt halefin dönemidir. mode immediate eski sahibi hemen gruptan çıkarır, at_term_end onu kendi döneminin sonuna dek bırakır. endsAt (gün) verilmezse halefin dönemi etkin sezonun sonunda biter. YTÜ bağlı olmayan birini Privileged gruba eklemenin uyarısı unverifiedAck ile onaylanır. Kimse kendine devredemez (403 self_extension). Yetki: grubun üyeliğini değiştirebilen: groups:manage (ya da ADMIN, YK grubu); TEAM_DELEGATION açıksa ekibin Lideri de. Privileged okuyucu (DK, global:read) değiştiremez.
//	@ID				handOverManagementMembership
//	@Tags			Yönetim üyelikleri
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			termId	path		string							true	"Dönem kimliği"	format(uuid)
//	@Param			body	body		ManagementTermHandoverRequest	true	"Halef ve devir biçimi"
//	@Success		200		{object}	membershipterm.Item
//	@Failure		400		{object}	openapi.Problem	"Kimlik, gövde, userId, mode ya da gün geçersiz, ya da bitiş geçmişte"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Grubun üyeliğini değiştirme yetkisi yok, korumalı grup ya da kendine devir (self_extension)"
//	@Failure		404		{object}	openapi.Problem	"Dönem yok, kapanmış, ya da grup ya da kişi yok"
//	@Failure		409		{object}	openapi.Problem	"Üye eklenemedi: grup sınırı (group_limit), grup ağacı uyuşmuyor (group_tree_mismatch) ya da hesap engelli"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422		{object}	openapi.Problem	"Bitiş izin verilenden sonra (term_too_long)"
//	@Failure		429		{object}	openapi.Problem	"Lider yazma bütçesi aşıldı (rate_limited)"
//	@Failure		503		{object}	openapi.Problem	"Değişikliğin denetim kaydı açılamadı (audit_unavailable) ya da grup koruması doğrulanamadı (protection_unverified)"
//	@Router			/management-memberships/{termId}/handover [post]
func (h *ManagementTermsHandler) Handover(c fiber.Ctx) error {
	p, id, ok, err := termRequest(c)
	if !ok {
		return err
	}
	var body handoverTermBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	if body.UserID == uuid.Nil {
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Bad Request", "field_required", fiber.Map{"field": "userId"})
	}
	in := membershipterm.HandoverInput{UserID: body.UserID, Mode: membershipterm.HandoverMode(body.Mode)}
	if strings.TrimSpace(body.EndsAt) != "" {
		endsAt, err := membershipterm.ParseDay(body.EndsAt)
		if err != nil {
			return termError(c, err)
		}
		in.EndsAt = &endsAt
	}
	ctx := identity.WithUnverifiedAck(auditContext(c, p), body.UnverifiedAck)
	item, err := h.svc.Handover(ctx, p, id, in)
	if err != nil {
		return termError(c, err)
	}
	return c.JSON(item)
}

// Remove answers DELETE /v1/management-memberships/{termId}: an expired
// term's holder leaves the Group.
//
//	@Summary		Süresi dolmuş üyeyi gruptan çıkar
//	@Description	Süresi dolmuş dönemin sahibini üye çıkarma yoluyla gruptan çıkarır ve dönemi kapatır. Süresi dolmamış dönem 409 term_not_expired (üye çıkarma rotası kullanılır). Yetki: grubun üyeliğini değiştirebilen: groups:manage (ya da ADMIN, YK grubu); TEAM_DELEGATION açıksa ekibin Lideri de. Privileged okuyucu (DK, global:read) değiştiremez.
//	@ID				removeManagementMembership
//	@Tags			Yönetim üyelikleri
//	@Security		keycloak
//	@Param			termId	path	string	true	"Dönem kimliği"	format(uuid)
//	@Success		204		"Çıkarıldı"
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Grubun üyeliğini değiştirme yetkisi yok ya da korumalı grup"
//	@Failure		404		{object}	openapi.Problem	"Dönem yok, kapanmış ya da kişi grupta değil"
//	@Failure		409		{object}	openapi.Problem	"Dönemin süresi dolmamış (term_not_expired) ya da grup ağacı uyuşmuyor (group_tree_mismatch)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429		{object}	openapi.Problem	"Lider yazma bütçesi aşıldı (rate_limited)"
//	@Failure		503		{object}	openapi.Problem	"Değişikliğin denetim kaydı açılamadı (audit_unavailable) ya da grup koruması doğrulanamadı (protection_unverified)"
//	@Router			/management-memberships/{termId} [delete]
func (h *ManagementTermsHandler) Remove(c fiber.Ctx) error {
	p, id, ok, err := termRequest(c)
	if !ok {
		return err
	}
	if err := h.svc.Remove(auditContext(c, p), p, id); err != nil {
		return termError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// termRequest is the caller and the route's term id. When ok is false the
// refusal is written and the route returns err, which is nil once it is.
func termRequest(c fiber.Ctx) (p authz.Principal, id uuid.UUID, ok bool, err error) {
	if p, err = caller(c); err != nil {
		return p, uuid.Nil, false, identityError(c, err)
	}
	if id, err = uuid.Parse(c.Params("termId")); err != nil {
		return p, uuid.Nil, false, badID(c, "termId")
	}
	return p, id, true, nil
}

func termError(c fiber.Ctx, err error) error {
	var refused *membershipterm.RefusalError
	switch {
	case errors.As(err, &refused):
		title := delegationTitles[refused.Status]
		if title == "" {
			title = "Unprocessable Entity"
		}
		return problemCode(c, refused.Status, title, refused.Code)
	case errors.Is(err, membershipterm.ErrOff), errors.Is(err, membershipterm.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, membershipterm.ErrEndsAtInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "ends_at_invalid")
	case errors.Is(err, membershipterm.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "term_invalid")
	}
	return identityError(c, err)
}
