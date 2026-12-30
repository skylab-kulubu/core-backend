package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/limiter"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/ticketpage"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// TicketPageHandler answers the ticket page's public routes
// (docs/ticket-page.md): no sign-in, the access key in the path is the
// right to read.
type TicketPageHandler struct {
	svc    *ticketpage.Service
	logger *log.Logger
}

func NewTicketPageHandler(svc *ticketpage.Service) *TicketPageHandler {
	return &TicketPageHandler{svc: svc, logger: log.Default()}
}

// TicketPDFsPerKeyMinute is how many PDFs one ticket's key may ask for in a
// minute: each one is drawn anew.
const TicketPDFsPerKeyMinute = 5

// TicketQRsPerClientMinute is the QR image's budget a minute per client
// address, its own: the mail shows it as a remote image, and Gmail's image
// proxy and Apple Mail's privacy preloading fetch it for many people from a
// few addresses (a published Event's mails go out together). The PNG is
// cheap to draw.
const TicketQRsPerClientMinute = 1200

// TicketCheckInsPerKeyMinute is how often one ticket's page may ask for
// its check-ins in a minute: the page asks every 4 seconds while it is
// shown on the Event's day (15 a minute), so two open tabs fit.
const TicketCheckInsPerKeyMinute = 30

// TicketCheckInsPerClientMinute is the check-ins route's budget a minute
// per client address, its own: at the door many holders share one address
// (the campus network, a mobile operator's NAT), each polling at 15 a
// minute. The per-key budget is the one that holds a page back.
const TicketCheckInsPerClientMinute = 3000

// TicketCheckInsLimit budgets the check-ins route by the key in its path
// (a hash of it, as TicketPDFLimit).
func TicketCheckInsLimit() fiber.Handler {
	return limiter.New(limiter.Config{
		Max:        TicketCheckInsPerKeyMinute,
		Expiration: time.Minute,
		KeyGenerator: func(c fiber.Ctx) string {
			sum := sha256.Sum256([]byte(c.Params("key")))
			return "ticket-check-ins:" + hex.EncodeToString(sum[:12])
		},
		LimitReached: func(c fiber.Ctx) error {
			ticketPageHeaders(c)
			c.Set(fiber.HeaderRetryAfter, "60")
			return problemDetailCode(c, fiber.StatusTooManyRequests, "Too Many Requests",
				"Too many requests for this ticket; retry in a minute.", "ticket_check_ins_rate_limited")
		},
	})
}

// TicketPDFLimit budgets the PDF route by the key in its path (a hash of
// it: the limiter's memory never holds the key).
func TicketPDFLimit() fiber.Handler {
	return limiter.New(limiter.Config{
		Max:        TicketPDFsPerKeyMinute,
		Expiration: time.Minute,
		KeyGenerator: func(c fiber.Ctx) string {
			sum := sha256.Sum256([]byte(c.Params("key")))
			return "ticket-pdf:" + hex.EncodeToString(sum[:12])
		},
		LimitReached: func(c fiber.Ctx) error {
			ticketPageHeaders(c)
			return problemDetailCode(c, fiber.StatusTooManyRequests, "Too Many Requests",
				"Too many PDFs for this ticket; retry in a minute.", "ticket_pdf_rate_limited")
		},
	})
}

// ticketPageHeaders keep the key out of caches, referrers and indexes.
func ticketPageHeaders(c fiber.Ctx) {
	c.Set(fiber.HeaderCacheControl, "no-store")
	c.Set(fiber.HeaderReferrerPolicy, "no-referrer")
	c.Set("X-Robots-Tag", "noindex, nofollow")
}

