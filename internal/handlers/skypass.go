package handlers

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/limiter"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/skypass"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/ticketqr"
)

type SkyPassHandler struct {
	svc     skypass.Service
	tickets ticket.Service
	// ticketKeys are the Ticket QR public keys published next to SkyPass's
	// (docs/ticket-qr.md); nil publishes none.
	ticketKeys TicketQRKeys
}

// TicketQRKeys are the Ticket QR public keys (*ticketqr.Signer).
type TicketQRKeys interface {
	JWKs() []ticketqr.JWK
}

func NewSkyPassHandler(svc skypass.Service, tickets ticket.Service) *SkyPassHandler {
	return &SkyPassHandler{svc: svc, tickets: tickets}
}

// WithTicketQRKeys publishes keys in the JWKS too.
func (h *SkyPassHandler) WithTicketQRKeys(keys TicketQRKeys) *SkyPassHandler {
	h.ticketKeys = keys
	return h
}

type cardBindBody struct {
	UID    string     `json:"uid"`
	UserID *uuid.UUID `json:"userId"`
} //	@name	SkyPassCardBindRequest

type verifyBody struct {
	Token string `json:"token"`
} //	@name	SkyPassVerifyRequest

type settleBody struct {
	Token string `json:"token"`
	UID   string `json:"uid"`
	// When the door device took the scan, for a scan sent later
	// (RFC 3339). Empty means now.
	ScannedAt string `json:"scannedAt"`
	// In venue entry mode, a scan at a session's door also takes the
	// session's check-in; ignored at the event's door.
	CheckIn bool `json:"checkIn"`
} //	@name	DoorScanRequest

// doorScanDuplicate is offlineDuplicate's answer, for the document: the
// record already there for a scan sent later.
type doorScanDuplicate struct {
	Duplicate bool `json:"duplicate"`
	// check_in, or entry for the day's venue entry.
	Kind string `json:"kind" example:"check_in"`
	// Null when the record came from a scan sent at once.
	ScannedAt *time.Time `json:"scannedAt"`
	// The record's id; present, with createdAt, when the record could be
	// read.
	ID        *uuid.UUID `json:"id,omitempty"`
	CreatedAt *time.Time `json:"createdAt,omitempty"`
	// The person's name, on a venue entry.
	Name string `json:"name,omitempty"`
} //	@name	DoorScanDuplicate

// scanContext is ctx carrying the body's scannedAt, checked against core's
// clock: 400 scanned_at_invalid for one that is not RFC 3339, 422
// scanned_at_in_future or scanned_at_too_old outside the bounds. ok false
// means the answer is written.
func scanContext(c fiber.Ctx, body settleBody) (context.Context, bool, error) {
	ctx := c.Context()
	raw := strings.TrimSpace(body.ScannedAt)
	if raw == "" {
		return ctx, true, nil
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return ctx, false, problemDetailCode(c, fiber.StatusBadRequest, "Bad Request",
			"scannedAt is not an RFC 3339 time.", "scanned_at_invalid")
	}
	switch err := ticket.CheckScannedAt(at, time.Now()); {
	case errors.Is(err, ticket.ErrScannedAtFuture):
		return ctx, false, problemDetailCode(c, fiber.StatusUnprocessableEntity, "Unprocessable Entity",
			"scannedAt is ahead of the server's clock; check the device's time.", "scanned_at_in_future")
	case errors.Is(err, ticket.ErrScannedAtTooOld):
		return ctx, false, problemDetailCode(c, fiber.StatusUnprocessableEntity, "Unprocessable Entity",
			"scannedAt is older than the door accepts (72 hours).", "scanned_at_too_old")
	}
	return skypass.WithScannedAt(ticket.WithScannedAt(ctx, at), at), true, nil
}

// offlineDuplicate answers a scan sent later whose Ticket is already in
// (that day's Venue entry, or that Session's Check-in): 200 with
// duplicate true and the record that is there (its id, scannedAt: null for
// a scan core took as it came, createdAt), so the door app sending its
// queue again, or two doors' queues, end as one record
// (docs/offline-door.md). handled false for anything else; a scan core took
// as it came never gets here (409 as before).
func offlineDuplicate(c fiber.Ctx, err error) (bool, error) {
	var dup *ticket.DuplicateScanError
	if !errors.As(err, &dup) {
		return false, nil
	}
	body := fiber.Map{"duplicate": true, "kind": dup.Kind, "scannedAt": dup.ScannedAt}
	if dup.ID != uuid.Nil {
		body["id"], body["createdAt"] = dup.ID, dup.CreatedAt
	}
	if dup.Kind == ticket.KindEntry {
		body["name"] = dup.Name
	}
	return true, c.Status(fiber.StatusOK).JSON(body)
}

