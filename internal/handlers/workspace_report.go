package handlers

import (
	"encoding/json"
	"log"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/attendeeexport"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// reportQuery reads season, from, to and, with scoped, scope. bad names
// the parameter it cannot take.
func reportQuery(c fiber.Ctx, scoped bool) (q workspace.ReportQuery, bad string) {
	if raw := strings.TrimSpace(c.Query("season")); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return q, "season"
		}
		q.SeasonID = &id
	}
	for _, one := range []struct {
		name   string
		target **time.Time
	}{{"from", &q.From}, {"to", &q.To}} {
		if raw := strings.TrimSpace(c.Query(one.name)); raw != "" {
			at, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				return q, one.name
			}
			at = at.UTC()
			*one.target = &at
		}
	}
	if q.From != nil && q.To != nil && !q.From.Before(*q.To) {
		return q, "to"
	}
	if raw := strings.TrimSpace(c.Query("scope")); scoped && raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return q, "scope"
		}
		q.Scope = id.String()
	}
	return q, ""
}

// Report answers GET /v1/workspaces/{groupId}/report?season=&from=&to=&
// scope=.
//
//	@Summary		Ekip raporunu getir
//	@Description	Ekibin ya da bir alt ekibinin (scope) toplantı ve görev raporu. members: şimdiki kişi sayısı ve etkin olanlar (son 28 günde en az bir toplantıda Var ya da Geç, en az bir görev teslim etmiş ya da bir modülü kendisi tamamlamış; oylamada oy vermek sayılmaz, çünkü oyu ele verirdi). attendance: kapanmış, arşivde olmayan toplantıların Var, Geç, Mazeretli, Yok sayıları ve oranı (rate = (Var + Geç) / (Var + Geç + Yok), bölünecek yoksa null), son dört hafta (recent), önceki dört hafta (previous), aradaki fark (change) ve hafta hafta seri (weeks; haftanın pazartesisi, İstanbul). tasks: yayımlanmış görevlerin (arşivdekiler de) zamanında, geç, eksik, bekleyen, muaf ve kapsam dışı atama sayıları, zamanında teslim oranı ve açık görev sayısı; items görev başına. learning: arşivde olmayan kursların, süre sonuna (asOf) dek başlamış modüllerinden, kursun kapsamındaki şimdiki üyelerin (Liderler hariç) tamamladıkları (completed, total, rate); modules modül başına, people[].learning kişi başına; dönem ve from bunu daraltmaz. meetings toplantı başına sayılar. people üye × toplantı tablosunun satırları: kişinin sayıları, meetings'te toplantı kimliğine göre durumu, attention'da ilgi bekleme nedenleri (absent_in_a_row: son 3 ya da daha çok toplantısında üst üste Yok; missing_tasks: son dört haftada 2 ya da daha çok eksik görev). Artık kapsamda olmayanlar former true ile sonda, ilgi listesine girmez; hesabı silinenler yalnız sayılarda. Alt ekip raporu o ekibin kişilerini bütün toplantı ve görevleriyle sayar; ayrılanları ve anonim satırları yalnız o alt ekibe özel kayıtlardan alır. Süre: season dönem kimliği; from (dahil) ve to (hariç) RFC 3339 zaman, toplantının başlangıcına ve görevin teslim tarihine göre; hiçbiri yoksa bugünün dönemi (bugünü kapsayan dönem yoksa period.noSeason true olur, toplantı ve görev sayılmaz; arşivli dönem kimliğiyle okunur); birlikte verilirse ikisi de uygulanır. Geçersiz süzgeç 400 (invalid_query, param); ekibin alt ekibi olmayan scope 400 scope_invalid. Yetki: kapsamı yöneten Lider (alt ekip Lideri yalnız kendi alt ekibini, scope ile), Privileged (ADMIN, YK) ve Privileged okuyucu (DK, global:read); üye, ekipte olmayan ve servis hesabı 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				getWorkspaceReport
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			season	query	string	false	"Dönem kimliği; season, from ve to yoksa bugünün dönemi"	format(uuid)
//	@Param			from	query	string	false	"Bu zamandan itibaren (RFC 3339)"	format(date-time)
//	@Param			to	query	string	false	"Bu zamandan önce (RFC 3339)"	format(date-time)
//	@Param			scope	query	string	false	"Alt ekibin Keycloak grup kimliği; yoksa bütün ekip"	format(uuid)
//	@Success		200	{object}	workspace.Report
//	@Failure		400	{object}	openapi.Problem	"Süzgeç geçersiz (invalid_query, param); scope ekibin alt ekibi değil (scope_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kapsamı yönetmiyor, Privileged okuyucu değil ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/report [get]
func (h *WorkspaceHandler) Report(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	q, bad := reportQuery(c, true)
	if bad != "" {
		return badQuery(c, bad)
	}
	report, err := h.svc.Report(c.Context(), p, c.Params("groupId"), q)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, report)
}

