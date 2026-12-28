package handlers

import (
	"strings"
	"unicode/utf8"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// workspaceModuleBody is POST …/courses/{courseId}/modules' and PATCH
// …/modules/{moduleId}'s body (workspace.ModuleInput), for the document.
type workspaceModuleBody struct {
	Title   *string `json:"title"`
	Summary *string `json:"summary"`
	// StartsOn is a day ("2026-10-05"); null clears it.
	StartsOn   *string                     `json:"startsOn"`
	Completion *workspace.ModuleCompletion `json:"completion"`
	Position   *int                        `json:"position"`
	Archived   *bool                       `json:"archived"`
} //	@name	WorkspaceModuleBody

// workspaceResourceBody is POST …/resources' and PATCH
// …/resources/{resourceId}'s body (workspace.ResourceInput), for the
// document.
type workspaceResourceBody struct {
	// Kind and MediaID are a new resource's only.
	Kind    *workspace.ResourceKind `json:"kind"`
	Title   *string                 `json:"title"`
	URL     *string                 `json:"url"`
	Note    *string                 `json:"note"`
	MediaID *uuid.UUID              `json:"mediaId"`
	Tags    *[]string               `json:"tags"`
	// ModuleID null unlinks the module.
	ModuleID *uuid.UUID `json:"moduleId"`
	Scope    *[]string  `json:"scope"`
	Archived *bool      `json:"archived"`
} //	@name	WorkspaceResourceBody

// recordRoute is the caller and the route's id named param.
func recordRoute(c fiber.Ctx, param string) (authz.Principal, uuid.UUID, error) {
	p, err := workspaceCaller(c)
	if err != nil {
		return p, uuid.Nil, err
	}
	id, err := uuid.Parse(c.Params(param))
	if err != nil {
		return p, uuid.Nil, fiber.ErrNotFound
	}
	return p, id, nil
}

// ListCourses answers GET …/courses.
//
//	@Summary		Kursları listele
//	@Description	Çağıranın okuduğu kurslar, eskisi önce; modules sıralı modüllerdir (position 1'den); her birinde mine çağıranın kendi tamamlaması (completedAt, source: manual, task ya da import; yoksa null), completed kaçını tamamladığıdır. Başkasının ilerlemesi burada görünmez. can: manage, complete. archived=true arşivdeki kurs ve modülleri de (yalnız onları yönetene ve Privileged okuyucuya). Yetki: çalışma alanını okuyan kişi; her kurs kendi kapsamını okuyana. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				listWorkspaceCourses
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			archived	query	boolean	false	"Arşivdekiler de"
//	@Success		200	{array}	workspace.CourseView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/courses [get]
func (h *WorkspaceHandler) ListCourses(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	v, err := h.svc.ListCourses(c.Context(), p, c.Params("groupId"), c.Query("archived") == "true")
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, v)
}

// CreateCourse answers POST …/courses.
//
//	@Summary		Kurs aç
//	@Description	title (1–120) zorunlu; summary Markdown (en çok 5000), scope ekibin alt ekipleri (en çok 20; boş bütün ekip; geçersiz 400 scope_invalid). Bir ekibin en çok 100 kursu olur (409 too_many_courses); arşivdekiler sayılmaz. Yetki: verilen kapsamı yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); okuyamayana 404, okuyup yönetemeyene (Privileged okuyucu DK dahil) 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				createWorkspaceCourse
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			body	body	workspace.CourseInput	true	"Kurs"
//	@Success		201	{object}	workspace.CourseView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı (invalid_body), alan eksik (field_required), geçersiz (field_invalid) ya da uzun (field_too_long, max), kapsam geçersiz (scope_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kapsamı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Ekipte 100 kurs var (too_many_courses, max)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/courses [post]
func (h *WorkspaceHandler) CreateCourse(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	var in workspace.CourseInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	v, err := h.svc.CreateCourse(c.Context(), p, c.Params("groupId"), in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, v)
}

