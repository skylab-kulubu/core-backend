package handlers

import (
	"errors"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/limiter"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// Walk-in at the door ("Kapıda kayıt", docs/walk-in.md).

// WalkInPath is the route: POST /v1/events/{eventId}/entries/walk-in.
const WalkInPath = "/v1/events/:eventId/entries/walk-in"

// WalkInLimits are the route's budgets for each signed-in subject: wide
// enough for a busy door registering people by hand, narrow enough that
// one token cannot write guests without end. The daily one counts the
// answered requests only.
type WalkInLimits struct {
	PerSubject       int
	PerSubjectWindow time.Duration
	PerSubjectDay    int
}

// DefaultWalkInLimits are the production budgets: 60 in ten minutes, 300
// answered a day, as Guest apply's.
func DefaultWalkInLimits() WalkInLimits {
	return WalkInLimits{PerSubject: 60, PerSubjectWindow: 10 * time.Minute, PerSubjectDay: 300}
}

// Handlers are the route's limiters, in order: the ten-minute one, then the
// daily ceiling.
func (l WalkInLimits) Handlers() []any {
	subject := func(c fiber.Ctx) string {
		ident, _ := c.Locals(authn.LocalsIdentity).(authn.Identity)
		return ident.ID.String()
	}
	signedOut := func(c fiber.Ctx) bool {
		_, ok := c.Locals(authn.LocalsIdentity).(authn.Identity)
		return !ok
	}
	return []any{
		limiter.New(limiter.Config{
			Max: l.PerSubject, Expiration: l.PerSubjectWindow,
			Next: signedOut, KeyGenerator: subject, LimitReached: doorQRRateLimited("walk_in_rate_limited"),
		}),
		limiter.New(limiter.Config{
			Max: l.PerSubjectDay, Expiration: 24 * time.Hour, SkipFailedRequests: true,
			Next: signedOut, KeyGenerator: subject, LimitReached: doorQRRateLimited("walk_in_rate_limited"),
		}),
	}
}

// walkInBody is the door's form: the name and the e-mail, required; a
// phone number, a university, a department and a grade, optional.
type walkInBody struct {
	FirstName   string `json:"firstName"`
	LastName    string `json:"lastName"`
	Email       string `json:"email"`
	PhoneNumber string `json:"phoneNumber"`
	University  string `json:"university"`
	Department  string `json:"department"`
	Grade       string `json:"grade" enums:"prep,1,2,3,4,masters,phd,graduate,other"`
} //	@name	WalkInRequest

// WalkIn is POST /v1/events/:eventId/entries/walk-in: the door registers a
// person with no Ticket; 201 with a new Ticket, 200 when their Ticket was
// already there. The caller rides in ctx for the Team audit row.
//
//	@Summary		Kapıda kayıt yap
//	@Description	Kapıda biletsiz gelen kişiyi kaydeder ("Kapıda kayıt"): firstName, lastName ve email zorunlu; phoneNumber, university, department ve grade isteğe bağlı (etkinliğin istatistikleri için). Misafir bileti yazılır ve postası her yeni biletinki gibi gider (ticketMail); yanıt 201 result created. E-postanın bileti zaten varsa (misafir bileti ya da birincil veya okul e-postası bu olan hesabın bileti) ikinci bilet yazılmaz: etkin bilet 200 result existing; bekleme listesindeki 409 ticket_waitlisted; başkasının iptal ettiği 409 ticket_cancelled, sahibinin iptal ettiği yeniden açılır. Kapasite aşılmaz, bekleme listesine yazılmaz: dolu etkinlik 409 event_full. Mekân girişi kipinde günün girişi de yazılır (entry; yeni bilette source walk_in, bulunan bilette desk); bugün girmiş kişi 409 already_entered. Yanıt e-postayı ya da telefonu taşımaz. Ekip denetim kaydına yazılır; kayıt açılamazsa 503 audit_unavailable. Kapı kapalıysa (taslak, iptal edilmiş, arşivlenmiş ya da bitmiş etkinlik) 403 event_closed. Token öznesi başına bütçe: 10 dakikada 60 istek ve günde 300 yanıtlanmış kayıt; aşılınca 429 (walk_in_rate_limited, retryAfterSeconds). Yetki: etkinliğin kapısında yoklama alabilen: ticket:validate (ya da ADMIN, YK grubu), etkinliğin kapı görevlileri, düzenleyici ekiplerden birinin Lideri ya da Ortak düzenleyici kişi; ekibin kapı taraması (Team door scan) açıksa o ekibin üyeleri.
//	@ID				registerWalkIn
//	@Tags			Kapı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			eventId	path		string			true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		WalkInRequest	true	"Kişinin adı, e-postası ve isteğe bağlı bilgileri"
//	@Success		200		{object}	ticket.WalkInOutcome	"Bilet zaten vardı (result existing)"
//	@Success		201		{object}	ticket.WalkInOutcome	"Bilet yazıldı (result created)"
//	@Failure		400		{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz; eksik alan (guest_fields_required; fields), ad 100 karakterden uzun (guest_name_too_long), denetim karakteri (guest_field_invalid; fields), e-posta (email_invalid), telefon (phone_invalid) ya da sınıf (grade_invalid) geçersiz, üniversite ya da bölüm 200 karakterden uzun (university_too_long, department_too_long)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Kapıda yoklama yetkisi yok ya da kapı kapalı (event_closed; reason: event_not_published, event_cancelled, event_archived, event_ended)"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		409		{object}	openapi.Problem	"Bilet bekleme listesinde (ticket_waitlisted) ya da iptal (ticket_cancelled), etkinlik dolu (event_full; waitlistEnabled), bugün zaten girmiş (already_entered; name)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429		{object}	openapi.Problem	"Token öznesinin bütçesi aşıldı (walk_in_rate_limited)"
//	@Failure		503		{object}	openapi.Problem	"Denetim kaydı açılamadı (audit_unavailable); bilet deposu durum tutmuyor (ticket_status_unavailable)"
//	@Router			/events/{eventId}/entries/walk-in [post]
func (h *TicketHandler) WalkIn(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	var body walkInBody
	if err := c.Bind().Body(&body); err != nil {
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "invalid_body")
	}
	out, err := h.svc.WalkIn(auditContext(c, p), p, eventID, ticket.WalkIn{
		FirstName: body.FirstName, LastName: body.LastName, Email: body.Email,
		PhoneNumber: body.PhoneNumber, University: body.University, Department: body.Department, Grade: body.Grade,
	})
	if err != nil {
		if errors.Is(err, teamaudit.ErrUnavailable) {
			return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", auditUnavailableCode)
		}
		return ticketError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	status := fiber.StatusOK
	if out.Result == ticket.WalkInCreated {
		status = fiber.StatusCreated
	}
	return c.Status(status).JSON(out)
}