// Progress answers GET /v1/workspaces/{groupId}/members/{userId}/progress?
// season=&from=&to=.
//
//	@Summary		Üye kartını getir
//	@Description	Bir kişinin ekipteki kartı: kapanmış toplantılardaki yoklaması (attendance: sayılar, oran, son dört hafta, önceki dört hafta ve fark; meetings tek tek) ve yayımlanmış görevlerdeki atamaları (tasks: sayılar ve zamanında teslim oranı; assignments tek tek: durum, geç mi, puan) ve kurs modüllerindeki ilerlemesi (learning: kendisinden beklenen, başlamış modüllerin tamamlananı; modules tek tek, done tamamlama tarihi ve kaynağı ya da null). person'da former (artık ekipte değil) ve active (son 28 günde bir toplantıya gelmiş görev teslim etmiş ya da bir modülü kendisi tamamlamış; oy vermek sayılmaz). Süre: season dönem kimliği; from (dahil) ve to (hariç) RFC 3339 zaman, toplantının başlangıcına ve görevin teslim tarihine göre; hiçbiri yoksa bugünün dönemi (bugünü kapsayan dönem yoksa period.noSeason true olur, toplantı ve görev sayılmaz; arşivli dönem kimliğiyle okunur); birlikte verilirse ikisi de uygulanır. Geçersiz süzgeç 400 (invalid_query, param). Yetki: kişinin kendisi; bütün ekibi yöneten Lider, Privileged (ADMIN, YK) ve Privileged okuyucu (DK, global:read) herkesinkini; alt ekip Lideri şimdi kendi alt ekibinde olanlarınkini, yalnız o alt ekibi de kapsayan toplantı ve görevlerle. Başkasınınki, ekipte hiç kaydı olmayan ve hesabı silinen kişininki 404; çalışma alanını okuyamayan kişi ve servis hesabı 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				getWorkspaceMemberProgress
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			userId	path	string	true	"Kişinin kimliği"	format(uuid)
//	@Param			season	query	string	false	"Dönem kimliği; season, from ve to yoksa bugünün dönemi"	format(uuid)
//	@Param			from	query	string	false	"Bu zamandan itibaren (RFC 3339)"	format(date-time)
//	@Param			to	query	string	false	"Bu zamandan önce (RFC 3339)"	format(date-time)
//	@Success		200	{object}	workspace.Progress
//	@Failure		400	{object}	openapi.Problem	"userId (invalid_id, param) ya da süzgeç geçersiz (invalid_query, param)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Kişinin kartı yok ya da çağıran göremez; grup üst ekip değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/members/{userId}/progress [get]
func (h *WorkspaceHandler) Progress(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	person, err := uuid.Parse(c.Params("userId"))
	if err != nil {
		return badID(c, "userId")
	}
	q, bad := reportQuery(c, false)
	if bad != "" {
		return badQuery(c, bad)
	}
	card, err := h.svc.Progress(c.Context(), p, c.Params("groupId"), person, q)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, card)
}

