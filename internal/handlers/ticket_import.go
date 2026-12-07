package handlers

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/requestid"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// The attendee import (docs/attendee-import.md):
// POST /v1/events/{eventId}/attendee-imports/preview and
// POST /v1/events/{eventId}/attendee-imports, the list in the body. The
// body is read once and dropped with the answer: no file, no row and no
// log line keeps it.

// maxImportBody is the longest body read: the list's limit and room for the
// JSON around it.
const maxImportBody = ticket.MaxImportBytes + 64<<10

type importBody struct {
	// Text is the list: a CSV file's text or rows pasted from a
	// spreadsheet.
	Text string `json:"text"`
	// SendMail sends each new Ticket's e-mail; on when left out.
	SendMail *bool `json:"sendMail"`
	// PastCapacity writes every new Ticket active, even past the Event's
	// capacity; off when left out.
	PastCapacity bool `json:"pastCapacity"`
} //	@name	AttendeeImportRequest

// importError answers a refused preview or import.
func importError(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, errImportBadID):
		return badID(c, "eventId")
	case errors.Is(err, errImportBadBody):
		return badBody(c)
	case errors.Is(err, ticket.ErrImportTooLarge):
		return problemWithFields(c, fiber.StatusRequestEntityTooLarge, "Payload Too Large",
			"Liste 2 MB'tan büyük.", "import_too_large", fiber.Map{"maxBytes": ticket.MaxImportBytes})
	case errors.Is(err, ticket.ErrImportTooManyRows):
		return problemWithFields(c, fiber.StatusRequestEntityTooLarge, "Payload Too Large",
			"Liste 1000 satırdan uzun.", "import_too_many_rows", fiber.Map{"maxRows": ticket.MaxImportRows})
	case errors.Is(err, ticket.ErrImportEmpty):
		return problemDetailCode(c, fiber.StatusBadRequest, "Bad Request", "Listede satır yok.", "import_empty")
	case errors.Is(err, ticket.ErrImportNoEmail):
		return problemDetailCode(c, fiber.StatusBadRequest, "Bad Request", "Listede e-posta sütunu bulunamadı.", "import_no_email_column")
	case errors.Is(err, ticket.ErrImportAmbiguousEmail):
		var amb *ticket.ImportAmbiguousEmailError
		columns := []string{}
		if errors.As(err, &amb) {
			columns = amb.Columns
		}
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request",
			"Listede birden çok e-posta sütunu var: "+strings.Join(columns, ", ")+". Yalnız birini bırakın.",
			"import_ambiguous_email_column", fiber.Map{"columns": columns})
	case errors.Is(err, ticket.ErrImportUnreadable):
		return problemDetailCode(c, fiber.StatusBadRequest, "Bad Request", "Liste okunamadı.", "import_unreadable")
	default:
		return resendError(c, err)
	}
}

// errImportBadID and errImportBadBody are a request readImport could not
// read: importError answers them 400 invalid_id and invalid_body.
var (
	errImportBadID   = errors.New("import: event id is not an id")
	errImportBadBody = errors.New("import: body is not JSON")
)

// readImport reads the request: the Event and the body. A bad id is
// errImportBadID, a bad body errImportBadBody, a body past the limit
// ticket.ErrImportTooLarge (importError answers them).
func readImport(c fiber.Ctx) (uuid.UUID, ticket.ImportInput, error) {
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return uuid.Nil, ticket.ImportInput{}, errImportBadID
	}
	raw := c.Body()
	if len(raw) > maxImportBody {
		return uuid.Nil, ticket.ImportInput{}, ticket.ErrImportTooLarge
	}
	var body importBody
	if err := json.Unmarshal(raw, &body); err != nil {
		return uuid.Nil, ticket.ImportInput{}, errImportBadBody
	}
	in := ticket.ImportInput{Text: body.Text, SendMail: body.SendMail == nil || *body.SendMail, PastCapacity: body.PastCapacity}
	return eventID, in, nil
}

