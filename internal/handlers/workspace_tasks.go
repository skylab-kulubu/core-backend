package handlers

import (
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// The team workspace's task routes (docs/team-workspace.md "Tasks").

// taskRoute is the caller and the route's task id; a written answer
// otherwise.
func taskRoute(c fiber.Ctx) (authz.Principal, uuid.UUID, error) {
	p, err := workspaceCaller(c)
	if err != nil {
		return p, uuid.Nil, err
	}
	id, err := uuid.Parse(c.Params("taskId"))
	if err != nil {
		return p, uuid.Nil, fiber.ErrNotFound
	}
	return p, id, nil
}

// assignmentRoute is taskRoute with the route's person.
func assignmentRoute(c fiber.Ctx) (authz.Principal, uuid.UUID, uuid.UUID, error) {
	p, id, err := taskRoute(c)
	if err != nil {
		return p, id, uuid.Nil, err
	}
	person, err := uuid.Parse(c.Params("userId"))
	if err != nil {
		return p, id, uuid.Nil, fiber.ErrNotFound
	}
	return p, id, person, nil
}

// workspaceTaskBody is POST /v1/workspaces/{groupId}/tasks' and PATCH
// /v1/workspaces/{groupId}/tasks/{taskId}'s body (workspace.TaskInput), for
// the document: closeAt and maxScore are set, cleared with null, or left
// out.
type workspaceTaskBody struct {
	Title       *string    `json:"title"`
	Description *string    `json:"description"`
	DueAt       *time.Time `json:"dueAt"`
	// CloseAt is not before dueAt; null clears it.
	CloseAt        *time.Time                `json:"closeAt"`
	SubmissionType *workspace.SubmissionType `json:"submissionType"`
	// MaxScore is 1–1000; null is no score.
	MaxScore        *int         `json:"maxScore"`
	LeadersIncluded *bool        `json:"leadersIncluded"`
	Scope           *[]string    `json:"scope"`
	People          *[]uuid.UUID `json:"people"`
	// ModuleID links the task to a course module; null unlinks.
	ModuleID *uuid.UUID `json:"moduleId"`
} //	@name	WorkspaceTaskBody

// workspaceAssignmentBody is PATCH
// /v1/workspaces/{groupId}/tasks/{taskId}/assignments/{userId}'s body
// (workspace.AssignmentInput), for the document.
type workspaceAssignmentBody struct {
	// DueAt is the person's own due; null takes the extension back.
	DueAt   *time.Time `json:"dueAt"`
	Excused *bool      `json:"excused"`
} //	@name	WorkspaceAssignmentBody

// ListTasks answers GET /v1/workspaces/{groupId}/tasks?status=&season=&
// scope=&archived=.
//
//	@Summary		Görevleri listele
//	@Description	Ekibin görevlerinden çağıranın okuduklarını döner; her birinde can (manage, review, self, readAssignments), counts (atamalar duruma göre; kapsam dışı olanlar ayrıca outOfScope, total geri kalanı) ve kendi ataması mine (yoksa null). Üye adı geçen kişileri görmez (people []). Süzgeçler: status virgüllü liste (draft, published), season dönem kimliği, scope bir grup kimliği (ekibin kendi kimliği: bütün ekibin görevleri), archived=true yalnız arşivlenmişler. Geçersiz süzgeç 400. Okuma: kapsamın yöneticisi (kapsamdaki her grubun Lideri, ADMIN, YK) taslakları da; kendi alt ekibinin kişileri için olan yayımlanmış görevleri o alt ekibin Lideri; yayımlanmış görevi kapsamın üyesi (kişilere özel görevde yalnız adı geçenler); Privileged okuyucu (DK, global:read) taslakları da. Yetki: çalışma alanını okuyan kişi; çalışma alanını okuyamayan kişi (ekipte değil, Lider değil, Privileged değil) ve servis hesabı 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				listWorkspaceTasks
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			status	query	string	false	"Virgüllü durum listesi: draft, published"
//	@Param			season	query	string	false	"Dönem kimliği"	format(uuid)
//	@Param			scope	query	string	false	"Kapsamında bu grup olan görevler; ekibin kendi kimliği bütün ekibinkiler"	format(uuid)
//	@Param			archived	query	string	false	"true: arşivlenmiş görevler"	Enums(true)
//	@Success		200	{array}	workspace.TaskView
//	@Failure		400	{object}	openapi.Problem	"Süzgeç geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/tasks [get]
func (h *WorkspaceHandler) ListTasks(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	var q workspace.TaskQuery
	if raw := strings.TrimSpace(c.Query("status")); raw != "" {
		for _, item := range strings.Split(raw, ",") {
			st := workspace.TaskStatus(strings.TrimSpace(item))
			if st != workspace.TaskDraft && st != workspace.TaskPublished {
				return problem(c, fiber.StatusBadRequest, "Bad Request")
			}
			q.Statuses = append(q.Statuses, st)
		}
	}
	if raw := strings.TrimSpace(c.Query("season")); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return problem(c, fiber.StatusBadRequest, "Bad Request")
		}
		q.SeasonID = &id
	}
	if raw := strings.TrimSpace(c.Query("scope")); raw != "" {
		if _, err := uuid.Parse(raw); err != nil {
			return problem(c, fiber.StatusBadRequest, "Bad Request")
		}
		q.Scope = raw
	}
	q.Archived = c.Query("archived") == "true"
	tasks, err := h.svc.ListTasks(c.Context(), p, c.Params("groupId"), q)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, tasks)
}

