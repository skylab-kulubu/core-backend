package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/formsfeed"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// FormRespondents serves an Event's Unticketed respondents
// (formsfeed.Respondents).
type FormRespondents interface {
	List(ctx context.Context, p authz.Principal, eventID uuid.UUID, q formsfeed.RespondentQuery) (formsfeed.RespondentPage, bool, error)
	Preview(ctx context.Context, p authz.Principal, eventID uuid.UUID, sel formsfeed.Selection) (formsfeed.Preview, error)
	Send(ctx context.Context, p authz.Principal, eventID uuid.UUID, sel formsfeed.Selection) (formsfeed.SendResult, *uuid.UUID, error)
	Job(ctx context.Context, p authz.Principal, eventID, jobID uuid.UUID) (formsfeed.TicketJob, error)
}

// FormRespondentHandler is the panel's "Bilet gönderilmedi" and "Forms'ta
// onay bekliyor" list and its sending (docs/form-respondents.md).
type FormRespondentHandler struct {
	respondents FormRespondents
}

// NewFormRespondentHandler builds the handler.
func NewFormRespondentHandler(respondents FormRespondents) *FormRespondentHandler {
	return &FormRespondentHandler{respondents: respondents}
}

// respondentJSON is one Unticketed respondent as the list answers it.
type respondentJSON struct {
	ID          uuid.UUID  `json:"id"`
	FormID      uuid.UUID  `json:"formId"`
	ResponseID  uuid.UUID  `json:"responseId"`
	UserID      *uuid.UUID `json:"userId"`
	FirstName   string     `json:"firstName"`
	LastName    string     `json:"lastName"`
	Email       string     `json:"email"`
	SubmittedAt *time.Time `json:"submittedAt"`
	FormsStatus string     `json:"formsStatus"`
	Source      string     `json:"source"`
} //	@name	FormRespondent

// respondentPage is GET /v1/events/{id}/respondents's answer, for the
// document.
type respondentPage struct {
	Items []respondentJSON `json:"items"`
	// The after value of the next page, null on the last page.
	NextCursor *string `json:"nextCursor"`
	Total      int     `json:"total"`
	// True while collecting the responses of the Event's forms (of formId,
	// when given) waits or runs.
	Collecting bool                    `json:"collecting"`
	Incomplete formsfeed.CollectCounts `json:"incomplete"`
} //	@name	FormRespondentPage

// respondentJobStarted is POST /v1/events/{id}/respondents/tickets's answer
// to all: true, for the document.
type respondentJobStarted struct {
	JobID uuid.UUID `json:"jobId" example:"5f7c2a8e-0000-4000-8000-000000000001"`
} //	@name	FormRespondentJobStarted
func (h *FormRespondentHandler) event(c fiber.Ctx) (authz.Principal, uuid.UUID, error) {
	p, err := caller(c)
	if err != nil {
		return authz.Principal{}, uuid.Nil, eventError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return authz.Principal{}, uuid.Nil, problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	return p, eventID, nil
}

func invalidRespondents(c fiber.Ctx) error {
	return problemCode(c, fiber.StatusBadRequest, "Bad Request", "respondents_invalid")
}

// List is GET /v1/events/{id}/respondents?formId=&formsStatus=accepted|pending&q=&after=&limit=:
// 200 {items, nextCursor, total, collecting}.
//
//	@Summary		Biletsiz yanıtlayanları listele
//	@Description	Etkinliğin başvuru ya da ek formunu yanıtlamış, Forms'ta reddedilmemiş ve etkinlikte bileti olmayan kişileri sayfa sayfa döner; sıra submittedAt'e (tarihsizler sonda), sonra id'ye göredir. Hesabı olan kişinin satırında (userId dolu) ad ve e-posta core hesabından gelir, silinmiş ya da engellenmiş kişide boştur; q yalnız misafirin adında ve e-postasında arar. collecting, formlardan yanıt toplama bekliyor ya da sürüyorsa true olur; incomplete son tam toplamalarda kimseyi adlandırmayan yanıtların sayılarıdır; yanıt önbelleğe alınmaz (no-store).
//	@Description
//	@Description	Yetki: etkinliğin biletlerini okuyabilen kişi: ticket:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur); sahip ekibin ya da ortak düzenleyen bir ekibin lideri; etkinliği düzenleyebilen ya da certificate:issue rolünü taşıyan ekip üyesi; ortak düzenleyen kişi. Servis hesabı kabul edilmez.
//	@ID				listFormRespondents
//	@Tags			Etkinlik formları
//	@Security		keycloak
//	@Produce		json
//	@Param			id			path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			formId		query		string	false	"Yalnız bu formun yanıtlayanları"	format(uuid)
//	@Param			formsStatus	query		string	false	"Forms'taki durum: accepted kabul edilmiş, pending onay bekliyor"	Enums(accepted,pending)
//	@Param			q			query		string	false	"Misafirin adında ya da e-postasında aranan, en çok 100 karakter"
//	@Param			after		query		string	false	"Önceki sayfanın nextCursor'ı"
//	@Param			limit		query		int		false	"Sayfa boyutu, 1–200"	minimum(1)	maximum(200)	default(50)
//	@Success		200			{object}	respondentPage
//	@Failure		400			{object}	openapi.Problem	"Kimlik geçersiz, ya da formId, formsStatus, q, limit ya da after geçersiz (respondents_invalid)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Etkinliğin biletlerini görme yetkisi yok"
//	@Failure		404			{object}	openapi.Problem	"Etkinlik yok, arşivde ya da görülemeyen taslak"
//	@Router			/events/{id}/respondents [get]
func (h *FormRespondentHandler) List(c fiber.Ctx) error {
	p, eventID, err := h.event(c)
	if err != nil {
		return err
	}
	q := formsfeed.RespondentQuery{FormsStatus: c.Query("formsStatus"), Q: c.Query("q"), After: c.Query("after")}
	if raw := c.Query("formId"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return invalidRespondents(c)
		}
		q.FormID = &id
	}
	if raw := c.Query("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > formsfeed.MaxRespondentPage {
			return invalidRespondents(c)
		}
		q.Limit = n
	}
	page, collecting, err := h.respondents.List(c.Context(), p, eventID, q)
	if err != nil {
		return h.error(c, err)
	}
	items := make([]respondentJSON, 0, len(page.Items))
	for _, r := range page.Items {
		items = append(items, respondentJSON{
			ID: r.ID, FormID: r.FormID, ResponseID: r.ResponseID, UserID: r.UserID,
			FirstName: r.FirstName, LastName: r.LastName, Email: r.Email,
			SubmittedAt: r.SubmittedAt, FormsStatus: r.FormsStatus, Source: r.Source,
		})
	}
	var next *string
	if page.NextCursor != "" {
		next = &page.NextCursor
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(fiber.Map{"items": items, "nextCursor": next, "total": page.Total, "collecting": collecting, "incomplete": page.Incomplete})
}