// PreviewImport says what importing the list would do, writing nothing.
//
//	@Summary		Katılımcı listesini önizle
//	@Description	Katılımcı listesini içe aktarmanın her satırda ne yapacağını döner, hiçbir şey yazmaz (imported: false). Liste text alanındadır: CSV metni ya da hesap tablosundan yapıştırılan satırlar; ilk satır başlıktır, e-posta sütunu zorunludur, ad ve soyad sütunları okunur, oturum sütunundaki adlar etkinliğin oturumlarıyla eşlenip raporda gösterilir (bilet oturuma bağlanmaz). Liste en çok 2 MB ve 1000 satır olabilir ve saklanmaz; satır sonuçları active, waitlisted, full (etkinlik dolu, bekleme listesi kapalı), existing (kişinin bileti zaten var, değişmez), duplicate (e-posta listede daha önce geçti) ve invalid (problem nedeni söyler), hesabı olan e-postaya üye bileti, olmayana misafir bileti yazılır.
//	@Description
//	@Description	Yetki: event:manage ya da ticket:manage rolü, ADMIN ya da YK grubu; düzenleyen ekiplerden birinin lideri, etkinliği düzenleyebilen üye ya da ortak düzenleyen kişi. Servis hesabı çağıramaz.
//	@ID				previewAttendeeImport
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			eventId	path		string					true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		AttendeeImportRequest	true	"Liste ve seçenekler"
//	@Success		200		{object}	ticket.ImportReport
//	@Failure		400		{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz; listede satır yok (import_empty), e-posta sütunu yok (import_no_email_column), birden çok e-posta sütunu (import_ambiguous_email_column; columns) ya da liste okunamadı (import_unreadable)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Etkinliği yürütme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da çağıran kişinin göremediği bir taslak"
//	@Failure		409		{object}	openapi.Problem	"Etkinlik iptal edilmiş (event_cancelled)"
//	@Failure		413		{object}	openapi.Problem	"Liste 2 MB'tan büyük (import_too_large; maxBytes) ya da 1000 satırdan uzun (import_too_many_rows; maxRows)"
//	@Failure		503		{object}	openapi.Problem	"Denetim kaydı açılamadı (audit_unavailable) ya da sunucu bilet durumunu tutmuyor (ticket_status_unavailable)"
//	@Router			/events/{eventId}/attendee-imports/preview [post]
func (h *TicketHandler) PreviewImport(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	eventID, in, err := readImport(c)
	if err != nil {
		return importError(c, err)
	}
	report, err := h.svc.PreviewImport(auditContext(c, p), p, eventID, in)
	if err != nil {
		return importError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(report)
}

// ImportAttendees writes the list's Tickets and answers what each row did.
//
//	@Summary		Katılımcı listesini içe aktar
//	@Description	Listedeki biletleri yazar ve her satırın sonucunu döner (imported: true). Yeni satırlar etkinliğin kapasitesine ve bekleme listesine göre yazılır, pastCapacity true ise kapasite aşılır; önizlemeden sonra bileti oluşan kişinin satırı existing, yeri kalmayan satır full olur. Liste biçimi, sınırlar ve satır sonuçları önizleme ucundakiyle aynıdır; liste saklanmaz ve aynı liste ikinci kez gönderilirse yeni bir şey yazılmaz.
//	@Description
//	@Description	Yetki: event:manage ya da ticket:manage rolü, ADMIN ya da YK grubu; düzenleyen ekiplerden birinin lideri, etkinliği düzenleyebilen üye ya da ortak düzenleyen kişi. Servis hesabı çağıramaz.
//	@ID				importAttendees
//	@Tags			Başvurular ve biletler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			eventId	path		string					true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		AttendeeImportRequest	true	"Liste ve seçenekler"
//	@Success		200		{object}	ticket.ImportReport
//	@Failure		400		{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz; listede satır yok (import_empty), e-posta sütunu yok (import_no_email_column), birden çok e-posta sütunu (import_ambiguous_email_column; columns) ya da liste okunamadı (import_unreadable)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Etkinliği yürütme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da çağıran kişinin göremediği bir taslak"
//	@Failure		409		{object}	openapi.Problem	"Etkinlik iptal edilmiş (event_cancelled)"
//	@Failure		413		{object}	openapi.Problem	"Liste 2 MB'tan büyük (import_too_large; maxBytes) ya da 1000 satırdan uzun (import_too_many_rows; maxRows)"
//	@Failure		503		{object}	openapi.Problem	"Denetim kaydı açılamadı (audit_unavailable) ya da sunucu bilet durumunu tutmuyor (ticket_status_unavailable)"
//	@Router			/events/{eventId}/attendee-imports [post]
func (h *TicketHandler) ImportAttendees(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	eventID, in, err := readImport(c)
	if err != nil {
		return importError(c, err)
	}
	report, err := h.svc.ImportAttendees(auditContext(c, p), p, eventID, in)
	if err != nil {
		return importError(c, err)
	}
	h.logImport(c, eventID, report)
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(report)
}

// logImport writes one line per import: the request, the Event and the
// counts, never a row (the Team audit record keeps who did it).
func (h *TicketHandler) logImport(c fiber.Ctx, eventID uuid.UUID, r ticket.ImportReport) {
	if h.logger == nil {
		return
	}
	if line, err := json.Marshal(struct {
		Event         string               `json:"event"`
		CorrelationID string               `json:"correlation_id"`
		EventID       string               `json:"event_id"`
		Summary       ticket.ImportSummary `json:"summary"`
		Mail          string               `json:"mail"`
	}{"attendees_imported", requestid.FromContext(c), eventID.String(), r.Summary, r.Mail}); err == nil {
		h.logger.Print(string(line))
	}
}
