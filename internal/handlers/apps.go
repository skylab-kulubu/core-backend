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
//	@Description	Katalogdaki her uygulamayı rolleri, önerilen rolleri, atama gerekip gerekmediği ve rollerinin doğrudan verildiği grup ve kişi sayısıyla döner; yapılandırmayla yönetilen atamalar da sayılır.
//	@Description
//	@Description	Yetki: groups:manage ya da global:read rolü; ADMIN, YK ya da DK grubu. Servis hesabı çağıramaz.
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
//	@Description	Uygulama rollerinin doğrudan verildiği grupları (yola göre) ve kişileri (ada göre) döner. area değeri code olan atama yapılandırmayla yönetilir ve bu uçlarla kaldırılamaz; reason nedenini verir. assignedBy ve assignedAt yalnız audit:read rolü taşıyana dolu gelir (auditVisible).
//	@Description
//	@Description	Yetki: groups:manage ya da global:read rolü; ADMIN, YK ya da DK grubu. Servis hesabı çağıramaz.
//	@ID				listAppAssignments
//	@Tags			Uygulamalar
//	@Security		keycloak
//	@Produce		json
//	@Param			clientId	path	string	true	"Uygulamanın Keycloak istemci kimliği (ör. forms)"
//	@Param			type	query	string	false	"Yalnız bu türden hedefler"	Enums(group,user)
//	@Param			role	query	string	false	"Yalnız bu rol; uygulamanın rollerinden biri"
//	@Success		200	{object}	identity.AppAssignments
//	@Failure		400	{object}	openapi.Problem	"type ya da role geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Atamaları okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Uygulama yok ya da özellik bu ortamda kapalı"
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
//	@Description	Uygulamanın bir rolünü bir ekibe, alt ekibe, bunların lider grubuna ya da bir kişiye doğrudan verir. Yeni atama 201 döner; hedef rolü zaten doğrudan taşıyorsa değişiklik olmaz, 200 ile aynı satır döner. ADMIN, YK, DK grupları, /ROLLER, servis hesabı, etkin olmayan kişi ve uygun olmayan gruplar hedef olamaz; Keycloak yönetim rolünü taşıyan rol verilmez.
//	@Description
//	@Description	Yetki: groups:manage rolü, ADMIN ya da YK grubu. Servis hesabı çağıramaz.
//	@ID				assignAppRole
//	@Tags			Uygulamalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			clientId	path	string	true	"Uygulamanın Keycloak istemci kimliği (ör. forms)"
//	@Param			body	body	identity.AppAssignmentInput	true	"Hedef ve rol"
//	@Success		200	{object}	identity.AppAssignment	"Hedef rolü zaten taşıyordu"
//	@Success		201	{object}	identity.AppAssignment	"Rol verildi"
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı ya da type, id, role geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"groups:manage rolü yok ya da Keycloak yönetim rolü (keycloak_admin_role)"
//	@Failure		404	{object}	openapi.Problem	"Uygulama, grup ya da kişi yok"
//	@Failure		409	{object}	openapi.Problem	"Rol bu hedefe verilemez (role_placement; reason alanı nedeni verir)"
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
//	@Description	Hedefin doğrudan taşıdığı uygulama rolünü kaldırır; gövde atamadakiyle aynıdır. Yapılandırmayla yönetilen hedeflerden (ADMIN, YK, DK grupları, /ROLLER, servis hesabı) rol bu uçla alınmaz.
//	@Description
//	@Description	Yetki: groups:manage rolü, ADMIN ya da YK grubu. Servis hesabı çağıramaz.
//	@ID				unassignAppRole
//	@Tags			Uygulamalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			clientId	path	string	true	"Uygulamanın Keycloak istemci kimliği (ör. forms)"
//	@Param			body	body	identity.AppAssignmentInput	true	"Hedef ve rol"
//	@Success		204	"Rol kaldırıldı"
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı ya da type, id, role geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"groups:manage rolü yok"
//	@Failure		404	{object}	openapi.Problem	"Uygulama, grup ya da kişi yok, ya da hedef rolü doğrudan taşımıyor (not_assigned)"
//	@Failure		409	{object}	openapi.Problem	"Rol bu hedeften bu uçla alınamaz (role_placement; reason alanı nedeni verir)"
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
//	@Description	Uygulamanın ekip denetim kaydındaki son 100 satırı (atama, geri alma, reddedilen istekler) en yeniden eskiye döner.
//	@Description
//	@Description	Yetki: atamaları okuma yetkisi (groups:manage ya da global:read rolü; ADMIN, YK ya da DK grubu) ve audit:read rolü. Servis hesabı çağıramaz.
//	@ID				listAppAudit
//	@Tags			Uygulamalar
//	@Security		keycloak
//	@Produce		json
//	@Param			clientId	path	string	true	"Uygulamanın Keycloak istemci kimliği (ör. forms)"
//	@Success		200	{array}	identity.AppAuditEntry
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Atamaları okuma yetkisi ya da audit:read rolü yok"
//	@Failure		404	{object}	openapi.Problem	"Uygulama yok ya da özellik bu ortamda kapalı"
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
//	@Description	type=group: yolu, kodu ya da Türkçe adı q'yu içeren ve uygulama rolü verilebilen grupları yola göre sıralı, en çok 20 tane döner. type=user: q en az 3 harf; ada göre en çok 10 kişi, e-posta q'nun kendisi değilse maskeli. Her hedefte uygulamanın o hedefe doğrudan verilmiş rolleri yer alır.
//	@Description
//	@Description	Yetki: groups:manage rolü, ADMIN ya da YK grubu. Servis hesabı çağıramaz.
//	@ID				searchAppTargets
//	@Tags			Uygulamalar
//	@Security		keycloak
//	@Produce		json
//	@Param			clientId	path	string	true	"Uygulamanın Keycloak istemci kimliği (ör. forms)"
//	@Param			type	query	string	true	"Hedef türü"	Enums(group,user)
//	@Param			q	query	string	false	"Aranan metin; kişide en az 3 harf"
//	@Success		200	{array}	identity.AppTarget
//	@Failure		400	{object}	openapi.Problem	"type geçersiz ya da kişi aramasında q 3 harften kısa"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"groups:manage rolü yok"
//	@Failure		404	{object}	openapi.Problem	"Uygulama yok ya da özellik bu ortamda kapalı"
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
