package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/formsfeed"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// FormMappings serves an Event's form mappings (formsfeed.Mappings).
type FormMappings interface {
	Questions(ctx context.Context, p authz.Principal, eventID, formID uuid.UUID) (formsfeed.FormQuestions, error)
	Get(ctx context.Context, p authz.Principal, eventID, formID uuid.UUID) (formsfeed.Mapping, error)
	Put(ctx context.Context, p authz.Principal, m formsfeed.Mapping) (formsfeed.Mapping, bool, error)
	Delete(ctx context.Context, p authz.Principal, eventID, formID uuid.UUID) error
}

// FormMappingHandler is the panel's form mapping (docs/form-mappings.md).
type FormMappingHandler struct {
	mappings FormMappings
	logger   *log.Logger
}

// NewFormMappingHandler builds the handler; logger nil writes no line.
func NewFormMappingHandler(mappings FormMappings, logger *log.Logger) *FormMappingHandler {
	return &FormMappingHandler{mappings: mappings, logger: logger}
}

// mappingJSON is a mapping as the routes read and answer it: question ids,
// null for none. phone, university, department and grade are optional
// (a body without them names none).
type mappingJSON struct {
	FirstName  *string    `json:"firstName"`
	LastName   *string    `json:"lastName"`
	FullName   *string    `json:"fullName"`
	Email      *string    `json:"email"`
	Phone      *string    `json:"phone"`
	University *string    `json:"university"`
	Department *string    `json:"department"`
	Grade      *string    `json:"grade"`
	UpdatedAt  *time.Time `json:"updatedAt,omitempty"`
} //	@name	FormMapping

func idOrNull(id string) *string {
	if id == "" {
		return nil
	}
	return &id
}

func valueOf(id *string) string {
	if id == nil {
		return ""
	}
	return *id
}

func mappingOut(m formsfeed.Mapping, withTime bool) mappingJSON {
	out := mappingJSON{
		FirstName: idOrNull(m.FirstName), LastName: idOrNull(m.LastName), FullName: idOrNull(m.FullName), Email: idOrNull(m.Email),
		Phone: idOrNull(m.Phone), University: idOrNull(m.University), Department: idOrNull(m.Department), Grade: idOrNull(m.Grade),
	}
	if withTime && !m.UpdatedAt.IsZero() {
		at := m.UpdatedAt.UTC()
		out.UpdatedAt = &at
	}
	return out
}

// formQuestionsAnswer is GET /v1/events/{id}/forms/{formId}/questions's
// answer, for the document: suggestion is what the form's identity fields
// give, the details never suggested (null).
type formQuestionsAnswer struct {
	FormID     uuid.UUID            `json:"formId" example:"5f7c2a8e-0000-4000-8000-000000000001"`
	Title      string               `json:"title" example:"Başvuru formu"`
	Questions  []formsfeed.Question `json:"questions"`
	Suggestion mappingJSON          `json:"suggestion"`
} //	@name	FormQuestions
// ids reads the caller and the route's Event and form. When ok is false the
// refusal is written and the route returns err, which is nil once it is.
func (h *FormMappingHandler) ids(c fiber.Ctx) (p authz.Principal, eventID, formID uuid.UUID, ok bool, err error) {
	if p, err = caller(c); err != nil {
		return authz.Principal{}, uuid.Nil, uuid.Nil, false, eventError(c, err)
	}
	if eventID, err = uuid.Parse(c.Params("id")); err != nil {
		return authz.Principal{}, uuid.Nil, uuid.Nil, false, badID(c, "id")
	}
	if formID, err = uuid.Parse(c.Params("formId")); err != nil || formID == uuid.Nil {
		return authz.Principal{}, uuid.Nil, uuid.Nil, false, badID(c, "formId")
	}
	return p, eventID, formID, true, nil
}

