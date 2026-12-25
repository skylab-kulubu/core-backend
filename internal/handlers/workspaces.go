package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// WorkspaceHandler serves the team workspace's routes
// (docs/team-workspace.md). They are mounted only while TEAM_WORKSPACE is
// pilot or on; off, every one is 404.
type WorkspaceHandler struct {
	svc  *workspace.Service
	logf func(string, ...any)
}

func NewWorkspaceHandler(svc *workspace.Service) *WorkspaceHandler {
	return &WorkspaceHandler{svc: svc}
}

// WorkspaceCapabilitiesSource answers the capabilities' workspace field
// (workspace.Service).
type WorkspaceCapabilitiesSource interface {
	CapabilitiesFor(ctx context.Context, p authz.Principal) (workspace.Capabilities, error)
	// NoticesOn reports whether the workspaces have notices (TEAM_NOTICES).
	NoticesOn() bool
}

// decodeStrict reads a JSON body into out: an unknown field, a second
// value or a body that is no object is an error.
func decodeStrict(body []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}
	return nil
}

// workspaceError answers err of a workspace route.
func workspaceError(c fiber.Ctx, err error) error {
	var refused *workspace.ProblemError
	var limited *workspace.RateLimitError
	var ambiguous *workspace.AmbiguousError
	var invalid *workspace.InvalidError
	switch {
	case errors.As(err, &limited):
		seconds := int(math.Ceil(limited.RetryAfter.Seconds()))
		c.Set(fiber.HeaderRetryAfter, strconv.Itoa(seconds))
		return problemWithFields(c, fiber.StatusTooManyRequests, "Too Many Requests",
			"too many wrong codes; try again in a few minutes", workspace.CodeRateLimited, fiber.Map{"retryAfterSeconds": seconds})
	case errors.As(err, &ambiguous):
		return problemWithFields(c, fiber.StatusConflict, "Conflict",
			"the code is open at more than one of your meetings; pick one and send its meetingId", workspace.CodeAmbiguous,
			fiber.Map{"options": ambiguous.Options})
	case errors.As(err, &refused):
		title := http.StatusText(refused.Status)
		return problemWithFields(c, refused.Status, title, refused.Detail, refused.Code, refused.Fields)
	case errors.Is(err, workspace.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, workspace.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.As(err, &invalid) && invalid.Field != "":
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Bad Request", "workspace_invalid", fiber.Map{"field": invalid.Field})
	case errors.Is(err, workspace.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "workspace_invalid")
	case errors.Is(err, teamaudit.ErrUnavailable):
		return problemDetailCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "the audit record cannot be written now", auditUnavailableCode)
	case errors.Is(err, workspace.ErrUnavailable):
		c.Set(fiber.HeaderCacheControl, "no-store")
		c.Set(fiber.HeaderRetryAfter, "30")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "directory_unavailable")
	}
	return err
}

// workspaceCaller is the route's caller; without one, fiber.ErrUnauthorized,
// which the handler returns and the error handler answers 401. The
// route helpers return their refusals as errors, not as an answer already
// written: writing one returns nil, and the handler would go on with an
// empty caller or id and answer again over it (a request without a token
// was 403).
func workspaceCaller(c fiber.Ctx) (authz.Principal, error) {
	p, err := caller(c)
	if err != nil {
		return p, fiber.ErrUnauthorized
	}
	return p, nil
}

// workspaceAnswer writes v as a read's answer, kept by no cache.
func workspaceAnswer(c fiber.Ctx, status int, v any) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.Status(status).JSON(v)
}

