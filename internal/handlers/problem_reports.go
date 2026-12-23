package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"math"
	"mime"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/core-backend/internal/problemreport"
)

// ProblemReportTeams decides each request using the current directory.
type ProblemReportTeams interface {
	List(context.Context, authz.Principal, problemreport.TeamQuery) (problemreport.TeamPage, error)
	Detail(context.Context, authz.Principal, uuid.UUID) (problemreport.TeamDetail, error)
	Patch(context.Context, authz.Principal, uuid.UUID, problemreport.Patch) (problemreport.TeamDetail, error)
	CapabilitiesFor(context.Context, authz.Principal) (problemreport.Capabilities, error)
}

// ProblemReportHandler serves personal and team reports (docs/problem-reports.md).
type ProblemReportHandler struct {
	reports *problemreport.Service
	teams   ProblemReportTeams
}

func NewProblemReportHandler(reports *problemreport.Service, teams ProblemReportTeams) *ProblemReportHandler {
	return &ProblemReportHandler{reports: reports, teams: teams}
}

// Reject non-person callers before parsing any body, path or query.
func problemReportCaller(c fiber.Ctx) (authz.Principal, error) {
	p, err := caller(c)
	if err != nil {
		return authz.Principal{}, err
	}
	if p.ServiceAccount || p.Product != "" || p.ID == uuid.Nil.String() {
		return authz.Principal{}, problemreport.ErrForbidden
	}
	return p, nil
}

// Both input types reject unknown, repeated and null fields.
func readProblemReportJSON(c fiber.Ctx, in any) bool {
	mediaType, _, err := mime.ParseMediaType(c.Get(fiber.HeaderContentType))
	return err == nil && mediaType == fiber.MIMEApplicationJSON && json.Unmarshal(requestBody(c), in) == nil
}

// A submission returns only a receipt. A retry can already have an answer.
type problemReportReceipt struct {
	ID        uuid.UUID `json:"id"`
	Kind      string    `json:"kind" enums:"bug,suggestion,other"`
	Status    string    `json:"status" enums:"open,closed"`
	CreatedAt time.Time `json:"createdAt" format:"date-time"`
	Answer    *string   `json:"answer"`
} // @name ProblemReportReceipt

func problemReportError(c fiber.Ctx, err error) error {
	var invalid *problemreport.InvalidError
	var limited *problemreport.RateLimitError
	switch {
	case errors.Is(err, fiber.ErrUnauthorized):
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	case errors.Is(err, problemreport.ErrNotFound):
		return problemCode(c, fiber.StatusNotFound, "Not Found", "problem_report_not_found")
	case errors.Is(err, problemreport.ErrForbidden):
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "problem_report_forbidden")
	case errors.As(err, &invalid):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request",
			"Invalid problem report fields.", "problem_report_invalid", fiber.Map{"fields": invalid.Fields})
	case errors.Is(err, problemreport.ErrAppUnknown):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "problem_report_app_unknown")
	case errors.Is(err, problemreport.ErrIdempotencyConflict):
		return problemCode(c, fiber.StatusConflict, "Conflict", "idempotency_conflict")
	case errors.Is(err, problemreport.ErrChanged):
		return problemCode(c, fiber.StatusConflict, "Conflict", "problem_report_changed")
	case errors.As(err, &limited):
		seconds := max(1, int(math.Ceil(limited.RetryAfter.Seconds())))
		c.Set(fiber.HeaderRetryAfter, strconv.Itoa(seconds))
		return problemWithFields(c, fiber.StatusTooManyRequests, "Too Many Requests",
			"Retry after the given seconds.", "problem_report_rate_limited", fiber.Map{"retryAfterSeconds": seconds})
	case errors.Is(err, problemreport.ErrUnavailable):
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "problem_report_unavailable")
	default:
		// An underlying error may contain private report text: the log
		// has only the type of what failed first.
		cause := err
		for next := errors.Unwrap(cause); next != nil; next = errors.Unwrap(cause) {
			cause = next
		}
		obslog.Printf(c.Context(), log.Default(), "problem reports: unexpected error of type %T", cause)
		return problemCode(c, fiber.StatusInternalServerError, "Internal Server Error", "internal_error")
	}
}

