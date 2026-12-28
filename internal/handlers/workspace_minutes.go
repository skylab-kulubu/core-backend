package handlers

import (
	"strings"
	"unicode/utf8"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// The minutes of a team meeting (docs/team-workspace.md "Minutes").

// GetMinutes answers GET …/meetings/{meetingId}/minutes.
//
//	@Summary		Toplantının tutanağını getir
//	@Description	Tutanak: state (none, draft, published), version (yazarken ve yayımlarken gönderilir; tutanak yokken 0), notes (Markdown) ve decisions, yazıldığı gibi: içindeki HTML ayıklanmaz, istemci onu düz metin olarak gösterir. author ilk yazan, chair toplantıyı yöneten (belirtilmemişse null), correctedAt ve correctedBy yayından sonraki son düzeltme (yoksa null), actionItems tutanaktan doğan görevler (taskId, title, dueAt, assignee; archived: yayından sonra arşivlendi, yayından önce arşivlenen listede yok) ve yoklamadan gelen participants (counts duruma göre sayılar; people Var ve Geç olanlar). Yayımlanmış tutanağı toplantının kapsamını okuyan herkes okur; participants.people yalnız yöneticiye ve Privileged okuyucuya, ötekilere null. Bir kişinin userId'si null ise erased hesabının silindiğini, removed kaydın kişiyi tuttuğu sürenin dolduğunu söyler. Yayımlanmadan yalnız toplantıyı yönetenler okur (tutanak yoksa state none); toplantıyı okuyan başka herkese, Privileged okuyucuya da, taslak olsun olmasın aynı 404 minutes_not_published. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				getWorkspaceMeetingMinutes
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Success		200	{object}	workspace.MinutesView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Tutanak yayımlanmadı (minutes_not_published); toplantı yok, kimlik geçersiz ya da kişi toplantıyı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meetings/{meetingId}/minutes [get]
func (h *WorkspaceHandler) GetMinutes(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	v, err := h.svc.Minutes(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, v)
}

// WriteMinutes answers PUT …/meetings/{meetingId}/minutes.
//
//	@Summary		Toplantının tutanağını yaz
//	@Description	Tutanağı bütünüyle değiştirir. Zorunlu: version okunan son sürüm (ilk yazışta 0), notes Markdown (en çok 20 000 karakter), decisions en çok 50 karar (her biri tek satır, en çok 500; boşlar atılır). HTML ayıklanmaz; istemci metni düz metin olarak gösterir. İsteğe bağlı chairId toplantıyı yöneten kişi: ekipteki biri, isteği yapanın kendisi ya da zaten yazılı olan (değilse 400 people_invalid); gönderilmezse kimse yazılmaz. Arada başkası yazdıysa 409 minutes_changed: yeniden okunur. Toplantı başladıktan (ya da yoklama açıldıktan) sonra yazılır (409 meeting_not_begun); iptal edilmiş toplantıya yazılmaz (409 meeting_cancelled). Yayımlanmış tutanak da değişir ve yayında kalır; metin değiştiyse correctedAt ve correctedBy yazılır. Yetki: toplantının kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); toplantıyı okuyamayana 404, okuyup yönetemeyene (Privileged okuyucu DK dahil) 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				writeWorkspaceMeetingMinutes
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Param			body	body	workspace.MinutesInput	true	"Tutanak"
//	@Success		200	{object}	workspace.MinutesView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı (invalid_body), alan eksik (field_required), geçersiz (field_invalid) ya da uzun (field_too_long, max), karar fazla (too_many_decisions), yöneten ekipte değil (people_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Toplantıyı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz ya da kişi toplantıyı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Tutanak arada değişti (minutes_changed), toplantı başlamadı (meeting_not_begun) ya da iptal (meeting_cancelled)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meetings/{meetingId}/minutes [put]
func (h *WorkspaceHandler) WriteMinutes(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	var in workspace.MinutesInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	v, err := h.svc.WriteMinutes(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, v)
}

// PublishMinutes answers POST …/meetings/{meetingId}/minutes/publish.
//
//	@Summary		Toplantının tutanağını yayımla
//	@Description	Tutanağın okunan sürümünü (version, zorunlu) toplantının kapsamına açar ve sürümü artırır; arada başkası yazdıysa yayımlanmaz (409 minutes_changed), yeniden okunur. Notu ve kararı olmayan tutanak yayımlanmaz (409 minutes_empty); yayımlanmış tutanak yeniden yayımlanmaz (409 minutes_published) ve yayından kalkmaz. Yetki: toplantının kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); toplantıyı okuyamayana 404, okuyup yönetemeyene (Privileged okuyucu DK dahil) 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				publishWorkspaceMeetingMinutes
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Param			body	body	workspace.PublishInput	true	"Yayımlanan sürüm"
//	@Success		200	{object}	workspace.MinutesView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı (invalid_body), sürüm eksik (field_required) ya da geçersiz (field_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Toplantıyı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz ya da kişi toplantıyı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Tutanak arada değişti (minutes_changed), boş (minutes_empty), yayımlanmış (minutes_published), toplantı başlamadı (meeting_not_begun) ya da iptal (meeting_cancelled)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meetings/{meetingId}/minutes/publish [post]
func (h *WorkspaceHandler) PublishMinutes(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	var in workspace.PublishInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	v, err := h.svc.PublishMinutes(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, v)
}

// CreateActionItem answers POST …/meetings/{meetingId}/minutes/action-items.
//
//	@Summary		Aksiyon maddesini göreve çevir
//	@Description	Aksiyon maddesinden tek adımda yayımlanmış bir görev açar: title (1–120), userId (toplantının kapsamında şimdi olan kişi, Liderler dahil; değilse 400 people_invalid), dueAt (RFC 3339, ileride; geçmişse 409 task_due_passed), isteğe bağlı description (Markdown, en çok 10 000). Görevin kapsamı toplantınınki, teslim türü none (Tamamladım), sourceMeeting'i bu toplantıdır; kişi görev bildirimini alır. Görev bundan sonra görev uçlarıyla değişir ve arşivlenir. Toplantı başladıktan sonra (409 meeting_not_begun), iptal edilmemişse (409 meeting_cancelled); tutanağın yazılmış ya da yayımlanmış olması gerekmez. Idempotency-Key gönderilirse aynı kişinin bu toplantıda aynı anahtarla yinelediği istek ikinci görev açmaz, ilkini döner; gövde ilkinden farklıysa 409 idempotency_conflict (gövde her değiştiğinde yeni anahtar üretilir). Anahtarın ve gövdenin yalnız özeti, 30 gün saklanır. Yetki: toplantının kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); toplantıyı okuyamayana 404, okuyup yönetemeyene (Privileged okuyucu DK dahil) 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				createWorkspaceMeetingActionItem
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Param			Idempotency-Key	header	string	false	"İsteğin tekrar anahtarı, en çok 128 karakter"
//	@Param			body	body	workspace.ActionItemInput	true	"Aksiyon maddesi"
//	@Success		201	{object}	workspace.TaskView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı (invalid_body), alan eksik (field_required) ya da uzun (field_too_long, max), kişi kapsamda değil (people_invalid), Idempotency-Key 128 karakterden uzun (request_key_too_long)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Toplantıyı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz ya da kişi toplantıyı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Son tarih geçmiş (task_due_passed), toplantı başlamadı (meeting_not_begun), iptal (meeting_cancelled) ya da aynı anahtar farklı gövdeyle kullanılmış (idempotency_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meetings/{meetingId}/minutes/action-items [post]
func (h *WorkspaceHandler) CreateActionItem(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	var in workspace.ActionItemInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	t, err := h.svc.CreateActionItem(c.Context(), p, c.Params("groupId"), id, in, c.Get("Idempotency-Key"))
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, t)
}