// MyWork answers GET /v1/users/me/work.
//
//	@Summary		İşlerim'i getir
//	@Description	Girişli kişinin İşlerim sayfası: çalışma alanı açık olan ve üyesi ya da Lideri olduğu üst ekipler (teams, oradaki rolüyle: leader, subteam_leader, member; Keycloak'tan şimdi okunur), bu ekiplerin bugün (İstanbul) ve sonraki 14 gündeki planlı ve açık toplantılarından kapsamını okuduğu toplantılar (meetings, başlangıca göre; her birinde kendi yoklaması mine ve ekibi team), kendi yoklama oranları (attendanceRates: ekip ve döneme göre Var, Geç, Mazeretli, Yok sayıları; rate = (Var + Geç) / (Var + Geç + Yok), bölünecek yoksa null; current bugünün dönemi; yalnız kapanmış ve arşivde olmayan toplantılar) ve yayımlanmış görevlerdeki açık atamaları (tasks: assigned, submitted, returned; teslim tarihi 30 gün öncesinden sonra olanlar, kişinin kendi teslim tarihine göre; assignment'ta canSubmit ve gerekirse submitRefusal) ve oy verebileceği açık oylamalar (polls: kapanışı en yakın önce; voted kişinin oyu olup olmadığı, ekibi team) ve okuduğu ekip notları (notices: şimdi sabitli ya da son 14 günde yazılmış, en çok 10, sabitlenenler önce, sonra yeniden eskiye, ekibi team; TEAM_NOTICES off iken boş). Ekibi yoksa listeler boş. Başkasının oranını kimse görmez. Yetki: her kişi; servis hesabı 403. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				getMyWork
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{object}	workspace.Work
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"TEAM_WORKSPACE off (rota yok)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/users/me/work [get]
func (h *WorkspaceHandler) MyWork(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	work, err := h.svc.MyWork(c.Context(), p)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, work)
}

// Get answers GET /v1/workspaces/{groupId}.
//
//	@Summary		Çalışma alanı özetini getir
//	@Description	Ekibin çalışma alanı özeti: ekip (team), çağıranın rolü (role: leader bütün ekibi yönetir; privileged ADMIN, YK; subteam_leader bir alt ekibi yönetir; member; reader DK ya da global:read, üye değilse), can (read; manage bütün ekip için; manageSome en az bir alt ekip için), alt ekipler (subTeams, kapsam seçicisi için; canManage her birinin) ve ekip ayarları (settings: lateAfterMinutes, absenceNoticeExcused, memberResources; PUT /v1/groups/{id}/settings yazar). Yetki: çalışma alanını okuyan kişi: ekipte ya da altındaki bir grupta üye, ekibi ya da bir alt ekibini yöneten Lider, Privileged (ADMIN, YK: workspace:manage), Privileged okuyucu (DK, global:read); öteki kişiler ve servis hesabı 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				getWorkspace
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Success		200	{object}	workspace.Summary
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId} [get]
func (h *WorkspaceHandler) Get(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	summary, err := h.svc.Workspace(c.Context(), p, c.Params("groupId"))
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, summary)
}

// ListSeries answers GET /v1/workspaces/{groupId}/meeting-series.
//
//	@Summary		Toplantı serilerini listele
//	@Description	Ekibin haftalık toplantı serilerinden çağıranın kapsamını okuduklarını döner (kapsamın üyesi, yöneten Lider, Privileged, Privileged okuyucu). archived=true yalnız arşivlenmiş serileri verir. Yetki: çalışma alanını okuyan kişi; çalışma alanını okuyamayan kişi (ekipte değil, Lider değil, Privileged değil) ve servis hesabı 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				listMeetingSeries
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			archived	query	string	false	"true: arşivlenmiş seriler"	Enums(true)
//	@Success		200	{array}	workspace.Series
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meeting-series [get]
func (h *WorkspaceHandler) ListSeries(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	series, err := h.svc.ListSeries(c.Context(), p, c.Params("groupId"), c.Query("archived") == "true")
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, series)
}