func skypassError(c fiber.Ctx, err error) error {
	var limited *skypass.WalletRateLimitError
	switch {
	case errors.As(err, &limited):
		seconds := int(math.Ceil(limited.RetryAfter.Seconds()))
		if seconds < 1 {
			seconds = 1
		}
		c.Set(fiber.HeaderRetryAfter, strconv.Itoa(seconds))
		return problemWithFields(c, fiber.StatusTooManyRequests, "Too Many Requests",
			"Too many wrong codes for this pass; retry after the given seconds.", "skypass_wallet_rate_limited",
			fiber.Map{"retryAfterSeconds": seconds})
	case errors.Is(err, skypass.ErrWalletCodeUsed):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict",
			"This Wallet code was already used; the pass shows a new one within a minute.", "skypass_wallet_code_used")
	case errors.Is(err, skypass.ErrWalletOff):
		return problemDetailCode(c, fiber.StatusServiceUnavailable, "Service Unavailable",
			"Google Wallet is not set up.", "skypass_google_wallet_off")
	case errors.Is(err, skypass.ErrWalletUpstream):
		c.Set(fiber.HeaderRetryAfter, "30")
		return problemDetailCode(c, fiber.StatusBadGateway, "Bad Gateway",
			"Google Wallet did not answer; try again.", "skypass_google_wallet_unavailable")
	case errors.Is(err, fiber.ErrUnauthorized):
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	case errors.Is(err, skypass.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, skypass.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, skypass.ErrConflict):
		return problem(c, fiber.StatusConflict, "Conflict")
	case errors.Is(err, skypass.ErrExpired):
		return problemDetailCode(c, fiber.StatusUnauthorized, "Unauthorized", "SkyPass kodunun süresi dolmuş.", "skypass_qr_expired")
	case errors.Is(err, skypass.ErrInvalid):
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	default:
		return err
	}
}

// JWKS is SkyPass's key (sp-e1) and the Ticket QR's (tk-e1, and the
// previous one during a rotation's window): a scanner picks the key by the
// token's kid (docs/ticket-qr.md). Also served as /v1/door/jwks.
//
//	@Summary		SkyPass ve bilet QR'ı açık anahtarlarını getir
//	@Description	Kapı tarayıcısının çevrimdışı doğrulamada kullandığı ES256 açık anahtarları (JWKS) döner: SkyPass (kid sp-e1) ve bilet QR'ı (kid tk-e1; anahtar değişimi sırasında bir öncekiyle birlikte). Tarayıcı anahtarı token'ın kid değerine göre seçer; GET /door/jwks aynı anahtarları döner.
//	@Description
//	@Description	Yetki: gerekmez.
//	@ID				getSkyPassJWKS
//	@Tags			SkyPass
//	@Security
//	@Produce		json
//	@Success		200	{object}	skypass.JWKS
//	@Router			/skypass/jwks [get]
func (h *SkyPassHandler) JWKS(c fiber.Ctx) error {
	set := h.svc.JWKS()
	if h.ticketKeys != nil {
		for _, k := range h.ticketKeys.JWKs() {
			set.Keys = append(set.Keys, skypass.JWK{Kty: k.Kty, Kid: k.Kid, Alg: k.Alg, Use: k.Use, Crv: k.Crv, X: k.X, Y: k.Y})
		}
	}
	return c.JSON(set)
}

// DoorJWKS is JWKS under its other name, /v1/door/jwks: the keys a door
// checks SkyPass's and the Ticket QR's tokens with.
//
//	@Summary		Kapının doğrulama anahtarlarını getir
//	@Description	GET /skypass/jwks ile aynı anahtar takımını döner: SkyPass (kid sp-e1) ve bilet QR'ı (kid tk-e1) ES256 açık anahtarları.
//	@Description
//	@Description	Yetki: gerekmez.
//	@ID				getDoorJWKS
//	@Tags			SkyPass
//	@Security
//	@Produce		json
//	@Success		200	{object}	skypass.JWKS
//	@Router			/door/jwks [get]
func (h *SkyPassHandler) DoorJWKS(c fiber.Ctx) error { return h.JWKS(c) }