// selectionJSON is the body of the preview and the send: {ids: [...]} or
// {all: true, formId?}.
type selectionJSON struct {
	IDs    []uuid.UUID `json:"ids"`
	All    bool        `json:"all"`
	FormID *uuid.UUID  `json:"formId"`
} //	@name	FormRespondentSelection

func (h *FormRespondentHandler) selection(c fiber.Ctx) (formsfeed.Selection, bool) {
	var body selectionJSON
	if err := json.Unmarshal(c.Body(), &body); err != nil {
		return formsfeed.Selection{}, false
	}
	sel := formsfeed.Selection{IDs: body.IDs, All: body.All, FormID: body.FormID}
	if !sel.All {
		sel.FormID = nil
	}
	return sel, true
}

// Preview is POST /v1/events/{id}/respondents/tickets/preview: 200
// {tickets, waitlisted, full, alreadyTicketed, pendingSkipped}.
//
//	@Summary		Biletsiz yanıtlayanlara bilet göndermeyi önizle
//	@Description	Seçilen satırlara bilet göndermenin sonucunu sayar, hiçbir şey yazmaz: bileti olmayan kabul edilmiş satırlardan kaçının kapasite içinde etkin bilet alacağı (tickets), kaçının bekleme listesine gireceği (waitlisted) ya da yer bulamayacağı (full); bileti olanlar (alreadyTicketed) ve Forms'ta onay bekleyenler (pendingSkipped; bunlara bilet gönderilmez). Sayım bağlayıcı değildir, gönderimde sonuç değişebilir. Seçim ya ids (etkinliğin 1–200 satırı) ya da all true (etkinliğin bütün satırları; formId yalnız all ile okunur ve o formun satırlarını seçer) olur, ikisi birden ya da hiçbiri olamaz.
//	@Description
//	@Description	Yetki: etkinliği düzenleyebilen ya da biletlerini atayabilen kişi: event:manage ya da ticket:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi. Servis hesabı kabul edilmez.
//	@ID				previewFormRespondentTickets
//	@Tags			Etkinlik formları
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string			true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		selectionJSON	true	"Seçim"
//	@Success		200		{object}	formsfeed.Preview
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz ya da seçim geçersiz (respondents_invalid)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Bilet gönderme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok, arşivde ya da görülemeyen taslak"
//	@Failure		409		{object}	openapi.Problem	"Etkinlik iptal edilmiş (event_cancelled) ya da bitmiş (event_ended)"
//	@Router			/events/{id}/respondents/tickets/preview [post]
func (h *FormRespondentHandler) Preview(c fiber.Ctx) error {
	p, eventID, err := h.event(c)
	if err != nil {
		return err
	}
	sel, ok := h.selection(c)
	if !ok {
		return invalidRespondents(c)
	}
	got, err := h.respondents.Preview(c.Context(), p, eventID, sel)
	if err != nil {
		return h.error(c, err)
	}
	return c.JSON(got)
}

