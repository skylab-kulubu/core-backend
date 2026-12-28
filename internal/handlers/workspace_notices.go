package handlers

import (
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// workspaceTeamNoticeBody describes workspace.NoticeInput.
type workspaceTeamNoticeBody struct {
	// Body Ekibin göreceği kısa metin (1–1 000 karakter, Markdown). Sağlık bilgisi yazma.
	Body *string `json:"body"`
	// PinnedUntil Notun üstte kalacağı an; ileride, en çok bir yıl sonra. null sabitlemeyi kaldırır.
	PinnedUntil *time.Time `json:"pinnedUntil"`
	Scope       *[]string  `json:"scope"`
	// Archived Yalnız PATCH: true arşivler, false arşivden çıkarır.
	Archived *bool `json:"archived"`
} //	@name	WorkspaceTeamNoticeBody

// noticeRoute is recordRoute with a code on its 404.
func noticeRoute(c fiber.Ctx) (p authz.Principal, id uuid.UUID, known bool, err error) {
	if p, err = workspaceCaller(c); err != nil {
		return p, uuid.Nil, false, err
	}
	id, err = uuid.Parse(c.Params("noticeId"))
	return p, id, err == nil, nil
}

// ListNotices answers GET …/notices.
//
//	@Summary		Ekip notlarını listele
//	@Description	Çağıranın okuduğu ekip notları, en çok 100: önce sabitlenenler (pinned; pinnedUntil sabitlemenin sonu), sonra yeniden eskiye. body Markdown metnidir; HTML ayıklanmaz, istemci onu Markdown olarak ayıklayıp gösterir. author yazan (hesabı silinen ya da silinmekte olan kişide null: Silinmiş kullanıcı), scope notun alt ekipleri (boş bütün ekip), can.edit değiştirebilir mi. Not yalnız çalışma alanında görünür, onay beklemez. archived=true yalnız arşivdekiler, son arşivlenen önce (yalnız onları yönetene ve Privileged okuyucuya). Yetki: çalışma alanını okuyan kişi; her not kendi kapsamını okuyana. Öteki kişiler ve servis hesabı 403 workspace_forbidden. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404 workspace_not_found. Rota TEAM_WORKSPACE off iken yok, TEAM_NOTICES off iken 404 workspace_not_found (features.teamNotices false); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				listWorkspaceNotices
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			archived	query	boolean	false	"Yalnız arşivdekiler"
//	@Success		200	{array}	workspace.NoticeView
//	@Failure		400	{object}	openapi.Problem	"Sorgu değeri geçersiz (invalid_query, param)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı (workspace_forbidden)"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da çalışma alanı yok, açık değil, ekip notları kapalı (workspace_not_found; TEAM_WORKSPACE, pilot, TEAM_NOTICES)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/notices [get]
func (h *WorkspaceHandler) ListNotices(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	archived := c.Query("archived")
	if archived != "" && archived != "true" && archived != "false" {
		return badQuery(c, "archived")
	}
	v, err := h.svc.Notices(c.Context(), p, c.Params("groupId"), archived == "true")
	if err != nil {
		return codedWorkspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, v)
}

// CreateNotice answers POST …/notices.
//
//	@Summary		Ekip notu yaz
//	@Description	Kapsamdakilerin çalışma alanında göreceği kısa bir not yazar; onay beklemez, dışarıda görünmez. body zorunlu (1–1 000 karakter, Markdown). Sağlık bilgisi yazma: metin kişinin sağlığını anlatmamalı. pinnedUntil notu o ana dek üstte tutar (ileride, en çok bir yıl sonra; null ya da yok: sabitlenmez). scope ekibin alt ekipleri (en çok 20; boş bütün ekip; geçersiz 400 scope_invalid). Bir ekibin arşivde olmayan en çok 500 notu olur (409 too_many_notices). Yetki: kapsamı yöneten Lider (alt ekip Lideri yalnız kendi alt ekibine) ve Privileged (ADMIN, YK: workspace:manage); üye, Privileged okuyucu (DK), ekipte olmayan ve servis hesabı 403 workspace_forbidden. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404 workspace_not_found. Rota TEAM_WORKSPACE off iken yok, TEAM_NOTICES off iken 404 workspace_not_found (features.teamNotices false); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				createWorkspaceNotice
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			body	body	workspaceTeamNoticeBody	true	"Not"
//	@Success		201	{object}	workspace.NoticeView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı ya da bilinmeyen alan (invalid_body); alan eksik (field_required), geçersiz (field_invalid) ya da uzun (field_too_long, max); kapsam geçersiz (scope_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kapsamı yönetmiyor ya da servis hesabı (workspace_forbidden)"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da çalışma alanı yok, açık değil, ekip notları kapalı (workspace_not_found; TEAM_WORKSPACE, pilot, TEAM_NOTICES)"
//	@Failure		409	{object}	openapi.Problem	"Ekibin 500 notu var (too_many_notices, max)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/notices [post]
func (h *WorkspaceHandler) CreateNotice(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	var in workspace.NoticeInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	v, err := h.svc.CreateNotice(c.Context(), p, c.Params("groupId"), in)
	if err != nil {
		return codedWorkspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, v)
}

// UpdateNotice answers PATCH …/notices/{noticeId}.
//
//	@Summary		Ekip notunu değiştir ya da arşivden çıkar
//	@Description	Gönderilen alanları yazar, gönderilmeyen kalır: body (Sağlık bilgisi yazma), pinnedUntil (null sabitlemeyi kaldırır), scope, archived. Arşivdeki not yalnız archived false ile değişir (409 notice_archived). Yetki: notun kapsamını yöneten Lider ve Privileged (ADMIN, YK: workspace:manage); yeni kapsamı da yönetmeli. Okuyup yönetmeyene 403 workspace_forbidden, okuyamayana 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404 workspace_not_found. Rota TEAM_WORKSPACE off iken yok, TEAM_NOTICES off iken 404 workspace_not_found (features.teamNotices false); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				updateWorkspaceNotice
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			noticeId	path	string	true	"Not kimliği"	format(uuid)
//	@Param			body	body	workspaceTeamNoticeBody	true	"Değişecek alanlar"
//	@Success		200	{object}	workspace.NoticeView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı ya da bilinmeyen alan (invalid_body); alan eksik (field_required), geçersiz (field_invalid) ya da uzun (field_too_long, max); kapsam geçersiz (scope_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Notu yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı (workspace_forbidden)"
//	@Failure		404	{object}	openapi.Problem	"Not yok, kimlik geçersiz ya da çağıran okuyamıyor; çalışma alanı yok, açık değil ya da ekip notları kapalı (workspace_not_found; TEAM_WORKSPACE, pilot, TEAM_NOTICES)"
//	@Failure		409	{object}	openapi.Problem	"Not arşivde (notice_archived) ya da ekibin 500 notu var (too_many_notices, max)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/notices/{noticeId} [patch]
func (h *WorkspaceHandler) UpdateNotice(c fiber.Ctx) error {
	p, id, known, err := noticeRoute(c)
	if err != nil {
		return err
	}
	if !known {
		return codedWorkspaceError(c, workspace.ErrNotFound)
	}
	var in workspace.NoticeInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	v, err := h.svc.UpdateNotice(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return codedWorkspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, v)
}

// ArchiveNotice answers DELETE …/notices/{noticeId}.
//
//	@Summary		Ekip notunu arşivle
//	@Description	Notu listeden kaldırır; silmez, PATCH archived false geri getirir. Arşivlenen not bir yıl sonra silinir. Zaten arşivdeyse de 204. Yetki: notun kapsamını yöneten Lider ve Privileged (ADMIN, YK: workspace:manage); okuyup yönetmeyene 403 workspace_forbidden, okuyamayana 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404 workspace_not_found. Rota TEAM_WORKSPACE off iken yok, TEAM_NOTICES off iken 404 workspace_not_found (features.teamNotices false); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				archiveWorkspaceNotice
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			noticeId	path	string	true	"Not kimliği"	format(uuid)
//	@Success		204	"Yapıldı; gövde yok"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Notu yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı (workspace_forbidden)"
//	@Failure		404	{object}	openapi.Problem	"Not yok, kimlik geçersiz ya da çağıran okuyamıyor; çalışma alanı yok, açık değil ya da ekip notları kapalı (workspace_not_found; TEAM_WORKSPACE, pilot, TEAM_NOTICES)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/notices/{noticeId} [delete]
func (h *WorkspaceHandler) ArchiveNotice(c fiber.Ctx) error {
	p, id, known, err := noticeRoute(c)
	if err != nil {
		return err
	}
	if !known {
		return codedWorkspaceError(c, workspace.ErrNotFound)
	}
	if err := h.svc.ArchiveNotice(c.Context(), p, c.Params("groupId"), id); err != nil {
		return codedWorkspaceError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.SendStatus(fiber.StatusNoContent)
}
