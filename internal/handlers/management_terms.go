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
//	@Summary		Yönetim üyeliklerinin görev sürelerini listele
//	@Description	Yönetim gruplarındaki açık görev sürelerini bitiş tarihine, sonra grup yoluna göre sıralı döner. Silinmiş ya da silinmekte olan kişinin adı boş gelir. Özellik bu ortamda kapalıysa bu uçlar 404 döner.
//	@Description
//	@Description	Yetki: groups:manage ya da global:read rolü, ADMIN, YK ya da DK grubu bütün görev sürelerini görür; başkası yalnız üyeliğini değiştirebildiği grupların görev sürelerini görür.
//	@ID				listManagementMemberships
//	@Tags			Yönetim üyelikleri
//	@Security		keycloak
//	@Produce		json
//	@Param			season	query		string	false	"Dönem kimliği"	format(uuid)
//	@Param			role	query		string	false	"Grup türü: board YK, audit DK, privileged ADMIN, team-leaders ekip liderleri"	Enums(board,audit,privileged,team-leaders)
//	@Param			status	query		string	false	"Görev süresinin durumu: active, expiring (14 gün içinde bitiyor), expired (bitişi geçti)"	Enums(active,expiring,expired)
//	@Success		200		{array}		membershipterm.Item
//	@Failure		400		{object}	openapi.Problem	"season, role ya da status geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404		{object}	openapi.Problem	"Özellik bu ortamda kapalı"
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
			return problem(c, fiber.StatusBadRequest, "Bad Request")
		}
		f.SeasonID = &id
	}
	if f.Role = strings.TrimSpace(c.Query("role")); f.Role != "" && !membershipterm.ValidRole(f.Role) {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	if f.Status = membershipterm.Status(strings.TrimSpace(c.Query("status"))); f.Status != "" && !membershipterm.ValidStatus(f.Status) {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	items, err := h.svc.List(c.Context(), p, f)
	if err != nil {
		return termError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(items)
}

type extendTermBody struct {
	// The new end day, YYYY-MM-DD: the term ends at the end of that day,
	// Istanbul time.
	EndsAt string `json:"endsAt" example:"2027-09-30"`
} //	@name	ManagementTermExtendRequest

// Extend answers POST /v1/management-memberships/{termId}/extend.
//
//	@Summary		Görev süresini uzat
//	@Description	Açık görev süresinin bitişini endsAt gününün sonuna (İstanbul saatiyle) taşır; süresi doldu işareti ve önceki uyarılar silinir, yeni bitiş için yeniden uyarı gider. endsAt bugünden sonra ve en geç bir sonraki dönemin sonunda (dönem tanımlı değilse bir yıl sonra) olmalıdır. Kişi kendi görev süresini uzatamaz.
//	@Description
//	@Description	Yetki: grubun üyeliğini değiştirebilen kişi: groups:manage rolü, ADMIN ya da YK grubu; liderlere yetki devri açıksa ekibi yöneten lider de.
//	@ID				extendManagementMembership
//	@Tags			Yönetim üyelikleri
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			termId	path		string						true	"Görev süresi kimliği"	format(uuid)
//	@Param			body	body		ManagementTermExtendRequest	true	"Yeni bitiş günü"
//	@Success		200		{object}	membershipterm.Item
//	@Failure		400		{object}	openapi.Problem	"Kimlik, gövde ya da gün geçersiz, ya da bitiş geçmişte"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Grubun üyeliğini değiştirme yetkisi yok ya da kendi görev süresi (self_extension)"
//	@Failure		404		{object}	openapi.Problem	"Görev süresi yok, kapanmış ya da grup yok"
//	@Failure		409		{object}	openapi.Problem	"Grup ağacı uyuşmuyor (group_tree_mismatch)"
//	@Failure		422		{object}	openapi.Problem	"Bitiş izin verilenden sonra (term_too_long)"
//	@Failure		429		{object}	openapi.Problem	"Lider yazma sınırı aşıldı (rate_limited; Retry-After)"
//	@Failure		503		{object}	openapi.Problem	"Değişikliğin denetim kaydı açılamadı (audit_unavailable) ya da grup koruması doğrulanamadı (protection_unverified; Retry-After)"
//	@Router			/management-memberships/{termId}/extend [post]
func (h *ManagementTermsHandler) Extend(c fiber.Ctx) error {
	p, id, err := termRequest(c)
	if err != nil {
		return err
	}
	var body extendTermBody
	if err := c.Bind().Body(&body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	endsAt, err := membershipterm.ParseDay(body.EndsAt)
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	item, err := h.svc.Extend(auditContext(c, p), p, id, endsAt)
	if err != nil {
		return termError(c, err)
	}
	return c.JSON(item)
}

type handoverTermBody struct {
	UserID uuid.UUID `json:"userId"`
	// immediate removes the current holder from the Group now; at_term_end
	// keeps them until their own term ends.
	Mode string `json:"mode"`
	// The successor's end day, YYYY-MM-DD. Left out, the term ends at the
	// end of the current season.
	EndsAt string `json:"endsAt"`
	// Confirms the warning about adding someone without a linked YTÜ
	// account to a Group under ADMIN, YK or DK.
	UnverifiedAck bool `json:"unverifiedAck"`
} //	@name	ManagementTermHandoverRequest

// Handover answers POST /v1/management-memberships/{termId}/handover with
// the successor's term.
//
//	@Summary		Görev süresini devret
//	@Description	userId'deki kişiyi görev süresinin grubuna üye olarak ekler ve ona bir görev süresi açar; yanıt yeni sahibin görev süresidir. mode immediate görev süresinin şimdiki sahibini hemen gruptan çıkarır, at_term_end onu kendi görev süresinin sonuna kadar bırakır; endsAt verilmezse yeni görev süresi etkin dönemin sonunda biter. YTÜ hesabı bağlı olmayan birini ADMIN, YK ya da DK altındaki bir gruba eklerken uyarı unverifiedAck ile onaylanır; kişi görev süresini kendine devredemez.
//	@Description
//	@Description	Yetki: grubun üyeliğini değiştirebilen kişi: groups:manage rolü, ADMIN ya da YK grubu; liderlere yetki devri açıksa ekibi yöneten lider de.
//	@ID				handOverManagementMembership
//	@Tags			Yönetim üyelikleri
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			termId	path		string							true	"Görev süresi kimliği"	format(uuid)
//	@Param			body	body		ManagementTermHandoverRequest	true	"Yeni sahip ve devir biçimi"
//	@Success		200		{object}	membershipterm.Item
//	@Failure		400		{object}	openapi.Problem	"Kimlik, gövde, userId, mode ya da gün geçersiz, ya da bitiş geçmişte"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Grubun üyeliğini değiştirme yetkisi yok, korunan grup ya da kendine devir (self_extension)"
//	@Failure		404		{object}	openapi.Problem	"Görev süresi yok, kapanmış, ya da grup ya da kişi yok"
//	@Failure		409		{object}	openapi.Problem	"Üye eklenemedi: grup sınırı (group_limit), grup ağacı uyuşmuyor (group_tree_mismatch) ya da kişinin hesabı etkin değil"
//	@Failure		422		{object}	openapi.Problem	"Bitiş izin verilenden sonra (term_too_long)"
//	@Failure		429		{object}	openapi.Problem	"Lider yazma sınırı aşıldı (rate_limited; Retry-After)"
//	@Failure		503		{object}	openapi.Problem	"Değişikliğin denetim kaydı açılamadı (audit_unavailable) ya da grup koruması doğrulanamadı (protection_unverified; Retry-After)"
//	@Router			/management-memberships/{termId}/handover [post]
func (h *ManagementTermsHandler) Handover(c fiber.Ctx) error {
	p, id, err := termRequest(c)
	if err != nil {
		return err
	}
	var body handoverTermBody
	if err := c.Bind().Body(&body); err != nil || body.UserID == uuid.Nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	in := membershipterm.HandoverInput{UserID: body.UserID, Mode: membershipterm.HandoverMode(body.Mode)}
	if strings.TrimSpace(body.EndsAt) != "" {
		endsAt, err := membershipterm.ParseDay(body.EndsAt)
		if err != nil {
			return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Süresi dolmuş görev süresinin sahibini gruptan çıkarır ve görev süresini kapatır. Görev süresi dolmamışsa çalışmaz; o durumda gruptan üye çıkarma ucu kullanılır.
//	@Description
//	@Description	Yetki: grubun üyeliğini değiştirebilen kişi: groups:manage rolü, ADMIN ya da YK grubu; liderlere yetki devri açıksa ekibi yöneten lider de.
//	@ID				removeManagementMembership
//	@Tags			Yönetim üyelikleri
//	@Security		keycloak
//	@Param			termId	path	string	true	"Görev süresi kimliği"	format(uuid)
//	@Success		204		"Çıkarıldı"
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Grubun üyeliğini değiştirme yetkisi yok ya da korunan grup"
//	@Failure		404		{object}	openapi.Problem	"Görev süresi yok, kapanmış ya da kişi grupta değil"
//	@Failure		409		{object}	openapi.Problem	"Görev süresi dolmamış (term_not_expired) ya da grup ağacı uyuşmuyor (group_tree_mismatch)"
//	@Failure		429		{object}	openapi.Problem	"Lider yazma sınırı aşıldı (rate_limited; Retry-After)"
//	@Failure		503		{object}	openapi.Problem	"Değişikliğin denetim kaydı açılamadı (audit_unavailable) ya da grup koruması doğrulanamadı (protection_unverified; Retry-After)"
//	@Router			/management-memberships/{termId} [delete]
func (h *ManagementTermsHandler) Remove(c fiber.Ctx) error {
	p, id, err := termRequest(c)
	if err != nil {
		return err
	}
	if err := h.svc.Remove(auditContext(c, p), p, id); err != nil {
		return termError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// termRequest is the caller and the route's term id; a written error
// answer otherwise.
func termRequest(c fiber.Ctx) (authz.Principal, uuid.UUID, error) {
	p, err := caller(c)
	if err != nil {
		return p, uuid.Nil, identityError(c, err)
	}
	id, err := uuid.Parse(c.Params("termId"))
	if err != nil {
		return p, uuid.Nil, problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	return p, id, nil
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
	case errors.Is(err, membershipterm.ErrInvalid):
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	return identityError(c, err)
}