// Send is POST /v1/events/{id}/respondents/tickets: ids → 200 {recorded,
// waitlisted, full, skipped}; all → 202 {jobId}. The sending's Team audit
// row names the caller (auditContext): without them it is refused 503.
//
//	@Summary		Biletsiz yanıtlayanlara bilet gönder
//	@Description	Seçilen satırlara bilet yazar: kişi başına tek bilet, hesabı olana REGISTERED, misafire misafir bileti; kapasite ve bekleme listesi her zamanki gibi uygulanır, başvuru kapalı olsa da yazılır ve bilet e-postası gider. ids ile hemen yazılır ve 200 ile recorded, waitlisted, full (dolu etkinlikte satır listede kalır) ve skipped (bileti olan, onay bekleyen ya da etkinliğin olmayan satır) döner; all true ile arka planda iş başlar ve 202 ile jobId döner, aynı etkinlik ve form için bekleyen iş varsa onun jobId'si gelir. Seçim kuralı önizlemedekiyle aynıdır; her istek ekip denetim kaydına yazılır.
//	@Description
//	@Description	Yetki: etkinliği düzenleyebilen ya da biletlerini atayabilen kişi: event:manage ya da ticket:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi. Servis hesabı kabul edilmez.
//	@ID				sendFormRespondentTickets
//	@Tags			Etkinlik formları
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string			true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		selectionJSON	true	"Seçim"
//	@Success		200		{object}	formsfeed.SendResult	"ids: yazıldı"
//	@Success		202		{object}	respondentJobStarted	"all: iş kuyrukta"
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz ya da seçim geçersiz (respondents_invalid)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Bilet gönderme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok, arşivde ya da görülemeyen taslak"
//	@Failure		409		{object}	openapi.Problem	"Etkinlik iptal edilmiş (event_cancelled) ya da bitmiş (event_ended)"
//	@Failure		503		{object}	openapi.Problem	"Ekip denetim kaydı açılamadı; bir şey yazılmadı (audit_unavailable)"
//	@Router			/events/{id}/respondents/tickets [post]
func (h *FormRespondentHandler) Send(c fiber.Ctx) error {
	p, eventID, err := h.event(c)
	if err != nil {
		return err
	}
	sel, ok := h.selection(c)
	if !ok {
		return invalidRespondents(c)
	}
	res, jobID, err := h.respondents.Send(auditContext(c, p), p, eventID, sel)
	if err != nil {
		return h.error(c, err)
	}
	if jobID != nil {
		return c.Status(fiber.StatusAccepted).JSON(fiber.Map{"jobId": *jobID})
	}
	return c.JSON(res)
}

// Job is GET /v1/events/{id}/respondents/ticket-jobs/{jobId}: 200 {jobId,
// formId, state, recorded, waitlisted, full, skipped, createdAt, updatedAt}.
//
//	@Summary		Bilet gönderme işinin durumunu al
//	@Description	all true ile başlatılan bilet gönderme işinin durumunu (queued, running, done, failed) ve şimdiye kadarki sayılarını döner. Başarısız iş beş kez denenir, sonra failed olur; etkinlik iptal edilir ya da biterse iş hemen failed olur. Biten iş 30 gün tutulur; yanıt önbelleğe alınmaz (no-store).
//	@Description
//	@Description	Yetki: etkinliği düzenleyebilen ya da biletlerini atayabilen kişi: event:manage ya da ticket:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi. Servis hesabı kabul edilmez.
//	@ID				getFormRespondentTicketJob
//	@Tags			Etkinlik formları
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			jobId	path		string	true	"İş kimliği"		format(uuid)
//	@Success		200		{object}	formsfeed.TicketJob
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Bilet gönderme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok, arşivde ya da görülemeyen taslak; ya da iş bu etkinliğin değil (ticket_job_not_found)"
//	@Router			/events/{id}/respondents/ticket-jobs/{jobId} [get]
func (h *FormRespondentHandler) Job(c fiber.Ctx) error {
	p, eventID, err := h.event(c)
	if err != nil {
		return err
	}
	jobID, err := uuid.Parse(c.Params("jobId"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	job, err := h.respondents.Job(c.Context(), p, eventID, jobID)
	if err != nil {
		return h.error(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(job)
}

func (h *FormRespondentHandler) error(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, formsfeed.ErrMappingEventNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, formsfeed.ErrMappingForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, formsfeed.ErrTicketJobNotFound):
		return problemCode(c, fiber.StatusNotFound, "Not Found", "ticket_job_not_found")
	case errors.Is(err, formsfeed.ErrRespondentsInvalid):
		return invalidRespondents(c)
	case errors.Is(err, formsfeed.ErrRespondentsEventCancelled):
		return problemCode(c, fiber.StatusConflict, "Conflict", "event_cancelled")
	case errors.Is(err, formsfeed.ErrRespondentsEventEnded):
		return problemCode(c, fiber.StatusConflict, "Conflict", "event_ended")
	case errors.Is(err, teamaudit.ErrUnavailable):
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", auditUnavailableCode)
	default:
		return err
	}
}