// CreateTask answers POST /v1/workspaces/{groupId}/tasks.
//
//	@Summary		Görev oluştur
//	@Description	Taslak görev açar (status draft); title, dueAt ve submissionType zorunlu. Alanlar: title 1–120, description HTML'siz Markdown (en çok 10 000), dueAt RFC 3339 (dakika), closeAt (dueAt'ten önce olamaz; null temizler), submissionType (file, link, text, none: Tamamladım), maxScore 1–1000 (null puan yok), leadersIncluded (yalnız Lider grubunda olanlar atama alır mı; varsayılan false), scope (ekibin alt ekipleri, en çok 20; boş bütün ekip; geçersiz 400 scope_invalid), people (kapsamdaki adı geçen kişiler, en çok 200; kapsam dışı ya da fazlası 400 people_invalid), moduleId (görevin ait olduğu kurs modülü; görevle tamamlanan modül, görev kabul edilince tamamlanır; okunmayan ya da arşivdeki modül 400 module_invalid). Dönemi teslim tarihinin düştüğü dönem, yoksa etkin dönem. Kural dışı ya da bilinmeyen alan 400. Yetki: verilen kapsamı yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); üye ve Privileged okuyucu (DK, global:read) 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				createWorkspaceTask
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			body	body	workspaceTaskBody	true	"Görev"
//	@Success		201	{object}	workspace.TaskView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, alan kuralı bozuk, zorunlu alan yok, kapsam (scope_invalid), kişiler (people_invalid) ya da modül (module_invalid) geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kapsamı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/tasks [post]
func (h *WorkspaceHandler) CreateTask(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	var in workspace.TaskInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	t, err := h.svc.CreateTask(c.Context(), p, c.Params("groupId"), in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, t)
}

// GetTask answers GET /v1/workspaces/{groupId}/tasks/{taskId}.
//
//	@Summary		Görevi getir
//	@Description	Görev; can, counts ve kendi ataması mine (GET listesindeki gibi). Kapsama yeni katılan kişiye ataması ilk okumada açılır (teslim tarihine kadar). Okuma: kapsamın yöneticisi (kapsamdaki her grubun Lideri, ADMIN, YK) taslakları da; kendi alt ekibinin kişileri için olan yayımlanmış görevleri o alt ekibin Lideri; yayımlanmış görevi kapsamın üyesi (kişilere özel görevde yalnız adı geçenler); Privileged okuyucu (DK, global:read) taslakları da. Görevi okuyamayana 404, çalışma alanını okuyamayana ve servis hesabına 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				getWorkspaceTask
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Success		200	{object}	workspace.TaskView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev yok, kimlik geçersiz ya da kişi görevi okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/tasks/{taskId} [get]
func (h *WorkspaceHandler) GetTask(c fiber.Ctx) error {
	p, id, err := taskRoute(c)
	if err != nil {
		return err
	}
	t, err := h.svc.GetTask(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, t)
}