// UpdateCourse answers PATCH …/courses/{courseId}.
//
//	@Summary		Kursu değiştir ya da arşivle
//	@Description	Gönderilen alanları yazar, gönderilmeyen kalır: title, summary, scope, archived (true arşivler, false geri getirir). Arşivdeki kurs yalnız geri getirilerek değişir (409 course_archived). Yanıtta arşivdeki modüller yoktur. Yetki: kursun kapsamını (ve yeni kapsamı) yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); okuyamayana 404, okuyup yönetemeyene (Privileged okuyucu DK dahil) 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				updateWorkspaceCourse
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			courseId	path	string	true	"Kurs kimliği"	format(uuid)
//	@Param			body	body	workspace.CourseInput	true	"Değişecek alanlar"
//	@Success		200	{object}	workspace.CourseView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı (invalid_body), alan eksik (field_required), geçersiz (field_invalid) ya da uzun (field_too_long, max), kapsam geçersiz (scope_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kursu ya da yeni kapsamı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Kurs yok, kimlik geçersiz ya da çağıran okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Kurs arşivde (course_archived) ya da ekipte 100 kurs var (too_many_courses, max)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/courses/{courseId} [patch]
func (h *WorkspaceHandler) UpdateCourse(c fiber.Ctx) error {
	p, id, err := recordRoute(c, "courseId")
	if err != nil {
		return err
	}
	var in workspace.CourseInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	v, err := h.svc.UpdateCourse(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, v)
}

// CreateModule answers POST …/courses/{courseId}/modules.
//
//	@Summary		Kursa modül ekle
//	@Description	Alanlar: title 1–120, summary Markdown (en çok 5000), startsOn planlanan gün (2026-10-05 ya da null; hiçbir şeyi kilitlemez), completion manual (kişi 'Tamamladım' der) ya da task (modüle bağlı görev kabul edilince), position kurstaki yeri (1'den; sondan büyüğü son). title zorunlu; completion verilmezse manual, position verilmezse sona. Bir kursun en çok 100 modülü olur (409 too_many_modules). Yanıt kursun yeni hâlidir. Yetki: kursun kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); okuyamayana 404, okuyup yönetemeyene (Privileged okuyucu DK dahil) 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				createWorkspaceModule
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			courseId	path	string	true	"Kurs kimliği"	format(uuid)
//	@Param			body	body	workspaceModuleBody	true	"Modül"
//	@Success		201	{object}	workspace.CourseView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı (invalid_body), alan eksik (field_required), geçersiz (field_invalid) ya da uzun (field_too_long, max)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kursu yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Kurs yok, kimlik geçersiz ya da çağıran okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Kurs arşivde (course_archived) ya da 100 modülü var (too_many_modules, max)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/courses/{courseId}/modules [post]
func (h *WorkspaceHandler) CreateModule(c fiber.Ctx) error {
	p, id, err := recordRoute(c, "courseId")
	if err != nil {
		return err
	}
	var in workspace.ModuleInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	v, err := h.svc.CreateModule(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, v)
}