// SearchMinutes answers GET /v1/workspaces/{groupId}/minutes.
//
//	@Summary		Tutanaklarda ara
//	@Description	Çalışma alanının tutanakları, en yeni toplantı önce, en çok 200. q toplantının başlığında ve gündeminde, tutanağın notlarında ve kararlarında aranır; büyük-küçük harf ve Türkçe harf farkı gözetilmez (cozum, Çözüm'ü bulur). excerpt metnin geçtiği ilk satırdır (en çok 200 karakter); metin yalnız başlıktaysa ya da q yoksa boş. Yetki: yayımlanmış tutanağı toplantının kapsamını okuyan kişi (kapsamın üyesi, kapsamı yöneten Lider, Privileged: ADMIN, YK, DK, global:read), taslağı yalnız toplantıyı yönetenler görür. Çalışma alanını okuyamayana ve servis hesabına 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				searchWorkspaceMinutes
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			q	query	string	false	"Aranan metin (en çok 100 karakter)"
//	@Param			season	query	string	false	"Yalnız bu dönemin toplantıları"	format(uuid)
//	@Success		200	{array}	workspace.FoundMinutes
//	@Failure		400	{object}	openapi.Problem	"Sorgu değeri geçersiz (invalid_query, param)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/minutes [get]
func (h *WorkspaceHandler) SearchMinutes(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	q := workspace.MinutesQuery{Text: strings.TrimSpace(c.Query("q"))}
	if !utf8.ValidString(q.Text) || strings.ContainsRune(q.Text, 0) || utf8.RuneCountInString(q.Text) > workspace.MaxMinutesQuery {
		return badQuery(c, "q")
	}
	if raw := strings.TrimSpace(c.Query("season")); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return badQuery(c, "season")
		}
		q.SeasonID = &id
	}
	found, err := h.svc.SearchMinutes(c.Context(), p, c.Params("groupId"), q)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, found)
}