// CreateSeries answers POST /v1/workspaces/{groupId}/meeting-series.
//
//	@Summary		Toplantı serisi oluştur
//	@Description	Haftalık toplantı serisi açar ve sonraki sekiz haftanın toplantılarını hemen oluşturur (sonra her 15 dakikada iş tamamlar; bitmiş gün oluşturulmaz). Alanlar: weekday 1 (Pazartesi) … 7 (Pazar), startTime "18:00" ve durationMinutes (5–720) İstanbul saatiyle; title 1–120, location en çok 200, onlineUrl http(s) adresi (en çok 500), startsOn gün (verilmezse bugün), endsOn gün (başlangıçtan en çok 400 gün sonra; "" bitişi temizler), leadersIncluded (varsayılan true), scope (ekibin alt ekipleri, en çok 20; boş ya da ekibin kendi kimliği bütün ekip; Lider grubu, alan ya da başka ekip 400 scope_invalid). Kural dışı alan ya da bilinmeyen alan 400. Yetki: verilen kapsamı yöneten Lider (alt ekip Lideri yalnız kendi alt ekibine) ya da Privileged (ADMIN, YK: workspace:manage); üye ve Privileged okuyucu (DK, global:read) 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				createMeetingSeries
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			body	body	workspace.SeriesInput	true	"Seri"
//	@Success		201	{object}	workspace.Series
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, alan kuralı bozuk ya da kapsam geçersiz (scope_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kapsamı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meeting-series [post]
func (h *WorkspaceHandler) CreateSeries(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	var in workspace.SeriesInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	series, err := h.svc.CreateSeries(c.Context(), p, c.Params("groupId"), in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, series)
}

// UpdateSeries answers PATCH /v1/workspaces/{groupId}/meeting-series/{seriesId}.
//
//	@Summary		Toplantı serisini değiştir
//	@Description	Gövdede gönderilen alanları yazar; gönderilmeyen kalır. Alanlar POST'takiyle aynı: weekday 1 (Pazartesi) … 7 (Pazar), startTime "18:00" ve durationMinutes (5–720) İstanbul saatiyle; title 1–120, location en çok 200, onlineUrl http(s) adresi (en çok 500), startsOn gün (verilmezse bugün), endsOn gün (başlangıçtan en çok 400 gün sonra; "" bitişi temizler), leadersIncluded (varsayılan true), scope (ekibin alt ekipleri, en çok 20; boş ya da ekibin kendi kimliği bütün ekip; Lider grubu, alan ya da başka ekip 400 scope_invalid). Değişiklik yalnız seriden geldiği gibi duran, henüz başlamamış planlı gelecek toplantılara yerinde uygulanır (kimlik ve mazeretler kalır); serinin artık olmayan günü mazeretleriyle silinir, yeni gün hemen oluşturulur; tek başına değiştirilmiş, iptal edilmiş ya da yapılmış toplantı kalır. Arşivlenmiş seri 404. Yetki: serinin kapsamını (ve yeni kapsamı) yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); kaydı okuyamayana 404, okuyup yönetemeyene 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				updateMeetingSeries
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			seriesId	path	string	true	"Seri kimliği"	format(uuid)
//	@Param			body	body	workspace.SeriesInput	true	"Değişecek alanlar"
//	@Success		200	{object}	workspace.Series
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, alan kuralı bozuk ya da kapsam geçersiz (scope_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Seriyi ya da yeni kapsamı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Seri yok, arşivde, kimlik geçersiz ya da okunamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meeting-series/{seriesId} [patch]
func (h *WorkspaceHandler) UpdateSeries(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	id, err := uuid.Parse(c.Params("seriesId"))
	if err != nil {
		return problem(c, fiber.StatusNotFound, "Not Found")
	}
	var in workspace.SeriesInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	series, err := h.svc.UpdateSeries(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, series)
}

// ArchiveSeries answers DELETE /v1/workspaces/{groupId}/meeting-series/{seriesId}.
//
//	@Summary		Toplantı serisini arşivle
//	@Description	Seriyi durdurur: artık toplantı oluşturmaz; kimsenin tek başına değiştirmediği gelecek toplantıları da arşivlenir, yapılmışlar kalır. Arşivlenmiş seri 404. Yetki: serinin kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); kaydı okuyamayana 404, okuyup yönetemeyene 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				archiveMeetingSeries
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			seriesId	path	string	true	"Seri kimliği"	format(uuid)
//	@Success		204	"Arşivlendi"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Seriyi yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Seri yok, arşivde, kimlik geçersiz ya da okunamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meeting-series/{seriesId} [delete]
func (h *WorkspaceHandler) ArchiveSeries(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	id, err := uuid.Parse(c.Params("seriesId"))
	if err != nil {
		return problem(c, fiber.StatusNotFound, "Not Found")
	}
	if err := h.svc.ArchiveSeries(c.Context(), p, c.Params("groupId"), id); err != nil {
		return workspaceError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// ListMeetings answers GET /v1/workspaces/{groupId}/meetings?from=&to=&
// status=&season=&series=&scope=&archived=.
//
//	@Summary		Toplantıları listele
//	@Description	Ekibin toplantılarından çağıranın kapsamını okuduklarını başlangıca göre döner; her birinde can (manage, self) ve kapsamındaysa kendi yoklaması mine. Süzgeçler: from ve to RFC 3339 zaman (from'dan sonra biten, to'dan önce başlayan), status virgüllü liste (scheduled, open, closed, cancelled), season ve series kimlik, scope bir grup kimliği (ekibin kendi kimliği: bütün ekibin toplantıları), archived=true yalnız arşivlenmişler. Geçersiz süzgeç 400. Yetki: çalışma alanını okuyan kişi; çalışma alanını okuyamayan kişi (ekipte değil, Lider değil, Privileged değil) ve servis hesabı 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				listWorkspaceMeetings
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			from	query	string	false	"Bu zamandan sonra bitenler (RFC 3339)"	format(date-time)
//	@Param			to	query	string	false	"Bu zamandan önce başlayanlar (RFC 3339)"	format(date-time)
//	@Param			status	query	string	false	"Virgüllü durum listesi: scheduled, open, closed, cancelled"
//	@Param			season	query	string	false	"Dönem kimliği"	format(uuid)
//	@Param			series	query	string	false	"Seri kimliği"	format(uuid)
//	@Param			scope	query	string	false	"Kapsamında bu grup olan toplantılar; ekibin kendi kimliği bütün ekibinkiler"	format(uuid)
//	@Param			archived	query	string	false	"true: arşivlenmiş toplantılar"	Enums(true)
//	@Success		200	{array}	workspace.MeetingView
//	@Failure		400	{object}	openapi.Problem	"Süzgeç geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meetings [get]
func (h *WorkspaceHandler) ListMeetings(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	var q workspace.MeetingQuery
	for name, target := range map[string]**time.Time{"from": &q.From, "to": &q.To} {
		if raw := strings.TrimSpace(c.Query(name)); raw != "" {
			t, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				return badQuery(c, name)
			}
			*target = &t
		}
	}
	for name, target := range map[string]**uuid.UUID{"season": &q.SeasonID, "series": &q.SeriesID} {
		if raw := strings.TrimSpace(c.Query(name)); raw != "" {
			id, err := uuid.Parse(raw)
			if err != nil {
				return badQuery(c, name)
			}
			*target = &id
		}
	}
	if raw := strings.TrimSpace(c.Query("status")); raw != "" {
		for _, item := range strings.Split(raw, ",") {
			st := workspace.Status(strings.TrimSpace(item))
			switch st {
			case workspace.StatusScheduled, workspace.StatusOpen, workspace.StatusClosed, workspace.StatusCancelled:
				q.Statuses = append(q.Statuses, st)
			default:
				return badQuery(c, "status")
			}
		}
	}
	if raw := strings.TrimSpace(c.Query("scope")); raw != "" {
		if _, err := uuid.Parse(raw); err != nil {
			return badQuery(c, "scope")
		}
		q.Scope = raw
	}
	q.Archived = c.Query("archived") == "true"
	meetings, err := h.svc.ListMeetings(c.Context(), p, c.Params("groupId"), q)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, meetings)
}

// CreateMeeting answers POST /v1/workspaces/{groupId}/meetings.
//
//	@Summary		Toplantı oluştur
//	@Description	Seriden bağımsız tek toplantı açar (status scheduled). Alanlar: title 1–120, startsAt (yeni toplantıda zorunlu), endsAt ya da durationMinutes (5–720 dakika), location en çok 200, onlineUrl http(s) adresi (en çok 500), agenda HTML'siz Markdown metni (en çok 10 000), leadersIncluded (Liderler bekleniyor mu; varsayılan true), scope (ekibin alt ekipleri, en çok 20; boş bütün ekip; geçersiz grup 400 scope_invalid). Dönemi başlangıcının düştüğü dönem, yoksa etkin dönem; geç kalma süresi ekibin ayarından kopyalanır. Kural dışı ya da bilinmeyen alan 400. Yetki: verilen kapsamı yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); üye ve Privileged okuyucu (DK, global:read) 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				createWorkspaceMeeting
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			body	body	workspace.MeetingInput	true	"Toplantı"
//	@Success		201	{object}	workspace.MeetingView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, alan kuralı bozuk, startsAt ya da süre yok, kapsam geçersiz (scope_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kapsamı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meetings [post]
func (h *WorkspaceHandler) CreateMeeting(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	var in workspace.MeetingInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	m, err := h.svc.CreateMeeting(c.Context(), p, c.Params("groupId"), in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, m)
}

// meetingRoute is the caller and the route's meeting id; a written answer
// otherwise.
func meetingRoute(c fiber.Ctx) (authz.Principal, uuid.UUID, error) {
	p, err := workspaceCaller(c)
	if err != nil {
		return p, uuid.Nil, err
	}
	id, err := uuid.Parse(c.Params("meetingId"))
	if err != nil {
		return p, uuid.Nil, fiber.ErrNotFound
	}
	return p, id, nil
}

// GetMeeting answers GET /v1/workspaces/{groupId}/meetings/{meetingId}.
//
//	@Summary		Toplantıyı getir
//	@Description	Toplantı; can.manage çağıranın yönetip yönetmediği, can.self kapsamında olup olmadığı (kendi katılımı ve mazereti), mine kendi yoklaması (kapsam dışındaysa null; awaitingCode: yoklama açık ve satırı yok). Yetki: toplantının kapsamını okuyan kişi (kapsamın üyesi, yöneten Lider, Privileged, Privileged okuyucu); kapsamı okuyamayana 404, çalışma alanını okuyamayana ve servis hesabına 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				getWorkspaceMeeting
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Success		200	{object}	workspace.MeetingView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz ya da kişi toplantıyı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meetings/{meetingId} [get]
func (h *WorkspaceHandler) GetMeeting(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	m, err := h.svc.GetMeeting(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, m)
}

// UpdateMeeting answers PATCH /v1/workspaces/{groupId}/meetings/{meetingId}.
//
//	@Summary		Toplantıyı değiştir
//	@Description	Gövdede gönderilen alanları yazar; gönderilmeyen kalır. Alanlar POST'takiyle aynı: title 1–120, startsAt (yeni toplantıda zorunlu), endsAt ya da durationMinutes (5–720 dakika), location en çok 200, onlineUrl http(s) adresi (en çok 500), agenda HTML'siz Markdown metni (en çok 10 000), leadersIncluded (Liderler bekleniyor mu; varsayılan true), scope (ekibin alt ekipleri, en çok 20; boş bütün ekip; geçersiz grup 400 scope_invalid). Zaman, kapsam ve leadersIncluded yalnız toplantı scheduled iken değişir; kapanmış, iptal edilmiş ya da arşivlenmiş toplantı 409 meeting_not_editable (araya başka değişiklik girdiyse de). Seriden gelen toplantı böyle değişince detached olur: serinin değişiklikleri artık ona ulaşmaz. Yetki: toplantının kapsamını (ve yeni kapsamı) yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); kaydı okuyamayana 404, okuyup yönetemeyene 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				updateWorkspaceMeeting
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Param			body	body	workspace.MeetingInput	true	"Değişecek alanlar"
//	@Success		200	{object}	workspace.MeetingView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, alan kuralı bozuk ya da kapsam geçersiz (scope_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Toplantıyı ya da yeni kapsamı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz ya da kişi toplantıyı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Toplantı değiştirilemez (meeting_not_editable)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meetings/{meetingId} [patch]
func (h *WorkspaceHandler) UpdateMeeting(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	var in workspace.MeetingInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	m, err := h.svc.UpdateMeeting(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, m)
}

// CancelMeeting answers POST …/meetings/{meetingId}/cancel.
//
//	@Summary		Toplantıyı iptal et
//	@Description	Planlı (scheduled) toplantıyı iptal eder; başka durumda 409 meeting_not_scheduled. Serinin iptal edilen günü bir daha oluşturulmaz. Arşivlenmiş toplantı 404. Yetki: toplantının kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); kaydı okuyamayana 404, okuyup yönetemeyene 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				cancelWorkspaceMeeting
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Success		200	{object}	workspace.MeetingView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Toplantıyı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, arşivde, kimlik geçersiz ya da kişi toplantıyı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Toplantı planlı değil (meeting_not_scheduled)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meetings/{meetingId}/cancel [post]
func (h *WorkspaceHandler) CancelMeeting(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	m, err := h.svc.CancelMeeting(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, m)
}

// RestoreMeeting answers POST …/meetings/{meetingId}/restore.
//
//	@Summary		Toplantının iptalini geri al
//	@Description	İptal edilmiş toplantıyı yeniden planlı yapar; iptal edilmemişse 409 meeting_not_cancelled, araya başka değişiklik girdiyse 409 meeting_not_scheduled. Arşivlenmiş toplantı 404. Yetki: toplantının kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); kaydı okuyamayana 404, okuyup yönetemeyene 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				restoreWorkspaceMeeting
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Success		200	{object}	workspace.MeetingView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Toplantıyı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, arşivde, kimlik geçersiz ya da kişi toplantıyı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Toplantı iptal edilmemiş (meeting_not_cancelled) ya da araya değişiklik girdi (meeting_not_scheduled)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meetings/{meetingId}/restore [post]
func (h *WorkspaceHandler) RestoreMeeting(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	m, err := h.svc.RestoreMeeting(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, m)
}

// CheckIn answers POST /v1/workspaces/check-in {code, via?, meetingId?}.
//
//	@Summary		Yoklama koduyla katıl
//	@Description	Toplantı ekranındaki altı haneli yoklama koduyla kişinin kendi yoklamasını yazar. Kod kişinin şu anki ekiplerinin açık toplantılarında aranır, sonra toplantının kapsamı denetlenir. Başlangıç artı toplantının lateAfterMinutes'ından sonra late, önce present. Kişinin satırı zaten varsa (kendi katılımı ya da yöneticinin işareti) değişmez: 200 ve already true. via: code (yazıldı, varsayılan) ya da qr. Kod kişinin iki toplantısında birden açıksa 409 ambiguous: options alanındaki toplantılardan birinin kimliği meetingId ile yeniden gönderilir. Yanlış kod 422 code_invalid (altı hane değil ya da hiçbir açık toplantıda yok) ve sayılır: son on dakikada beş yanlış koddan sonra 429 rate_limited (Retry-After başlığı ve retryAfterSeconds alanı). Sayılmayanlar: açık toplantının önceki dilimden gerçek kodu (422 code_expired, 10 dakikaya kadar), son 10 dakikada kapanmış toplantının kodu (409 meeting_closed), kapsam dışı (403 not_in_scope), hesabının silinmesi istenmiş ya da anonimleştirilmiş kişi (409 not_expected, satır yazılmaz). Bilinmeyen gövde alanı 400. Yetki: her kişi; servis hesabı 403. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				checkInToMeeting
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body	workspace.CheckInInput	true	"Kod, isteğe bağlı via ve meetingId"
//	@Success		200	{object}	workspace.CheckInResult
//	@Header			429	{integer}	Retry-After	"Yeniden denemeden önce beklenecek saniye"
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, bilinmeyen alan ya da via geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Servis hesabı ya da kişi toplantının kapsamında değil (not_in_scope)"
//	@Failure		404	{object}	openapi.Problem	"TEAM_WORKSPACE off (rota yok)"
//	@Failure		409	{object}	openapi.Problem	"Toplantının yoklaması kapandı (meeting_closed), hesap silinmekte (not_expected) ya da kod iki toplantıda açık (ambiguous; options)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Kod geçersiz (code_invalid) ya da eski dilimin kodu (code_expired)"
//	@Failure		429	{object}	openapi.Problem	"Son on dakikada beş yanlış kod (rate_limited; retryAfterSeconds)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/check-in [post]
func (h *WorkspaceHandler) CheckIn(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	var in workspace.CheckInInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	result, err := h.svc.CheckIn(c.Context(), p, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, result)
}

// OpenAttendance answers POST …/meetings/{meetingId}/open.
//
//	@Summary		Yoklamayı aç
//	@Description	Planlı toplantının yoklamasını açar (status open) ve yoklama kodunun sırrını üretir; başlangıçtan en erken 15 dakika önce (önce 409 attendance_not_yet), başka durumda ya da arşivliyse 409 meeting_not_scheduled. Yetki: toplantının kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); kaydı okuyamayana 404, okuyup yönetemeyene 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				openMeetingAttendance
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Success		200	{object}	workspace.MeetingView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Toplantıyı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz ya da kişi toplantıyı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Toplantı planlı değil (meeting_not_scheduled) ya da henüz erken (attendance_not_yet)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meetings/{meetingId}/open [post]
func (h *WorkspaceHandler) OpenAttendance(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	m, err := h.svc.OpenAttendance(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, m)
}

// CloseAttendance answers POST …/meetings/{meetingId}/close.
//
//	@Summary		Yoklamayı kapat
//	@Description	Açık yoklamayı kapatır (status closed); açık değilse 409 meeting_not_open. Kapsamdaki kişiler Keycloak'tan şimdi okunur ve dondurulur: satırı olmayan absent (source close) olur, mazeret bildirmişse ve ekip mazereti sayıyorsa excused (source notice). Liderler toplantı leadersIncluded false demedikçe sayılır. Kapanan toplantı yeniden açılmaz; satırları işaret almaya devam eder. Keycloak'tan kesin cevap alınamazsa yoklama açık kalır (503). Yetki: toplantının kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); kaydı okuyamayana 404, okuyup yönetemeyene 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				closeMeetingAttendance
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Success		200	{object}	workspace.MeetingView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Toplantıyı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz ya da kişi toplantıyı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Yoklama açık değil (meeting_not_open)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meetings/{meetingId}/close [post]
func (h *WorkspaceHandler) CloseAttendance(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	m, err := h.svc.CloseAttendance(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, m)
}

// Code answers GET …/meetings/{meetingId}/code.
//
//	@Summary		Yoklama kodunu getir
//	@Description	Açık yoklamanın şu anki altı haneli kodu: toplantının sırrıyla toplantı kimliği ve 30 saniyelik dilim üzerinden HMAC-SHA256 (HOTP kırpması). Şu anki ve bir önceki dilimin kodu kabul edilir; kod saklanmaz. validUntil kodun ekrandan kalkacağı an, secondsLeft kalan saniye; panel yoklar ve QR'ı kendi çizer. Yoklama açık değilse 409 meeting_not_open. Yetki: toplantının kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); üye ve Privileged okuyucu (DK, global:read) 403; kaydı okuyamayana 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				getMeetingCode
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Success		200	{object}	workspace.Code
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Toplantıyı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz ya da kişi toplantıyı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Yoklama açık değil (meeting_not_open)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meetings/{meetingId}/code [get]
func (h *WorkspaceHandler) Code(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	code, err := h.svc.Code(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, code)
}

// Attendance answers GET …/meetings/{meetingId}/attendance.
//
//	@Summary		Yoklama listesini getir
//	@Description	counts (present, late, excused, absent, pending, notices) toplantıyı okuyan herkese. rows (her kişinin userId, adı, status, source, markedAt, notice; ada göre) yalnız toplantıyı yönetene ve Privileged okuyucuya (DK, global:read); kimse yoksa []; üyeye null. mine çağıranın kendi yoklaması (kapsamında ya da satırı varsa). Yoklama kapanmadıkça kapsamda olup satırı olmayan kişi pending (hesabının silinmesi istenmiş ya da anonimleştirilmiş kişi hariç). notices yalnız listedeki kişilerin mazeretlerini sayar. Yetki: toplantıyı okuyan kişi; kaydı okuyamayana 404, çalışma alanını okuyamayana ve servis hesabına 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				getMeetingAttendance
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Success		200	{object}	workspace.AttendanceView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz ya da kişi toplantıyı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meetings/{meetingId}/attendance [get]
func (h *WorkspaceHandler) Attendance(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	view, err := h.svc.Attendance(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, view)
}

// AttendanceChanges answers GET …/meetings/{meetingId}/attendance/changes.
//
//	@Summary		Yoklama değişikliklerini listele
//	@Description	Yöneticilerin yoklama işaretleri: kişi, eski ve yeni durum, kim (changedBy), ne zaman ve dayanak (basis: leader ya da privileged). Yetki: toplantıyı yöneten Lider, Privileged (ADMIN, YK: workspace:manage) ve Privileged okuyucu (DK, global:read); üye 403, kaydı okuyamayana 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				listAttendanceChanges
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Success		200	{array}	workspace.Change
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Yöneten ya da Privileged okuyucu değil, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz ya da kişi toplantıyı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meetings/{meetingId}/attendance/changes [get]
func (h *WorkspaceHandler) AttendanceChanges(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	changes, err := h.svc.Changes(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, changes)
}

type markBody struct {
	Status workspace.AttendanceStatus `json:"status"`
} //	@name	WorkspaceMarkBody

// Mark answers PUT …/meetings/{meetingId}/attendance/{userId} {status}.
//
//	@Summary		Kişinin yoklamasını işaretle
//	@Description	Bir kişinin yoklama durumunu yazar (present, late, excused, absent; pending olmaz, 400). Yoklama açıkken kapsamda olan ya da satırı olan kişiye; kapandıktan sonra yalnız satırı olana (sonradan katılan beklenmez); hesabının silinmesi istenmiş ya da anonimleştirilmiş kişiye asla (409 not_expected). Yoklama açık ya da kapalı değilse 409 meeting_not_open. Her değişiklik eski ve yeni durum, kim ve dayanakla saklanır (attendance/changes). Yetki: toplantının kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); üye ve Privileged okuyucu (DK, global:read) 403; kaydı okuyamayana 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				markAttendance
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Param			userId	path	string	true	"İşaretlenen kişinin kimliği"	format(uuid)
//	@Param			body	body	markBody	true	"Yeni durum"
//	@Success		200	{object}	workspace.AttendanceRow
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, bilinmeyen alan ya da durum geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Toplantıyı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz ya da kişi toplantıyı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Yoklama açık ya da kapalı değil (meeting_not_open) ya da kişi beklenmiyor (not_expected)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meetings/{meetingId}/attendance/{userId} [put]
func (h *WorkspaceHandler) Mark(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	userID, err := uuid.Parse(c.Params("userId"))
	if err != nil {
		return problem(c, fiber.StatusNotFound, "Not Found")
	}
	var body markBody
	if err := decodeStrict(c.Body(), &body); err != nil {
		return badBody(c)
	}
	row, err := h.svc.Mark(c.Context(), p, c.Params("groupId"), id, userID, body.Status)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, row)
}

type noticeBody struct {
	Note string `json:"note"`
} //	@name	WorkspaceNoticeBody

// PutNotice answers PUT …/meetings/{meetingId}/absence-notice {note}.
//
//	@Summary		Mazeret bildir
//	@Description	Çağıranın kendi mazeretini yazar ya da değiştirir: tek satır, en çok 200 karakterlik not (boş olabilir; gövde de boş olabilir). Neden alanı yoktur; sağlık bilgisi yazılmamalı (KVKK). Not toplantıdan 30 gün sonra silinir. Ekip mazereti sayıyorsa kapanışta excused olur. Toplantı scheduled ya da open değilse (kapanmış, iptal) 409 meeting_not_editable. Yetki: toplantının kapsamındaki kişi (kendisi); kapsam dışı ve Privileged olarak okuyan 403, kaydı okuyamayana 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				putAbsenceNotice
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Param			body	body	noticeBody	false	"Not; gövde gönderilmeyebilir"
//	@Success		200	{object}	workspace.Notice
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, bilinmeyen alan ya da not 200 karakterden uzun"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kişi toplantının kapsamında değil, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz ya da kişi toplantıyı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Toplantının yoklaması kapandı ya da toplantı iptal (meeting_not_editable)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meetings/{meetingId}/absence-notice [put]
func (h *WorkspaceHandler) PutNotice(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	var body noticeBody
	if len(bytes.TrimSpace(requestBody(c))) > 0 {
		if err := decodeStrict(c.Body(), &body); err != nil {
			return badBody(c)
		}
	}
	notice, err := h.svc.PutNotice(c.Context(), p, c.Params("groupId"), id, body.Note)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, notice)
}

// DeleteNotice answers DELETE …/meetings/{meetingId}/absence-notice.
//
//	@Summary		Mazereti geri al
//	@Description	Çağıranın kendi mazeretini siler; mazeret yoksa 404. Toplantı scheduled ya da open değilse (kapanmış, iptal) 409 meeting_not_editable. Yetki: toplantının kapsamındaki kişi (kendisi); kapsam dışı 403, kaydı okuyamayana 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				deleteAbsenceNotice
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Success		204	"Silindi"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kişi toplantının kapsamında değil, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Mazeret yok, toplantı yok, kimlik geçersiz ya da kişi toplantıyı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Toplantının yoklaması kapandı ya da toplantı iptal (meeting_not_editable)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/meetings/{meetingId}/absence-notice [delete]
func (h *WorkspaceHandler) DeleteNotice(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	if err := h.svc.DeleteNotice(c.Context(), p, c.Params("groupId"), id); err != nil {
		return workspaceError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}