// UpdateTask answers PATCH /v1/workspaces/{groupId}/tasks/{taskId}.
//
//	@Summary		Görevi değiştir
//	@Description	Gövdede gönderilen alanları yazar; gönderilmeyen kalır. Alanlar POST'takiyle aynı: title 1–120, description HTML'siz Markdown (en çok 10 000), dueAt RFC 3339 (dakika), closeAt (dueAt'ten önce olamaz; null temizler), submissionType (file, link, text, none: Tamamladım), maxScore 1–1000 (null puan yok), leadersIncluded (yalnız Lider grubunda olanlar atama alır mı; varsayılan false), scope (ekibin alt ekipleri, en çok 20; boş bütün ekip; geçersiz 400 scope_invalid), people (kapsamdaki adı geçen kişiler, en çok 200; kapsam dışı ya da fazlası 400 people_invalid), moduleId (görevin ait olduğu kurs modülü; görevle tamamlanan modül, görev kabul edilince tamamlanır; okunmayan ya da arşivdeki modül 400 module_invalid). Taslakta her alan değişir; yayımlanmış görevde yalnız title, description, dueAt, closeAt ve moduleId (değişince görevin verdiği modül tamamlamaları da yeni modüle göre düzelir) (öteki alanlar 409 task_not_editable); arşivlenmiş görev değişmez (409 task_not_editable). Teslim tarihi değişince dönem yeniden belirlenir. Yetki: görevin kapsamını (ve yeni kapsamı) yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); kaydı okuyamayana 404, okuyup yönetemeyene 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				updateWorkspaceTask
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Param			body	body	workspaceTaskBody	true	"Değişecek alanlar"
//	@Success		200	{object}	workspace.TaskView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, alan kuralı bozuk, kapsam (scope_invalid), kişiler (people_invalid) ya da modül (module_invalid) geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Görevi ya da yeni kapsamı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev yok, kimlik geçersiz ya da kişi görevi okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Görev değiştirilemez (task_not_editable)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/tasks/{taskId} [patch]
func (h *WorkspaceHandler) UpdateTask(c fiber.Ctx) error {
	p, id, err := taskRoute(c)
	if err != nil {
		return err
	}
	var in workspace.TaskInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	t, err := h.svc.UpdateTask(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, t)
}

// PublishTask answers POST …/tasks/{taskId}/publish.
//
//	@Summary		Görevi yayımla
//	@Description	Teslim tarihi ileride olan taslağı yayımlar (geçmişse 409 task_due_passed; yayımlanmışsa 409 task_not_draft; arşivdeyse 409 task_archived). Kişiler Keycloak'tan şimdi okunur ve her birine atama açılır: adı geçen kişiler kapsamdaysa onlar, yoksa kapsamın herkesi (Lider grupları yalnız leadersIncluded ile). Yetki: görevin kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); kaydı okuyamayana 404, okuyup yönetemeyene 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				publishWorkspaceTask
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Success		200	{object}	workspace.TaskView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Görevi yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev yok, kimlik geçersiz ya da kişi görevi okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Görev taslak değil (task_not_draft), arşivde (task_archived) ya da teslim tarihi geçti (task_due_passed)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/tasks/{taskId}/publish [post]
func (h *WorkspaceHandler) PublishTask(c fiber.Ctx) error {
	p, id, err := taskRoute(c)
	if err != nil {
		return err
	}
	t, err := h.svc.PublishTask(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, t)
}

