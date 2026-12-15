package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"math"
	"strconv"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/formsfeed"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// FormBackfills queues an organizer's backfill of a form
// (formsfeed.Backfills).
type FormBackfills interface {
	Request(ctx context.Context, p authz.Principal, eventID, formID uuid.UUID) (bool, error)
}

// FormBackfillHandler is the panel's "Bu kişilere de bilet yaz"
// (docs/form-pulls.md).
type FormBackfillHandler struct {
	backfills FormBackfills
	logger    *log.Logger
}

// NewFormBackfillHandler builds the handler; logger nil writes no line.
func NewFormBackfillHandler(backfills FormBackfills, logger *log.Logger) *FormBackfillHandler {
	return &FormBackfillHandler{backfills: backfills, logger: logger}
}

// formBackfillAnswer is POST /v1/events/{id}/forms/{formId}/backfill's
// answer, for the document.
type formBackfillAnswer struct {
	// Queued is true when a gathering was queued now, false when one of
	// the form waits already.
	Queued bool `json:"queued" example:"true"`
} //	@name	FormBackfillResult

// Request is POST /v1/events/{id}/forms/{formId}/backfill: 202
// {"queued": true}, or 200 {"queued": false} when a backfill of the form
// waits already. 404 for an Event the caller cannot see (or archived), 403
// for one they may not edit, 409 event_cancelled, event_ended,
// form_not_listed or form_in_use, 403 forms_access_denied for a form the
// caller is not on the team of in Forms, 429 backfill_cooldown (with
// Retry-After) within 15 minutes of the form's last one, 503 forms_pull_off,
// 503 forms_unavailable when Forms could not tell.
//
//	@Summary		Formun yanıtlarını yeniden topla
//	@Description	Panelin form eşlemesindeki "Yanıtları yeniden topla" düğmesi: formun bütün yanıtlarının toplanmasını kuyruğa koyar (biletsiz yanıtlayanlar listesine yazılır, bilet yazılmaz). Gövde yok. Kuyruğa girdiyse 202 queued true; formun bekleyen bir toplaması varsa 200 queued false. Sırayla: etkinlik yok, arşivde ya da düzenlenemeyen taslak 404; düzenleme yetkisi yok 403; iptal edilmiş 409 event_cancelled; bitmiş 409 event_ended; form etkinliğin başvuru ya da ek formu değil 409 form_not_listed; başka güncel etkinlik formu kullanıyor 409 form_in_use; EVENTS_FORMS_ENABLED kapalı 503 forms_pull_off; formun Forms ekibinde değil 403 forms_access_denied; Forms okunamadı 503 forms_unavailable. Formun son isteğinden 15 dakika geçmeden 429 backfill_cooldown (Retry-After: kalan saniye). Her istek bir form_backfill_request günlük satırı yazar (kim olduğu yazılmaz). Yetki: etkinliği düzenleyebilen kişi (event:manage ya da ADMIN, YK grubu, etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi) ve formun Forms'taki ekibinde (sahip, editör ya da izleyici). Servis hesabı 403.
//	@ID				backfillEventForm
//	@Tags			Etkinlik formları
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			formId	path		string	true	"Form kimliği"		format(uuid)
//	@Success		200		{object}	formBackfillAnswer	"Formun bekleyen toplaması var (queued false)"
//	@Success		202		{object}	formBackfillAnswer	"Kuyruğa girdi (queued true)"
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok, servis hesabı, ya da formun Forms ekibinde değil (forms_access_denied)"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok, arşivde ya da düzenlenemeyen taslak"
//	@Failure		409		{object}	openapi.Problem	"Etkinlik iptal (event_cancelled) ya da bitti (event_ended), form etkinlikte yok (form_not_listed) ya da başka etkinlikte (form_in_use)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429		{object}	openapi.Problem	"15 dakika dolmadı (backfill_cooldown)"
//	@Header			429		{string}	Retry-After	"Kalan saniye"
//	@Failure		503		{object}	openapi.Problem	"EVENTS_FORMS_ENABLED kapalı (forms_pull_off) ya da Forms okunamadı (forms_unavailable)"
//	@Router			/events/{id}/forms/{formId}/backfill [post]
func (h *FormBackfillHandler) Request(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	formID, err := uuid.Parse(c.Params("formId"))
	if err != nil || formID == uuid.Nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	queued, err := h.backfills.Request(c.Context(), p, eventID, formID)
	h.log(c, eventID, formID, queued, err)
	switch {
	case err == nil && queued:
		return c.Status(fiber.StatusAccepted).JSON(fiber.Map{"queued": true})
	case err == nil:
		return c.JSON(fiber.Map{"queued": false})
	case errors.Is(err, formsfeed.ErrBackfillEventNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, formsfeed.ErrBackfillForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, formsfeed.ErrBackfillCancelled):
		return problemCode(c, fiber.StatusConflict, "Conflict", "event_cancelled")
	case errors.Is(err, formsfeed.ErrBackfillEnded):
		return problemCode(c, fiber.StatusConflict, "Conflict", "event_ended")
	case errors.Is(err, formsfeed.ErrBackfillNotListed):
		return problemCode(c, fiber.StatusConflict, "Conflict", "form_not_listed")
	case errors.Is(err, formsfeed.ErrBackfillFormInUse):
		return problemCode(c, fiber.StatusConflict, "Conflict", "form_in_use")
	case errors.Is(err, formsfeed.ErrBackfillCooldown):
		wait := formsfeed.BackfillCooldown
		var cooldown *formsfeed.BackfillCooldownError
		if errors.As(err, &cooldown) {
			wait = cooldown.RetryAfter
		}
		c.Set(fiber.HeaderRetryAfter, strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		return problemCode(c, fiber.StatusTooManyRequests, "Too Many Requests", "backfill_cooldown")
	case errors.Is(err, formsfeed.ErrBackfillOff):
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "forms_pull_off")
	case errors.Is(err, formsfeed.ErrFormsAccessDenied):
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "forms_access_denied")
	case errors.Is(err, formsfeed.ErrFormsUnavailable):
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "forms_unavailable")
	default:
		return err
	}
}

// log writes one line per request: the Event, the form and how it ended,
// never who asked.
func (h *FormBackfillHandler) log(c fiber.Ctx, eventID, formID uuid.UUID, queued bool, err error) {
	if h.logger == nil {
		return
	}
	outcome := "queued"
	switch {
	case errors.Is(err, formsfeed.ErrBackfillCooldown):
		outcome = "cooldown"
	case errors.Is(err, formsfeed.ErrFormsAccessDenied):
		outcome = "forms_access_denied"
	case errors.Is(err, formsfeed.ErrFormsUnavailable):
		outcome = "forms_unavailable"
	case err != nil:
		outcome = "refused"
	case !queued:
		outcome = "waiting"
	}
	payload, marshalErr := json.Marshal(struct {
		Event         string `json:"event"`
		CorrelationID string `json:"correlation_id"`
		EventID       string `json:"event_id"`
		FormID        string `json:"form_id"`
		Outcome       string `json:"outcome"`
	}{"form_backfill_request", obs.RequestID(c), eventID.String(), formID.String(), outcome})
	if marshalErr == nil {
		obslog.Print(c.Context(), h.logger, string(payload))
	}
}
