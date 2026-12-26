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
//	@Summary		Panel özetini al
//	@Description	Yönetim panelinin ana sayfası tek istekte: etkinlik sayıları, son 30 günün başvuruları (İstanbul saatiyle), süren, gelecek ve son 30 günde biten etkinlikler, panel ana sayfası (home). Girişli her kişi çağırabilir; kapsam kişinin başvurularını okuyabildiği etkinliklerdir: ticket:manage ya da ADMIN, YK, DK grubu, global:read hepsini; düzenleyici ekiplerin Liderleri, düzenleyebilen üyeleri, sertifika veren üyeleri ve Ortak düzenleyici kişiler kendi etkinliklerini görür. Kişiler bölümü (members) yalnız kişileri okuyabilene (users:read, users:manage ya da ADMIN, YK, DK grubu, global:read) gelir, başkasına null; dizin okunamazsa membersUnavailable true. members.yearMembers bugünün üyelik yılının sayılarıdır (yılın adı, üye sayısı, ekipte olup üye olmayan sayısı); yalnız üyelikleri okuyabilene gelir, yıl yokken null; members.active kayıtlı kişi sayısıdır, üyelikten bağımsızdır. home.todo.membershipYear üyelik yıllarını ayarlayana (membership:manage ya da ADMIN, YK grubu) yeni yılın açılmadığını söyler: missing bugünü içeren yıl yok, ending yılın bitmesine en çok 30 gün var; ikisinde de sonraki yıl ayarlanmamıştır, yoksa null. Kişi adı taşır, önbelleğe alınmaz.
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
//	@Summary		Etkinlik istatistiklerini al
//	@Description	Özetin kapsadığı her etkinlik başvurularıyla, geçmiş ve tarihsiz olanlar dahil (panelin etkinlik listesi). Girişli her kişi çağırabilir; kapsam kişinin başvurularını okuyabildiği etkinliklerdir: ticket:manage ya da ADMIN, YK, DK grubu, global:read hepsini; düzenleyici ekiplerin Liderleri, düzenleyebilen üyeleri, sertifika veren üyeleri ve Ortak düzenleyici kişiler kendi etkinliklerini görür. Kişinin görünümüdür, önbelleğe alınmaz.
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
