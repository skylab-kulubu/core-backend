package handlers

import (
	"errors"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// AppsHandler answers the app assignment routes (docs/app-assignments.md):
// the panel's Uygulamalar page, Entra's Enterprise apps → "Users and
// groups". They are mounted only with APP_ASSIGNMENTS=on.
type AppsHandler struct {
	svc identity.Service
}

func NewAppsHandler(svc identity.Service) *AppsHandler {
	return &AppsHandler{svc: svc}
}

// notAssignedCode answers a removal of an app role the target does not
// hold directly.
const notAssignedCode = "not_assigned"

func appsError(c fiber.Ctx, err error) error {
	if errors.Is(err, identity.ErrAppNotAssigned) {
		return problemCode(c, fiber.StatusNotFound, "Not Found", notAssignedCode)
	}
	return identityError(c, err)
}

// List answers GET /v1/apps.
//
//	@Summary		Uygulamaları listele
//	@Description	Uygulama kataloğundaki her uygulama: rolleri, önerilen rolleri, atama gerekip gerekmediği ve rollerinin doğrudan verildiği grup ve kişi sayısı (kodun yönettikleri dahil). Yanıt önbelleğe alınmaz. Yetki: groups:manage ya da Privileged okuyucu (global:read). Rota yalnız APP_ASSIGNMENTS açıkken var (kapalıyken 404). Yalnız kişiler çağırır; servis hesabı 403.
//	@ID				listApps
//	@Tags			Uygulamalar
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}	identity.AppSummary
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Atamaları okuma yetkisi yok"
//	@Router			/apps [get]
func (h *AppsHandler) List(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	apps, err := h.svc.Apps(c.Context(), p)
	if err != nil {
		return appsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(apps)
}

// Assignments answers GET /v1/apps/:clientId/assignments?type=&role=.
//
//	@Summary		Uygulama atamalarını listele
//	@Description	Uygulama rollerinin doğrudan verildiği gruplar (yola göre) ve kişiler (ada göre). area code olan atamayı kod (Keycloak uzlaştırıcısı) yönetir, panel kaldıramaz; reason nedenini söyler. assignedBy ve assignedAt yalnız audit:read taşıyana dolu döner (auditVisible). Yanıt önbelleğe alınmaz. Yetki: groups:manage ya da Privileged okuyucu (global:read). Rota yalnız APP_ASSIGNMENTS açıkken var (kapalıyken 404). Yalnız kişiler çağırır; servis hesabı 403.
//	@ID				listAppAssignments
//	@Tags			Uygulamalar
//	@Security		keycloak
//	@Produce		json
//	@Param			clientId	path	string	true	"Uygulamanın Keycloak client'ı (ör. forms)"
//	@Param			type	query	string	false	"Yalnız bu türden hedefler"	Enums(group,user)
//	@Param			role	query	string	false	"Yalnız bu rol; uygulamanın rollerinden biri"
//	@Success		200	{object}	identity.AppAssignments
//	@Failure		400	{object}	openapi.Problem	"type ya da role geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Atamaları okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Uygulama yok ya da APP_ASSIGNMENTS kapalı"
//	@Router			/apps/{clientId}/assignments [get]
func (h *AppsHandler) Assignments(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	out, err := h.svc.AppAssignments(c.Context(), p, c.Params("clientId"), identity.AppAssignmentFilter{
		Type: c.Query("type"), Role: c.Query("role"),
	})
	if err != nil {
		return appsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(out)
}

// Assign answers POST /v1/apps/:clientId/assignments {type, id, role,
// note?}: 201 with the row, 200 with it when the target held the role
// already (nothing changed, no audit row).
//
//	@Summary		Uygulama rolü ata
//	@Description	Uygulamanın bir rolünü bir ekibe, alt ekibe, bunların Lider grubuna ya da bir kişiye doğrudan verir. Yeni atama 201; hedef rolü zaten doğrudan taşıyorsa değişiklik yok, 200 ve aynı satır. Uygulamanın olmayan rolü, Privileged kök, /ROLLER, servis hesabı, etkin olmayan kişi ve uygun olmayan grup 409 role_placement (reason alanında neden); Keycloak yönetim rolünü taşıyan rol 403 keycloak_admin_role. Her değişiklik ve reddedilen her istek Ekip denetim kaydına yazılır; kayıt açılamazsa değişiklik yapılmaz (503 audit_unavailable). Yetki: groups:manage (Privileged okuyucu ve global:read değiştiremez). Rota yalnız APP_ASSIGNMENTS açıkken var (kapalıyken 404). Yalnız kişiler çağırır; servis hesabı 403.
//	@ID				assignAppRole
//	@Tags			Uygulamalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			clientId	path	string	true	"Uygulamanın Keycloak client'ı (ör. forms)"
//	@Param			body	body	identity.AppAssignmentInput	true	"Hedef ve rol"
//	@Success		200	{object}	identity.AppAssignment	"Hedef rolü zaten taşıyordu"
//	@Success		201	{object}	identity.AppAssignment	"Rol verildi"
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı ya da type, id, role geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"groups:manage yok ya da Keycloak yönetim rolü (keycloak_admin_role)"
//	@Failure		404	{object}	openapi.Problem	"Uygulama, grup ya da kişi yok"
//	@Failure		409	{object}	openapi.Problem	"Rol bu hedefe verilemez (role_placement)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/apps/{clientId}/assignments [post]
func (h *AppsHandler) Assign(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var in identity.AppAssignmentInput
	if err := c.Bind().Body(&in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	row, created, err := h.svc.AssignApp(auditContext(c, p), p, c.Params("clientId"), in)
	if err != nil {
		return appsError(c, err)
	}
	if created {
		c.Status(fiber.StatusCreated)
	}
	return c.JSON(row)
}

// Unassign answers DELETE /v1/apps/:clientId/assignments with the same body
// as Assign: 204, or 404 not_assigned when the target does not hold the role
// directly.
//
//	@Summary		Uygulama rolünü geri al
//	@Description	Hedefin doğrudan taşıdığı uygulama rolünü kaldırır; gövde atamadakiyle aynı. Hedef rolü doğrudan taşımıyorsa 404 not_assigned. Kodun yönettiği hedef (Privileged kök, /ROLLER, servis hesabı) 409 role_placement. Her değişiklik ve reddedilen her istek Ekip denetim kaydına yazılır; kayıt açılamazsa değişiklik yapılmaz (503 audit_unavailable). Yetki: groups:manage (Privileged okuyucu ve global:read değiştiremez). Rota yalnız APP_ASSIGNMENTS açıkken var (kapalıyken 404). Yalnız kişiler çağırır; servis hesabı 403.
//	@ID				unassignAppRole
//	@Tags			Uygulamalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			clientId	path	string	true	"Uygulamanın Keycloak client'ı (ör. forms)"
//	@Param			body	body	identity.AppAssignmentInput	true	"Hedef ve rol"
//	@Success		204	"Rol kaldırıldı"
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı ya da type, id, role geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"groups:manage yok"
//	@Failure		404	{object}	openapi.Problem	"Uygulama, grup ya da kişi yok, ya da hedef rolü doğrudan taşımıyor (not_assigned)"
//	@Failure		409	{object}	openapi.Problem	"Rol bu hedeften panelde alınamaz (role_placement)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/apps/{clientId}/assignments [delete]
func (h *AppsHandler) Unassign(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var in identity.AppAssignmentInput
	if err := c.Bind().Body(&in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	if err := h.svc.UnassignApp(auditContext(c, p), p, c.Params("clientId"), in); err != nil {
		return appsError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// Audit answers GET /v1/apps/:clientId/audit: the app's last hundred rows of
// the Team audit record.
//
//	@Summary		Uygulamanın denetim kaydını getir
//	@Description	Uygulamanın Ekip denetim kaydındaki son yüz satırı (atama, geri alma, reddedilen istekler), en yeni önce. Yanıt önbelleğe alınmaz. Yetki: atamaları okuma (groups:manage ya da Privileged okuyucu, global:read) ve audit:read. Rota yalnız APP_ASSIGNMENTS açıkken var (kapalıyken 404). Yalnız kişiler çağırır; servis hesabı 403.
//	@ID				listAppAudit
//	@Tags			Uygulamalar
//	@Security		keycloak
//	@Produce		json
//	@Param			clientId	path	string	true	"Uygulamanın Keycloak client'ı (ör. forms)"
//	@Success		200	{array}	identity.AppAuditEntry
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Atamaları okuma yetkisi ya da audit:read yok"
//	@Failure		404	{object}	openapi.Problem	"Uygulama yok ya da APP_ASSIGNMENTS kapalı"
//	@Router			/apps/{clientId}/audit [get]
func (h *AppsHandler) Audit(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	rows, err := h.svc.AppAudit(c.Context(), p, c.Params("clientId"))
	if err != nil {
		return appsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(rows)
}

// Targets answers GET /v1/apps/:clientId/targets?type=group|user&q=.
//
//	@Summary		Atama hedeflerini ara
//	@Description	type=group: yolu, kodu ya da Türkçe adı q'yu içeren ve uygulama rolü verilebilen gruplar, yola göre, en çok 20. type=user: q en az 3 harf; adına göre en çok 10 kişi, e-posta q'nun kendisi değilse maskeli. Her hedefte uygulamanın onda doğrudan duran rolleri. Yanıt önbelleğe alınmaz. Yetki: groups:manage (Privileged okuyucu ve global:read değiştiremez). Rota yalnız APP_ASSIGNMENTS açıkken var (kapalıyken 404). Yalnız kişiler çağırır; servis hesabı 403.
//	@ID				searchAppTargets
//	@Tags			Uygulamalar
//	@Security		keycloak
//	@Produce		json
//	@Param			clientId	path	string	true	"Uygulamanın Keycloak client'ı (ör. forms)"
//	@Param			type	query	string	true	"Hedef türü"	Enums(group,user)
//	@Param			q	query	string	false	"Aranan metin; kişide en az 3 harf"
//	@Success		200	{array}	identity.AppTarget
//	@Failure		400	{object}	openapi.Problem	"type geçersiz ya da kişi aramasında q 3 harften kısa"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"groups:manage yok"
//	@Failure		404	{object}	openapi.Problem	"Uygulama yok ya da APP_ASSIGNMENTS kapalı"
//	@Router			/apps/{clientId}/targets [get]
func (h *AppsHandler) Targets(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	targets, err := h.svc.AppTargets(c.Context(), p, c.Params("clientId"), c.Query("type"), c.Query("q"))
	if err != nil {
		return appsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(targets)
}