// CourseProgress answers GET …/courses/{courseId}/progress.
//
//	@Summary		Kursun ilerleme tablosunu getir
//	@Description	Üye × modül tablosu. modules sütunlardır: kapsamın üyelerinden (Lider grupları hariç) kaçının tamamladığı (completed, total, rate) ve onların dışında tamamlayanların sayısı (others: Liderler, ayrılanlar, hesabı silinenler). people satırlardır: expected kurs beklenen üye, former artık kapsamda olmayan; modules tamamladıkları, modül kimliğine göre (completedAt, source). Arşivdeki modüller yoktur. scope bir alt ekibin kişilerini verir (kurs o alt ekip için değilse ya da grup ekibin değilse 400 scope_invalid). Yetki: Kursu yöneten Lider, Privileged (ADMIN, YK) ve Privileged okuyucu (DK, global:read); alt ekip Lideri yalnız kendi alt ekibini, scope ile; üye 403, kursu okuyamayana 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				getWorkspaceCourseProgress
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			courseId	path	string	true	"Kurs kimliği"	format(uuid)
//	@Param			scope	query	string	false	"Yalnız bu alt ekibin kişileri"	format(uuid)
//	@Success		200	{object}	workspace.CourseProgress
//	@Failure		400	{object}	openapi.Problem	"Sorgu değeri (invalid_query, param) ya da kapsam (scope_invalid) geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kapsamı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Kurs yok, kimlik geçersiz ya da çağıran okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/courses/{courseId}/progress [get]
func (h *WorkspaceHandler) CourseProgress(c fiber.Ctx) error {
	p, id, err := recordRoute(c, "courseId")
	if err != nil {
		return err
	}
	scope := strings.TrimSpace(c.Query("scope"))
	if scope != "" {
		group, err := uuid.Parse(scope)
		if err != nil {
			return badQuery(c, "scope")
		}
		scope = group.String()
	}
	v, err := h.svc.CourseProgress(c.Context(), p, c.Params("groupId"), id, scope)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, v)
}

// UpdateModule answers PATCH …/modules/{moduleId}.
//
//	@Summary		Modülü değiştir, taşı ya da arşivle
//	@Description	Gönderilen alanları yazar, gönderilmeyen kalır. Alanlar: title 1–120, summary Markdown (en çok 5000), startsOn planlanan gün (2026-10-05 ya da null; hiçbir şeyi kilitlemez), completion manual (kişi 'Tamamladım' der) ya da task (modüle bağlı görev kabul edilince), position kurstaki yeri (1'den; sondan büyüğü son). position verilince öteki modüller yeniden sıralanır; archived true arşivler, false geri getirir. completion değişince verilmiş tamamlamalar kalır; task olunca bağlı görevi önceden kabul edilenler de tamamlamış sayılır. Yanıt kursun yeni hâlidir. Yetki: kursun kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); okuyamayana 404, okuyup yönetemeyene (Privileged okuyucu DK dahil) 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				updateWorkspaceModule
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			moduleId	path	string	true	"Modül kimliği"	format(uuid)
//	@Param			body	body	workspaceModuleBody	true	"Değişecek alanlar"
//	@Success		200	{object}	workspace.CourseView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı (invalid_body), alan eksik (field_required), geçersiz (field_invalid) ya da uzun (field_too_long, max)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kursu yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Modül yok, kimlik geçersiz ya da çağıran okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Kurs (course_archived) ya da modül (module_archived) arşivde, ya da kursun 100 modülü var (too_many_modules, max)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/modules/{moduleId} [patch]
func (h *WorkspaceHandler) UpdateModule(c fiber.Ctx) error {
	p, id, err := recordRoute(c, "moduleId")
	if err != nil {
		return err
	}
	var in workspace.ModuleInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	v, err := h.svc.UpdateModule(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, v)
}

// CompleteModule answers PUT …/modules/{moduleId}/progress.
//
//	@Summary		Modülü tamamladım de
//	@Description	Çağıranın kendi tamamlamasını yazar (source manual); gövde yoktur, yinelemek ilk tarihi değiştirmez. Görevle tamamlanan modülde elle işaretlenmez (409 module_by_task). Yetki: yalnız kursun kapsamındaki kişi, yalnız kendisi için; kapsam dışındaki yönetici ve Privileged 403 not_in_scope, okuyamayana 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				completeWorkspaceModule
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			moduleId	path	string	true	"Modül kimliği"	format(uuid)
//	@Success		200	{object}	workspace.ModuleView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kursun kapsamında değil (not_in_scope), çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Modül yok, kimlik geçersiz ya da çağıran okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Modül göreviyle tamamlanır (module_by_task), modül (module_archived) ya da kurs (course_archived) arşivde"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/modules/{moduleId}/progress [put]
func (h *WorkspaceHandler) CompleteModule(c fiber.Ctx) error {
	p, id, err := recordRoute(c, "moduleId")
	if err != nil {
		return err
	}
	v, err := h.svc.CompleteModule(c.Context(), p, c.Params("groupId"), id, true)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, v)
}