// Questions is GET /v1/events/{id}/forms/{formId}/questions: 200 {formId,
// title, questions: [{id, type, question, inputType, identity}],
// suggestion: {firstName, lastName, fullName, email, …}} (the details are
// never suggested: null).
//
//	@Summary		Formun sorularını al
//	@Description	Formun başlığı ve soruları (Forms'tan okunur; inputType ve identity Forms vermezse yok) ve formun kimlik alanlarının önerdiği eşleme (suggestion; ayrıntılar phone, university, department, grade hiç önerilmez, null). Her istek bir form_mapping günlük satırı yazar (kim olduğu yazılmaz). Yetki: etkinliği düzenleyebilen kişi (event:manage ya da ADMIN, YK grubu, etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi) ve formun Forms'taki ekibinde (sahip, editör ya da izleyici; her istekte Forms'tan okunur, değilse 403 forms_access_denied). Servis hesabı 403. Taslağı düzenleyemeyene 404. Form etkinliğin başvuru ya da ek formu olmalı (değilse 404 form_not_listed). EVENTS_FORMS_ENABLED kapalıyken etkinlik denetimleri geçince 503 forms_pull_off.
//	@ID				listFormQuestions
//	@Tags			Etkinlik formları
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			formId	path		string	true	"Form kimliği"		format(uuid)
//	@Success		200		{object}	formQuestionsAnswer
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok, servis hesabı, ya da formun Forms ekibinde değil (forms_access_denied)"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok, arşivde ya da düzenlenemeyen taslak; form etkinlikte yok (form_not_listed), ya da Forms'ta böyle form yok (form_not_found)"
//	@Failure		503		{object}	openapi.Problem	"EVENTS_FORMS_ENABLED kapalı (forms_pull_off) ya da Forms okunamadı (forms_unavailable)"
//	@Router			/events/{id}/forms/{formId}/questions [get]
func (h *FormMappingHandler) Questions(c fiber.Ctx) error {
	p, eventID, formID, ok, err := h.ids(c)
	if !ok {
		return err
	}
	got, err := h.mappings.Questions(c.Context(), p, eventID, formID)
	h.log(c, "questions", eventID, formID, err)
	if err != nil {
		return h.error(c, err)
	}
	return c.JSON(fiber.Map{
		"formId": got.FormID, "title": got.Title, "questions": got.Questions, "suggestion": mappingOut(got.Suggestion, false),
	})
}

// Get is GET /v1/events/{id}/forms/{formId}/mapping: 200 the mapping, 404
// mapping_not_found without one.
//
//	@Summary		Form eşlemesini al
//	@Description	Kayıtlı eşleme: her alan formun bir soru kimliği ya da null; updatedAt son kayıt. Eşleme yoksa 404 mapping_not_found. Yetki: etkinliği düzenleyebilen kişi (event:manage ya da ADMIN, YK grubu, etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi) ve formun Forms'taki ekibinde (sahip, editör ya da izleyici; her istekte Forms'tan okunur, değilse 403 forms_access_denied). Servis hesabı 403. Taslağı düzenleyemeyene 404. Form etkinliğin başvuru ya da ek formu olmalı (değilse 404 form_not_listed). EVENTS_FORMS_ENABLED kapalıyken etkinlik denetimleri geçince 503 forms_pull_off.
//	@ID				getFormMapping
//	@Tags			Etkinlik formları
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			formId	path		string	true	"Form kimliği"		format(uuid)
//	@Success		200		{object}	mappingJSON
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok, servis hesabı, ya da formun Forms ekibinde değil (forms_access_denied)"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok, arşivde ya da düzenlenemeyen taslak; form etkinlikte yok (form_not_listed), Forms'ta böyle form yok (form_not_found) ya da eşleme yok (mapping_not_found)"
//	@Failure		503		{object}	openapi.Problem	"EVENTS_FORMS_ENABLED kapalı (forms_pull_off) ya da Forms okunamadı (forms_unavailable)"
//	@Router			/events/{id}/forms/{formId}/mapping [get]
func (h *FormMappingHandler) Get(c fiber.Ctx) error {
	p, eventID, formID, ok, err := h.ids(c)
	if !ok {
		return err
	}
	m, err := h.mappings.Get(c.Context(), p, eventID, formID)
	if err != nil {
		return h.error(c, err)
	}
	return c.JSON(mappingOut(m, true))
}

