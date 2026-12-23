package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/limiter"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/attendancedisplay"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
)

// AttendanceDisplays is an Event's attendance display links
// (attendancedisplay.Service).
type AttendanceDisplays interface {
	Create(ctx context.Context, p authz.Principal, eventID uuid.UUID, in attendancedisplay.Input) (attendancedisplay.Created, error)
	List(ctx context.Context, p authz.Principal, eventID uuid.UUID) ([]attendancedisplay.View, error)
	Revoke(ctx context.Context, p authz.Principal, eventID, displayID uuid.UUID) error
	Current(ctx context.Context, key string) (attendancedisplay.Current, error)
}

// AttendanceDisplayHandler serves the links and their screens
// (docs/attendance-display.md).
type AttendanceDisplayHandler struct {
	displays AttendanceDisplays
	logger   *log.Logger
}

func NewAttendanceDisplayHandler(displays AttendanceDisplays) *AttendanceDisplayHandler {
	return &AttendanceDisplayHandler{displays: displays, logger: log.Default()}
}

// AttendanceDisplaysPerKeyMinute is how often one link's screens may ask in
// a minute: at the default lifetime a screen asks every 15 seconds, so the
// projector, OBS and a preview are 12, and a reload or two fits.
const AttendanceDisplaysPerKeyMinute = 20

// AttendanceDisplayLimit budgets the screen's route by the key in its path
// (a hash of it: the limiter's memory never holds the key).
func AttendanceDisplayLimit() fiber.Handler {
	limited := doorQRRateLimited("attendance_display_rate_limited")
	return limiter.New(limiter.Config{
		Max:        AttendanceDisplaysPerKeyMinute,
		Expiration: time.Minute,
		KeyGenerator: func(c fiber.Ctx) string {
			sum := sha256.Sum256([]byte(c.Params("displayKey")))
			return "attendance-display:" + hex.EncodeToString(sum[:12])
		},
		LimitReached: func(c fiber.Ctx) error {
			ticketPageHeaders(c)
			return limited(c)
		},
	})
}

// attendanceDisplayBody is POST /v1/events/{id}/attendance-displays's body.
type attendanceDisplayBody struct {
	// SessionID pins the link to a Session; left out, it follows the clock.
	SessionID *uuid.UUID `json:"sessionId"`
	// Label is what the panel's list calls it, 1–80 characters.
	Label string `json:"label" validate:"required" example:"Oditoryum perdesi"`
	// TTLSeconds is how long each QR lives, 60–180.
	TTLSeconds *int `json:"ttlSeconds" default:"60" example:"60"`
} //	@name	AttendanceDisplayRequest

// attendanceDisplayList is GET /v1/events/{id}/attendance-displays's answer.
type attendanceDisplayList struct {
	Items []attendancedisplay.View `json:"items"`
} //	@name	AttendanceDisplayList

func attendanceDisplayError(c fiber.Ctx, err error) error {
	var invalid *attendancedisplay.InvalidError
	switch {
	case errors.As(err, &invalid):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Bad Request", "attendance_display_invalid", fiber.Map{"fields": invalid.Fields})
	case errors.Is(err, attendancedisplay.ErrNoEventDates):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "event_dates_required")
	case errors.Is(err, attendancedisplay.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	default:
		return ticketError(c, err)
	}
}

// caller and the Event's id; with ok false the answer is written.
func (h *AttendanceDisplayHandler) event(c fiber.Ctx) (p authz.Principal, eventID uuid.UUID, ok bool, err error) {
	c.Set(fiber.HeaderCacheControl, "no-store")
	p, err = caller(c)
	if err != nil {
		return p, uuid.Nil, false, problem(c, fiber.StatusUnauthorized, "Unauthorized")
	}
	eventID, err = uuid.Parse(c.Params("id"))
	if err != nil {
		return p, uuid.Nil, false, badID(c, "id")
	}
	return p, eventID, true, nil
}