// ticketPageError answers a refusal with no personal data. An unexpected
// error is logged here, naming the key by its first four characters only,
// so the error handler never writes the whole path.
func (h *TicketPageHandler) ticketPageError(c fiber.Ctx, route string, err error) error {
	switch {
	case errors.Is(err, ticketpage.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, ticketpage.ErrGone):
		return problemCode(c, fiber.StatusGone, "Gone", "ticket_page_closed")
	case errors.Is(err, ticket.ErrCancelClosed):
		return problemCode(c, fiber.StatusConflict, "Conflict", "ticket_cancel_closed")
	case errors.Is(err, ticket.ErrTicketCheckedIn):
		return problemCode(c, fiber.StatusConflict, "Conflict", "ticket_checked_in")
	case errors.Is(err, ticket.ErrTicketInCompetition):
		return problemCode(c, fiber.StatusConflict, "Conflict", "ticket_in_competition")
	case errors.Is(err, ticket.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, ticket.ErrStatusUnavailable):
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", ticketStatusUnavailableCode)
	case errors.Is(err, ticketpage.ErrUnavailable):
		if !errors.Is(err, context.Canceled) {
			obslog.Printf(c.Context(), h.logger, "ticket page: %s %s: %v", route, ticketpage.LogKey(c.Params("key")), err)
		}
		c.Set(fiber.HeaderRetryAfter, "30")
		// The page and the QR sign the Ticket QR; the PDF draws it too.
		code := "ticket_qr_unavailable"
		if route == "pdf" {
			code = "ticket_pdf_unavailable"
		}
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", code)
	default:
		obslog.Printf(c.Context(), h.logger, "ticket page: %s %s: %v", route, ticketpage.LogKey(c.Params("key")), err)
		return problemCode(c, fiber.StatusInternalServerError, "Internal Server Error", "internal_error")
	}
}

// Page is GET /v1/public/tickets/{key}.
//
//	@Summary		Bilet sayfasını al
//	@Description	Kulüp sitesinin bilet sayfasının okuduğu JSON: etkinlik (ad, zaman, yer, harita, kapak, tema, düzenleyiciler), sahibin adı, bilet kodu, durum (state: active, event_cancelled, ended, ticket_cancelled, waitlisted), cancellable (sahibi şimdi iptal edebilir mi) ve etkin bilette QR token'ı ile QR ve PDF adresleri; iptal edilmiş etkinlik, iptal edilmiş ya da bekleme listesindeki bilette QR ve PDF gelmez. Kişinin e-postası, telefonu gelmez. Giriş yok: yoldaki erişim anahtarı okuma hakkıdır. Bilinmeyen anahtar, sahibi olmayan ya da hesabı etkin olmayan kişinin bileti, taslak ya da arşivlenmiş etkinlik 404; etkinlik bitişinden sayfanın süresi kadar sonra 410 ticket_page_closed. Yanıt önbelleğe alınmaz (no-store, no-referrer, noindex). İstemci adresi başına dakikada 120 istek (aşılınca 429 rate_limited, Retry-After).
//	@ID				getTicketPage
//	@Tags			Bilet sayfası
//	@Security
//	@Produce		json
//	@Param			key	path		string	true	"Biletin erişim anahtarı (postadaki bağlantıdan)"
//	@Success		200	{object}	ticketpage.View
//	@Failure		404	{object}	openapi.Problem	"Anahtar bilinmiyor ya da sayfa yok"
//	@Failure		410	{object}	openapi.Problem	"Sayfa kapandı (ticket_page_closed)"
//	@Failure		429	{object}	openapi.Problem	"İstemci adresi başına dakikada 120 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Failure		503	{object}	openapi.Problem	"QR imzalanamıyor (ticket_qr_unavailable; Retry-After 30)"
//	@Router			/public/tickets/{key} [get]
func (h *TicketPageHandler) Page(c fiber.Ctx) error {
	ticketPageHeaders(c)
	view, err := h.svc.Page(c.Context(), c.Params("key"))
	if err != nil {
		return h.ticketPageError(c, "page", err)
	}
	return c.JSON(view)
}

// TicketCancelsPerClientMinute is the cancel route's budget a minute per
// client address (kontenjan-iptal-hatirlatma 03).
const TicketCancelsPerClientMinute = 10

