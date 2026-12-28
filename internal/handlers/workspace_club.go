package handlers

import (
	"encoding/json"
	"errors"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/attendeeexport"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// The codes of a Team's status and the club's overview for the answers the
// workspace's other routes give without one.
const (
	workspaceNotFoundCode  = "workspace_not_found"
	workspaceForbiddenCode = "workspace_forbidden"
)

// codedWorkspaceError is workspaceError with a code on every answer.
func codedWorkspaceError(c fiber.Ctx, err error) error {
	var refused *workspace.ProblemError
	switch {
	case errors.As(err, &refused) && refused.Status == fiber.StatusServiceUnavailable:
		c.Set(fiber.HeaderCacheControl, "no-store")
		c.Set(fiber.HeaderRetryAfter, "30")
	case errors.Is(err, workspace.ErrNotFound):
		return problemCode(c, fiber.StatusNotFound, "Not Found", workspaceNotFoundCode)
	case errors.Is(err, workspace.ErrForbidden):
		return problemCode(c, fiber.StatusForbidden, "Forbidden", workspaceForbiddenCode)
	}
	return workspaceError(c, err)
}

// StatusUpdates answers GET /v1/workspaces/{groupId}/status-updates.
//
//	@Summary		Ekip durumlarını listele
//	@Description	Ekibin durum güncellemeleri, yeniden eskiye, en çok 100: status (on_track Yolunda, at_risk Riskli, off_track Yolunda değil), note, yazıldığı dönem (seasonId), yazan (author; hesabı silinen ya da silinmekte olan kişide null) ve writtenAt. Bir güncelleme değişmez; yenisi yazılır. Üç yıl sonra silinir. Yetki: bütün ekibi yöneten Lider, Privileged (ADMIN, YK: workspace:manage) ve Privileged okuyucu (DK, global:read); üye, alt ekip Lideri, ekipte olmayan ve servis hesabı 403 workspace_forbidden. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404 workspace_not_found. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				listWorkspaceStatusUpdates
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Success		200	{array}	workspace.StatusUpdate
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Bütün ekibi yönetmiyor, Privileged okuyucu değil ya da servis hesabı (workspace_forbidden)"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da çalışma alanı yok, açık değil (workspace_not_found; TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/status-updates [get]
func (h *WorkspaceHandler) StatusUpdates(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	got, err := h.svc.StatusUpdates(c.Context(), p, c.Params("groupId"))
	if err != nil {
		return codedWorkspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, got)
}

// WriteStatus answers POST /v1/workspaces/{groupId}/status-updates.
//
//	@Summary		Ekip durumunu yaz
//	@Description	Ekibin durumunu yazar: status zorunlu (on_track Yolunda, at_risk Riskli, off_track Yolunda değil), note isteğe bağlı, en çok 2 000 karakter. Güncelleme bugünün dönemine yazılır ve sonra değişmez; yenisi yazılır. Alan kuralı bozuksa 400 field_required, field_invalid ya da field_too_long (field, max); gövde okunamazsa ya da bilinmeyen alan varsa 400 invalid_body. Yetki: bütün ekibi yöneten Lider ve Privileged (ADMIN, YK: workspace:manage); Privileged okuyucu (DK, global:read), üye, alt ekip Lideri, ekipte olmayan ve servis hesabı 403 workspace_forbidden. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404 workspace_not_found. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				writeWorkspaceStatus
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			body	body	workspace.StatusInput	true	"Durum"
//	@Success		201	{object}	workspace.StatusUpdate
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı ya da bilinmeyen alan (invalid_body); alan kuralı bozuk (field_required, field_invalid, field_too_long)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Bütün ekibi yönetmiyor ya da servis hesabı (workspace_forbidden)"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da çalışma alanı yok, açık değil (workspace_not_found; TEAM_WORKSPACE, pilot)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/status-updates [post]
func (h *WorkspaceHandler) WriteStatus(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	var in workspace.StatusInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	got, err := h.svc.WriteStatus(c.Context(), p, c.Params("groupId"), in)
	if err != nil {
		return codedWorkspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, got)
}

// clubQuery reads season, weeks and area; bad names the parameter it cannot
// take.
func clubQuery(c fiber.Ctx) (q workspace.ClubQuery, bad string) {
	if raw := strings.TrimSpace(c.Query("season")); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return q, "season"
		}
		q.SeasonID = &id
	}
	if raw := strings.TrimSpace(c.Query("weeks")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > workspace.MaxClubWeeks {
			return q, "weeks"
		}
		q.Weeks = n
	}
	if raw := strings.TrimSpace(c.Query("area")); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return q, "area"
		}
		q.Area = id.String()
	}
	return q, ""
}