// ArchiveTask answers POST …/tasks/{taskId}/archive.
//
//	@Summary		Görevi arşivle
//	@Description	Görevi arşivler: saklanır ve okuyanlarca okunur, liste yalnız archived=true ile gösterir; teslim, inceleme, uzatma ve yorum almaz (409 task_not_open). Zaten arşivdeyse 409 task_archived. Yetki: görevin kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); kaydı okuyamayana 404, okuyup yönetemeyene 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				archiveWorkspaceTask
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Success		200	{object}	workspace.TaskView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Görevi yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev yok, kimlik geçersiz ya da kişi görevi okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Görev zaten arşivde (task_archived)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/tasks/{taskId}/archive [post]
func (h *WorkspaceHandler) ArchiveTask(c fiber.Ctx) error {
	p, id, err := taskRoute(c)
	if err != nil {
		return err
	}
	t, err := h.svc.ArchiveTask(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, t)
}

// RestoreTask answers POST …/tasks/{taskId}/restore.
//
//	@Summary		Görevi arşivden geri al
//	@Description	Arşivlenmiş görevi geri alır; arşivde değilse 409 task_not_archived. Yetki: görevin kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); kaydı okuyamayana 404, okuyup yönetemeyene 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				restoreWorkspaceTask
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Success		200	{object}	workspace.TaskView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Görevi yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev yok, kimlik geçersiz ya da kişi görevi okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Görev arşivde değil (task_not_archived)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/tasks/{taskId}/restore [post]
func (h *WorkspaceHandler) RestoreTask(c fiber.Ctx) error {
	p, id, err := taskRoute(c)
	if err != nil {
		return err
	}
	t, err := h.svc.RestoreTask(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, t)
}

// ExtendTask answers POST …/tasks/{taskId}/extensions {dueAt}.
//
//	@Summary		Herkesin teslim tarihini uzat
//	@Description	Hâlâ assigned durumda ve kapsamda olan, teslim tarihi verilen tarihten erken her atamaya o tarihi verir; kendi tarihi daha geç olan kişi olduğu gibi kalır. dueAt ileride ve görevin teslim tarihinden sonra olmalı (değilse 400). Yanıt güncellenen atama sayısı ve tarih. Taslak ya da arşivlenmiş görev 409 task_not_open. Yetki: görevin kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); kaydı okuyamayana 404, okuyup yönetemeyene 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				extendWorkspaceTask
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Param			body	body	workspace.ExtensionInput	true	"Yeni teslim tarihi"
//	@Success		200	{object}	workspace.Extensions
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, bilinmeyen alan ya da tarih geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Görevi yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev yok, kimlik geçersiz ya da kişi görevi okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Görev açık değil (task_not_open)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/tasks/{taskId}/extensions [post]
func (h *WorkspaceHandler) ExtendTask(c fiber.Ctx) error {
	p, id, err := taskRoute(c)
	if err != nil {
		return err
	}
	var in workspace.ExtensionInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	got, err := h.svc.Extend(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, got)
}

// Submit answers POST …/tasks/{taskId}/submission {files, links, text}.
//
//	@Summary		Görevi teslim et
//	@Description	Çağıranın kendi atamasına yeni bir sürüm ekler (hiçbiri silinmez) ve atamasını sürümleriyle döner. İçerik görevin türüne göre: file için files (1–10 Media kimliği; önce POST /v1/media ile purpose=team_submission yüklenir), link için links (1–5 http(s) bağlantısı, en çok 500 karakter), text için text (en çok 10 000), none için {} (Tamamladım); öteki türlerde text nottur. Başka türün içeriği 400. Dosya yalnız çağıranın yüklediği ve bu atamanın önceki sürümleri dışında hiçbir şeye bağlı olmayan team_submission Media olabilir; değilse 422 file_invalid. Atama yok 403 not_assigned; kişi artık kapsamda değil 403 not_in_scope; muaf 409 assignment_excused; kabul edilmiş 409 assignment_accepted; kapanış geçti 409 submission_closed; taslak ya da arşivlenmiş görev 409 task_not_open. Teslim tarihinden sonraki sürüm late olarak işaretlenir. Yetki: atamanın sahibi kişi; görevi okuyamayana 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				submitTaskAssignment
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Param			body	body	workspace.SubmissionInput	true	"Teslim içeriği"
//	@Success		201	{object}	workspace.AssignmentDetail
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, bilinmeyen alan ya da içerik görevin türüne uymuyor"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Atama yok (not_assigned), kişi kapsamda değil (not_in_scope), çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev yok, kimlik geçersiz ya da kişi görevi okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Görev açık değil (task_not_open), teslim kapandı (submission_closed), kişi muaf (assignment_excused) ya da teslim kabul edildi (assignment_accepted)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Dosya çağıranın bu göreve yüklediği dosya değil (file_invalid)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/tasks/{taskId}/submission [post]
func (h *WorkspaceHandler) Submit(c fiber.Ctx) error {
	p, id, err := taskRoute(c)
	if err != nil {
		return err
	}
	var in workspace.SubmissionInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	got, err := h.svc.Submit(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, got)
}

