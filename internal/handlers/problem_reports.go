package handlers

import (
	"encoding/json"
	"errors"
	"math"
	"mime"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/problemreport"
)

// ProblemReportHandler serves a person's own reports (docs/problem-reports.md).
type ProblemReportHandler struct {
	reports *problemreport.Service
}

func NewProblemReportHandler(reports *problemreport.Service) *ProblemReportHandler {
	return &ProblemReportHandler{reports: reports}
}

// A submission returns only a receipt. A retry can already have an answer.
type problemReportReceipt struct {
	ID        uuid.UUID `json:"id"`
	Kind      string    `json:"kind"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"createdAt"`
	Answer    *string   `json:"answer"`
} // @name ProblemReportReceipt

func problemReportError(c fiber.Ctx, err error) error {
	var invalid *problemreport.InvalidError
	var limited *problemreport.RateLimitError
	switch {
	case errors.Is(err, problemreport.ErrForbidden):
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "problem_report_forbidden")
	case errors.As(err, &invalid):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request",
			"Invalid problem report fields.", "problem_report_invalid", fiber.Map{"fields": invalid.Fields})
	case errors.Is(err, problemreport.ErrAppUnknown):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "problem_report_app_unknown")
	case errors.Is(err, problemreport.ErrIdempotencyConflict):
		return problemCode(c, fiber.StatusConflict, "Conflict", "idempotency_conflict")
	case errors.As(err, &limited):
		seconds := max(1, int(math.Ceil(limited.RetryAfter.Seconds())))
		c.Set(fiber.HeaderRetryAfter, strconv.Itoa(seconds))
		return problemWithFields(c, fiber.StatusTooManyRequests, "Too Many Requests",
			"Retry after the given seconds.", "problem_report_rate_limited", fiber.Map{"retryAfterSeconds": seconds})
	case errors.Is(err, problemreport.ErrUnavailable):
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "problem_report_unavailable")
	default:
		// An underlying error may contain private report text.
		return problem(c, fiber.StatusInternalServerError, "Internal Server Error")
	}
}

// Create is POST /v1/problem-reports.
//
//	@Summary		Sorun bildir
//	@Description	Bildiren kişi oturumdan belirlenir. app yapılandırılmış uygulama adı, kind bug, suggestion veya other olmalıdır. description baş ve sondaki boşluklar çıkarılınca 10–2000 karakter olmalıdır. context içindeki her alan en fazla 100 karakter olabilir. mediaIds atlanır veya boş dizi gönderilir. Alan adları büyük ve küçük harfe duyarlıdır. Ek alanlar, yinelenen adlar ve null değerler reddedilir.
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
	p, err := caller(c)
	if err != nil {
		return err
	}
	// Reject service accounts before parsing even a malformed body.
	if p.ServiceAccount || p.Product != "" {
		return problemReportError(c, problemreport.ErrForbidden)
	}
	var in problemreport.Input
	mediaType, _, err := mime.ParseMediaType(c.Get(fiber.HeaderContentType))
	if err != nil || mediaType != fiber.MIMEApplicationJSON || json.Unmarshal(requestBody(c), &in) != nil {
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
	p, err := caller(c)
	if err != nil {
		return err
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