// Create is POST /v1/problem-reports.
//
//	@Summary		Sorun bildir
//	@Description	Bildiren kişi oturumdan belirlenir. app yapılandırılmış uygulama adı, kind bug, suggestion veya other olmalıdır. description baş ve sondaki boşluklar çıkarılınca 10–2000 karakter olmalıdır. context içindeki her alan en fazla 100 karakter olabilir. PROBLEM_REPORT_IMAGES kapalıyken mediaIds atlanır veya boş dizi gönderilir. Açıkken mediaIds en fazla üç ekran görüntüsünün Medya kimliğini gösterilecekleri sırayla taşır: kişinin POST /media ile problem_report_image amacıyla yüklediği, taraması temiz biten ve başka bildirime eklenmemiş görseller. Bu koşulu sağlamayan bir kimlik bütün isteği 400 ile reddettirir. Alan adları büyük ve küçük harfe duyarlıdır. Ek alanlar, yinelenen adlar ve null değerler reddedilir.
//	@Description	Kişi tüm uygulamalarda son 24 saatte en fazla beş yeni bildirim oluşturabilir. Aynı anahtar ve içerikle tekrar gönderim yeni kayıt oluşturmadan güncel özeti döndürür. İlk kayıtta answer null olur. Yanıt önbelleğe alınmaz.
//	@ID				createProblemReport
//	@Tags			Sorun bildirimleri
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			Idempotency-Key	header	string	false	"Kişiye özel tekrar anahtarı, en fazla 128 bayt"
//	@Param			body	body	problemreport.Input	true	"Sorun bildirimi"
//	@Success		201	{object}	problemReportReceipt
//	@Failure		400	{object}	openapi.Problem	"Geçersiz alanlar (problem_report_invalid, fields) veya bilinmeyen uygulama (problem_report_app_unknown)"
//	@Failure		401	{object}	openapi.Problem	"Oturum yok veya geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kişisel hesap gerekli (problem_report_forbidden)"
//	@Failure		404	{object}	openapi.Problem	"PROBLEM_REPORTS kapalı"
//	@Failure		409	{object}	openapi.Problem	"Aynı anahtar farklı içerikle kullanılmış (idempotency_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB sınırını aşıyor (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"24 saatlik kota doldu (problem_report_rate_limited, retryAfterSeconds)"
//	@Header			429	{string}	Retry-After	"Yeniden denemeden önce beklenecek saniye"
//	@Failure		500	{object}	openapi.Problem	"Beklenmeyen hata"
//	@Failure		503	{object}	openapi.Problem	"Erişim denetlenemedi veya bildirim hizmeti kullanılamıyor"
//	@Router			/problem-reports [post]
func (h *ProblemReportHandler) Create(c fiber.Ctx) error {
	p, err := problemReportCaller(c)
	if err != nil {
		return problemReportError(c, err)
	}
	var in problemreport.Input
	if !readProblemReportJSON(c, &in) {
		return problemReportError(c, &problemreport.InvalidError{Fields: []string{"body"}})
	}
	r, err := h.reports.Create(c.Context(), p, in, c.Get("Idempotency-Key"))
	if err != nil {
		return problemReportError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(problemReportReceipt{
		ID: r.ID, Kind: r.Kind, Status: r.Status, CreatedAt: r.CreatedAt, Answer: r.Answer,
	})
}

// Mine is GET /v1/problem-reports/me.
//
//	@Summary		Kendi sorun bildirimlerini getir
//	@Description	Yalnızca oturumdaki kişinin bildirimleri ve cevapları, en yeniden en eskiye sıralanır. Kayıt yoksa boş dizi döner. Cevap verilmemişse answer null olur. Yanıt önbelleğe alınmaz.
//	@ID				listMyProblemReports
//	@Tags			Sorun bildirimleri
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}		problemreport.Report
//	@Failure		401	{object}	openapi.Problem	"Oturum yok veya geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kişisel hesap gerekli (problem_report_forbidden)"
//	@Failure		404	{object}	openapi.Problem	"PROBLEM_REPORTS kapalı"
//	@Failure		500	{object}	openapi.Problem	"Beklenmeyen hata"
//	@Failure		503	{object}	openapi.Problem	"Erişim denetlenemedi veya bildirim hizmeti kullanılamıyor"
//	@Router			/problem-reports/me [get]
func (h *ProblemReportHandler) Mine(c fiber.Ctx) error {
	p, err := problemReportCaller(c)
	if err != nil {
		return problemReportError(c, err)
	}
	reports, err := h.reports.Mine(c.Context(), p)
	if err != nil {
		return problemReportError(c, err)
	}
	if reports == nil {
		reports = []problemreport.Report{}
	}
	return c.JSON(reports)
}