// ReopenModule answers DELETE …/modules/{moduleId}/progress.
//
//	@Summary		Tamamladım işaretini geri al
//	@Description	Çağıranın kendi elle verdiği tamamlamayı siler; yoksa da 204. Kabul edilmiş görevin verdiği tamamlama geri alınmaz (409 module_by_task). Yetki: yalnız kursun kapsamındaki kişi, yalnız kendisi için; kapsam dışındaki yönetici ve Privileged 403 not_in_scope, okuyamayana 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				reopenWorkspaceModule
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			moduleId	path	string	true	"Modül kimliği"	format(uuid)
//	@Success		204	"Yapıldı; gövde yok"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kursun kapsamında değil (not_in_scope), çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Modül yok, kimlik geçersiz ya da çağıran okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Modül göreviyle tamamlanır (module_by_task), modül (module_archived) ya da kurs (course_archived) arşivde"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/modules/{moduleId}/progress [delete]
func (h *WorkspaceHandler) ReopenModule(c fiber.Ctx) error {
	p, id, err := recordRoute(c, "moduleId")
	if err != nil {
		return err
	}
	if _, err := h.svc.CompleteModule(c.Context(), p, c.Params("groupId"), id, false); err != nil {
		return workspaceError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.SendStatus(fiber.StatusNoContent)
}

// ListResources answers GET …/resources.
//
//	@Summary		Kaynakları listele
//	@Description	Çağıranın okuduğu bağlantılar, dosyalar ve notlar, yenisi önce. q başlıkta, adreste, notta ve etikette arar (Türkçe harf ve büyük küçük harf ayırmadan, en çok 100 karakter); tag tek etiket, module modül kimliği, kind link, file ya da note, archived=true arşivdekiler de (yalnız onları geri getirebilene ve Privileged okuyucuya: Liderin arşivlediğini ekleyen üye görmez). Listede note null'dır, excerpt notun başıdır (en çok 300 karakter); tamamı GET {resourceId} ile. file: ad, tür, boyut ve tarama durumu (scan: pending, clean, rejected); fileRemoved dosyanın saklama süresi dolduğu için silindiğini söyler. addedBy ekleyen; hesabı silindiyse erased true. can.edit değiştirebilir mi. Yetki: çalışma alanını okuyan kişi; her kaynak kendi kapsamını okuyana. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				listWorkspaceResources
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			q	query	string	false	"Aranan metin"
//	@Param			tag	query	string	false	"Etiket"
//	@Param			module	query	string	false	"Modül kimliği"	format(uuid)
//	@Param			kind	query	string	false	"Tür"	Enums(link, file, note)
//	@Param			archived	query	boolean	false	"Arşivdekiler de"
//	@Success		200	{array}	workspace.ResourceView
//	@Failure		400	{object}	openapi.Problem	"Sorgu değeri geçersiz (invalid_query, param)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/resources [get]
func (h *WorkspaceHandler) ListResources(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	q := workspace.ResourceQuery{
		Text: c.Query("q"), Tag: c.Query("tag"), Kind: workspace.ResourceKind(strings.TrimSpace(c.Query("kind"))), Archived: c.Query("archived") == "true",
	}
	// No text holds a NUL or a broken letter, and PostgreSQL refuses one.
	for _, one := range []struct{ name, text string }{{"q", q.Text}, {"tag", q.Tag}} {
		if !utf8.ValidString(one.text) || strings.ContainsRune(one.text, 0) {
			return badQuery(c, one.name)
		}
	}
	if utf8.RuneCountInString(q.Text) > workspace.MaxResourceQuery {
		return badQuery(c, "q")
	}
	if q.Kind != "" && !workspace.ValidResourceKind(q.Kind) {
		return badQuery(c, "kind")
	}
	if raw := strings.TrimSpace(c.Query("module")); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return badQuery(c, "module")
		}
		q.ModuleID = &id
	}
	v, err := h.svc.ListResources(c.Context(), p, c.Params("groupId"), q)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, v)
}

