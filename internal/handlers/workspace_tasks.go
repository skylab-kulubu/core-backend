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
	// When submissions close; not before dueAt. null clears it.
	CloseAt        *time.Time                `json:"closeAt"`
	SubmissionType *workspace.SubmissionType `json:"submissionType"`
	// Highest score, 1–1000; null means the task is not scored.
	MaxScore        *int         `json:"maxScore"`
	LeadersIncluded *bool        `json:"leadersIncluded"`
	Scope           *[]string    `json:"scope"`
	People          *[]uuid.UUID `json:"people"`
} //	@name	WorkspaceTaskBody

// workspaceAssignmentBody is PATCH
// /v1/workspaces/{groupId}/tasks/{taskId}/assignments/{userId}'s body
// (workspace.AssignmentInput), for the document.
type workspaceAssignmentBody struct {
	// This person's own due date; null removes the extension.
	DueAt   *time.Time `json:"dueAt"`
	Excused *bool      `json:"excused"`
} //	@name	WorkspaceAssignmentBody

// ListTasks answers GET /v1/workspaces/{groupId}/tasks?status=&season=&
// scope=&archived=.
//
//	@Summary		Görevleri listele
//	@Description	Ekibin görevlerinden çağıranın okuyabildiklerini döner. Her görevde çağıranın yapabilecekleri (can: manage, review, self, readAssignments), duruma göre atama sayıları (counts; kapsam dışına çıkmış kişilerin atamaları outOfScope'ta, total kapsamdaki atamaların toplamı) ve kendi ataması (mine, yoksa null) bulunur; people alanı yalnız görevi yönetene ve DK grubu ya da global:read rolüne dolu döner. Süzgeçler: status virgüllü durum listesi (draft, published), season dönem kimliği, scope bir grup kimliği (ekibin kendi kimliği bütün ekibin görevlerini verir), archived=true yalnız arşivlenmiş görevler.
//	@Description
//	@Description	Yetki: taslağı kapsamı yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu ve DK grubu ya da global:read rolü (yalnız okur) görür. Yayımlanmış görevi bunlara ek olarak kapsamdaki kişiler (belirli kişilere verilmiş görevde yalnız o kişiler) ve kendi alt ekibinin kişilerine verilmiş görevde o alt ekibin lideri görür.
//	@ID				listWorkspaceTasks
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			status	query	string	false	"Virgüllü durum listesi: draft, published"
//	@Param			season	query	string	false	"Dönem kimliği"	format(uuid)
//	@Param			scope	query	string	false	"Kapsamında bu grup olan görevler; ekibin kendi kimliği bütün ekibinkiler"	format(uuid)
//	@Param			archived	query	string	false	"true: arşivlenmiş görevler"	Enums(true)
//	@Success		200	{array}	workspace.TaskView
//	@Failure		400	{object}	openapi.Problem	"Süzgeç geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da ekipte çalışma alanı kapalı"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Taslak görev açar (status draft); title, dueAt ve submissionType zorunludur. Alanlar: title 1–120 karakter; description HTML içermeyen Markdown, en çok 10 000 karakter; dueAt RFC 3339 zaman, dakika hassasiyetinde; closeAt teslimin kapandığı an, dueAt'ten önce olamaz (null siler); submissionType file, link, text ya da none (içeriksiz, yalnız tamamlandı bildirimi); maxScore 1–1000 (null puansız); leadersIncluded yalnız liderler grubunda olan kişilerin de atama alıp almayacağı (varsayılan false); scope ekibin en çok 20 alt ekibi (boş bütün ekip demektir); people kapsamdan en çok 200 kişi. Görev, teslim tarihinin düştüğü döneme, yoksa etkin döneme bağlanır; bilinmeyen alan kabul edilmez.
//	@Description
//	@Description	Yetki: verilen kapsamı yöneten lider (alt ekibin lideri yalnız kendi alt ekibi için), workspace:manage rolü, ADMIN ya da YK grubu.
//	@ID				createWorkspaceTask
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			body	body	workspaceTaskBody	true	"Görev"
//	@Success		201	{object}	workspace.TaskView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, alan kuralı bozuk, zorunlu alan yok, kapsam (scope_invalid) ya da kişiler (people_invalid) geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kapsamı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da ekipte çalışma alanı kapalı"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Görevi verir; can, counts, mine ve people alanları görev listesindeki gibidir. Kapsama sonradan katılan kişinin ataması, teslim tarihi geçmediyse ilk okumada açılır.
//	@Description
//	@Description	Yetki: taslağı kapsamı yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu ve DK grubu ya da global:read rolü (yalnız okur) görür. Yayımlanmış görevi bunlara ek olarak kapsamdaki kişiler (belirli kişilere verilmiş görevde yalnız o kişiler) ve kendi alt ekibinin kişilerine verilmiş görevde o alt ekibin lideri görür.
//	@ID				getWorkspaceTask
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Success		200	{object}	workspace.TaskView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev yok, kimlik geçersiz, çağıran görevi okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Gövdede gönderilen alanları değiştirir, gönderilmeyenler aynı kalır; alan kuralları görev oluşturmadaki gibidir. Taslakta her alan, yayımlanmış görevde yalnız title, description, dueAt ve closeAt değişir; arşivlenmiş görev değiştirilemez. Teslim tarihi değişirse görevin dönemi yeniden belirlenir.
//	@Description
//	@Description	Yetki: görevin kapsamını ve yeni kapsamı yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu.
//	@ID				updateWorkspaceTask
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Param			body	body	workspaceTaskBody	true	"Değişecek alanlar"
//	@Success		200	{object}	workspace.TaskView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, alan kuralı bozuk, kapsam (scope_invalid) ya da kişiler (people_invalid) geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Görevi ya da yeni kapsamı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev yok, kimlik geçersiz, çağıran görevi okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		409	{object}	openapi.Problem	"Görev arşivlenmiş ya da yayımlanmış görevde değişmeyen bir alan gönderildi (task_not_editable)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Teslim tarihi gelmemiş taslak görevi yayımlar ve kişilere atama açar: görevde kişiler belirtilmişse kapsamdaki bu kişilere, belirtilmemişse kapsamdaki herkese. Yalnız liderler grubunda olan kişiler leadersIncluded true ise atama alır.
//	@Description
//	@Description	Yetki: görevin kapsamını yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu.
//	@ID				publishWorkspaceTask
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Success		200	{object}	workspace.TaskView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Görevi yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev yok, kimlik geçersiz, çağıran görevi okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		409	{object}	openapi.Problem	"Görev taslak değil (task_not_draft), arşivde (task_archived) ya da teslim tarihi geçti (task_due_passed)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Görevi arşivler. Arşivlenmiş görev saklanır ve okunabilir, ama listede yalnız archived=true ile görünür; teslim, inceleme, uzatma ve yorum kabul etmez.
//	@Description
//	@Description	Yetki: görevin kapsamını yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu.
//	@ID				archiveWorkspaceTask
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Success		200	{object}	workspace.TaskView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Görevi yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev yok, kimlik geçersiz, çağıran görevi okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		409	{object}	openapi.Problem	"Görev zaten arşivde (task_archived)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Arşivlenmiş görevi arşivden çıkarır.
//	@Description
//	@Description	Yetki: görevin kapsamını yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu.
//	@ID				restoreWorkspaceTask
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Success		200	{object}	workspace.TaskView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Görevi yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev yok, kimlik geçersiz, çağıran görevi okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		409	{object}	openapi.Problem	"Görev arşivde değil (task_not_archived)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Kapsamda olup hâlâ assigned durumdaki ve teslim tarihi verilen tarihten erken olan her atamaya bu tarihi verir; daha geç tarihi olan kişi değişmez. dueAt gelecekte ve görevin teslim tarihinden sonra olmalıdır. Yanıt güncellenen atama sayısını ve tarihi verir.
//	@Description
//	@Description	Yetki: görevin kapsamını yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu.
//	@ID				extendWorkspaceTask
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Param			body	body	workspace.ExtensionInput	true	"Yeni teslim tarihi"
//	@Success		200	{object}	workspace.Extensions
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, bilinmeyen alan ya da tarih geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Görevi yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev yok, kimlik geçersiz, çağıran görevi okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		409	{object}	openapi.Problem	"Görev açık değil (task_not_open)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Çağıranın kendi atamasına yeni bir teslim sürümü ekler (önceki sürümler silinmez) ve atamayı sürümleriyle döner. İçerik görevin türüne uymalıdır: file için files (1–10 medya kimliği; dosyalar önce POST /v1/media ile purpose=team_submission olarak yüklenir), link için links (1–5 http(s) bağlantısı, her biri en çok 500 karakter), text için text (en çok 10 000 karakter), none için boş nesne ({}); öteki türlerde text isteğe bağlı nottur. Dosya çağıranın yüklediği ve bu atamanın önceki sürümleri dışında hiçbir yere bağlanmamış bir medya olmalıdır; teslim tarihinden sonra gelen sürüm late olarak işaretlenir.
//	@Description
//	@Description	Yetki: atamanın sahibi kişi.
//	@ID				submitTaskAssignment
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Param			body	body	workspace.SubmissionInput	true	"Teslim içeriği"
//	@Success		201	{object}	workspace.AssignmentDetail
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, bilinmeyen alan ya da içerik görevin türüne uymuyor"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Atama yok (not_assigned), kişi kapsamda değil (not_in_scope), çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev yok, kimlik geçersiz, çağıran görevi okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		409	{object}	openapi.Problem	"Görev açık değil (task_not_open), teslim kapandı (submission_closed), kişi muaf (assignment_excused) ya da teslim kabul edildi (assignment_accepted)"
//	@Failure		422	{object}	openapi.Problem	"Dosya çağıranın team_submission amacıyla yüklediği, başka bir yere bağlanmamış bir medya değil (file_invalid)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Görevin atamalarını ada göre sıralı verir: ad, soyad, erased, canReview. Sürümler bu listede yoktur.
//	@Description
//	@Description	Yetki: görevin kapsamını yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu bütün atamaları, alt ekibin lideri yalnız kendi alt ekibinin kişilerini görür; DK grubu ya da global:read rolü bütün atamaları okur (canReview false).
//	@ID				listTaskAssignments
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Success		200	{array}	workspace.AssignmentLine
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Atamaları inceleyemiyor ve DK grubu ya da global:read rolü yok, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev yok, kimlik geçersiz, çağıran görevi okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Bir kişinin atamasını bütün sürümleriyle (yeniden eskiye) verir; can (submit, review, comment) çağıranın yapabileceklerini gösterir. Kişinin kendi atamasında canSubmit döner; teslim edemiyorsa nedeni submitRefusal'dadır (task_not_open, assignment_excused, assignment_accepted, submission_closed, not_in_scope).
//	@Description
//	@Description	Yetki: atamanın kişisi; inceleyicileri (görevin kapsamını yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu; kendi alt ekibinin kişisi için alt ekibin lideri); DK grubu ya da global:read rolü (yalnız okur).
//	@ID				getTaskAssignment
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Param			userId	path	string	true	"Atamanın kişisinin kimliği"	format(uuid)
//	@Success		200	{object}	workspace.AssignmentDetail
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev ya da atama yok, kimlik geçersiz, çağıran atamayı okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Kişiye özel teslim tarihini (dueAt) ve muafiyeti (excused) değiştirir; en az biri gönderilmelidir. dueAt gelecekte olmalı ve görevin teslim tarihinden önce olamaz; null uzatmayı geri alır. Muafiyet puanı ve incelemeyi siler; muafiyet geri alınınca atama, sürümü varsa submitted, yoksa assigned olur.
//	@Description
//	@Description	Yetki: kişinin inceleyicisi (görevin kapsamını yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu; kendi alt ekibinin kişisi için alt ekibin lideri). Kimse kendi atamasını değiştiremez.
//	@ID				updateTaskAssignment
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Param			userId	path	string	true	"Atamanın kişisinin kimliği"	format(uuid)
//	@Param			body	body	workspaceAssignmentBody	true	"Uzatma ve/veya muafiyet"
//	@Success		200	{object}	workspace.AssignmentDetail
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, bilinmeyen alan, boş ya da tarih geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"İnceleyici değil, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev ya da atama yok, kimlik geçersiz, çağıran atamayı okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		409	{object}	openapi.Problem	"Görev açık değil (task_not_open)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Atamanın son sürümünü kabul eder (decision: accept) ya da düzeltme ister (return). version incelenen sürümdür ve zorunludur; score yalnız görevde maxScore varsa 0 ile maxScore arasında verilir (null puanı siler); comment en çok 2 000 karakterdir. return ile birlikte dueAt verilirse kişiye uzatma kurallarıyla yeni teslim tarihi verilir; inceleme atamanın konuşmasına da eklenir.
//	@Description
//	@Description	Yetki: kişinin inceleyicisi (görevin kapsamını yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu; kendi alt ekibinin kişisi için alt ekibin lideri). Kimse kendi atamasını inceleyemez.
//	@ID				reviewTaskAssignment
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Param			userId	path	string	true	"Atamanın kişisinin kimliği"	format(uuid)
//	@Param			body	body	workspace.ReviewInput	true	"İnceleme"
//	@Success		200	{object}	workspace.AssignmentDetail
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, bilinmeyen alan ya da alan kuralı bozuk (version, decision, score, comment, dueAt)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"İnceleyici değil, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev ya da atama yok, kimlik geçersiz, çağıran atamayı okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		409	{object}	openapi.Problem	"Görev açık değil (task_not_open), teslim yok (not_submitted) ya da yeni sürüm geldi (submission_changed)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Atamanın konuşmasını eskiden yeniye verir: yazar (authorId, ad; hesabı silinmiş yazarda erased true), body, inceleme kaydıysa decision ve score, createdAt.
//	@Description
//	@Description	Yetki: atamanın kişisi ve inceleyicileri; DK grubu ya da global:read rolü (yalnız okur).
//	@ID				listAssignmentComments
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Param			userId	path	string	true	"Atamanın kişisinin kimliği"	format(uuid)
//	@Success		200	{array}	workspace.Comment
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev ya da atama yok, kimlik geçersiz, çağıran atamayı okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Atamanın konuşmasına 1–2 000 karakterlik yorum ekler.
//	@Description
//	@Description	Yetki: atamanın kişisi ve inceleyicileri.
//	@ID				addAssignmentComment
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Param			userId	path	string	true	"Atamanın kişisinin kimliği"	format(uuid)
//	@Param			body	body	commentBody	true	"Yorum"
//	@Success		201	{object}	workspace.Comment
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, bilinmeyen alan, yorum boş ya da 2 000 karakterden uzun"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Atamanın kişisi ya da inceleyicisi değil, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Görev ya da atama yok, kimlik geçersiz, çağıran atamayı okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		409	{object}	openapi.Problem	"Görev açık değil (task_not_open)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Atamanın sürümlerindeki bir dosya için beş dakika geçerli, token'sız açılan okuma bağlantısı (url, expiresAt) verir. Dosya bu atamanın bir sürümüne ait olmalıdır.
//	@Description
//	@Description	Yetki: atamanın kişisi ve inceleyicileri; DK grubu ya da global:read rolü (yalnız okur).
//	@ID				createSubmissionFileLink
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			taskId	path	string	true	"Görev kimliği"	format(uuid)
//	@Param			userId	path	string	true	"Atamanın kişisinin kimliği"	format(uuid)
//	@Param			mediaId	path	string	true	"Dosyanın medya kimliği"	format(uuid)
//	@Success		201	{object}	media.ReadLink
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Dosya bu atamanın değil, görev ya da atama yok, kimlik geçersiz, çağıran atamayı okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		409	{object}	openapi.Problem	"Dosya taranıyor (media_scanning; retryAfterSeconds)"
//	@Failure		410	{object}	openapi.Problem	"Tarama dosyayı reddetti ve dosya silindi (media_rejected; scanResult)"
//	@Failure		422	{object}	openapi.Problem	"Özel medya bu ortamda kapalı (private_media_disabled)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