// List is GET /v1/problem-reports.
//
//	@Summary		Yetkili olduğun uygulamalardaki sorun bildirimlerini listele
//	@Description	Erişim her sayfada güncel ekip üyeliği ve ayarına göre denetlenir. Önce açık bildirimler, aynı durumda en yeni bildirimler gelir. Boş sonuçta items boş dizidir. Son sayfada nextCursor boş metindir. Yanıt önbelleğe alınmaz.
//	@ID				listTeamProblemReports
//	@Tags			Sorun bildirimleri
//	@Security		keycloak
//	@Produce		json
//	@Param			app	query	string	false	"Uygulama adı. Atlanırsa erişilebilen tüm uygulamalar"
//	@Param			status	query	string	false	"Durum"	Enums(open,closed)
//	@Param			cursor	query	string	false	"Önceki sayfanın nextCursor değeri"
//	@Param			limit	query	int	false	"Sayfadaki en fazla kayıt sayısı"	minimum(1)	maximum(100)	default(50)
//	@Success		200	{object}	problemreport.TeamPage
//	@Failure		400	{object}	openapi.Problem	"Geçersiz süzgeç veya sayfa (problem_report_invalid, fields) ya da bilinmeyen uygulama (problem_report_app_unknown)"
//	@Failure		401	{object}	openapi.Problem	"Oturum yok veya geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Listeye erişim yok (problem_report_forbidden)"
//	@Failure		404	{object}	openapi.Problem	"PROBLEM_REPORTS kapalı"
//	@Failure		500	{object}	openapi.Problem	"Beklenmeyen hata"
//	@Failure		503	{object}	openapi.Problem	"Erişim denetlenemedi veya bildirim hizmeti kullanılamıyor"
//	@Router			/problem-reports [get]
func (h *ProblemReportHandler) List(c fiber.Ctx) error {
	p, err := problemReportCaller(c)
	if err != nil {
		return problemReportError(c, err)
	}
	query := problemreport.TeamQuery{App: c.Query("app"), Status: c.Query("status"), Cursor: c.Query("cursor")}
	args := c.Request().URI().QueryArgs()
	for _, key := range []string{"app", "status", "cursor", "limit"} {
		if len(args.PeekMulti(key)) > 1 {
			return problemReportError(c, &problemreport.InvalidError{Fields: []string{key}})
		}
	}
	if args.Has("limit") {
		// Only an omitted limit may use the service's zero-value default.
		limit, err := strconv.ParseUint(c.Query("limit"), 10, 8)
		if err != nil || limit == 0 {
			return problemReportError(c, &problemreport.InvalidError{Fields: []string{"limit"}})
		}
		query.Limit = int(limit)
	}
	page, err := h.teams.List(c.Context(), p, query)
	if err != nil {
		return problemReportError(c, err)
	}
	return c.JSON(page)
}