// CreateResource answers POST …/resources.
//
//	@Summary		Kaynak ekle
//	@Description	kind ve title zorunlu. kind link (url http(s), en çok 500), file (mediaId: çağıranın team_resource amaçlı, başka yere bağlanmamış kendi yüklemesi; değilse 422 file_invalid) ya da note (note Markdown, en çok 10 000). title 1–120, tags en çok 10 (her biri en çok 30 karakter), moduleId ekibin okuduğu bir modülü (geçersiz 400 module_invalid) ya da null, scope ekibin alt ekipleri (en çok 20; boş bütün ekip; geçersiz 400 scope_invalid). Dosya önce POST /v1/media?purpose=team_resource ile yüklenir. Bir ekibin en çok 500 (409 too_many_resources), yönetici olmayan bir kişinin en çok 100 kaynağı olur (409 too_many_own_resources); arşivdekiler sayılmaz. Yetki: Kapsamı yöneten Lider ve Privileged (ADMIN, YK) her zaman; memberResources ayarı açıkken (varsayılan) kapsamdaki her grubun üyesi olan kişi de. Ayar kapalıysa üyeye 403 resources_closed. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				createWorkspaceResource
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			body	body	workspaceResourceBody	true	"Kaynak"
//	@Success		201	{object}	workspace.ResourceView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı (invalid_body), alan eksik (field_required), geçersiz (field_invalid) ya da uzun (field_too_long, max), modül (module_invalid) ya da kapsam (scope_invalid) geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Üyeler kaynak ekleyemiyor (resources_closed), kapsamda değil, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Ekibin 500 (too_many_resources, max) ya da kişinin 100 (too_many_own_resources, max) kaynağı var"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Dosya çağıranın bu iş için yüklediği dosya değil (file_invalid)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/resources [post]
func (h *WorkspaceHandler) CreateResource(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	var in workspace.ResourceInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	v, err := h.svc.CreateResource(c.Context(), p, c.Params("groupId"), in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, v)
}

// GetResource answers GET …/resources/{resourceId}.
//
//	@Summary		Kaynağı getir
//	@Description	Tek kaynak, notun tamamıyla (note; HTML ayıklanmaz, istemci onu Markdown olarak ayıklayıp gösterir). Yetki: kaynağın kapsamını okuyan kişi; arşivdekini yalnız geri getirebilen ve Privileged okuyucu; okuyamayana 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				getWorkspaceResource
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			resourceId	path	string	true	"Kaynak kimliği"	format(uuid)
//	@Success		200	{object}	workspace.ResourceView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Kaynak yok, kimlik geçersiz ya da çağıran okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/resources/{resourceId} [get]
func (h *WorkspaceHandler) GetResource(c fiber.Ctx) error {
	p, id, err := recordRoute(c, "resourceId")
	if err != nil {
		return err
	}
	v, err := h.svc.GetResource(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, v)
}