// ListAssignments answers GET …/tasks/{taskId}/assignments.
//
//	@Summary		Görevin atamalarını listele
//	@Description	Görevin atama satırları (ad, soyad, erased, canReview; sürümler yok), ada göre. Yetki: görevin kapsamını yöneten Lider ve Privileged (ADMIN, YK) herkesi, alt ekip Lideri yalnız kendi alt ekibinin kişilerini, Privileged okuyucu (DK, global:read) herkesi görür (canReview false); üye 403, görevi okuyamayana 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				listTaskAssignments
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Success		200	{array}	workspace.AssignmentLine
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"İnceleyici ya da Privileged okuyucu değil, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev yok, kimlik geçersiz ya da kişi görevi okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/tasks/{taskId}/assignments [get]
func (h *WorkspaceHandler) ListAssignments(c fiber.Ctx) error {
	p, id, err := taskRoute(c)
	if err != nil {
		return err
	}
	lines, err := h.svc.ListAssignments(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, lines)
}

// GetAssignment answers GET …/tasks/{taskId}/assignments/{userId}.
//
//	@Summary		Atamayı getir
//	@Description	Bir kişinin ataması bütün sürümleriyle (yeniden eskiye); can (submit, review, comment). Kişinin kendi atamasında canSubmit ve gerekirse submitRefusal (task_not_open, assignment_excused, assignment_accepted, submission_closed, not_in_scope). Yetki: atamanın kişisi, inceleyicileri (kapsamı yöneten Lider, Privileged; kendi alt ekibinin kişisi için alt ekip Lideri) ve Privileged okuyucu (DK, global:read); başkasına 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				getTaskAssignment
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Param			userId	path	string	true	"Atamanın kişisi (kişi kimliği)"	format(uuid)
//	@Success		200	{object}	workspace.AssignmentDetail
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev ya da atama yok, kimlik geçersiz, ya da çağıran atamanın kişisi, inceleyicisi ya da Privileged okuyucu değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/tasks/{taskId}/assignments/{userId} [get]
func (h *WorkspaceHandler) GetAssignment(c fiber.Ctx) error {
	p, id, person, err := assignmentRoute(c)
	if err != nil {
		return err
	}
	got, err := h.svc.GetAssignment(c.Context(), p, c.Params("groupId"), id, person)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, got)
}