// BindCard is POST /v1/skypass/card-bind: the caller binds their Student
// card's UID; an admin clears another person's.
//
//	@Summary		Öğrenci kartını bağla
//	@Description	Çağıran kişi öğrenci kartının UID'ini SkyPass'ına bağlar (onaltılık 8–20 hane, çift sayıda; ":", "-" ve boşluk yok sayılır); boş uid kendi kartını kaldırır. userId başka bir kişiyi gösterirse yalnız o kişinin kartını kaldırmak için kullanılır (uid boş); başkasına kart bağlanamaz. Yanıt kişinin güncel kaydıdır.
//	@Description
//	@Description	Yetki: kendi kartı için kişi token'ı, ek rol gerekmez; başkasının kartını kaldırmak için users:manage rolü, ADMIN ya da YK grubu.
//	@ID				bindSkyPassCard
//	@Tags			SkyPass
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		SkyPassCardBindRequest	true	"Kart UID'i, isteğe bağlı kişi"
//	@Success		200		{object}	user.User
//	@Failure		400		{object}	openapi.Problem	"Gövde ya da UID geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Başkasının kartını kaldırma yetkisi yok ya da başkasına kart bağlanmak istendi"
//	@Failure		404		{object}	openapi.Problem	"Kişi yok ya da hesabı etkin değil"
//	@Failure		409		{object}	openapi.Problem	"Kart başka bir kişiye bağlı"
//	@Router			/skypass/card-bind [post]
func (h *SkyPassHandler) BindCard(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return skypassError(c, err)
	}
	var body cardBindBody
	if err := c.Bind().Body(&body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	got, err := h.svc.BindCard(c.Context(), p, body.UID, body.UserID)
	if err != nil {
		return skypassError(c, err)
	}
	return c.JSON(got)
}

// UnbindCard removes the caller's own bound card (docs/skypass-card.md).
//
//	@Summary		Öğrenci kartını kaldır
//	@Description	Çağıran kişinin SkyPass'ına bağlı öğrenci kartını kaldırır; bağlı kart yoksa da 204 döner.
//	@Description
//	@Description	Yetki: kişi token'ı; ek rol gerekmez, yalnız kendi kartı için.
//	@ID				unbindSkyPassCard
//	@Tags			SkyPass
//	@Security		keycloak
//	@Success		204	"Kaldırıldı"
//	@Failure		400	{object}	openapi.Problem	"Token'ın öznesi kimlik değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Kişinin etkin kaydı yok"
//	@Router			/skypass/card-bind [delete]
func (h *SkyPassHandler) UnbindCard(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return skypassError(c, err)
	}
	if err := h.svc.UnbindCard(c.Context(), p); err != nil {
		return skypassError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// LookupCard is GET /v1/skypass/card?uid=: whose Student card the door
// read.
//
//	@Summary		Kartın sahibini bul
//	@Description	Kapıda okunan öğrenci kartı UID'inin sahibini döner.
//	@Description
//	@Description	Yetki: ticket:validate rolü, ADMIN ya da YK grubu.
//	@ID				lookupSkyPassCard
//	@Tags			SkyPass
//	@Security		keycloak
//	@Produce		json
//	@Param			uid	query		string	true	"Kart UID'i, onaltılık 8–20 hane"
//	@Success		200	{object}	skypass.Holder
//	@Failure		400	{object}	openapi.Problem	"UID yok ya da geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"ticket:validate rolü yok"
//	@Failure		404	{object}	openapi.Problem	"Karta bağlı kişi yok"
//	@Router			/skypass/card [get]
func (h *SkyPassHandler) LookupCard(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return skypassError(c, err)
	}
	got, err := h.svc.Lookup(c.Context(), p, c.Query("uid"))
	if err != nil {
		return skypassError(c, err)
	}
	return c.JSON(got)
}

// Mint is POST /v1/skypass/qr: the caller's SkyPass QR token.
//
//	@Summary		SkyPass QR'ı üret
//	@Description	Çağıran kişinin uygulamada gösterdiği SkyPass QR'ının değerini döner: 60 saniye geçerli, ES256 imzalı token (kid sp-e1); exp bitiş anıdır. Çağıranın core'da etkin kaydı olmalıdır.
//	@Description
//	@Description	Yetki: kişi token'ı; ek rol gerekmez, yalnız kendi pası için.
//	@ID				mintSkyPassQR
//	@Tags			SkyPass
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{object}	skypass.Token
//	@Failure		400	{object}	openapi.Problem	"Token'ın öznesi kimlik değil ya da imza anahtarı yok"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Kişinin etkin kaydı yok"
//	@Router			/skypass/qr [post]
func (h *SkyPassHandler) Mint(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return skypassError(c, err)
	}
	tok, err := h.svc.Mint(c.Context(), p)
	if err != nil {
		return skypassError(c, err)
	}
	return c.JSON(tok)
}

