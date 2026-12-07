package handlers

import (
	"errors"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/dashboard"
)

type DashboardHandler struct {
	svc dashboard.Service
}

func NewDashboardHandler(svc dashboard.Service) *DashboardHandler {
	return &DashboardHandler{svc: svc}
}

// Summary answers GET /v1/dashboard/summary: the admin panel's counts for
// the Events the caller may read the applications of, and the Members
// section for a caller who may read people (docs/dashboard-summary.md).
// It names people, so no cache keeps it.
//
//	@Summary		Yönetim özetini getir
//	@Description	Yönetim özetini tek istekte döner: etkinlik sayıları, son 30 günün başvuruları (İstanbul saatiyle), süren, gelecek ve son 30 günde biten etkinlikler ve ana sayfa verileri (home). Üyeler bölümü (members) yalnız kişileri okuyabilene gelir, başkasına null döner; kişi dizini okunamazsa membersUnavailable true olur. Yanıt kişi adı taşır ve önbelleğe alınmaz.
//	@Description
//	@Description	Yetki: kişi token'ı taşıyan herkes; yanıt kişinin başvurularını okuyabildiği etkinlikleri kapsar. ticket:manage rolü, global:read rolü, ADMIN, YK ya da DK grubu bütün etkinlikleri görür; etkinliğin düzenleyen ekiplerinin liderleri, düzenleyebilen ve sertifika verebilen üyeleri ve ortak düzenleyenler kendi etkinliklerini görür. Üyeler bölümü için users:read ya da users:manage rolü, global:read rolü, ADMIN, YK ya da DK grubu gerekir.
//	@ID				getDashboardSummary
//	@Tags			Genel bakış
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{object}	dashboard.Summary
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Router			/dashboard/summary [get]
func (h *DashboardHandler) Summary(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		if errors.Is(err, fiber.ErrUnauthorized) {
			return problem(c, fiber.StatusUnauthorized, "Unauthorized")
		}
		return err
	}
	summary, err := h.svc.Summary(c.Context(), p)
	if err != nil {
		return err
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(summary)
}

// EventStats answers GET /v1/dashboard/event-stats: every Event the summary
// covers with its applications, past and undated ones too, for the panel's
// Event list (docs/dashboard-summary.md, "Event stats"). It is the caller's
// view, so no cache keeps it.
//
//	@Summary		Etkinlik istatistiklerini getir
//	@Description	Yönetim özetinin kapsadığı her etkinliği başvurularıyla döner; geçmiş ve tarihsiz etkinlikler de dahildir. Yanıt önbelleğe alınmaz.
//	@Description
//	@Description	Yetki: kişi token'ı taşıyan herkes; yanıt kişinin başvurularını okuyabildiği etkinlikleri kapsar. ticket:manage rolü, global:read rolü, ADMIN, YK ya da DK grubu bütün etkinlikleri görür; etkinliğin düzenleyen ekiplerinin liderleri, düzenleyebilen ve sertifika verebilen üyeleri ve ortak düzenleyenler kendi etkinliklerini görür.
//	@ID				getDashboardEventStats
//	@Tags			Genel bakış
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{object}	dashboard.EventStatsAnswer
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Router			/dashboard/event-stats [get]
func (h *DashboardHandler) EventStats(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		if errors.Is(err, fiber.ErrUnauthorized) {
			return problem(c, fiber.StatusUnauthorized, "Unauthorized")
		}
		return err
	}
	stats, err := h.svc.EventStats(c.Context(), p)
	if err != nil {
		return err
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(stats)
}