// UpdateAssignment answers PATCH …/tasks/{taskId}/assignments/{userId}
// {dueAt, excused}.
//
//	@Summary		Kişinin teslim tarihini ya da muafiyetini değiştir
//	@Description	dueAt kişiye özel uzatma (ileride ve görevin teslim tarihinden önce olamaz, değilse 400; null uzatmayı geri alır) ve/veya excused (muafiyet). Muafiyet puanı ve incelemeyi temizler; geri alınınca sürümü varsa submitted, yoksa assigned olur. İkisi de yoksa 400. Taslak ya da arşivlenmiş görev 409 task_not_open. Yetki: kişinin inceleyicisi (görevin kapsamını yöneten Lider, Privileged: ADMIN, YK; kendi alt ekibinin kişisi için alt ekip Lideri; kendisi hariç); Privileged okuyucu 403, atamayı okuyamayana 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				updateTaskAssignment
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Param			userId	path	string	true	"Atamanın kişisi (kişi kimliği)"	format(uuid)
//	@Param			body	body	workspaceAssignmentBody	true	"Uzatma ve/veya muafiyet"
//	@Success		200	{object}	workspace.AssignmentDetail
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, bilinmeyen alan, boş ya da tarih geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"İnceleyici değil, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev ya da atama yok, kimlik geçersiz, ya da çağıran atamanın kişisi, inceleyicisi ya da Privileged okuyucu değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Görev açık değil (task_not_open)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/tasks/{taskId}/assignments/{userId} [patch]
func (h *WorkspaceHandler) UpdateAssignment(c fiber.Ctx) error {
	p, id, person, err := assignmentRoute(c)
	if err != nil {
		return err
	}
	var in workspace.AssignmentInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	got, err := h.svc.UpdateAssignment(c.Context(), p, c.Params("groupId"), id, person, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, got)
}

// Review answers POST …/tasks/{taskId}/assignments/{userId}/review
// {decision, comment, score}.
//
//	@Summary		Teslimi incele
//	@Description	Son sürümü kabul eder (accept) ya da düzeltme ister (return). version incelenen sürüm (zorunlu; arada yenisi geldiyse 409 submission_changed). score yalnız görevin maxScore'u varsa, 0 ile o arasında (değilse 400; null puanı temizler). comment en çok 2 000 karakter. dueAt yalnız return ile: kişiye aynı adımda yeni teslim tarihi (uzatma kuralıyla). Durumu ve puanı yazar, incelemeyi konuşmaya ekler. Teslim yoksa 409 not_submitted; taslak ya da arşivlenmiş görev 409 task_not_open. Yetki: kişinin inceleyicisi (görevin kapsamını yöneten Lider, Privileged: ADMIN, YK; kendi alt ekibinin kişisi için alt ekip Lideri; kendisi hariç); Privileged okuyucu 403, atamayı okuyamayana 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				reviewTaskAssignment
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Param			userId	path	string	true	"Atamanın kişisi (kişi kimliği)"	format(uuid)
//	@Param			body	body	workspace.ReviewInput	true	"İnceleme"
//	@Success		200	{object}	workspace.AssignmentDetail
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, bilinmeyen alan ya da alan kuralı bozuk (version, decision, score, comment, dueAt)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"İnceleyici değil, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev ya da atama yok, kimlik geçersiz, ya da çağıran atamanın kişisi, inceleyicisi ya da Privileged okuyucu değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Görev açık değil (task_not_open), teslim yok (not_submitted) ya da yeni sürüm geldi (submission_changed)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/tasks/{taskId}/assignments/{userId}/review [post]
func (h *WorkspaceHandler) Review(c fiber.Ctx) error {
	p, id, person, err := assignmentRoute(c)
	if err != nil {
		return err
	}
	var in workspace.ReviewInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	got, err := h.svc.Review(c.Context(), p, c.Params("groupId"), id, person, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, got)
}

// Comments answers GET …/tasks/{taskId}/assignments/{userId}/comments.
//
//	@Summary		Atamanın konuşmasını listele
//	@Description	Atama altındaki konuşma, eskiden yeniye: yazar (authorId, ad; silinmiş yazarda erased true), body, incelemeyse decision ve score, createdAt. Yetki: atamanın kişisi, inceleyicileri ve Privileged okuyucu (DK, global:read; yalnız okur); başkasına 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				listAssignmentComments
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Param			userId	path	string	true	"Atamanın kişisi (kişi kimliği)"	format(uuid)
//	@Success		200	{array}	workspace.Comment
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev ya da atama yok, kimlik geçersiz, ya da çağıran atamanın kişisi, inceleyicisi ya da Privileged okuyucu değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/tasks/{taskId}/assignments/{userId}/comments [get]
func (h *WorkspaceHandler) Comments(c fiber.Ctx) error {
	p, id, person, err := assignmentRoute(c)
	if err != nil {
		return err
	}
	got, err := h.svc.Comments(c.Context(), p, c.Params("groupId"), id, person)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, got)
}