// Verify is POST /v1/skypass/verify: whose SkyPass the door scanned,
// without a check-in.
//
//	@Summary		SkyPass'ı doğrula
//	@Description	Okutulan SkyPass QR token'ının ya da Google Wallet kodunun sahibini döner; yoklama almaz ve Wallet kodunu harcamaz. Yanlış Wallet kodları tarayıcı ve pas başına sınırlıdır.
//	@Description
//	@Description	Yetki: ticket:validate rolü, ADMIN ya da YK grubu.
//	@ID				verifySkyPass
//	@Tags			SkyPass
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		SkyPassVerifyRequest	true	"Okutulan değer"
//	@Success		200		{object}	skypass.Holder
//	@Failure		400		{object}	openapi.Problem	"Gövde, token ya da Wallet kodu geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz, ya da SkyPass token'ının süresi dolmuş (skypass_qr_expired)"
//	@Failure		403		{object}	openapi.Problem	"ticket:validate rolü yok"
//	@Failure		404		{object}	openapi.Problem	"Sahibi yok ya da hesabı etkin değil"
//	@Failure		409		{object}	openapi.Problem	"Wallet kodu kullanılmış (skypass_wallet_code_used)"
//	@Failure		429		{object}	openapi.Problem	"Yanlış Wallet kodu sınırı aşıldı (skypass_wallet_rate_limited; retryAfterSeconds)"
//	@Router			/skypass/verify [post]
func (h *SkyPassHandler) Verify(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return skypassError(c, err)
	}
	var body verifyBody
	if err := c.Bind().Body(&body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	got, err := h.svc.Verify(c.Context(), p, body.Token)
	if err != nil {
		return skypassError(c, err)
	}
	return c.JSON(got)
}