// Cancel is POST /v1/public/tickets/{key}/cancel: no body; 200
// {"state":"ticket_cancelled"}, again for a Ticket already cancelled. The
// log line names the request alone: never the key, the Ticket or a person.
//
//	@Summary		Bileti sayfadan iptal et
//	@Description	Biletin sahibi bilet sayfasından biletini iptal eder; gövde yok. Etkin bilet etkinlik başlayana dek, bekleme listesindeki etkinlik bitene dek (sonra 409 ticket_cancel_closed); katılmış (yoklaması alınmış ya da canlı oturumu olmayan etkinlikte mekân girişi olan; ticket_checked_in) ve yarışma katılımcısının (ticket_in_competition) bileti iptal edilmez. Zaten iptal edilmiş bilet de aynı yanıtı alır: {"state":"ticket_cancelled"}. Bilet durum postaları açıksa sahibine söylenir, etkin biletin yeri bekleme listesine geçer. Giriş yok: yoldaki erişim anahtarı okuma hakkıdır. Bilinmeyen anahtar, sahibi olmayan ya da hesabı etkin olmayan kişinin bileti, taslak ya da arşivlenmiş etkinlik 404; etkinlik bitişinden sayfanın süresi kadar sonra 410 ticket_page_closed. Yanıt önbelleğe alınmaz (no-store, no-referrer, noindex). İstemci adresi başına dakikada 10 istek (aşılınca 429 rate_limited, Retry-After).
//	@ID				cancelTicketFromPage
//	@Tags			Bilet sayfası
//	@Security
//	@Produce		json
//	@Param			key	path		string	true	"Biletin erişim anahtarı (postadaki bağlantıdan)"
//	@Success		200	{object}	ticketpage.CancelView
//	@Failure		404	{object}	openapi.Problem	"Anahtar bilinmiyor ya da sayfa yok"
//	@Failure		409	{object}	openapi.Problem	"İptal süresi geçti (ticket_cancel_closed), katılmış (ticket_checked_in) ya da yarışma katılımcısının (ticket_in_competition)"
//	@Failure		410	{object}	openapi.Problem	"Sayfa kapandı (ticket_page_closed)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"İstemci adresi başına dakikada 10 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Failure		503	{object}	openapi.Problem	"Bilet deposu durum tutmuyor (ticket_status_unavailable)"
//	@Router			/public/tickets/{key}/cancel [post]
func (h *TicketPageHandler) Cancel(c fiber.Ctx) error {
	ticketPageHeaders(c)
	view, err := h.svc.Cancel(c.Context(), c.Params("key"))
	if err != nil {
		return h.ticketPageError(c, "cancel", err)
	}
	obslog.Printf(c.Context(), h.logger, `{"event":"ticket_cancelled_by_holder","route":"ticket_page","correlation_id":%q}`, obs.RequestID(c))
	return c.JSON(view)
}

// CheckIns is GET /v1/public/tickets/{key}/check-ins.
//
//	@Summary		Biletin yoklamalarını al
//	@Description	Bilet sayfasının etkinlik günü açıkken yokladığı liste: biletin kendi yoklamaları, oturumun başlığı ve anıyla, en eskisi önce (kapıda sahibini karşılamak için). Giriş yok: yoldaki erişim anahtarı okuma hakkıdır. Bilinmeyen anahtar, sahibi olmayan ya da hesabı etkin olmayan kişinin bileti, taslak ya da arşivlenmiş etkinlik 404; etkinlik bitişinden sayfanın süresi kadar sonra 410 ticket_page_closed. Yanıt önbelleğe alınmaz (no-store, no-referrer, noindex). Bütçe anahtar başına dakikada 30 (aşılınca 429 ticket_check_ins_rate_limited, Retry-After 60) ve istemci adresi başına dakikada 3000 (aşılınca 429 rate_limited, Retry-After).
//	@ID				listTicketPageCheckIns
//	@Tags			Bilet sayfası
//	@Security
//	@Produce		json
//	@Param			key	path		string	true	"Biletin erişim anahtarı (postadaki bağlantıdan)"
//	@Success		200	{object}	ticketpage.CheckInsView
//	@Failure		404	{object}	openapi.Problem	"Anahtar bilinmiyor ya da sayfa yok"
//	@Failure		410	{object}	openapi.Problem	"Sayfa kapandı (ticket_page_closed)"
//	@Failure		429	{object}	openapi.Problem	"Anahtar başına bütçe aşıldı (ticket_check_ins_rate_limited); istemci adresi başına bütçe aşıldı (rate_limited)"
//	@Router			/public/tickets/{key}/check-ins [get]
func (h *TicketPageHandler) CheckIns(c fiber.Ctx) error {
	ticketPageHeaders(c)
	view, err := h.svc.CheckIns(c.Context(), c.Params("key"))
	if err != nil {
		return h.ticketPageError(c, "check-ins", err)
	}
	return c.JSON(view)
}