type commentBody struct {
	Body string `json:"body"`
} //	@name	WorkspaceCommentBody

// AddComment answers POST …/tasks/{taskId}/assignments/{userId}/comments
// {body}.
//
//	@Summary		Atamaya yorum yaz
//	@Description	Atamanın konuşmasına 1–2 000 karakterlik yorum ekler. Taslak ya da arşivlenmiş görev 409 task_not_open. Yetki: atamanın kişisi ve inceleyicileri; Privileged okuyucu (DK, global:read) 403, başkasına 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				addAssignmentComment
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Param			userId	path	string	true	"Atamanın kişisi (kişi kimliği)"	format(uuid)
//	@Param			body	body	commentBody	true	"Yorum"
//	@Success		201	{object}	workspace.Comment
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, bilinmeyen alan, yorum boş ya da 2 000 karakterden uzun"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kişi ya da inceleyici değil, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev ya da atama yok, kimlik geçersiz, ya da çağıran atamanın kişisi, inceleyicisi ya da Privileged okuyucu değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Görev açık değil (task_not_open)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/tasks/{taskId}/assignments/{userId}/comments [post]
func (h *WorkspaceHandler) AddComment(c fiber.Ctx) error {
	p, id, person, err := assignmentRoute(c)
	if err != nil {
		return err
	}
	var body commentBody
	if err := decodeStrict(c.Body(), &body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	got, err := h.svc.AddComment(c.Context(), p, c.Params("groupId"), id, person, body.Body)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, got)
}

// FileLink answers POST …/tasks/{taskId}/assignments/{userId}/files/
// {mediaId}/link: a five-minute read link, the Media's own errors as
// /v1/media's (media_scanning, media_rejected).
//
//	@Summary		Teslim dosyasına okuma bağlantısı al
//	@Description	Kişinin kendi sürümlerinden birindeki dosya için beş dakikalık, token'sız açılan okuma bağlantısı (url, expiresAt); her bağlantı ve her açılış erişim günlüğüne yazılır. Dosya bu atamanın değilse 404. Tarama sürüyorsa 409 media_scanning (retryAfterSeconds, Retry-After); tarama reddettiyse dosya silinmiştir, 410 media_rejected (scanResult). Özel Media kapalıysa 422 private_media_disabled. Yetki: atamanın kişisi, inceleyicileri ve Privileged okuyucu (DK, global:read); başkasına 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				createSubmissionFileLink
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Param			userId	path	string	true	"Atamanın kişisi (kişi kimliği)"	format(uuid)
//	@Param			mediaId	path	string	true	"Dosyanın Media kimliği"	format(uuid)
//	@Success		201	{object}	media.ReadLink
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Dosya bu atamanın değil, görev ya da atama yok, kimlik geçersiz ya da çağıran okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Dosya taranıyor (media_scanning; retryAfterSeconds)"
//	@Failure		410	{object}	openapi.Problem	"Tarama dosyayı reddetti, silindi (media_rejected; scanResult)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Özel Media kapalı (private_media_disabled)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/tasks/{taskId}/assignments/{userId}/files/{mediaId}/link [post]
func (h *WorkspaceHandler) FileLink(c fiber.Ctx) error {
	p, id, person, err := assignmentRoute(c)
	if err != nil {
		return err
	}
	mediaID, err := uuid.Parse(c.Params("mediaId"))
	if err != nil {
		return problem(c, fiber.StatusNotFound, "Not Found")
	}
	link, err := h.svc.FileLink(c.Context(), p, c.Params("groupId"), id, person, mediaID)
	if err != nil {
		if handled, answer := privateProblem(c, err, h.logf); handled {
			return answer
		}
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, link)
}
