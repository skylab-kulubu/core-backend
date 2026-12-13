package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/attendeeexport"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// The attendee export (docs/attendee-export.md):
// POST /v1/events/{eventId}/exports answers a report of the Event's
// attendees as an XLSX or CSV file, for a reader of its Tickets. Each
// download is a ticket.export row of the Team audit record; the file is
// made in memory and kept nowhere.

// StandingsReader is the Event's attendance by its certificate rule
// (certificate.Service.Standings).
type StandingsReader interface {
	Standings(ctx context.Context, ev event.Event) (certificate.Standings, error)
}

// ExportHandler serves the attendee export.
type ExportHandler struct {
	tickets   ticket.Service
	standings StandingsReader
	logger    *log.Logger
	now       func() time.Time
}

// NewExportHandler serves exports from tickets; standings nil writes no
// certificate counts.
func NewExportHandler(tickets ticket.Service, standings StandingsReader) *ExportHandler {
	return &ExportHandler{tickets: tickets, standings: standings, logger: log.Default(), now: time.Now}
}

type exportBody struct {
	Report    string     `json:"report"`
	Format    string     `json:"format"`
	SessionID *uuid.UUID `json:"sessionId"`
	// TicketIDs, when present, are the rows the panel shows: the file has
	// those alone, in that order.
	TicketIDs *[]uuid.UUID `json:"ticketIds"`
} //	@name	EventExportRequest

// Export is POST /v1/events/:eventId/exports.
//
//	@Summary		Katılımcıları dışa aktar
//	@Description	Etkinliğin katılımcı raporunu XLSX ya da CSV dosyası olarak döner; dosya bellekte yapılır, saklanmaz. report: attendees, session (sessionId ile), matrix, entries, certificates ya da door_staff (kapı görevlisi istatistikleri; ticketIds almaz). format xlsx (varsayılan) ya da csv. ticketIds gönderilirse dosyada yalnız o biletler, o sırayla (en çok 20000). Her indirme Ekip denetim kaydına ticket.export satırı olarak yazılır; kayıt açılamazsa dosya verilmez (503 audit_unavailable). Taslağı göremeyen 404 alır. Yetki: etkinliğin biletlerini okuyabilen kişi: ticket:manage (ya da ADMIN, YK grubu) ya da Privileged okuyucu (DK, global:read), düzenleyici ekiplerden birinin Lideri, etkinliği düzenleyebilen ekip üyesi, certificate:issue taşıyan ekip üyesi ya da Ortak düzenleyici kişi; kapı görevlileri ve servis hesapları okuyamaz. certificates raporu ve sertifika sütunları için sertifikaları okuma yetkisi de gerekir.
//	@ID				exportEventAttendees
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		application/vnd.openxmlformats-officedocument.spreadsheetml.sheet,text/csv
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		exportBody	true	"Rapor, biçim, oturum ve seçili biletler"
//	@Success		200	{file}		binary	"XLSX ya da CSV dosya"
//	@Header			200	{string}	Content-Disposition	"attachment; dosya adı"
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz (invalid_id, param), gövde JSON değil (invalid_body), rapor, biçim, oturum ya da seçim geçersiz (invalid_export)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Biletleri ya da (certificates raporu için) sertifikaları okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik ya da oturum yok, ya da görülemeyen taslak"
//	@Failure		413	{object}	openapi.Problem	"Gövde 4 MiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Ekip denetim kaydı açılamadı, dosya verilmedi (audit_unavailable); bilet deposu durum tutmuyor (ticket_status_unavailable)"
//	@Router			/events/{eventId}/exports [post]
func (h *ExportHandler) Export(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return ticketError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	var body exportBody
	if err := json.Unmarshal(c.Body(), &body); err != nil {
		return badBody(c)
	}
	req := ticket.ExportRequest{Report: body.Report, Format: body.Format}
	if req.Format == "" {
		req.Format = "xlsx"
	}
	if body.SessionID != nil {
		req.SessionID = *body.SessionID
	}
	if body.TicketIDs != nil {
		req.Selected, req.TicketIDs = true, *body.TicketIDs
	}
	data, err := h.tickets.BeginExport(auditContext(c, p), p, eventID, req)
	if err != nil {
		if errors.Is(err, ticket.ErrExportInvalid) {
			return problemDetailCode(c, fiber.StatusBadRequest, "Bad Request", "Bu dışa aktarma yapılamıyor.", "invalid_export")
		}
		return resendError(c, err)
	}
	file, err := h.make(c.Context(), data)
	h.tickets.FinishExport(c.Context(), data, file.Rows, err)
	if err != nil {
		return err
	}
	if h.logger != nil {
		// One line per export: the request, the Event and the file's
		// shape, never a row's content or who asked (the audit row keeps
		// that).
		if line, err := json.Marshal(struct {
			Event         string `json:"event"`
			CorrelationID string `json:"correlation_id"`
			EventID       string `json:"event_id"`
			Report        string `json:"report"`
			Format        string `json:"format"`
			Selected      bool   `json:"selected"`
			Rows          int    `json:"rows"`
		}{"attendees_exported", obs.RequestID(c), eventID.String(), req.Report, req.Format, req.Selected, file.Rows}); err == nil {
			obslog.Print(c.Context(), h.logger, string(line))
		}
	}
	c.Set(fiber.HeaderContentType, file.ContentType)
	c.Set(fiber.HeaderContentDisposition, attendeeexport.Disposition(file.Name))
	c.Set(fiber.HeaderCacheControl, "no-store")
	c.Set(fiber.HeaderXContentTypeOptions, "nosniff")
	return c.Status(fiber.StatusOK).Send(file.Body)
}

func (h *ExportHandler) make(ctx context.Context, data *ticket.ExportData) (attendeeexport.File, error) {
	var standings *certificate.Standings
	if h.standings != nil && attendeeexport.NeedsStandings(data.Request.Report) {
		read, err := h.standings.Standings(ctx, data.Event)
		if err != nil {
			return attendeeexport.File{}, err
		}
		standings = &read
	}
	table, err := attendeeexport.Build(data, standings)
	if err != nil {
		return attendeeexport.File{}, err
	}
	return attendeeexport.Make(data, table, h.now())
}