// Put is PUT /v1/events/{id}/forms/{formId}/mapping with {firstName,
// lastName, fullName, email, phone, university, department, grade}
// (question ids, null or "" for none): 201 when
// it is the first, 200 when it replaced one, with the mapping.
//
//	@Summary		Form eşlemesini kaydet
//	@Description	Formun hangi sorusunun misafirin adını, soyadını (ya da ad soyadını tek soruda), e-postasını ve isteğe bağlı telefonunu, üniversitesini, bölümünü, sınıfını tuttuğunu kaydeder; öncekinin yerine geçer. Kural: email, ve ya firstName ile lastName ya da fullName; bir soru iki kez geçmez (değilse 400 mapping_invalid). Soru kimliği en çok 100 karakter, virgülsüz; null ya da boş yok demek, gönderilmeyen ayrıntı yok sayılır. Kimlikler Forms'tan okunan formda olmalı (değilse 422 mapping_question_missing, missing: olmayanlar). Aynı formun öbür etkinliklerdeki eşlemeleriyle 20'den çok soru 400 mapping_too_many_questions (max). İlk kayıt 201 ve formun yanıtlarının toplanmasını kuyruğa koyar; sonrakiler 200. Gövdedeki updatedAt okunmaz. Her istek bir form_mapping günlük satırı yazar. Yetki: etkinliği düzenleyebilen kişi (event:manage ya da ADMIN, YK grubu, etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi) ve formun Forms'taki ekibinde (sahip, editör ya da izleyici; her istekte Forms'tan okunur, değilse 403 forms_access_denied). Servis hesabı 403. Taslağı düzenleyemeyene 404. Form etkinliğin başvuru ya da ek formu olmalı (değilse 404 form_not_listed). EVENTS_FORMS_ENABLED kapalıyken etkinlik denetimleri geçince 503 forms_pull_off.
//	@ID				putFormMapping
//	@Tags			Etkinlik formları
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string		true	"Etkinlik kimliği"	format(uuid)
//	@Param			formId	path		string		true	"Form kimliği"		format(uuid)
//	@Param			body	body		mappingJSON	true	"Eşleme: soru kimlikleri"
//	@Success		200		{object}	mappingJSON	"Var olan eşlemenin yerine geçti"
//	@Success		201		{object}	mappingJSON	"İlk eşleme"
//	@Failure		400		{object}	openapi.Problem	"Kimlik ya da gövde geçersiz, eşleme kurala uymuyor (mapping_invalid) ya da çok soru (mapping_too_many_questions, max)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok, servis hesabı, ya da formun Forms ekibinde değil (forms_access_denied)"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok, arşivde ya da düzenlenemeyen taslak; form etkinlikte yok (form_not_listed), ya da Forms'ta böyle form yok (form_not_found)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422		{object}	openapi.Problem	"Formda olmayan soru kimliği (mapping_question_missing, missing)"
//	@Failure		503		{object}	openapi.Problem	"EVENTS_FORMS_ENABLED kapalı (forms_pull_off) ya da Forms okunamadı (forms_unavailable)"
//	@Router			/events/{id}/forms/{formId}/mapping [put]
func (h *FormMappingHandler) Put(c fiber.Ctx) error {
	p, eventID, formID, ok, err := h.ids(c)
	if !ok {
		return err
	}
	var body mappingJSON
	if err := json.Unmarshal(c.Body(), &body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	saved, created, err := h.mappings.Put(c.Context(), p, formsfeed.Mapping{
		EventID: eventID, FormID: formID,
		FirstName: valueOf(body.FirstName), LastName: valueOf(body.LastName), FullName: valueOf(body.FullName), Email: valueOf(body.Email),
		Phone: valueOf(body.Phone), University: valueOf(body.University), Department: valueOf(body.Department), Grade: valueOf(body.Grade),
	})
	h.log(c, "put", eventID, formID, err)
	if err != nil {
		return h.error(c, err)
	}
	status := fiber.StatusOK
	if created {
		status = fiber.StatusCreated
	}
	return c.Status(status).JSON(mappingOut(saved, true))
}

// Delete is DELETE /v1/events/{id}/forms/{formId}/mapping: 204, 404
// mapping_not_found without one.
//
//	@Summary		Form eşlemesini sil
//	@Description	Kayıtlı eşlemeyi siler; yoksa 404 mapping_not_found. Forms'ta artık olmayan formun eşlemesi de silinir. Her istek bir form_mapping günlük satırı yazar. Yetki: etkinliği düzenleyebilen kişi (event:manage ya da ADMIN, YK grubu, etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi) ve formun Forms'taki ekibinde (sahip, editör ya da izleyici; her istekte Forms'tan okunur, değilse 403 forms_access_denied). Servis hesabı 403. Taslağı düzenleyemeyene 404. Form etkinliğin başvuru ya da ek formu olmalı (değilse 404 form_not_listed). EVENTS_FORMS_ENABLED kapalıyken etkinlik denetimleri geçince 503 forms_pull_off.
//	@ID				deleteFormMapping
//	@Tags			Etkinlik formları
//	@Security		keycloak
//	@Param			id		path	string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			formId	path	string	true	"Form kimliği"		format(uuid)
//	@Success		204		"Silindi"
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok, servis hesabı, ya da formun Forms ekibinde değil (forms_access_denied)"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok, arşivde ya da düzenlenemeyen taslak; form etkinlikte yok (form_not_listed), ya da eşleme yok (mapping_not_found)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503		{object}	openapi.Problem	"EVENTS_FORMS_ENABLED kapalı (forms_pull_off) ya da Forms okunamadı (forms_unavailable)"
//	@Router			/events/{id}/forms/{formId}/mapping [delete]
func (h *FormMappingHandler) Delete(c fiber.Ctx) error {
	p, eventID, formID, ok, err := h.ids(c)
	if !ok {
		return err
	}
	err = h.mappings.Delete(c.Context(), p, eventID, formID)
	h.log(c, "delete", eventID, formID, err)
	if err != nil {
		return h.error(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func (h *FormMappingHandler) error(c fiber.Ctx, err error) error {
	var missing *formsfeed.MappingQuestionMissingError
	switch {
	case errors.Is(err, formsfeed.ErrMappingEventNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, formsfeed.ErrMappingForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, formsfeed.ErrFormsAccessDenied):
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "forms_access_denied")
	case errors.Is(err, formsfeed.ErrMappingNotListed):
		return problemCode(c, fiber.StatusNotFound, "Not Found", "form_not_listed")
	case errors.Is(err, formsfeed.ErrMappingNotFound):
		return problemCode(c, fiber.StatusNotFound, "Not Found", "mapping_not_found")
	case errors.Is(err, formsfeed.ErrFormGone):
		return problemCode(c, fiber.StatusNotFound, "Not Found", "form_not_found")
	case errors.Is(err, formsfeed.ErrMappingInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "mapping_invalid")
	case errors.Is(err, formsfeed.ErrMappingTooManyQuestions):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Bad Request",
			"mapping_too_many_questions", fiber.Map{"max": formsfeed.MaxFields})
	case errors.As(err, &missing):
		// The ids are the caller's own; never an answer.
		return problemWithFields(c, fiber.StatusUnprocessableEntity, "Unprocessable Entity", "Unprocessable Entity",
			"mapping_question_missing", fiber.Map{"missing": missing.Missing})
	case errors.Is(err, formsfeed.ErrFormsPullOff):
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "forms_pull_off")
	case errors.Is(err, formsfeed.ErrFormsUnavailable):
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "forms_unavailable")
	default:
		return err
	}
}

// log writes one line per questions read, save and delete: the Event, the
// form and how it ended, never who asked nor an answer.
func (h *FormMappingHandler) log(c fiber.Ctx, action string, eventID, formID uuid.UUID, err error) {
	if h.logger == nil {
		return
	}
	outcome, reason := "ok", ""
	switch {
	case errors.Is(err, formsfeed.ErrFormsUnavailable):
		outcome, reason = "forms_unavailable", "failed"
		switch {
		case errors.Is(err, formsfeed.ErrForbidden):
			reason = "forbidden"
		case errors.Is(err, formsfeed.ErrInvalid):
			reason = "invalid"
		}
	case err != nil:
		outcome = "refused"
	}
	payload, marshalErr := json.Marshal(struct {
		Event         string `json:"event"`
		CorrelationID string `json:"correlation_id"`
		Action        string `json:"action"`
		EventID       string `json:"event_id"`
		FormID        string `json:"form_id"`
		Outcome       string `json:"outcome"`
		Reason        string `json:"reason,omitempty"`
	}{"form_mapping", obs.RequestID(c), action, eventID.String(), formID.String(), outcome, reason})
	if marshalErr == nil {
		obslog.Print(c.Context(), h.logger, string(payload))
	}
}