// Detail is GET /v1/problem-reports/:id.
//
//	@Summary		Sorun bildiriminin ayrıntılarını getir
//	@Description	Bildiren kişi kendi kaydını görür. Diğer okuyucuların erişimi kaydın uygulaması ve sahibi olan ekip üzerinden yeniden denetlenir. Yalnız bu okuyuculara reporter içinde bildirenin kimliği ve adı döner. Cevap verilmemişse answer null olur. Yanıt önbelleğe alınmaz.
//	@ID				getProblemReport
//	@Tags			Sorun bildirimleri
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Bildirim kimliği (UUID)"
//	@Success		200	{object}	problemreport.TeamDetail
//	@Failure		400	{object}	openapi.Problem	"Geçersiz bildirim kimliği (problem_report_invalid, fields)"
//	@Failure		401	{object}	openapi.Problem	"Oturum yok veya geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Bildirime erişim yok (problem_report_forbidden)"
//	@Failure		404	{object}	openapi.Problem	"Bildirim bulunamadı (problem_report_not_found) veya PROBLEM_REPORTS kapalı"
//	@Failure		500	{object}	openapi.Problem	"Beklenmeyen hata"
//	@Failure		503	{object}	openapi.Problem	"Erişim denetlenemedi veya bildirim hizmeti kullanılamıyor"
//	@Router			/problem-reports/{id} [get]
func (h *ProblemReportHandler) Detail(c fiber.Ctx) error {
	p, err := problemReportCaller(c)
	if err != nil {
		return problemReportError(c, err)
	}
	id, ok := pathID(c, "id")
	if !ok || id == uuid.Nil {
		return problemReportError(c, &problemreport.InvalidError{Fields: []string{"id"}})
	}
	detail, err := h.teams.Detail(c.Context(), p, id)
	if err != nil {
		return problemReportError(c, err)
	}
	return c.JSON(detail)
}

// problemReportPatch describes the wire format. problemreport.Patch
// validates field presence and the service checks the stored revision.
type problemReportPatch struct {
	UpdatedAt time.Time `json:"updatedAt" validate:"required" format:"date-time" example:"2026-12-19T20:50:00.123456Z"`
	Status    *string   `json:"status,omitempty" enums:"open,closed"`
	Answer    *string   `json:"answer,omitempty"`
} // @name ProblemReportPatch

// Patch is PATCH /v1/problem-reports/:id.
//
//	@Summary		Sorun bildirimini yanıtla, kapat veya yeniden aç
//	@Description	İlgili kayıtta güncel problemReport.manage yetkisi gerekir. DK salt okurdur. Son okunan updatedAt ile birlikte status veya answer alanlarından en az birini gönderin. Ek alanlar, yinelenen adlar ve null değerler reddedilir.
//	@Description	Yalnız durum değişirse yanıt korunur. Kapalı bir kaydın yanıtını değiştirmek için status alanında open gönderin. Yanıtın başındaki ve sonundaki boşluklar karşılaştırmada dikkate alınmaz. Boş yanıt kabul edilmez. Değişiklik yoksa updatedAt korunur. Eski sürümde önce güncel kaydı okuyun.
//	@ID				patchProblemReport
//	@Tags			Sorun bildirimleri
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Bildirim kimliği (UUID)"
//	@Param			body	body	problemReportPatch	true	"Son okunan sürüm ve değişiklikler"
//	@Success		200	{object}	problemreport.TeamDetail	"Güncel bildirim ayrıntıları"
//	@Failure		400	{object}	openapi.Problem	"Geçersiz kimlik, alan veya durum geçişi (problem_report_invalid, fields)"
//	@Failure		401	{object}	openapi.Problem	"Oturum yok veya geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kaydı yönetme yetkisi yok (problem_report_forbidden)"
//	@Failure		404	{object}	openapi.Problem	"Bildirim bulunamadı (problem_report_not_found) veya PROBLEM_REPORTS kapalı"
//	@Failure		409	{object}	openapi.Problem	"Kayıt değişmiş (problem_report_changed)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 1 MiB sınırını aşıyor (body_too_large, max)"
//	@Failure		500	{object}	openapi.Problem	"Beklenmeyen hata"
//	@Failure		503	{object}	openapi.Problem	"Erişim denetlenemedi veya değişiklik kaydedilemedi"
//	@Router			/problem-reports/{id} [patch]
func (h *ProblemReportHandler) Patch(c fiber.Ctx) error {
	p, err := problemReportCaller(c)
	if err != nil {
		return problemReportError(c, err)
	}
	id, ok := pathID(c, "id")
	if !ok || id == uuid.Nil {
		return problemReportError(c, &problemreport.InvalidError{Fields: []string{"id"}})
	}
	var in problemreport.Patch
	if !readProblemReportJSON(c, &in) {
		return problemReportError(c, &problemreport.InvalidError{Fields: []string{"body"}})
	}
	detail, err := h.teams.Patch(c.Context(), p, id, in)
	if err != nil {
		return problemReportError(c, err)
	}
	return c.JSON(detail)
}