// CheckInSession is POST /v1/sessions/{sessionId}/check-in/scan: a check-in
// from whatever the door scanned (docs/ticket-qr.md).
//
//	@Summary		Kapıda tarananla yoklama al
//	@Description	Kapı tarayıcısının okuttuğu değerle oturumda yoklama alır: bilet QR'ı (kid tk-e1) kendi biletine, SkyPass QR'ı (kid sp-e1), Google Wallet kodu (okutulunca harcanır) ya da öğrenci kartı UID'i kişinin biletine yazılır. Önce kapı yetkisi denetlenir, sonra değer okunur. Etkinlik mekân girişi kipindeyse (venue) günün mekân girişi yazılır (kind entry); checkIn true oturumun yoklamasını da ister.
//	@Description
//	@Description	scannedAt, çevrimdışı taranan değerin tarama anıdır (RFC 3339, en çok 72 saat önce); zaten kayıtlı bir taramayı yeniden gönderen istek 200 ile duplicate true ve var olan kaydı alır. Yanlış Wallet kodları tarayıcı ve pas başına sınırlıdır.
//	@Description
//	@Description	Yetki: ticket:validate rolü, ADMIN ya da YK grubu; etkinliğin kapı görevlisi; düzenleyen ekiplerden birinin lideri ya da ortak düzenleyen kişi; kapı taraması açık olan sahip ekibin ya da yönetimi üyelere açık ortak düzenleyen ekibin üyesi.
//	@ID				scanCheckIn
//	@Tags			Oturumlar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			sessionId	path		string			true	"Oturum kimliği"	format(uuid)
//	@Param			body		body		DoorScanRequest	true	"Taranan değer"
//	@Success		200			{object}	doorScanDuplicate	"Çevrimdışı tarama zaten kayıtlı (duplicate true)"
//	@Success		201			{object}	ticket.CheckIn
//	@Failure		400			{object}	openapi.Problem	"Kimlik, gövde, scannedAt (scanned_at_invalid), token ya da UID geçersiz, oturum biletin etkinliğinde değil (session_not_in_event)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz, SkyPass token'ının süresi dolmuş (skypass_qr_expired), bilet kodu geçersiz (ticket_qr_invalid) ya da süresi dolmuş (ticket_qr_expired)"
//	@Failure		403			{object}	openapi.Problem	"Kapıda yoklama yetkisi yok ya da oturum açık değil (session_closed)"
//	@Failure		404			{object}	openapi.Problem	"Oturum, kişi ya da bilet yok ya da etkinlik görülemeyen bir taslak"
//	@Failure		409			{object}	openapi.Problem	"Zaten yoklama alınmış (already_checked_in) ya da bugün girmiş (already_entered), bilet iptal (ticket_cancelled) ya da bekleme listesinde (ticket_waitlisted), Wallet kodu kullanılmış (skypass_wallet_code_used)"
//	@Failure		410			{object}	openapi.Problem	"Bilet yenilenmiş, QR artık geçersiz (ticket_qr_superseded)"
//	@Failure		422			{object}	openapi.Problem	"scannedAt sunucu saatinden ileride (scanned_at_in_future) ya da çok eski (scanned_at_too_old)"
//	@Failure		429			{object}	openapi.Problem	"Yanlış Wallet kodu sınırı aşıldı (skypass_wallet_rate_limited; retryAfterSeconds)"
//	@Router			/sessions/{sessionId}/check-in/scan [post]
func (h *SkyPassHandler) CheckInSession(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return skypassError(c, err)
	}
	sessionID, err := uuid.Parse(c.Params("sessionId"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	var body settleBody
	if err := c.Bind().Body(&body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	if h.tickets == nil {
		return problem(c, fiber.StatusInternalServerError, "Internal Server Error")
	}
	ctx, ok, answered := scanContext(c, body)
	if !ok {
		return answered
	}
	if body.CheckIn {
		ctx = ticket.WithSessionCheckIn(ctx)
	}
	// The door first: reading a Google Wallet code spends it, and the
	// answer to someone who may not scan here must not depend on whose
	// credential it is (no Ticket → 404 would tell).
	if err := h.tickets.AuthorizeSessionDoor(ctx, p, sessionID); err != nil {
		return ticketError(c, err)
	}
	// A Ticket QR (kid tk-e1) goes to its Ticket; anything else is SkyPass's
	// as before: its QR (sp-e1), a Google Wallet code or a card UID.
	if body.Token != "" && ticketqr.IsTicketQR(body.Token) {
		ci, err := h.tickets.CheckInTicketQR(ctx, p, sessionID, body.Token)
		if handled, answer := offlineDuplicate(c, err); handled {
			return answer
		}
		if err != nil {
			return ticketQRError(c, err)
		}
		return c.Status(fiber.StatusCreated).JSON(ci)
	}
	got, err := h.svc.HolderFrom(ctx, p, body.Token, body.UID)
	if err != nil {
		return skypassError(c, err)
	}
	ci, err := h.tickets.CheckInUser(ctx, p, sessionID, got.ID)
	if handled, answer := offlineDuplicate(c, err); handled {
		return answer
	}
	if err != nil {
		return ticketError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(ci)
}

// CheckInSessionSkyPass is CheckInSession under its other name,
// /v1/sessions/{sessionId}/check-in/skypass: the old one the released
// sky-app calls, kept as is.
//
//	@Summary		Kapıda tarananla yoklama al (kullanımdan kalktı)
//	@Description	Kullanımdan kalktı; POST /sessions/{sessionId}/check-in/scan ile aynı davranır ve yeni istemciler onu kullanır. Kapı tarayıcısının okuttuğu değerle oturumda yoklama alır: bilet QR'ı (kid tk-e1) kendi biletine, SkyPass QR'ı (kid sp-e1), Google Wallet kodu (okutulunca harcanır) ya da öğrenci kartı UID'i kişinin biletine yazılır. Önce kapı yetkisi denetlenir, sonra değer okunur. Etkinlik mekân girişi kipindeyse (venue) günün mekân girişi yazılır (kind entry); checkIn true oturumun yoklamasını da ister.
//	@Description
//	@Description	scannedAt, çevrimdışı taranan değerin tarama anıdır (RFC 3339, en çok 72 saat önce); zaten kayıtlı bir taramayı yeniden gönderen istek 200 ile duplicate true ve var olan kaydı alır. Yanlış Wallet kodları tarayıcı ve pas başına sınırlıdır.
//	@Description
//	@Description	Yetki: ticket:validate rolü, ADMIN ya da YK grubu; etkinliğin kapı görevlisi; düzenleyen ekiplerden birinin lideri ya da ortak düzenleyen kişi; kapı taraması açık olan sahip ekibin ya da yönetimi üyelere açık ortak düzenleyen ekibin üyesi.
//	@ID				checkInBySkyPass
//	@Tags			Oturumlar
//	@Security		keycloak
//	@Deprecated
//	@Accept			json
//	@Produce		json
//	@Param			sessionId	path		string			true	"Oturum kimliği"	format(uuid)
//	@Param			body		body		DoorScanRequest	true	"Taranan değer"
//	@Success		200			{object}	doorScanDuplicate	"Çevrimdışı tarama zaten kayıtlı (duplicate true)"
//	@Success		201			{object}	ticket.CheckIn
//	@Failure		400			{object}	openapi.Problem	"Kimlik, gövde, scannedAt (scanned_at_invalid), token ya da UID geçersiz, oturum biletin etkinliğinde değil (session_not_in_event)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz, SkyPass token'ının süresi dolmuş (skypass_qr_expired), bilet kodu geçersiz (ticket_qr_invalid) ya da süresi dolmuş (ticket_qr_expired)"
//	@Failure		403			{object}	openapi.Problem	"Kapıda yoklama yetkisi yok ya da oturum açık değil (session_closed)"
//	@Failure		404			{object}	openapi.Problem	"Oturum, kişi ya da bilet yok ya da etkinlik görülemeyen bir taslak"
//	@Failure		409			{object}	openapi.Problem	"Zaten yoklama alınmış (already_checked_in) ya da bugün girmiş (already_entered), bilet iptal (ticket_cancelled) ya da bekleme listesinde (ticket_waitlisted), Wallet kodu kullanılmış (skypass_wallet_code_used)"
//	@Failure		410			{object}	openapi.Problem	"Bilet yenilenmiş, QR artık geçersiz (ticket_qr_superseded)"
//	@Failure		422			{object}	openapi.Problem	"scannedAt sunucu saatinden ileride (scanned_at_in_future) ya da çok eski (scanned_at_too_old)"
//	@Failure		429			{object}	openapi.Problem	"Yanlış Wallet kodu sınırı aşıldı (skypass_wallet_rate_limited; retryAfterSeconds)"
//	@Router			/sessions/{sessionId}/check-in/skypass [post]
func (h *SkyPassHandler) CheckInSessionSkyPass(c fiber.Ctx) error { return h.CheckInSession(c) }

// EnterEvent is POST /v1/events/:eventId/entries/scan: today's Venue entry
// of whatever the door scanned, no Session picked (docs/venue-entry.md).
// As CheckInSession: the door first, then the code.
//
//	@Summary		Kapıda tarananla mekân girişi yaz
//	@Description	Oturum seçmeden etkinliğin kapısında okutulan değerle günün mekân girişini yazar (source scan): bilet QR'ı (kid tk-e1) kendi biletine, SkyPass QR'ı (kid sp-e1), Google Wallet kodu (okutulunca harcanır) ya da öğrenci kartı UID'i kişinin etkinlikteki biletine yazılır. Önce kapı yetkisi ve kapının açık olduğu denetlenir, sonra değer okunur; taslak, iptal edilmiş, arşivlenmiş ya da bitişinin üstünden bir gün geçmiş etkinlikte kapı kapalıdır. Yalnız etkin bilet girer; gövdenin checkIn alanı burada yok sayılır.
//	@Description
//	@Description	scannedAt, çevrimdışı taranan değerin tarama anıdır (RFC 3339, en çok 72 saat önce); kapı o ana göre değerlendirilir. Zaten yazılmış bir girişi yeniden gönderen istek 200 ile duplicate true ve var olan girişi alır. Yanlış Wallet kodları tarayıcı ve pas başına sınırlıdır.
//	@Description
//	@Description	Yetki: ticket:validate rolü, ADMIN ya da YK grubu; etkinliğin kapı görevlisi; düzenleyen ekiplerden birinin lideri ya da ortak düzenleyen kişi; kapı taraması açık olan sahip ekibin ya da yönetimi üyelere açık ortak düzenleyen ekibin üyesi.
//	@ID				scanEventEntry
//	@Tags			Kapı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			eventId	path		string			true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		DoorScanRequest	true	"Taranan değer"
//	@Success		200		{object}	doorScanDuplicate	"Çevrimdışı tarama zaten kayıtlı (duplicate true, kind entry)"
//	@Success		201		{object}	ticket.DoorEntry
//	@Failure		400		{object}	openapi.Problem	"Kimlik, gövde, scannedAt (scanned_at_invalid), token ya da UID geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz, SkyPass token'ının süresi dolmuş (skypass_qr_expired), bilet kodu geçersiz (ticket_qr_invalid) ya da süresi dolmuş (ticket_qr_expired)"
//	@Failure		403		{object}	openapi.Problem	"Kapıda yoklama yetkisi yok ya da kapı kapalı (event_closed; reason: event_not_published, event_cancelled, event_archived, event_ended)"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik, kişi ya da bilet yok ya da etkinlik görülemeyen bir taslak"
//	@Failure		409		{object}	openapi.Problem	"Bugün zaten girmiş (already_entered; name), bilet iptal (ticket_cancelled) ya da bekleme listesinde (ticket_waitlisted), Wallet kodu kullanılmış (skypass_wallet_code_used)"
//	@Failure		410		{object}	openapi.Problem	"Bilet yenilenmiş, QR artık geçersiz (ticket_qr_superseded)"
//	@Failure		422		{object}	openapi.Problem	"scannedAt sunucu saatinden ileride (scanned_at_in_future) ya da çok eski (scanned_at_too_old)"
//	@Failure		429		{object}	openapi.Problem	"Yanlış Wallet kodu sınırı aşıldı (skypass_wallet_rate_limited; retryAfterSeconds)"
//	@Router			/events/{eventId}/entries/scan [post]
func (h *SkyPassHandler) EnterEvent(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return skypassError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	var body settleBody
	if err := c.Bind().Body(&body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	if h.tickets == nil {
		return problem(c, fiber.StatusInternalServerError, "Internal Server Error")
	}
	ctx, ok, answered := scanContext(c, body)
	if !ok {
		return answered
	}
	if err := h.tickets.AuthorizeEventDoor(ctx, p, eventID); err != nil {
		return ticketError(c, err)
	}
	if body.Token != "" && ticketqr.IsTicketQR(body.Token) {
		entry, err := h.tickets.EnterTicketQR(ctx, p, eventID, body.Token)
		if handled, answer := offlineDuplicate(c, err); handled {
			return answer
		}
		if err != nil {
			return ticketQRError(c, err)
		}
		return c.Status(fiber.StatusCreated).JSON(entry)
	}
	got, err := h.svc.HolderFrom(ctx, p, body.Token, body.UID)
	if err != nil {
		return skypassError(c, err)
	}
	entry, err := h.tickets.EnterUser(ctx, p, eventID, got.ID)
	if handled, answer := offlineDuplicate(c, err); handled {
		return answer
	}
	if err != nil {
		return ticketError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(entry)
}

// ticketQRError answers a Ticket QR scan's refusal (docs/ticket-qr.md).
func ticketQRError(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, ticket.ErrTicketQRInvalid):
		return problemDetailCode(c, fiber.StatusUnauthorized, "Unauthorized", "Bilet kodu geçersiz.", "ticket_qr_invalid")
	case errors.Is(err, ticket.ErrTicketQRExpired):
		return problemDetailCode(c, fiber.StatusUnauthorized, "Unauthorized", "Bilet kodunun süresi dolmuş.", "ticket_qr_expired")
	case errors.Is(err, ticket.ErrTicketQRSuperseded):
		return problemDetailCode(c, fiber.StatusGone, "Gone",
			"Bu bilet yenilenmiş; kişiden son postadaki bileti açmasını iste.", "ticket_qr_superseded")
	default:
		return ticketError(c, err)
	}
}

// WalletStatus tells the caller's app whether to offer "Add to Google
// Wallet" (docs/skypass-google-wallet.md).
//
//	@Summary		Google Wallet durumunu getir
//	@Description	Uygulamanın Google Wallet'a ekleme seçeneğini gösterip göstermeyeceğini söyler: google.available, Google Wallet bu ortamda kurulu değilse false olur; google.issued, kişinin kapıda geçen bir pası varsa true olur ve pasın telefona kaydedildiğini göstermez. Çağıranın core'da etkin kaydı olmalıdır.
//	@Description
//	@Description	Yetki: kişi token'ı; ek rol gerekmez, yalnız kendi pası için.
//	@ID				getSkyPassWallet
//	@Tags			SkyPass
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{object}	skypass.WalletStatus
//	@Failure		400	{object}	openapi.Problem	"Token'ın öznesi kimlik değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Kişinin etkin kaydı yok"
//	@Router			/skypass/wallet [get]
func (h *SkyPassHandler) WalletStatus(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return skypassError(c, err)
	}
	got, err := h.svc.WalletStatus(c.Context(), p)
	if err != nil {
		return skypassError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(got)
}

// GoogleWalletLink answers the caller's "Add to Google Wallet" link.
//
//	@Summary		Google Wallet'a ekleme bağlantısı al
//	@Description	Çağıran kişinin pasını güncel adı ve SKY numarasıyla Google'a yazar (yoksa yeni pas oluşturur) ve Google Wallet'a ekleme bağlantısını döner; çağıranın core'da etkin kaydı olmalıdır. Kişi başına dakikada 10 istek yapılabilir; pas iptaliyle (DELETE /skypass/wallet/google) aynı sınırı paylaşır.
//	@Description
//	@Description	Yetki: kişi token'ı; ek rol gerekmez, yalnız kendi pası için.
//	@ID				createGoogleWalletLink
//	@Tags			SkyPass
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{object}	skypass.WalletLink
//	@Failure		400	{object}	openapi.Problem	"Token'ın öznesi kimlik değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Kişinin etkin kaydı yok"
//	@Failure		429	{object}	openapi.Problem	"Kişi başına sınır aşıldı (skypass_wallet_link_rate_limited; retryAfterSeconds)"
//	@Failure		502	{object}	openapi.Problem	"Google Wallet cevap vermedi (skypass_google_wallet_unavailable)"
//	@Failure		503	{object}	openapi.Problem	"Google Wallet kurulu değil (skypass_google_wallet_off)"
//	@Router			/skypass/wallet/google [post]
func (h *SkyPassHandler) GoogleWalletLink(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return skypassError(c, err)
	}
	got, err := h.svc.GoogleWalletLink(c.Context(), p)
	if err != nil {
		return skypassError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(got)
}

// RevokeGoogleWallet ends the caller's Wallet pass.
//
//	@Summary		Google Wallet pasını iptal et
//	@Description	Çağıran kişinin Wallet pasını bitirir: kodları hemen geçersiz olur, Google'daki kopyası etkisizleşir ve sonraki bağlantı yeni bir pas oluşturur; telefon kaybolduğunda kullanılır. Çağıranın core'da etkin kaydı olmalıdır. Kişi başına dakikada 10 istek yapılabilir; ekleme bağlantısıyla (POST /skypass/wallet/google) aynı sınırı paylaşır.
//	@Description
//	@Description	Yetki: kişi token'ı; ek rol gerekmez, yalnız kendi pası için.
//	@ID				revokeGoogleWallet
//	@Tags			SkyPass
//	@Security		keycloak
//	@Success		204	"İptal edildi"
//	@Failure		400	{object}	openapi.Problem	"Token'ın öznesi kimlik değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Kişinin etkin kaydı yok"
//	@Failure		429	{object}	openapi.Problem	"Kişi başına sınır aşıldı (skypass_wallet_link_rate_limited; retryAfterSeconds)"
//	@Failure		502	{object}	openapi.Problem	"Google Wallet cevap vermedi (skypass_google_wallet_unavailable)"
//	@Failure		503	{object}	openapi.Problem	"Google Wallet kurulu değil ya da paslar Google'dan geri çekilmeyi bekliyor (skypass_google_wallet_off)"
//	@Router			/skypass/wallet/google [delete]
func (h *SkyPassHandler) RevokeGoogleWallet(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return skypassError(c, err)
	}
	if err := h.svc.RevokeGoogleWallet(c.Context(), p); err != nil {
		return skypassError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// SkyPassWalletLinksPerMinute is how many save links (and revocations) one
// person may ask for per minute: each one writes to Google.
const SkyPassWalletLinksPerMinute = 10

// SkyPassWalletLimit budgets the Wallet writes by the caller's token
// subject. Requests without an identity pass through to the handler, which
// answers 401.
func SkyPassWalletLimit() fiber.Handler {
	return limiter.New(limiter.Config{
		Max:        SkyPassWalletLinksPerMinute,
		Expiration: time.Minute,
		Next: func(c fiber.Ctx) bool {
			_, ok := c.Locals(authn.LocalsIdentity).(authn.Identity)
			return !ok
		},
		KeyGenerator: func(c fiber.Ctx) string {
			ident, _ := c.Locals(authn.LocalsIdentity).(authn.Identity)
			return ident.ID.String()
		},
		LimitReached: func(c fiber.Ctx) error {
			seconds, _ := strconv.Atoi(string(c.Response().Header.Peek(fiber.HeaderRetryAfter)))
			return problemWithFields(c, fiber.StatusTooManyRequests, "Too Many Requests",
				"Too many requests; retry after the given seconds.", "skypass_wallet_link_rate_limited", fiber.Map{"retryAfterSeconds": seconds})
		},
	})
}
