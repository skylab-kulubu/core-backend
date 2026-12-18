package handlers

import (
	"errors"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/subjectrequest"
)

// SubjectRequestHandler serves the register of KVKK md. 11 data subject
// requests to the board (docs/subject-requests.md). Every answer is
// no-store: it names people.
type SubjectRequestHandler struct {
	requests subjectrequest.Service
}

func NewSubjectRequestHandler(requests subjectrequest.Service) *SubjectRequestHandler {
	return &SubjectRequestHandler{requests: requests}
}

func subjectRequestError(c fiber.Ctx, err error) error {
	var refused *subjectrequest.InvalidError
	switch {
	case errors.Is(err, fiber.ErrUnauthorized):
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	case errors.Is(err, subjectrequest.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, subjectrequest.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, subjectrequest.ErrConflict):
		return problemCode(c, fiber.StatusConflict, "Conflict", "subject_request_changed")
	case errors.As(err, &refused):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", refused.Code)
	default:
		return err
	}
}

// subjectRequestPatch is PATCH /v1/subject-requests/:id's body, for the
// document (subjectrequest.Patch reads each field as optional).
type subjectRequestPatch struct {
	ReceivedOn       string                 `json:"receivedOn" format:"date"`
	Channel          subjectrequest.Channel `json:"channel"`
	RequesterName    string                 `json:"requesterName" example:"Ayşe Yılmaz"`
	RequesterContact string                 `json:"requesterContact" example:"ayse@example.com"`
	UserID           *string                `json:"userId" format:"uuid"`
	RequestTypes     []subjectrequest.Type  `json:"requestTypes"`
	Status           subjectrequest.Status  `json:"status"`
	AnsweredOn       *string                `json:"answeredOn" format:"date"`
	AnswerSummary    *string                `json:"answerSummary"`
	Responder        *string                `json:"responder"`
	UpdatedAt        *time.Time             `json:"updatedAt"`
} //	@name	SubjectRequestPatch

// List is GET /v1/subject-requests: the register, newest first.
//
//	@Summary		Veri sahibi başvurularını listele
//	@Description	KVKK md. 11 başvuru defteri, en çok 500 başvuru; iz kaydı (events) yalnız tek başvuruda. Yanıt saklanmaz (no-store). Yetki: kulüp yönetimi (ADMIN ya da YK grubu) ya da subject-request:manage rolü; okuma da yazma sayılır, DK ve global:read okuyucuları reddedilir. Servis hesabı reddedilir.
//	@ID				listSubjectRequests
//	@Tags			Veri sahibi başvuruları
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}		subjectrequest.Request
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Yetki yok"
//	@Router			/subject-requests [get]
func (h *SubjectRequestHandler) List(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	p, err := caller(c)
	if err != nil {
		return subjectRequestError(c, err)
	}
	items, err := h.requests.List(c.Context(), p)
	if err != nil {
		return subjectRequestError(c, err)
	}
	return c.JSON(items)
}

// Get is GET /v1/subject-requests/:id: one request with its trail.
//
//	@Summary		Veri sahibi başvurusunu getir
//	@Description	Tek başvuru ve iz kaydı (events: kim, ne zaman, hangi alanlar; değer yok), eskisi önce. Yanıt saklanmaz (no-store). Yetki: kulüp yönetimi (ADMIN ya da YK grubu) ya da subject-request:manage rolü; okuma da yazma sayılır, DK ve global:read okuyucuları reddedilir. Servis hesabı reddedilir.
//	@ID				getSubjectRequest
//	@Tags			Veri sahibi başvuruları
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Başvuru kimliği"	format(uuid)
//	@Success		200	{object}	subjectrequest.Request
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Yetki yok"
//	@Failure		404	{object}	openapi.Problem	"Başvuru yok ya da kimlik geçersiz"
//	@Router			/subject-requests/{id} [get]
func (h *SubjectRequestHandler) Get(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	p, err := caller(c)
	if err != nil {
		return subjectRequestError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusNotFound, "Not Found")
	}
	item, err := h.requests.Get(c.Context(), p, id)
	if err != nil {
		return subjectRequestError(c, err)
	}
	return c.JSON(item)
}