// workspaceExports are the files a Team downloads: the report and the
// format of each name.
var workspaceExports = map[string][2]string{
	"attendance.csv":  {workspace.ExportAttendance, "csv"},
	"attendance.xlsx": {workspace.ExportAttendance, "xlsx"},
	"tasks.csv":       {workspace.ExportTasks, "csv"},
	"tasks.xlsx":      {workspace.ExportTasks, "xlsx"},
}

// Export answers GET /v1/workspaces/{groupId}/exports/{file}?season=&
// from=&to=&scope=.
//
//	@Summary		Ekip raporunu indir
//	@Description	Ekip raporunun bir tablosunu CSV ya da XLSX dosyası olarak döner; dosya bellekte yapılır, saklanmaz. attendance: üye × toplantı (Ad, Soyad, Üyelik, toplantı başına Var, Geç, Mazeretli ya da Yok, sonda sayılar ve devam oranı). tasks: kişi ve görev başına bir satır (görev, kişinin son tarihi, Ad, Soyad, Üyelik, durum, teslim zamanı, geç mi, puan, en yüksek puan). Satırlar aynı süzgeçli raporunkilerdir; e-posta yazılmaz, hesabı silinen kişinin satırı yoktur. CSV'de formül, tarih ya da sayı sanılacak metin kesme işaretiyle başlar. Her indirme Ekip denetim kaydına workspace.export satırı olarak yazılır; kayıt açılamazsa dosya verilmez (503 audit_unavailable). Süre: season dönem kimliği; from (dahil) ve to (hariç) RFC 3339 zaman, toplantının başlangıcına ve görevin teslim tarihine göre; hiçbiri yoksa bugünün dönemi (bugünü kapsayan dönem yoksa period.noSeason true olur, toplantı ve görev sayılmaz; arşivli dönem kimliğiyle okunur); birlikte verilirse ikisi de uygulanır. Geçersiz süzgeç 400 (invalid_query, param); ekibin alt ekibi olmayan scope 400 scope_invalid. Yetki: raporu okuyan kişi: kapsamı yöneten Lider (alt ekip Lideri yalnız kendi alt ekibini, scope ile), Privileged (ADMIN, YK) ve Privileged okuyucu (DK, global:read); üye, ekipte olmayan ve servis hesabı 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				exportWorkspaceReport
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		text/csv,application/vnd.openxmlformats-officedocument.spreadsheetml.sheet
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			file	path	string	true	"Tablo ve biçim"	Enums(attendance.csv, attendance.xlsx, tasks.csv, tasks.xlsx)
//	@Param			season	query	string	false	"Dönem kimliği; season, from ve to yoksa bugünün dönemi"	format(uuid)
//	@Param			from	query	string	false	"Bu zamandan itibaren (RFC 3339)"	format(date-time)
//	@Param			to	query	string	false	"Bu zamandan önce (RFC 3339)"	format(date-time)
//	@Param			scope	query	string	false	"Alt ekibin Keycloak grup kimliği; yoksa bütün ekip"	format(uuid)
//	@Success		200	{file}		binary	"CSV ya da XLSX dosya"
//	@Header			200	{string}	Content-Disposition	"attachment; dosya adı"
//	@Failure		400	{object}	openapi.Problem	"Süzgeç geçersiz (invalid_query, param); scope ekibin alt ekibi değil (scope_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kapsamı yönetmiyor, Privileged okuyucu değil ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Böyle bir dosya yok; grup üst ekip değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Ekip denetim kaydı açılamadı, dosya verilmedi (audit_unavailable); Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/exports/{file} [get]
func (h *WorkspaceHandler) Export(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	kind, ok := workspaceExports[c.Params("file")]
	if !ok {
		return problem(c, fiber.StatusNotFound, "Not Found")
	}
	q, bad := reportQuery(c, true)
	if bad != "" {
		return badQuery(c, bad)
	}
	data, err := h.svc.BeginExport(auditContext(c, p), p, c.Params("groupId"), kind[0], kind[1], q)
	if err != nil {
		return workspaceError(c, err)
	}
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