// Create is POST /v1/events/{id}/attendance-displays.
//
//	@Summary		Yoklama ekranı bağlantısı oluştur
//	@Description	Projeksiyonda ya da OBS'de giriş yapmadan açılan, dönen yoklama QR'ını gösteren bir bağlantı oluşturur. url yalnız bu yanıtta gelir; core anahtarın yalnız özetini saklar, kaybolan bağlantı iptal edilip yenisi açılır. sessionId verilirse ekran o oturumun QR'ını oturum penceresi boyunca (başlangıçtan 12 saat önce, bitişten 12 saat sonra) gösterir; verilmezse o anda süren oturumu saatten bulur. Oturumun başlangıç ve bitiş saati olmalıdır. ttlSeconds her QR'ın ömrüdür (60–180, varsayılan 60); görüntü salona gecikmeli ulaşıyorsa uzatılır. Bağlantı etkinliğin bitişinden 12 saat sonra ölür. Bağlantıyı açan herkes yoklama QR'ını görür: canlı yayına konmaz. Yetki: etkinliğin kapısında yoklama alabilen: ticket:validate (ya da ADMIN, YK grubu), etkinliğin kapı görevlileri, düzenleyici ekiplerden birinin Lideri ya da Ortak düzenleyici kişi; ekibin kapı taraması (Team door scan) açıksa o ekibin üyeleri.
//	@ID				createAttendanceDisplay
//	@Tags			Oturumlar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Etkinlik"	format(uuid)
//	@Param			body	body		AttendanceDisplayRequest	true	"Ad, varsa oturum ve QR ömrü"
//	@Success		201		{object}	attendancedisplay.Created
//	@Failure		400		{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz, alan geçersiz (attendance_display_invalid; fields: label, ttlSeconds, sessionId: oturum bu etkinlikte yok, arşivde ya da iptal), oturumun saatleri yok (session_times_required) ya da etkinliğin tarihi yok (event_dates_required)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Kapıda yoklama yetkisi yok ya da etkinlik açık değil (event_closed; reason: event_not_published, event_cancelled, event_archived, event_ended)"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak; ATTENDANCE_DISPLAY_URL boşsa her zaman"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/events/{id}/attendance-displays [post]
func (h *AttendanceDisplayHandler) Create(c fiber.Ctx) error {
	p, eventID, ok, err := h.event(c)
	if !ok {
		return err
	}
	var body attendanceDisplayBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	created, err := h.displays.Create(c.Context(), p, eventID, attendancedisplay.Input{
		SessionID: body.SessionID, Label: body.Label, TTLSeconds: body.TTLSeconds,
	})
	if err != nil {
		return attendanceDisplayError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

// List is GET /v1/events/{id}/attendance-displays.
//
//	@Summary		Yoklama ekranı bağlantılarını listele
//	@Description	Etkinliğin yoklama ekranı bağlantıları, en yenisi önce, iptal edilenler dahil: ad, sabitlendiği oturum, açan kişi (createdBy, createdByName), ekranı en son ne zaman sordu (lastSeenAt, dakika hassasiyetinde) ve ekranın şu an gösterdiği durum (state). Bağlantının adresi gelmez. Yetki: etkinliğin kapısında yoklama alabilen: ticket:validate (ya da ADMIN, YK grubu), etkinliğin kapı görevlileri, düzenleyici ekiplerden birinin Lideri ya da Ortak düzenleyici kişi; ekibin kapı taraması (Team door scan) açıksa o ekibin üyeleri. Etkinliğin biletlerini okuyabilen de okur (DK grubu, global:read).
//	@ID				listAttendanceDisplays
//	@Tags			Oturumlar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik"	format(uuid)
//	@Success		200	{object}	attendanceDisplayList
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Bağlantıları okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok, arşivde ya da görülemeyen taslak; ATTENDANCE_DISPLAY_URL boşsa her zaman"
//	@Router			/events/{id}/attendance-displays [get]
func (h *AttendanceDisplayHandler) List(c fiber.Ctx) error {
	p, eventID, ok, err := h.event(c)
	if !ok {
		return err
	}
	list, err := h.displays.List(c.Context(), p, eventID)
	if err != nil {
		return attendanceDisplayError(c, err)
	}
	return c.JSON(attendanceDisplayList{Items: list})
}

// Revoke is DELETE /v1/events/{id}/attendance-displays/{displayId}.
//
//	@Summary		Yoklama ekranı bağlantısını iptal et
//	@Description	Bağlantıyı iptal eder; ekranı bir sonraki sorusunda revoked alır ve QR göstermez. O ana kadar gösterdiği son QR kendi ömrü bitene kadar (en çok 180 saniye) geçer. Zaten iptal edilmiş bağlantı için de 204. Etkinlik taslak, iptal, arşivde ya da bitmiş olsa da iptal edilir. Yetki: etkinliğin kapısında yoklama alabilen: ticket:validate (ya da ADMIN, YK grubu), etkinliğin kapı görevlileri, düzenleyici ekiplerden birinin Lideri ya da Ortak düzenleyici kişi; ekibin kapı taraması (Team door scan) açıksa o ekibin üyeleri.
//	@ID				revokeAttendanceDisplay
//	@Tags			Oturumlar
//	@Security		keycloak
//	@Produce		json
//	@Param			id			path	string	true	"Etkinlik"	format(uuid)
//	@Param			displayId	path	string	true	"Bağlantı"	format(uuid)
//	@Success		204
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kapıda yoklama yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik ya da bağlantı yok; ATTENDANCE_DISPLAY_URL boşsa her zaman"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/events/{id}/attendance-displays/{displayId} [delete]
func (h *AttendanceDisplayHandler) Revoke(c fiber.Ctx) error {
	p, eventID, ok, err := h.event(c)
	if !ok {
		return err
	}
	displayID, err := uuid.Parse(c.Params("displayId"))
	if err != nil {
		return badID(c, "displayId")
	}
	if err := h.displays.Revoke(c.Context(), p, eventID, displayID); err != nil {
		return attendanceDisplayError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// Current is GET /v1/attendance-displays/{displayKey}/current.
//
//	@Summary		Yoklama ekranının şu an göstereceğini al
//	@Description	Ekran sayfasının okuduğu JSON. Giriş yok: yoldaki anahtar okuma hakkıdır. state active ise o oturumun yeni basılmış yoklama QR'ı (url ve çizimi svg: siyah beyaz, dört modül boşluklu) gelir; öteki durumlarda QR gelmez: between_sessions (sıradaki oturum sessionTitle ve startsAt ile), overlap_pick_needed (aynı anda birden çok oturum: oturuma sabit bağlantı gerekir), not_started, ended, revoked. Ekran refreshAfterSeconds sonra yeniden sorar, durum ne olursa olsun. Yanıt önbelleğe alınmaz (no-store, no-referrer, noindex). Bağlantı başına dakikada 20 istek (attendance_display_rate_limited), istemci adresi başına 120 (rate_limited); aşılınca 429, Retry-After.
//	@ID				getAttendanceDisplayCurrent
//	@Tags			Oturumlar
//	@Security
//	@Produce		json
//	@Param			displayKey	path		string	true	"Bağlantının anahtarı"
//	@Success		200			{object}	attendancedisplay.Current
//	@Failure		404			{object}	openapi.Problem	"Böyle bir bağlantı yok (not_found)"
//	@Failure		429			{object}	openapi.Problem	"İstek bütçesi aşıldı (attendance_display_rate_limited, rate_limited; retryAfterSeconds)"
//	@Header			429			{string}	Retry-After		"Yeniden denemeden önce beklenecek saniye"
//	@Failure		500			{object}	openapi.Problem	"Beklenmeyen hata (internal_error)"
//	@Router			/attendance-displays/{displayKey}/current [get]
func (h *AttendanceDisplayHandler) Current(c fiber.Ctx) error {
	ticketPageHeaders(c)
	current, err := h.displays.Current(c.Context(), c.Params("displayKey"))
	if errors.Is(err, attendancedisplay.ErrNotFound) {
		// The site calls a link invalid on this code only.
		return problemCode(c, fiber.StatusNotFound, "Not Found", "not_found")
	}
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			obslog.Printf(c.Context(), h.logger, "attendance display: current: %v", err)
		}
		return problemCode(c, fiber.StatusInternalServerError, "Internal Server Error", "internal_error")
	}
	return c.JSON(current)
}