// ClubOverview answers GET /v1/club/workspaces?season=&weeks=&area=.
//
//	@Summary		Kulüp geneli ekip özetini getir
//	@Description	Çalışma alanı açık olan bütün üst ekipler yan yana. teams ekip başına: üye ve etkin üye (şimdi; etkinlik ekip raporundaki gibi), dönemdeki toplantı sayısı, devam sayıları ve oranı (son dört hafta, önceki dört hafta, fark; weeks her ekipte aynı haftalar, eskiden yeniye), zamanında teslim, son toplantı (lastMeetingAt), son ekip durumu (status) ve uyarılar (alerts); en çok uyarılı ekip önce, sonra ada göre. Uyarı kodları, listedeki sırayla: no_recent_meeting (21 gündür toplantı yok), low_attendance (son dört haftanın devamı %60'ın altında), attendance_drop (önceki dört haftaya göre 15 puan ya da daha çok düşüş), low_on_time (son dört haftada son tarihi geçen görevlerde zamanında teslim %50'nin altında), no_leader (Lider yok ya da hepsinin Yönetim süresi dolmuş), no_status (30 gündür ekip durumu yazılmamış); her birinde value, threshold ve since. club bütün açık ekiplerin toplamı, area süzgecinden bağımsız: ekip sayıları (son 21 günde ve ondan önceki 21 günde toplantı yapan, uyarılı), üyeler (iki ekipteki kişi bir kez), toplantı, devam, teslim; oranlar bütün satırların oranıdır, ekip oranlarının ortalaması değil. areas alan süzgecinin seçenekleri. season yoksa bugünün dönemi (bugünü kapsayan dönem yoksa period.noSeason true olur, toplantı ve görev sayılmaz); weeks haftalık serinin uzunluğu (1–53, varsayılan 12); area alanın Keycloak grup kimliği. Üyeler, son toplantı, durum ve uyarılar her dönemde şimdikidir. Geçersiz süzgeç 400 (invalid_query, param); alan olmayan area 400 area_invalid. Yetki: Privileged ve Privileged okuyucu (ADMIN, YK, DK; workspace:manage, global:read); Lider, üye ve servis hesabı 403 workspace_forbidden. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'teki ekipler sayılır. Keycloak okunamazsa 503 directory_unavailable, özet 15 saniyede çıkmazsa 503 club_overview_timeout (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				getClubWorkspaces
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			season	query	string	false	"Dönem kimliği; yoksa bugünün dönemi"	format(uuid)
//	@Param			weeks	query	integer	false	"Haftalık serinin uzunluğu (varsayılan 12)"	minimum(1)	maximum(53)
//	@Param			area	query	string	false	"Alanın Keycloak grup kimliği; yoksa bütün alanlar"	format(uuid)
//	@Success		200	{object}	workspace.ClubOverview
//	@Failure		400	{object}	openapi.Problem	"Süzgeç geçersiz (invalid_query, param); area bir alan değil (area_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Privileged ya da Privileged okuyucu değil, ya da servis hesabı (workspace_forbidden)"
//	@Failure		404	{object}	openapi.Problem	"TEAM_WORKSPACE off (rota yok)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable); özet zamanında çıkmadı (club_overview_timeout)"
//	@Router			/club/workspaces [get]
func (h *WorkspaceHandler) ClubOverview(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	q, bad := clubQuery(c)
	if bad != "" {
		return badQuery(c, bad)
	}
	got, err := h.svc.ClubOverview(c.Context(), p, q)
	if err != nil {
		return codedWorkspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, got)
}