// UpdateResource answers PATCH …/resources/{resourceId}.
//
//	@Summary		Kaynağı değiştir ya da arşivden çıkar
//	@Description	Gönderilen alanları yazar, gönderilmeyen kalır: title, url (bağlantıda), note (notta), tags, moduleId (null bağı kaldırır), scope, archived. kind ve mediaId değişmez (400 field_invalid). Arşivdeki kaynak yalnız archived false ile değişir (409 resource_archived). Geri getirilen kaynak, ekleyen üyenin 100 sınırına sayılır (409 too_many_own_resources); yöneticinin arşivlediğini ekleyen üye okuyamaz ve geri getiremez (404). Yetki: kapsamını yöneten Lider, Privileged (ADMIN, YK) ve ayar açıkken, kapsamda kaldıkça, ekleyen kişi kendi kaynağını; ötekilere 403, okuyamayana 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				updateWorkspaceResource
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			resourceId	path	string	true	"Kaynak kimliği"	format(uuid)
//	@Param			body	body	workspaceResourceBody	true	"Değişecek alanlar"
//	@Success		200	{object}	workspace.ResourceView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı (invalid_body), alan eksik (field_required), geçersiz (field_invalid) ya da uzun (field_too_long, max), modül (module_invalid) ya da kapsam (scope_invalid) geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kaynağı değiştiremez (ayar kapalıysa resources_closed), çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Kaynak yok, kimlik geçersiz ya da çağıran okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Kaynak arşivde (resource_archived), ekibin 500 (too_many_resources, max) ya da kişinin 100 kaynağı var (too_many_own_resources, max)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/resources/{resourceId} [patch]
func (h *WorkspaceHandler) UpdateResource(c fiber.Ctx) error {
	p, id, err := recordRoute(c, "resourceId")
	if err != nil {
		return err
	}
	var in workspace.ResourceInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	v, err := h.svc.UpdateResource(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, v)
}

// ArchiveResource answers DELETE …/resources/{resourceId}.
//
//	@Summary		Kaynağı arşivle
//	@Description	Kaynağı listeden kaldırır; silmez, PATCH archived false geri getirir (yöneticinin arşivlediğini yalnız yöneticiler). Zaten arşivdeyse de 204. Yetki: kapsamını yöneten Lider, Privileged (ADMIN, YK) ve ayar açıkken, kapsamda kaldıkça, ekleyen kişi kendi kaynağını; ötekilere 403, okuyamayana 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				archiveWorkspaceResource
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			resourceId	path	string	true	"Kaynak kimliği"	format(uuid)
//	@Success		204	"Yapıldı; gövde yok"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kaynağı değiştiremez (ayar kapalıysa resources_closed), çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Kaynak yok, kimlik geçersiz ya da çağıran okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/resources/{resourceId} [delete]
func (h *WorkspaceHandler) ArchiveResource(c fiber.Ctx) error {
	p, id, err := recordRoute(c, "resourceId")
	if err != nil {
		return err
	}
	if err := h.svc.ArchiveResource(c.Context(), p, c.Params("groupId"), id); err != nil {
		return workspaceError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.SendStatus(fiber.StatusNoContent)
}

// ResourceFileLink answers POST …/resources/{resourceId}/link.
//
//	@Summary		Kaynak dosyasına okuma bağlantısı al
//	@Description	Dosya için beş dakikalık, token'sız açılan okuma bağlantısı (url, expiresAt); her bağlantı ve her açılış erişim günlüğüne yazılır. Dosyası olmayan ya da dosyası silinmiş kaynakta 404. Tarama sürüyorsa 409 media_scanning (retryAfterSeconds, Retry-After); tarama reddettiyse dosya silinmiştir, 410 media_rejected (scanResult). Özel Media kapalıysa 422 private_media_disabled. Yetki: kaynağı okuyan kişi; başkasına 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				createWorkspaceResourceLink
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			resourceId	path	string	true	"Kaynak kimliği"	format(uuid)
//	@Success		201	{object}	media.ReadLink
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Kaynak yok, kimlik geçersiz ya da çağıran okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Dosya taranıyor (media_scanning; retryAfterSeconds)"
//	@Failure		410	{object}	openapi.Problem	"Tarama dosyayı reddetti, silindi (media_rejected; scanResult)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Özel Media kapalı (private_media_disabled)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/resources/{resourceId}/link [post]
func (h *WorkspaceHandler) ResourceFileLink(c fiber.Ctx) error {
	p, id, err := recordRoute(c, "resourceId")
	if err != nil {
		return err
	}
	v, err := h.svc.ResourceFileLink(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		if handled, answer := privateProblem(c, err, h.logf); handled {
			return answer
		}
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, v)
}
