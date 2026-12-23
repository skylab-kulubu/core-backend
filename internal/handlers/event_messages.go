package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/eventmessage"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// EventMessages checks the caller against the current Event and Tickets.
// List projects each item for that caller before it reaches the handler.
type EventMessages interface {
	Send(context.Context, authz.Principal, uuid.UUID, eventmessage.Draft, string) (eventmessage.Item, error)
	Cancel(context.Context, authz.Principal, uuid.UUID, uuid.UUID) error
	List(context.Context, authz.Principal, uuid.UUID) ([]eventmessage.Item, error)
}

type EventMessageHandler struct{ messages EventMessages }

func NewEventMessageHandler(messages EventMessages) *EventMessageHandler {
	return &EventMessageHandler{messages: messages}
}

func eventMessageCaller(c fiber.Ctx) (authz.Principal, uuid.UUID, bool, error) {
	c.Set(fiber.HeaderCacheControl, "no-store")
	p, err := caller(c)
	if err != nil {
		return p, uuid.Nil, false, problem(c, fiber.StatusUnauthorized, "Unauthorized")
	}
	if p.ServiceAccount || p.Product != "" {
		return p, uuid.Nil, false, problem(c, fiber.StatusForbidden, "Forbidden")
	}
	id, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return p, uuid.Nil, false, badID(c, "eventId")
	}
	return p, id, true, nil
}

func eventMessageError(c fiber.Ctx, err error) error {
	var invalid *eventmessage.InvalidError
	var key *ticket.InvalidError
	var limited *eventmessage.RateLimitError
	switch {
	case errors.Is(err, eventmessage.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, eventmessage.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.As(err, &invalid):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Bad Request", invalid.Error(), fiber.Map{"fields": invalid.Fields})
	case errors.Is(err, eventmessage.ErrStatementRequired):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "event_message_statement_required")
	case errors.As(err, &key) && key.Code == ticket.CodeRequestKeyTooLong:
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", key.Code)
	case errors.As(err, &limited):
		seconds := max(1, int(math.Ceil(limited.RetryAfter.Seconds())))
		c.Set(fiber.HeaderRetryAfter, strconv.Itoa(seconds))
		return problemCode(c, fiber.StatusTooManyRequests, "Too Many Requests", limited.Error())
	case errors.Is(err, teamaudit.ErrUnavailable):
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", auditUnavailableCode)
	case errors.Is(err, commpref.ErrAddressDirectoryUnavailable):
		// Who a message reaches depends on the verified address directory.
		c.Set(fiber.HeaderRetryAfter, "30")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "event_message_directory_unavailable")
	}
	for _, reason := range []error{
		eventmessage.ErrNotPublished, eventmessage.ErrCancelled, eventmessage.ErrEnded,
		eventmessage.ErrNoRecipients, eventmessage.ErrAlreadySending,
	} {
		if errors.Is(err, reason) {
			return problemCode(c, fiber.StatusConflict, "Conflict", reason.Error())
		}
	}
	// The global error handler logs errors. Never pass through a storage
	// error that could include the message or the request key.
	return errors.New("event message request failed")
}

type eventMessageBody struct {
	Title          string               `json:"title" validate:"required" maxLength:"80"`
	Body           string               `json:"body" validate:"required" maxLength:"1000"`
	Audience       []eventmessage.Group `json:"audience" validate:"required,min=1,max=2,unique"`
	AboutThisEvent bool                 `json:"aboutThisEvent" validate:"required"`
} // @name EventMessageRequest

// Struct decoding accepts case variants and repeated names. Consume each
// exact name once, including JSON escapes. Missing values are left for
// Draft.Validate after authorization and replay. Explicit null is no value
// of the requested type, including inside the audience array.
func decodeEventMessage(raw []byte, body *eventMessageBody) bool {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return false
	}
	var audience []*eventmessage.Group
	fields := map[string]any{
		"title": &body.Title, "body": &body.Body,
		"audience": &audience, "aboutThisEvent": &body.AboutThisEvent,
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	for dec.More() {
		token, err := dec.Token()
		name, ok := token.(string)
		if err != nil || !ok || fields[name] == nil {
			return false
		}
		var value json.RawMessage
		if dec.Decode(&value) != nil || bytes.Equal(value, []byte("null")) || json.Unmarshal(value, fields[name]) != nil {
			return false
		}
		delete(fields, name)
	}
	for _, group := range audience {
		if group == nil {
			return false
		}
		body.Audience = append(body.Audience, *group)
	}
	return true
}

