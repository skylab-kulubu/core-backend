package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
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
	return &WorkspaceHandler{svc: svc, logf: log.Printf}
}

// WorkspaceCapabilitiesSource answers the capabilities' workspace field
// (workspace.Service).
type WorkspaceCapabilitiesSource interface {
	CapabilitiesFor(ctx context.Context, p authz.Principal) (workspace.Capabilities, error)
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
		return problemDetailCode(c, refused.Status, title, refused.Detail, refused.Code)
	case errors.Is(err, workspace.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, workspace.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, workspace.ErrInvalid):
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Summary		Kendi işlerini getir
//	@Description	Çağıran kişinin çalışma alanı açık ekiplerdeki işlerini tek yanıtta verir: üyesi ya da lideri olduğu üst ekipler ve oradaki rolü (teams), bu ekiplerin bugünden (İstanbul saati) 14 gün sonrasına kadarki planlı ve yoklaması açık toplantıları (meetings, başlangıca göre; her birinde kendi yoklaması mine), ekip ve döneme göre yoklama oranları (attendanceRates) ve yayımlanmış görevlerdeki açık atamaları (tasks). Yoklama oranı (Var + Geç) / (Var + Geç + Yok) olarak yalnız kapanmış ve arşivlenmemiş toplantılardan hesaplanır; payda sıfırsa null'dur. tasks, kişiye özel teslim tarihi 30 günden daha önce geçmemiş assigned, submitted ve returned atamaları içerir; ekibi olmayan kişide listeler boştur.
//	@Description
//	@Description	Yetki: kişi token'ı; ek rol gerekmez, yalnız kendi verisi için. Servis hesabı 403 alır.
//	@ID				getMyWork
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{object}	workspace.Work
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Servis hesabı token'ı"
//	@Failure		404	{object}	openapi.Problem	"Özellik bu ortamda kapalı"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Ekibin çalışma alanı özetini verir: ekip (team), çağıranın rolü (role), yapabilecekleri (can: read; manage bütün ekip için; manageSome en az bir alt ekip için), alt ekipler ve her birini yönetip yönetemediği (subTeams, canManage) ve ekip ayarları (settings: lateAfterMinutes, absenceNoticeExcused). role değerleri: leader (ekibi yönetir), subteam_leader (bir alt ekibi yönetir), member, privileged (workspace:manage rolü, ADMIN ya da YK grubu), reader (ekipte olmayan DK grubu üyesi ya da global:read rolü). Ayarlar PUT /v1/groups/{id}/settings ile değişir.
//	@Description
//	@Description	Yetki: ekibin ya da altındaki bir grubun üyesi, ekibi ya da bir alt ekibini yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur).
//	@ID				getWorkspace
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Success		200	{object}	workspace.Summary
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da ekipte çalışma alanı kapalı"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Ekibin haftalık toplantı serilerinden çağıranın okuyabildiklerini döner. archived=true yalnız arşivlenmiş serileri verir.
//	@Description
//	@Description	Yetki: ekibin ya da altındaki bir grubun üyesi, ekibi ya da bir alt ekibini yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur).
//	@ID				listMeetingSeries
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			archived	query	string	false	"true: arşivlenmiş seriler"	Enums(true)
//	@Success		200	{array}	workspace.Series
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da ekipte çalışma alanı kapalı"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Haftalık toplantı serisi açar ve sonraki sekiz haftanın toplantılarını hemen oluşturur; seri sürdükçe sekiz haftalık pencere düzenli olarak tamamlanır, geçmiş günlere toplantı oluşturulmaz. Alanlar: weekday 1 (Pazartesi)–7 (Pazar); startTime (ör. "18:00") ve durationMinutes (5–720) İstanbul saatiyle; title 1–120 karakter; location en çok 200 karakter; onlineUrl en çok 500 karakterlik http(s) adresi; startsOn gün (verilmezse bugün); endsOn gün, başlangıçtan en çok 400 gün sonra ("" bitişi siler); leadersIncluded (varsayılan true); scope ekibin en çok 20 alt ekibi (boş ya da ekibin kendi kimliği bütün ekip demektir). Bilinmeyen alan kabul edilmez.
//	@Description
//	@Description	Yetki: verilen kapsamı yöneten lider (alt ekibin lideri yalnız kendi alt ekibi için), workspace:manage rolü, ADMIN ya da YK grubu.
//	@ID				createMeetingSeries
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			body	body	workspace.SeriesInput	true	"Seri"
//	@Success		201	{object}	workspace.Series
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, alan kuralı bozuk ya da kapsam geçersiz (scope_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kapsamı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da ekipte çalışma alanı kapalı"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
//	@Router			/workspaces/{groupId}/meeting-series [post]
func (h *WorkspaceHandler) CreateSeries(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	var in workspace.SeriesInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Gövdede gönderilen alanları değiştirir, gönderilmeyenler aynı kalır; alan kuralları seri oluşturmadaki gibidir. Değişiklik, seriden geldiği gibi duran ve henüz başlamamış planlı toplantılara yerinde uygulanır (kimlikleri ve mazeretleri kalır); serinin artık kapsamadığı günlerin toplantıları mazeretleriyle silinir, yeni günlerin toplantıları hemen oluşturulur. Tek başına değiştirilmiş, iptal edilmiş ya da yapılmış toplantılar değişmez.
//	@Description
//	@Description	Yetki: serinin kapsamını ve yeni kapsamı yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu.
//	@ID				updateMeetingSeries
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			seriesId	path	string	true	"Seri kimliği"	format(uuid)
//	@Param			body	body	workspace.SeriesInput	true	"Değişecek alanlar"
//	@Success		200	{object}	workspace.Series
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, alan kuralı bozuk ya da kapsam geçersiz (scope_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Seriyi ya da yeni kapsamı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Seri yok, arşivde, kimlik geçersiz, çağıran seriyi okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Seriyi durdurur; seri artık toplantı oluşturmaz. Tek başına değiştirilmemiş gelecek toplantıları da arşivlenir, yapılmış toplantılar kalır.
//	@Description
//	@Description	Yetki: serinin kapsamını yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu.
//	@ID				archiveMeetingSeries
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			seriesId	path	string	true	"Seri kimliği"	format(uuid)
//	@Success		204	"Arşivlendi"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Seriyi yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Seri yok, arşivde, kimlik geçersiz, çağıran seriyi okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Ekibin toplantılarından çağıranın okuyabildiklerini başlangıca göre sıralı döner; her toplantıda çağıranın yapabilecekleri (can: manage, self) ve kapsamındaysa kendi yoklaması (mine) bulunur. Süzgeçler: from'dan sonra biten ve to'dan önce başlayan toplantılar (RFC 3339), status virgüllü durum listesi, season ve series kimlikleri, scope bir grup kimliği (ekibin kendi kimliği bütün ekibin toplantılarını verir), archived=true yalnız arşivlenmiş toplantılar.
//	@Description
//	@Description	Yetki: ekibin ya da altındaki bir grubun üyesi, ekibi ya da bir alt ekibini yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur).
//	@ID				listWorkspaceMeetings
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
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
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da ekipte çalışma alanı kapalı"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
				return problem(c, fiber.StatusBadRequest, "Bad Request")
			}
			*target = &t
		}
	}
	for name, target := range map[string]**uuid.UUID{"season": &q.SeasonID, "series": &q.SeriesID} {
		if raw := strings.TrimSpace(c.Query(name)); raw != "" {
			id, err := uuid.Parse(raw)
			if err != nil {
				return problem(c, fiber.StatusBadRequest, "Bad Request")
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
				return problem(c, fiber.StatusBadRequest, "Bad Request")
			}
		}
	}
	if raw := strings.TrimSpace(c.Query("scope")); raw != "" {
		if _, err := uuid.Parse(raw); err != nil {
			return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Seriye bağlı olmayan tek bir toplantı açar (status scheduled). Alanlar: title 1–120 karakter; startsAt ile endsAt ya da durationMinutes (5–720 dakika) zorunlu; location en çok 200 karakter; onlineUrl en çok 500 karakterlik http(s) adresi; agenda HTML içermeyen Markdown, en çok 10 000 karakter; leadersIncluded liderlerin de beklenip beklenmediği (varsayılan true); scope ekibin en çok 20 alt ekibi (boş bütün ekip demektir). Toplantı, başlangıcının düştüğü döneme, yoksa etkin döneme bağlanır; geç kalma süresi ekibin ayarından alınır. Bilinmeyen alan kabul edilmez.
//	@Description
//	@Description	Yetki: verilen kapsamı yöneten lider (alt ekibin lideri yalnız kendi alt ekibi için), workspace:manage rolü, ADMIN ya da YK grubu.
//	@ID				createWorkspaceMeeting
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			body	body	workspace.MeetingInput	true	"Toplantı"
//	@Success		201	{object}	workspace.MeetingView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, alan kuralı bozuk, startsAt ya da süre yok, kapsam geçersiz (scope_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kapsamı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da ekipte çalışma alanı kapalı"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
//	@Router			/workspaces/{groupId}/meetings [post]
func (h *WorkspaceHandler) CreateMeeting(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	var in workspace.MeetingInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Toplantıyı verir. can.manage çağıranın toplantıyı yönetip yönetemediğini, can.self kapsamda olup kendi katılımını ve mazeretini yazıp yazamayacağını gösterir. mine çağıranın kendi yoklamasıdır (kapsam dışındaysa null); awaitingCode, yoklama açıkken kişinin henüz kaydı yoksa true olur.
//	@Description
//	@Description	Yetki: toplantının kapsamındaki kişi, kapsamı yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur).
//	@ID				getWorkspaceMeeting
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Success		200	{object}	workspace.MeetingView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz, çağıran toplantıyı okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Gövdede gönderilen alanları değiştirir, gönderilmeyenler aynı kalır; alan kuralları toplantı oluşturmadaki gibidir. Zaman, kapsam ve leadersIncluded yalnız toplantı planlıyken (scheduled) değişir; kapanmış, iptal edilmiş ya da arşivlenmiş toplantı değiştirilemez. Seriden gelen toplantı değiştirilince seriden ayrılır (detached) ve serinin sonraki değişiklikleri ona uygulanmaz.
//	@Description
//	@Description	Yetki: toplantının kapsamını ve yeni kapsamı yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu.
//	@ID				updateWorkspaceMeeting
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Param			body	body	workspace.MeetingInput	true	"Değişecek alanlar"
//	@Success		200	{object}	workspace.MeetingView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, alan kuralı bozuk ya da kapsam geçersiz (scope_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Toplantıyı ya da yeni kapsamı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz, çağıran toplantıyı okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		409	{object}	openapi.Problem	"Toplantı kapanmış, iptal edilmiş, arşivlenmiş, planlı değilken zamanı ya da kapsamı gönderildi ya da araya başka değişiklik girdi (meeting_not_editable)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
//	@Router			/workspaces/{groupId}/meetings/{meetingId} [patch]
func (h *WorkspaceHandler) UpdateMeeting(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	var in workspace.MeetingInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Planlı (scheduled) toplantıyı iptal eder. Seriden gelen toplantının iptal edilen günü yeniden oluşturulmaz.
//	@Description
//	@Description	Yetki: toplantının kapsamını yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu.
//	@ID				cancelWorkspaceMeeting
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Success		200	{object}	workspace.MeetingView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Toplantıyı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, arşivde, kimlik geçersiz, çağıran toplantıyı okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		409	{object}	openapi.Problem	"Toplantı planlı değil ya da araya başka değişiklik girdi (meeting_not_scheduled)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	İptal edilmiş toplantıyı yeniden planlı (scheduled) duruma getirir.
//	@Description
//	@Description	Yetki: toplantının kapsamını yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu.
//	@ID				restoreWorkspaceMeeting
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Success		200	{object}	workspace.MeetingView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Toplantıyı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, arşivde, kimlik geçersiz, çağıran toplantıyı okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		409	{object}	openapi.Problem	"Toplantı iptal edilmemiş (meeting_not_cancelled) ya da araya başka değişiklik girdi (meeting_not_scheduled)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Toplantıda gösterilen altı haneli yoklama koduyla çağıranın kendi yoklamasını yazar: başlangıçtan lateAfterMinutes dakika sonrasına kadar present, daha sonra late. Kişinin kaydı zaten varsa değişmez ve yanıtta already true döner. Kod, kişinin ekiplerindeki açık toplantılarda aranır ve yalnız kişinin kapsamında olduğu toplantıda geçerlidir; birden çok toplantıda açıksa yanıtın options alanı bu toplantıları verir ve istek birinin kimliği meetingId'de gönderilerek yinelenir. via code (varsayılan) ya da qr olur.
//	@Description
//	@Description	Son on dakikada beş yanlış koddan sonra yeni deneme bir süre kabul edilmez. Süresi geçmiş gerçek kod (10 dakikaya kadar), son 10 dakikada kapanmış toplantının kodu, kapsam dışı istek ve silinmesi istenmiş ya da anonimleştirilmiş hesap yanlış deneme sayılmaz; bu son durumda kayıt yazılmaz.
//	@Description
//	@Description	Yetki: kişi token'ı; ek rol gerekmez, yalnız kendi yoklaması için. Servis hesabı 403 alır.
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
//	@Failure		404	{object}	openapi.Problem	"Özellik bu ortamda kapalı"
//	@Failure		409	{object}	openapi.Problem	"Toplantının yoklaması kapandı (meeting_closed), hesabın silinmesi istenmiş ya da hesap anonimleştirilmiş (not_expected) ya da kod birden çok toplantıda açık (ambiguous; options)"
//	@Failure		422	{object}	openapi.Problem	"Kod geçersiz (code_invalid) ya da süresi geçmiş (code_expired)"
//	@Failure		429	{object}	openapi.Problem	"Son on dakikada beş yanlış kod (rate_limited; retryAfterSeconds)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
//	@Router			/workspaces/check-in [post]
func (h *WorkspaceHandler) CheckIn(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	var in workspace.CheckInInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Planlı toplantının yoklamasını açar (status open) ve yoklama kodlarını üretmeye başlar. Yoklama başlangıçtan en erken 15 dakika önce açılabilir.
//	@Description
//	@Description	Yetki: toplantının kapsamını yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu.
//	@ID				openMeetingAttendance
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Success		200	{object}	workspace.MeetingView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Toplantıyı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz, çağıran toplantıyı okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		409	{object}	openapi.Problem	"Toplantı planlı değil ya da arşivlenmiş (meeting_not_scheduled) ya da başlangıca 15 dakikadan çok var (attendance_not_yet)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Açık yoklamayı kapatır (status closed). Kapsamdaki kişiler o an Keycloak'tan okunur ve liste dondurulur: kaydı olmayan kişi absent (source: close) olur; mazeret bildirmişse ve ekip mazereti sayıyorsa excused (source: notice) olur. Liderler, toplantının leadersIncluded değeri false değilse listeye girer; kapanan yoklama yeniden açılmaz, ama kayıtlar işaretlenmeye devam edebilir.
//	@Description
//	@Description	Yetki: toplantının kapsamını yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu.
//	@ID				closeMeetingAttendance
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Success		200	{object}	workspace.MeetingView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Toplantıyı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz, çağıran toplantıyı okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		409	{object}	openapi.Problem	"Yoklama açık değil (meeting_not_open)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı, yoklama açık kaldı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Açık yoklamanın şu anki altı haneli kodunu verir. Kod 30 saniyede bir değişir; şu anki ve bir önceki kod kabul edilir. validUntil kodun gösterilmesinin bittiği an, secondsLeft kalan saniyedir; istemci bu süre dolunca yeni kodu ister ve QR'ı kendisi çizer.
//	@Description
//	@Description	Yetki: toplantının kapsamını yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu.
//	@ID				getMeetingCode
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Success		200	{object}	workspace.Code
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Toplantıyı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz, çağıran toplantıyı okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		409	{object}	openapi.Problem	"Yoklama açık değil (meeting_not_open)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Toplantının yoklamasını verir. counts (present, late, excused, absent, pending, notices) toplantıyı okuyan herkese döner; rows (her kişinin userId, adı, status, source, markedAt, notice; ada göre) yalnız toplantıyı yönetene ve DK grubu ya da global:read rolüne döner (kimse yoksa []), öteki kişilere null'dur. mine çağıranın kendi kaydıdır (kapsamındaysa ya da kaydı varsa). Yoklama kapanana kadar kapsamda olup kaydı olmayan kişi pending sayılır (silinmesi istenmiş ya da anonimleştirilmiş hesaplar hariç); notices yalnız listedeki kişilerin mazeretlerini sayar.
//	@Description
//	@Description	Yetki: toplantının kapsamındaki kişi, kapsamı yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur).
//	@ID				getMeetingAttendance
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Success		200	{object}	workspace.AttendanceView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz, çağıran toplantıyı okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Yöneticilerin yoklamada yaptığı işaretleri verir: kişi, eski ve yeni durum, değiştiren (changedBy), zaman ve dayanak (basis: leader ya da privileged).
//	@Description
//	@Description	Yetki: toplantının kapsamını yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur).
//	@ID				listAttendanceChanges
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Success		200	{array}	workspace.Change
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Toplantıyı yönetmiyor ve DK grubu ya da global:read rolü yok, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz, çağıran toplantıyı okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
//	@Description	Bir kişinin yoklama durumunu yazar: present, late, excused ya da absent (pending yazılamaz). Yoklama açıkken kapsamdaki ya da kaydı olan kişi, kapandıktan sonra yalnız kaydı olan kişi işaretlenebilir; silinmesi istenmiş ya da anonimleştirilmiş hesap işaretlenemez. Her değişiklik eski ve yeni durum, değiştiren ve dayanakla saklanır ve yoklama değişiklikleri listesinden okunur.
//	@Description
//	@Description	Yetki: toplantının kapsamını yöneten lider, workspace:manage rolü, ADMIN ya da YK grubu.
//	@ID				markAttendance
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Param			userId	path	string	true	"İşaretlenen kişinin kimliği"	format(uuid)
//	@Param			body	body	markBody	true	"Yeni durum"
//	@Success		200	{object}	workspace.AttendanceRow
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, bilinmeyen alan ya da durum geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Toplantıyı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz, çağıran toplantıyı okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		409	{object}	openapi.Problem	"Yoklama açılmamış ya da toplantı iptal edilmiş (meeting_not_open), kişi bu toplantıda beklenmiyor ya da hesabının silinmesi istenmiş (not_expected)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Çağıranın bu toplantı için mazeretini yazar ya da değiştirir. note en çok 200 karakterlik, tek satırlık isteğe bağlı açıklamadır; gövde boş da gönderilebilir. Not sağlık bilgisi içermemelidir ve toplantıdan 30 gün sonra silinir; ekip mazereti sayıyorsa kişi yoklama kapanınca excused olur. Mazeret yalnız toplantı planlıyken ya da yoklaması açıkken değişir.
//	@Description
//	@Description	Yetki: toplantının kapsamındaki kişi, yalnız kendisi için.
//	@ID				putAbsenceNotice
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Param			body	body	noticeBody	false	"Not; gövde gönderilmeyebilir"
//	@Success		200	{object}	workspace.Notice
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, bilinmeyen alan ya da not 200 karakterden uzun"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kişi toplantının kapsamında değil, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Toplantı yok, kimlik geçersiz, çağıran toplantıyı okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		409	{object}	openapi.Problem	"Toplantının yoklaması kapandı ya da toplantı iptal edildi (meeting_not_editable)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
//	@Router			/workspaces/{groupId}/meetings/{meetingId}/absence-notice [put]
func (h *WorkspaceHandler) PutNotice(c fiber.Ctx) error {
	p, id, err := meetingRoute(c)
	if err != nil {
		return err
	}
	var body noticeBody
	if len(bytes.TrimSpace(c.Body())) > 0 {
		if err := decodeStrict(c.Body(), &body); err != nil {
			return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Çağıranın bu toplantıdaki mazeretini siler. Mazeret yalnız toplantı planlıyken ya da yoklaması açıkken silinir.
//	@Description
//	@Description	Yetki: toplantının kapsamındaki kişi, yalnız kendisi için.
//	@ID				deleteAbsenceNotice
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği (ekip kodu değil)"
//	@Param			meetingId	path	string	true	"Toplantı kimliği"	format(uuid)
//	@Success		204	"Silindi"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kişi toplantının kapsamında değil, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Mazeret yok, toplantı yok, kimlik geçersiz, çağıran toplantıyı okuyamıyor ya da ekipte çalışma alanı kapalı"
//	@Failure		409	{object}	openapi.Problem	"Toplantının yoklaması kapandı ya da toplantı iptal edildi (meeting_not_editable)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After: 30)"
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
