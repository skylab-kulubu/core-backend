package handlers

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/raffle"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// Raffles is an Event's raffles (raffle.Service).
type Raffles interface {
	Preview(ctx context.Context, p authz.Principal, eventID uuid.UUID, c raffle.Criteria) (raffle.Preview, error)
	Draw(ctx context.Context, p authz.Principal, eventID uuid.UUID, req raffle.Request, requestKey string) (raffle.Raffle, error)
	List(ctx context.Context, p authz.Principal, eventID uuid.UUID) ([]raffle.Summary, error)
	Get(ctx context.Context, p authz.Principal, eventID, raffleID uuid.UUID) (raffle.Raffle, error)
	Verification(ctx context.Context, p authz.Principal, eventID, raffleID uuid.UUID) (raffle.Verification, error)
	Forfeit(ctx context.Context, p authz.Principal, eventID, raffleID uuid.UUID, position int, reason string) (raffle.Raffle, error)
}

// RaffleHandler serves /v1/events/{id}/raffles (docs/raffle.md).
type RaffleHandler struct {
	raffles Raffles
}

// NewRaffleHandler builds the handler.
func NewRaffleHandler(raffles Raffles) *RaffleHandler {
	return &RaffleHandler{raffles: raffles}
}

// event reads the caller and the Event's id; with ok false the answer is
// written (401, 400 invalid_id) and err is what writing it returned.
func (h *RaffleHandler) event(c fiber.Ctx) (p authz.Principal, eventID uuid.UUID, ok bool, err error) {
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

// raffle is event and the raffle's id.
func (h *RaffleHandler) raffle(c fiber.Ctx) (p authz.Principal, eventID, raffleID uuid.UUID, ok bool, err error) {
	p, eventID, ok, err = h.event(c)
	if !ok {
		return p, eventID, uuid.Nil, false, err
	}
	raffleID, err = uuid.Parse(c.Params("raffleId"))
	if err != nil {
		return p, eventID, uuid.Nil, false, badID(c, "raffleId")
	}
	return p, eventID, raffleID, true, nil
}

// rafflePreviewBody is POST /v1/events/{id}/raffles/preview's body, for the
// document.
type rafflePreviewBody struct {
	Criteria raffle.Criteria `json:"criteria"`
} //	@name	RafflePreviewRequest

// raffleForfeitBody is POST /v1/events/{id}/raffles/{raffleId}/forfeits's
// body, for the document.
type raffleForfeitBody struct {
	// Position is the winner's place in the draw's order (1 first).
	Position int `json:"position" example:"1"`
	// Reason is why they forfeit, 3–300 characters.
	Reason string `json:"reason" example:"Çekilişte salonda değildi"`
} //	@name	RaffleForfeitRequest

// raffleList is GET /v1/events/{id}/raffles's answer, for the document.
type raffleList struct {
	Items []raffle.Summary `json:"items"`
} //	@name	RaffleList
// Preview is POST /v1/events/{id}/raffles/preview {criteria}: 200 {eligible,
// excluded, candidates (masked names), truncated}.
//
//	@Summary		Çekilişe kimin katılacağını önizle
//	@Description	Ölçütlere göre kaç biletin kazanabileceği, dışlananların sayısı (her kişi eşleşen ilk dışlamada sayılır: geçmiş kazananlar, düzenleyiciler, kapı görevlileri, ortak düzenleyiciler) ve adları maskeli adaylar (Ay*** Yı***), en çok 1000 (fazlası varsa truncated). İptal edilmiş ve bekleme listesindeki bilet katılmaz. Ekip üyeleri Keycloak'tan okunur; cevap vermezse 503 raffle_directory_unavailable (Retry-After: 5). Hiçbir şey yazılmaz. Yetki: etkinliği düzenleyebilen ya da biletlerini atayabilen kişi: event:manage ya da ticket:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) okuyamaz da (403); servis hesabı reddedilir. Kapı görevlisi bu yetkiyi taşımaz. Taslağı göremeyene 404, görüp yetkisi olmayana 403. Arşivdeki etkinlik 404. Yanıt saklanmaz (no-store).
//	@ID				previewRaffle
//	@Tags			Çekilişler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string				true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		rafflePreviewBody	true	"Ölçütler"
//	@Success		200		{object}	raffle.Preview
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id, param), gövde JSON değil (invalid_body) ya da ölçüt geçersiz (raffle_invalid)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Çekiliş yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok, arşivde ya da görülemeyen taslak"
//	@Failure		413		{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		503		{object}	openapi.Problem	"Ekip dizini cevap vermiyor (raffle_directory_unavailable)"
//	@Header			503		{string}	Retry-After	"raffle_directory_unavailable'da 5"
//	@Router			/events/{id}/raffles/preview [post]
func (h *RaffleHandler) Preview(c fiber.Ctx) error {
	p, eventID, ok, err := h.event(c)
	if !ok {
		return err
	}
	var body struct {
		Criteria raffle.Criteria `json:"criteria"`
	}
	if err := json.Unmarshal(c.Body(), &body); err != nil {
		return badBody(c)
	}
	preview, err := h.raffles.Preview(c.Context(), p, eventID, body.Criteria)
	if err != nil {
		return raffleError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(preview)
}

// Draw is POST /v1/events/{id}/raffles {title, criteria, winners,
// alternates}: 201 the raffle. Its Team audit row names the caller
// (auditContext): without them it is refused 503 and nothing is drawn.
//
//	@Summary		Çekiliş yap
//	@Description	Ölçütlere uyan biletler arasından winners (1–100) kazanan ve alternates (0–100) yedek çeker; yedekler kazananlardan arta kalanla sınırlanır. title en çok 120 karakter, boşsa "Çekiliş". Kazanandan az aday varsa 409 raffle_too_few_candidates (eligible: aday sayısı). Çekiliş crypto/rand ile ve doğrulanabilir (sky-raffle-v1): kayıt uygun biletleri, listenin özetini, tohumu ve algoritmayı tutar. Önce Ekip denetim kaydı açılır; açılamazsa çekilmez (503 audit_unavailable). Aynı kişinin aynı Idempotency-Key ve içerikle ikinci isteği yeniden çekmez, ilk çekilişi şimdiki hâliyle döner; içerik farklıysa 409 idempotency_conflict. Yeni anahtar, ya da anahtarsız istek, yeni bir çekiliştir. Kimse e-postalanmaz. Yetki: etkinliği düzenleyebilen ya da biletlerini atayabilen kişi: event:manage ya da ticket:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) okuyamaz da (403); servis hesabı reddedilir. Kapı görevlisi bu yetkiyi taşımaz. Taslağı göremeyene 404, görüp yetkisi olmayana 403. Arşivdeki etkinlik 404. Yanıt saklanmaz (no-store).
//	@ID				drawRaffle
//	@Tags			Çekilişler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id				path		string			true	"Etkinlik kimliği"	format(uuid)
//	@Param			Idempotency-Key	header		string			false	"İsteğin tekrar anahtarı: çeken kişiye ve etkinliğe özel, en çok 128 karakter"
//	@Param			body			body		raffle.Request	true	"Çekiliş"
//	@Success		201		{object}	raffle.Raffle
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id, param), gövde JSON değil (invalid_body), istek geçersiz (raffle_invalid) ya da Idempotency-Key 128 karakterden uzun (request_key_too_long)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Çekiliş yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok, arşivde ya da görülemeyen taslak"
//	@Failure		409		{object}	openapi.Problem	"Kazanan sayısından az aday (raffle_too_few_candidates, eligible) ya da anahtar başka bir çekilişte kullanılmış (idempotency_conflict)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		503		{object}	openapi.Problem	"Ekip dizini cevap vermiyor (raffle_directory_unavailable) ya da denetim kaydı açılamadı (audit_unavailable)"
//	@Header			503		{string}	Retry-After	"raffle_directory_unavailable'da 5"
//	@Router			/events/{id}/raffles [post]
func (h *RaffleHandler) Draw(c fiber.Ctx) error {
	p, eventID, ok, err := h.event(c)
	if !ok {
		return err
	}
	var req raffle.Request
	if err := json.Unmarshal(c.Body(), &req); err != nil {
		return badBody(c)
	}
	drawn, err := h.raffles.Draw(auditContext(c, p), p, eventID, req, c.Get("Idempotency-Key"))
	if err != nil {
		return raffleError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.Status(fiber.StatusCreated).JSON(drawn)
}

// List is GET /v1/events/{id}/raffles: 200 {items}, newest first.
//
//	@Summary		Etkinliğin çekilişlerini listele
//	@Description	Etkinliğin bütün çekilişleri, en yeni önce; yerleri (entries) olmadan. Hiçbir çekiliş silinmez. Yetki: etkinliği düzenleyebilen ya da biletlerini atayabilen kişi: event:manage ya da ticket:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) okuyamaz da (403); servis hesabı reddedilir. Kapı görevlisi bu yetkiyi taşımaz. Taslağı göremeyene 404, görüp yetkisi olmayana 403. Arşivdeki etkinlik 404. Yanıt saklanmaz (no-store).
//	@ID				listRaffles
//	@Tags			Çekilişler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{object}	raffleList
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id, param)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çekiliş yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok, arşivde ya da görülemeyen taslak"
//	@Router			/events/{id}/raffles [get]
func (h *RaffleHandler) List(c fiber.Ctx) error {
	p, eventID, ok, err := h.event(c)
	if !ok {
		return err
	}
	items, err := h.raffles.List(c.Context(), p, eventID)
	if err != nil {
		return raffleError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(fiber.Map{"items": items})
}

// Get is GET /v1/events/{id}/raffles/{raffleId}: 200 the raffle.
//
//	@Summary		Çekilişi getir
//	@Description	Çekiliş, ölçütleri, sayıları, kimin ne zaman çektiği, listHash, seed, algorithm ve çekiliş sırasındaki yerleri (entries: position, status winner/alternate/forfeited, ticketId, name, maskedEmail, ticketType, promotedAt, forfeitedAt, forfeitReason, forfeitedBy). E-posta adresi yalnız maskeli döner. Yetki: etkinliği düzenleyebilen ya da biletlerini atayabilen kişi: event:manage ya da ticket:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) okuyamaz da (403); servis hesabı reddedilir. Kapı görevlisi bu yetkiyi taşımaz. Taslağı göremeyene 404, görüp yetkisi olmayana 403. Arşivdeki etkinlik 404. Yanıt saklanmaz (no-store).
//	@ID				getRaffle
//	@Tags			Çekilişler
//	@Security		keycloak
//	@Produce		json
//	@Param			id			path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			raffleId	path		string	true	"Çekiliş kimliği"	format(uuid)
//	@Success		200			{object}	raffle.Raffle
//	@Failure		400			{object}	openapi.Problem	"Kimlik geçersiz (invalid_id, param)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Çekiliş yetkisi yok"
//	@Failure		404			{object}	openapi.Problem	"Etkinlik yok, arşivde ya da görülemeyen taslak, ya da çekiliş bu etkinliğin değil (raffle_not_found)"
//	@Router			/events/{id}/raffles/{raffleId} [get]
func (h *RaffleHandler) Get(c fiber.Ctx) error {
	p, eventID, raffleID, ok, err := h.raffle(c)
	if !ok {
		return err
	}
	r, err := h.raffles.Get(c.Context(), p, eventID, raffleID)
	if err != nil {
		return raffleError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(r)
}

// Verification is GET /v1/events/{id}/raffles/{raffleId}/verification: 200
// {algorithm, seed, listHash, ticketIds, order}.
//
//	@Summary		Çekilişin doğrulama verisini al
//	@Description	Sırayı yeniden çekmek için gereken her şey: algorithm, seed, listHash, uygun biletlerin kimlikleri (ticketIds, listenin sırasıyla) ve çekilen sıra (order); yalnız kimlikler, ad ya da adres yok. Yetki: etkinliği düzenleyebilen ya da biletlerini atayabilen kişi: event:manage ya da ticket:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) okuyamaz da (403); servis hesabı reddedilir. Kapı görevlisi bu yetkiyi taşımaz. Taslağı göremeyene 404, görüp yetkisi olmayana 403. Arşivdeki etkinlik 404. Yanıt saklanmaz (no-store).
//	@ID				getRaffleVerification
//	@Tags			Çekilişler
//	@Security		keycloak
//	@Produce		json
//	@Param			id			path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			raffleId	path		string	true	"Çekiliş kimliği"	format(uuid)
//	@Success		200			{object}	raffle.Verification
//	@Failure		400			{object}	openapi.Problem	"Kimlik geçersiz (invalid_id, param)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Çekiliş yetkisi yok"
//	@Failure		404			{object}	openapi.Problem	"Etkinlik yok, arşivde ya da görülemeyen taslak, ya da çekiliş bu etkinliğin değil (raffle_not_found)"
//	@Router			/events/{id}/raffles/{raffleId}/verification [get]
func (h *RaffleHandler) Verification(c fiber.Ctx) error {
	p, eventID, raffleID, ok, err := h.raffle(c)
	if !ok {
		return err
	}
	v, err := h.raffles.Verification(c.Context(), p, eventID, raffleID)
	if err != nil {
		return raffleError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(v)
}

// Forfeit is POST /v1/events/{id}/raffles/{raffleId}/forfeits {position,
// reason}: 200 the raffle, its next alternate a winner. Audited as Draw.
//
//	@Summary		Kazananın yerini yedeğe ver
//	@Description	position'daki kazanan gelmedi: yeri reason ile (3–300 karakter) düşer, kalan ilk yedek kazanan olur. Yeniden çekim yok, kayıt silinmez. O yerde kazanan yoksa 409 raffle_entry_not_winner, yedek kalmadıysa 409 raffle_no_alternates; ikisinde de bir şey değişmez. Önce Ekip denetim kaydı açılır (gerekçe yazılmaz); açılamazsa değişiklik yapılmaz (503 audit_unavailable). Yanıt güncel çekiliştir. Yetki: etkinliği düzenleyebilen ya da biletlerini atayabilen kişi: event:manage ya da ticket:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) okuyamaz da (403); servis hesabı reddedilir. Kapı görevlisi bu yetkiyi taşımaz. Taslağı göremeyene 404, görüp yetkisi olmayana 403. Arşivdeki etkinlik 404. Yanıt saklanmaz (no-store).
//	@ID				forfeitRaffleEntry
//	@Tags			Çekilişler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id			path		string				true	"Etkinlik kimliği"	format(uuid)
//	@Param			raffleId	path		string				true	"Çekiliş kimliği"	format(uuid)
//	@Param			body		body		raffleForfeitBody	true	"Düşen yer ve gerekçe"
//	@Success		200			{object}	raffle.Raffle
//	@Failure		400			{object}	openapi.Problem	"Kimlik geçersiz (invalid_id, param), gövde JSON değil (invalid_body), position ya da reason geçersiz (raffle_invalid)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Çekiliş yetkisi yok"
//	@Failure		404			{object}	openapi.Problem	"Etkinlik yok, arşivde ya da görülemeyen taslak, ya da çekiliş bu etkinliğin değil (raffle_not_found)"
//	@Failure		409			{object}	openapi.Problem	"O yerde kazanan yok (raffle_entry_not_winner) ya da yedek kalmadı (raffle_no_alternates)"
//	@Failure		413			{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503			{object}	openapi.Problem	"Denetim kaydı açılamadı; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/events/{id}/raffles/{raffleId}/forfeits [post]
func (h *RaffleHandler) Forfeit(c fiber.Ctx) error {
	p, eventID, raffleID, ok, err := h.raffle(c)
	if !ok {
		return err
	}
	var body struct {
		Position int    `json:"position"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal(c.Body(), &body); err != nil {
		return badBody(c)
	}
	r, err := h.raffles.Forfeit(auditContext(c, p), p, eventID, raffleID, body.Position, body.Reason)
	if err != nil {
		return raffleError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(r)
}

func raffleError(c fiber.Ctx, err error) error {
	var tooFew *raffle.TooFewError
	var key *ticket.InvalidError
	switch {
	case errors.As(err, &key) && key.Code == ticket.CodeRequestKeyTooLong:
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", key.Code)
	case errors.As(err, &tooFew):
		return problemWithFields(c, fiber.StatusConflict, "Conflict", "Conflict", "raffle_too_few_candidates",
			fiber.Map{"eligible": tooFew.Eligible})
	case errors.Is(err, raffle.ErrIdempotencyConflict):
		return problemCode(c, fiber.StatusConflict, "Conflict", "idempotency_conflict")
	case errors.Is(err, raffle.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "raffle_invalid")
	case errors.Is(err, raffle.ErrEventNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, raffle.ErrNotFound):
		return problemCode(c, fiber.StatusNotFound, "Not Found", "raffle_not_found")
	case errors.Is(err, raffle.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, raffle.ErrNotWinner):
		return problemCode(c, fiber.StatusConflict, "Conflict", "raffle_entry_not_winner")
	case errors.Is(err, raffle.ErrNoAlternates):
		return problemCode(c, fiber.StatusConflict, "Conflict", "raffle_no_alternates")
	case errors.Is(err, raffle.ErrDirectory):
		c.Set(fiber.HeaderRetryAfter, "5")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "raffle_directory_unavailable")
	case errors.Is(err, teamaudit.ErrUnavailable):
		c.Set(fiber.HeaderCacheControl, "no-store")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", auditUnavailableCode)
	default:
		return err
	}
}