// Creation and replay never include author, recipient counts or sentAt.
type eventMessageCreated struct {
	ID        uuid.UUID            `json:"id"`
	Title     string               `json:"title"`
	Body      string               `json:"body"`
	Audience  []eventmessage.Group `json:"audience" validate:"min=1,max=2,unique"`
	Status    eventmessage.Status  `json:"status"`
	SendsAt   time.Time            `json:"sendsAt"`
	CreatedAt time.Time            `json:"createdAt"`
} // @name EventMessageCreated

type eventMessageList struct {
	Items []eventmessage.Item `json:"items"`
} // @name EventMessageList

// Send is POST /v1/events/{eventId}/messages.
//
//	@Summary		Etkinlik mesajını sıraya al
//	@Description	Etkinliği düzenleyebilen kişi, yayımdaki etkinliğin kayıtlılarına (active), bekleyenlerine (waitlisted) ya da ikisine birden yazar. DK ve servis hesapları gönderemez. Başlık en çok 80, düz metin en çok 1000 karakterdir. aboutThisEvent true ile mesajın yalnız bu etkinlikle ilgili olduğu ve tanıtım içermediği doğrulanır. Kanalı alıcının tercihleri belirler. İlk 60 saniye içinde geri alınabilir. Aynı kişi ve etkinlik için aynı anahtar önceki kaydı döndürür. Son 24 saatte geri alınmayan beş mesajdan sonra Retry-After saniye cinsinden bekleme süresidir.
//	@ID				sendEventMessage
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			eventId path string true "Etkinlik kimliği" format(uuid)
//	@Param			Idempotency-Key header string false "Tekrar anahtarı, en çok 128 bayt"
//	@Param			body body eventMessageBody true "Başlık, mesaj, kitle ve beyan"
//	@Success		201 {object} eventMessageCreated
//	@Failure		400 {object} openapi.Problem "Geçersiz kimlik (invalid_id), gövde (invalid_body), alan (event_message_invalid, fields), eksik beyan (event_message_statement_required) veya uzun anahtar (request_key_too_long)"
//	@Failure		401 {object} openapi.Problem "Token yok ya da geçersiz"
//	@Failure		403 {object} openapi.Problem "Mesaj gönderme yetkisi yok"
//	@Failure		404 {object} openapi.Problem "Etkinlik yok, arşivde ya da görülemeyen taslak"
//	@Failure		409 {object} openapi.Problem "Etkinlik taslak (event_not_published), iptal edilmiş (event_cancelled), bitişinden yedi gün geçmiş (event_ended) ya da seçilen kitle boş (event_message_no_recipients)"
//	@Failure		413 {object} openapi.Problem "Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429 {object} openapi.Problem "Son 24 saatin mesaj sınırı doldu (event_message_rate_limited, Retry-After)"
//	@Header			429 {integer} Retry-After "Yeniden denemeden önce beklenecek saniye"
//	@Failure		503 {object} openapi.Problem "Denetim kaydı açılamadı (audit_unavailable) ya da doğrulanmış adres dizini okunamadı (event_message_directory_unavailable, Retry-After)"
//	@Router			/events/{eventId}/messages [post]
func (h *EventMessageHandler) Send(c fiber.Ctx) error {
	p, id, ok, err := eventMessageCaller(c)
	if !ok {
		return err
	}
	var body eventMessageBody
	if !decodeEventMessage(requestBody(c), &body) {
		return badBody(c)
	}
	// Domain validation follows authorization and the replay check.
	m, err := h.messages.Send(auditContext(c, p), p, id, eventmessage.Draft(body), c.Get("Idempotency-Key"))
	if err != nil {
		return eventMessageError(c, err)
	}
	if m.Details == nil {
		return errors.New("event message creation missing details")
	}
	return c.Status(fiber.StatusCreated).JSON(eventMessageCreated{
		ID: m.ID, Title: m.Title, Body: m.Body, Audience: m.Audience,
		Status: m.Status, SendsAt: m.SendsAt, CreatedAt: m.CreatedAt,
	})
}