// Create is POST /v1/subject-requests: a request that reached the club.
//
//	@Summary		Veri sahibi başvurusunu kaydet
//	@Description	info@, posta ya da elden gelen başvuruyu deftere yazar; son gün (dueOn) geliş gününden 30 gün sonra. Boş status received, boş responder "YK Başkanı". Geliş günü bugünden ileri ya da bir yıldan eski olamaz; cevaplanmış ya da reddedilmiş başvuru cevap günü ister. Kimlik numarası ya da belge saklanmaz. Her değişiklik iz kaydı bırakır. Yanıt saklanmaz (no-store). Yetki: kulüp yönetimi (ADMIN ya da YK grubu) ya da subject-request:manage rolü; okuma da yazma sayılır, DK ve global:read okuyucuları reddedilir. Servis hesabı reddedilir.
//	@ID				createSubjectRequest
//	@Tags			Veri sahibi başvuruları
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		subjectrequest.Input	true	"Başvuru"
//	@Success		201		{object}	subjectrequest.Request
//	@Failure		400		{object}	openapi.Problem	"Gövde okunamadı ya da alan geçersiz (received_on_invalid, channel_invalid, requester_name_invalid, requester_contact_invalid, request_types_invalid, status_invalid, answered_on_required, answered_on_invalid, answer_summary_invalid, responder_invalid, user_invalid, user_unknown)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yetki yok"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/subject-requests [post]
func (h *SubjectRequestHandler) Create(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	p, err := caller(c)
	if err != nil {
		return subjectRequestError(c, err)
	}
	var body subjectrequest.Input
	if err := c.Bind().Body(&body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	created, err := h.requests.Create(c.Context(), p, body)
	if err != nil {
		return subjectRequestError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

// Update is PATCH /v1/subject-requests/:id: a change of the request.
//
//	@Summary		Veri sahibi başvurusunu değiştir
//	@Description	Gönderilmeyen alan değerini korur; null hesabı ve cevap gününü temizler, özeti ve cevaplayanı boşaltır (cevaplayan yine "YK Başkanı" olur); receivedOn, channel, requesterName, requesterContact, requestTypes ve status null olamaz. Açık bir duruma dönen başvurunun cevap günü, yama yenisini göndermedikçe temizlenir. updatedAt verilirse son okunan sürüm olmalı: araya başka değişiklik girdiyse 409 (subject_request_changed). Değişen alan yoksa başvuru olduğu gibi döner. Yanıt saklanmaz (no-store). Yetki: kulüp yönetimi (ADMIN ya da YK grubu) ya da subject-request:manage rolü; okuma da yazma sayılır, DK ve global:read okuyucuları reddedilir. Servis hesabı reddedilir.
//	@ID				updateSubjectRequest
//	@Tags			Veri sahibi başvuruları
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string				true	"Başvuru kimliği"	format(uuid)
//	@Param			body	body		subjectRequestPatch	true	"Değişen alanlar"
//	@Success		200		{object}	subjectrequest.Request
//	@Failure		400		{object}	openapi.Problem	"Gövde okunamadı ya da alan geçersiz (received_on_invalid, channel_invalid, requester_name_invalid, requester_contact_invalid, request_types_invalid, status_invalid, answered_on_required, answered_on_invalid, answer_summary_invalid, responder_invalid, user_invalid, user_unknown)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yetki yok"
//	@Failure		404		{object}	openapi.Problem	"Başvuru yok ya da kimlik geçersiz"
//	@Failure		409		{object}	openapi.Problem	"Başvuru son okunandan beri değişti (subject_request_changed)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/subject-requests/{id} [patch]
func (h *SubjectRequestHandler) Update(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	p, err := caller(c)
	if err != nil {
		return subjectRequestError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusNotFound, "Not Found")
	}
	var body subjectrequest.Patch
	if err := c.Bind().Body(&body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	updated, err := h.requests.Update(c.Context(), p, id, body)
	if err != nil {
		return subjectRequestError(c, err)
	}
	return c.JSON(updated)
}