// ClubOverviewCSV answers GET /v1/club/workspaces.csv?season=&weeks=&area=.
//
//	@Summary		Kulüp geneli ekip özetini indir
//	@Description	Kulüp geneli ekip özetinin ekip satırları CSV dosyası olarak, aynı süzgeçlerle ve aynı sırada: Alan, Ekip, Üye, Etkin üye, Toplantı, Devam oranı, Son dört hafta, Önceki dört hafta, Zamanında, Geç, Eksik, Zamanında teslim, Son toplantı, Durum, Durum notu, Durum tarihi, Uyarılar ve haftaların devam oranları; son satır bütün açık ekipler (Kulüp geneli). Kişi adı sütunu yok (durum notu yazıldığı gibidir). Formül, tarih ya da sayı sanılacak metin kesme işaretiyle başlar. Dosya bellekte yapılır, saklanmaz; her indirme Ekip denetim kaydına workspace.export satırı olarak yazılır, kayıt açılamazsa dosya verilmez (503 audit_unavailable). Geçersiz süzgeç 400 (invalid_query, param); alan olmayan area 400 area_invalid. Yetki: Privileged ve Privileged okuyucu (ADMIN, YK, DK; workspace:manage, global:read); Lider, üye ve servis hesabı 403 workspace_forbidden. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'teki ekipler sayılır. Keycloak okunamazsa 503 directory_unavailable, özet 15 saniyede çıkmazsa 503 club_overview_timeout (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				exportClubWorkspaces
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		text/csv
//	@Param			season	query	string	false	"Dönem kimliği; yoksa bugünün dönemi"	format(uuid)
//	@Param			weeks	query	integer	false	"Haftalık serinin uzunluğu (varsayılan 12)"	minimum(1)	maximum(53)
//	@Param			area	query	string	false	"Alanın Keycloak grup kimliği; yoksa bütün alanlar"	format(uuid)
//	@Success		200	{file}		binary	"CSV dosya"
//	@Header			200	{string}	Content-Disposition	"attachment; dosya adı"
//	@Failure		400	{object}	openapi.Problem	"Süzgeç geçersiz (invalid_query, param); area bir alan değil (area_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Privileged ya da Privileged okuyucu değil, ya da servis hesabı (workspace_forbidden)"
//	@Failure		404	{object}	openapi.Problem	"TEAM_WORKSPACE off (rota yok)"
//	@Failure		503	{object}	openapi.Problem	"Ekip denetim kaydı açılamadı, dosya verilmedi (audit_unavailable); Keycloak okunamadı (directory_unavailable); özet zamanında çıkmadı (club_overview_timeout)"
//	@Router			/club/workspaces.csv [get]
func (h *WorkspaceHandler) ClubOverviewCSV(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	q, bad := clubQuery(c)
	if bad != "" {
		return badQuery(c, bad)
	}
	data, err := h.svc.BeginClubExport(auditContext(c, p), p, "csv", q)
	if err != nil {
		return codedWorkspaceError(c, err)
	}
	return h.sendExport(c, data)
}

// sendExport makes data's file, closes its audit row and answers the file.
func (h *WorkspaceHandler) sendExport(c fiber.Ctx, data *workspace.ExportData) error {
	file, err := attendeeexport.MakeWorkspace(data, time.Now())
	h.svc.FinishExport(c.Context(), data, file.Rows, err)
	if err != nil {
		return err
	}
	// One line per download: the request, the Team and the file's shape,
	// never a row's content or who asked (the audit row keeps that).
	if line, err := json.Marshal(struct {
		Event         string `json:"event"`
		CorrelationID string `json:"correlation_id"`
		GroupID       string `json:"group_id"`
		Report        string `json:"report"`
		Format        string `json:"format"`
		Rows          int    `json:"rows"`
	}{"workspace_exported", obs.RequestID(c), data.Group.ID, data.Report, data.Format, file.Rows}); err == nil {
		obslog.Print(c.Context(), log.Default(), string(line))
	}
	c.Set(fiber.HeaderContentType, file.ContentType)
	c.Set(fiber.HeaderContentDisposition, attendeeexport.Disposition(file.Name))
	c.Set(fiber.HeaderCacheControl, "no-store")
	c.Set(fiber.HeaderXContentTypeOptions, "nosniff")
	return c.Status(fiber.StatusOK).Send(file.Body)
}