// Cancel is POST /v1/events/{eventId}/messages/{messageId}/cancel.
//
//	@Summary		Etkinlik mesajını geri al
//	@Description	Etkinliği düzenleyebilen kişi ilk 60 saniyede sıradaki mesajı geri alabilir. DK ve servis hesapları geri alamaz.
//	@ID				cancelEventMessage
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId path string true "Etkinlik kimliği" format(uuid)
//	@Param			messageId path string true "Mesaj kimliği" format(uuid)
//	@Success		204 "Mesaj geri alındı"
//	@Failure		400 {object} openapi.Problem "Kimlik geçersiz (invalid_id)"
//	@Failure		401 {object} openapi.Problem "Token yok ya da geçersiz"
//	@Failure		403 {object} openapi.Problem "Mesajı geri alma yetkisi yok"
//	@Failure		404 {object} openapi.Problem "Etkinlik veya mesaj yok, etkinlik arşivde ya da görülemeyen taslak"
//	@Failure		409 {object} openapi.Problem "Süre dolmuş ya da mesaj artık sırada değil (event_message_already_sending)"
//	@Failure		413 {object} openapi.Problem "Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503 {object} openapi.Problem "Denetim kaydı açılamadı (audit_unavailable)"
//	@Router			/events/{eventId}/messages/{messageId}/cancel [post]
func (h *EventMessageHandler) Cancel(c fiber.Ctx) error {
	p, id, ok, err := eventMessageCaller(c)
	if !ok {
		return err
	}
	messageID, err := uuid.Parse(c.Params("messageId"))
	if err != nil {
		return badID(c, "messageId")
	}
	if err := h.messages.Cancel(auditContext(c, p), p, id, messageID); err != nil {
		return eventMessageError(c, err)
	}
	return c.Status(fiber.StatusNoContent).Send(nil)
}

// List is GET /v1/events/{eventId}/messages.
//
//	@Summary		Etkinlik mesajlarını listele
//	@Description	Yeniden eskiye. Düzenleyici ve DK tüm mesajları durum, yazar ve sayılarla görür. Bilet sahibi, gönderimin alıcı kuralı onu bugün mesajın kitlesine seçiyorsa gönderilmiş mesajın id, title, body ve sentAt alanlarını görür. Bitmemiş ya da başarısız mesajı yalnız gönderim kendisine ulaştıysa görür (sentAt yok). İptal edilmiş bilet, iki hesabın paylaştığı adres ya da devre dışı hesap erişim sağlamaz. Servis hesapları okuyamaz. Yanıt saklanmaz (no-store).
//	@ID				listEventMessages
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId path string true "Etkinlik kimliği" format(uuid)
//	@Success		200 {object} eventMessageList
//	@Failure		400 {object} openapi.Problem "Kimlik geçersiz (invalid_id)"
//	@Failure		401 {object} openapi.Problem "Token yok ya da geçersiz"
//	@Failure		403 {object} openapi.Problem "Mesajları okuma yetkisi yok"
//	@Failure		404 {object} openapi.Problem "Etkinlik yok, arşivde ya da görülemeyen taslak"
//	@Failure		503 {object} openapi.Problem "Doğrulanmış adres dizini okunamadı (event_message_directory_unavailable, Retry-After)"
//	@Router			/events/{eventId}/messages [get]
func (h *EventMessageHandler) List(c fiber.Ctx) error {
	p, id, ok, err := eventMessageCaller(c)
	if !ok {
		return err
	}
	items, err := h.messages.List(c.Context(), p, id)
	if err != nil {
		return eventMessageError(c, err)
	}
	if items == nil {
		items = []eventmessage.Item{}
	}
	return c.JSON(eventMessageList{Items: items})
}