// QR is GET /v1/public/tickets/{key}/qr.png.
//
//	@Summary		Bilet QR'ını PNG olarak al
//	@Description	Biletin kapıda okutulan QR'ı (bilet QR'ı, kid tk-e1): 512 piksel, siyah beyaz PNG; postadaki uzak görsel budur. İptal edilmiş etkinlik, iptal edilmiş ya da bekleme listesindeki bilet 410. Giriş yok: yoldaki erişim anahtarı okuma hakkıdır. Bilinmeyen anahtar, sahibi olmayan ya da hesabı etkin olmayan kişinin bileti, taslak ya da arşivlenmiş etkinlik 404; etkinlik bitişinden sayfanın süresi kadar sonra 410 ticket_page_closed. Yanıt önbelleğe alınmaz (no-store, no-referrer, noindex). İstemci adresi başına dakikada 1200 istek (posta sağlayıcılarının görsel vekilleri birçok kişi için az adresten ister; aşılınca 429 rate_limited, Retry-After).
//	@ID				getTicketPageQR
//	@Tags			Bilet sayfası
//	@Security
//	@Produce		image/png
//	@Param			key	path		string	true	"Biletin erişim anahtarı (postadaki bağlantıdan)"
//	@Success		200	{file}		binary			"PNG görsel"
//	@Failure		404	{object}	openapi.Problem	"Anahtar bilinmiyor ya da sayfa yok"
//	@Failure		410	{object}	openapi.Problem	"Sayfa kapandı (ticket_page_closed) ya da bilette QR yok"
//	@Failure		429	{object}	openapi.Problem	"İstemci adresi başına dakikada 1200 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Failure		503	{object}	openapi.Problem	"QR imzalanamıyor (ticket_qr_unavailable; Retry-After 30)"
//	@Router			/public/tickets/{key}/qr.png [get]
func (h *TicketPageHandler) QR(c fiber.Ctx) error {
	ticketPageHeaders(c)
	png, err := h.svc.QRPNG(c.Context(), c.Params("key"))
	if err != nil {
		return h.ticketPageError(c, "qr", err)
	}
	c.Set(fiber.HeaderContentType, "image/png")
	return c.Send(png)
}

// PDF is GET /v1/public/tickets/{key}/pdf.
//
//	@Summary		Bileti PDF olarak al
//	@Description	Biletin PDF'i (A4; uzun program ya da açıklamada daha çok sayfa), her istekte yeniden çizilir, saklanmaz; ek olarak iner (Content-Disposition). İptal edilmiş etkinlik, iptal edilmiş ya da bekleme listesindeki bilet 410. Çizici yoksa, meşgulse ya da cevap vermiyorsa 503 ticket_pdf_unavailable (Retry-After 30). Giriş yok: yoldaki erişim anahtarı okuma hakkıdır. Bilinmeyen anahtar, sahibi olmayan ya da hesabı etkin olmayan kişinin bileti, taslak ya da arşivlenmiş etkinlik 404; etkinlik bitişinden sayfanın süresi kadar sonra 410 ticket_page_closed. Yanıt önbelleğe alınmaz (no-store, no-referrer, noindex). Bütçe anahtar başına dakikada 5 PDF (aşılınca 429 ticket_pdf_rate_limited) ve sayfayla ortak istemci adresi başına dakikada 120 istek (aşılınca 429 rate_limited, Retry-After).
//	@ID				getTicketPagePDF
//	@Tags			Bilet sayfası
//	@Security
//	@Produce		application/pdf
//	@Param			key	path		string	true	"Biletin erişim anahtarı (postadaki bağlantıdan)"
//	@Success		200	{file}		binary			"PDF bilet"
//	@Header			200	{string}	Content-Disposition	"attachment; filename=…"
//	@Failure		404	{object}	openapi.Problem	"Anahtar bilinmiyor ya da sayfa yok"
//	@Failure		410	{object}	openapi.Problem	"Sayfa kapandı (ticket_page_closed) ya da bilette PDF yok"
//	@Failure		429	{object}	openapi.Problem	"Anahtar başına PDF bütçesi aşıldı (ticket_pdf_rate_limited); istemci adresi başına bütçe aşıldı (rate_limited)"
//	@Failure		503	{object}	openapi.Problem	"PDF şimdi çizilemiyor (ticket_pdf_unavailable)"
//	@Router			/public/tickets/{key}/pdf [get]
func (h *TicketPageHandler) PDF(c fiber.Ctx) error {
	ticketPageHeaders(c)
	name, pdf, err := h.svc.PDF(c.Context(), c.Params("key"))
	if err != nil {
		return h.ticketPageError(c, "pdf", err)
	}
	c.Set(fiber.HeaderContentType, "application/pdf")
	c.Set(fiber.HeaderContentDisposition, `attachment; filename="`+name+`"`)
	c.Set(fiber.HeaderContentLength, strconv.Itoa(len(pdf)))
	return c.Send(pdf)
}
