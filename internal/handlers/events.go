package handlers

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/ownerteam"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

type EventHandler struct {
	svc event.Service
}

func NewEventHandler(svc event.Service) *EventHandler {
	return &EventHandler{svc: svc}
}

type eventBody struct {
	ID          *uuid.UUID `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Location    string     `json:"location"`
	// The place's point and address (docs/event-location.md): the point
	// both or neither.
	LocationLat     *float64               `json:"locationLat"`
	LocationLng     *float64               `json:"locationLng"`
	LocationAddress string                 `json:"locationAddress"`
	OwnerTeam       string                 `json:"ownerTeam"`
	FormURL         string                 `json:"formUrl"`
	FormAlias       *string                `json:"formAlias"`
	ExtraFormURLs   *[]event.EventFormLink `json:"extraFormUrls"`
	// ExternalRegistrationURL on create: an https address, none for none
	// (docs/attendee-import.md).
	ExternalRegistrationURL string `json:"externalRegistrationUrl"`
	Capacity                int    `json:"capacity"`
	// WaitlistEnabled on create; none is on (docs/event-capacity.md).
	WaitlistEnabled *bool `json:"waitlistEnabled"`
	// AttendanceWelcomeMail, AttendanceRecordedMail and
	// AttendanceSummaryMail on create; none is on
	// (docs/attendance-mail.md).
	AttendanceWelcomeMail  *bool `json:"attendanceWelcomeMail"`
	AttendanceRecordedMail *bool `json:"attendanceRecordedMail"`
	AttendanceSummaryMail  *bool `json:"attendanceSummaryMail"`
	// FormResponsesAutoTicket on create; none is on
	// (docs/form-respondents.md).
	FormResponsesAutoTicket *bool `json:"formResponsesAutoTicket"`
	// AttendeeNote: the organizer's note for whoever enters; none keeps it
	// (docs/attendance-mail.md).
	AttendeeNote *string `json:"attendeeNote"`
	// TicketNote: the announcement the ticket mails carry; none keeps it
	// (docs/ticket-note.md).
	TicketNote *string `json:"ticketNote"`
	// Theme and TicketAccentColor on create: a key of the catalogue (none,
	// "" or "kurumsal" for Kurumsal) and #RRGGBB, none for none
	// (docs/event-theme.md).
	Theme             *string `json:"theme"`
	TicketAccentColor *string `json:"ticketAccentColor"`
	// EntryMode on create: per_session, venue, or none for automatic
	// (docs/venue-entry.md).
	EntryMode *event.EntryMode `json:"entryMode"`
	StartDate *time.Time       `json:"startDate"`
	EndDate   *time.Time       `json:"endDate"`
	Linkedin  string           `json:"linkedin"`
	// Status is read on create alone (draft or published; none is
	// published). An update (event.Patch) reads neither it nor active,
	// which is derived: a client that sends the whole Event
	// back cannot change the status with it.
	Status          string     `json:"status"`
	Ranked          bool       `json:"ranked"`
	PrizeInfo       string     `json:"prizeInfo"`
	CoverImageID    *uuid.UUID `json:"coverImageId"`
	AttendanceRule  string     `json:"attendanceRule"`
	AttendanceRatio *float64   `json:"attendanceRatio"`
	// AttendanceMinCount is the count rule's threshold, none for the
	// default (docs/certificate-rule.md).
	AttendanceMinCount *int `json:"attendanceMinCount"`
	// AttendanceAutoFinalize on create; none is off: certificates are
	// sent by hand unless the organizer turns it on
	// (docs/certificate-rule.md).
	AttendanceAutoFinalize *bool        `json:"attendanceAutoFinalize"`
	DoorStaffIDs           *[]uuid.UUID `json:"doorStaffIds"`
	// Registration closure on create; none is open.
	RegistrationClosed   bool       `json:"registrationClosed"`
	RegistrationClosesAt *time.Time `json:"registrationClosesAt"`
	// The Event's feedback on create: no mode is event, no
	// feedbackAutoSend is true.
	FeedbackMode      string `json:"feedbackMode"`
	FeedbackFormURL   string `json:"feedbackFormUrl"`
	FeedbackFormAlias string `json:"feedbackFormAlias"`
	FeedbackAutoSend  *bool  `json:"feedbackAutoSend"`
} //	@name	EventCreateRequest

// eventPatchRequest is PUT and PATCH /v1/events/{id}'s body (event.Patch),
// for the document: event.Patch's fields as the client sends them. A field
// left out keeps the Event's value; null (or "" for text) clears one that
// may be empty.
type eventPatchRequest struct {
	Name                    *string               `json:"name" example:"Hackathon"`
	Description             *string               `json:"description"`
	Location                *string               `json:"location" example:"YTÜ Davutpaşa"`
	LocationLat             *float64              `json:"locationLat"`
	LocationLng             *float64              `json:"locationLng"`
	LocationAddress         *string               `json:"locationAddress"`
	OwnerTeam               *string               `json:"ownerTeam" example:"WEBLAB"`
	FormURL                 *string               `json:"formUrl"`
	FormAlias               *string               `json:"formAlias"`
	ExtraFormURLs           []event.EventFormLink `json:"extraFormUrls"`
	ExternalRegistrationURL *string               `json:"externalRegistrationUrl"`
	Capacity                *int                  `json:"capacity"`
	WaitlistEnabled         *bool                 `json:"waitlistEnabled"`
	AttendanceWelcomeMail   *bool                 `json:"attendanceWelcomeMail"`
	AttendanceRecordedMail  *bool                 `json:"attendanceRecordedMail"`
	AttendanceSummaryMail   *bool                 `json:"attendanceSummaryMail"`
	FormResponsesAutoTicket *bool                 `json:"formResponsesAutoTicket"`
	AttendeeNote            *string               `json:"attendeeNote"`
	TicketNote              *string               `json:"ticketNote"`
	Theme                   *string               `json:"theme"`
	TicketAccentColor       *string               `json:"ticketAccentColor" example:"#1A2B3C"`
	EntryMode               *event.EntryMode      `json:"entryMode"`
	StartDate               *time.Time            `json:"startDate"`
	EndDate                 *time.Time            `json:"endDate"`
	Linkedin                *string               `json:"linkedin"`
	Ranked                  *bool                 `json:"ranked"`
	PrizeInfo               *string               `json:"prizeInfo"`
	CoverImageID            *uuid.UUID            `json:"coverImageId"`
	AttendanceRule          *string               `json:"attendanceRule"`
	AttendanceRatio         *float64              `json:"attendanceRatio"`
	AttendanceMinCount      *int                  `json:"attendanceMinCount"`
	AttendanceAutoFinalize  *bool                 `json:"attendanceAutoFinalize"`
	DoorStaffIDs            []uuid.UUID           `json:"doorStaffIds"`
	RegistrationClosed      *bool                 `json:"registrationClosed"`
	RegistrationClosesAt    *time.Time            `json:"registrationClosesAt"`
	CancelReason            *string               `json:"cancelReason"`
	FeedbackMode            *event.FeedbackMode   `json:"feedbackMode"`
	FeedbackFormURL         *string               `json:"feedbackFormUrl"`
	FeedbackFormAlias       *string               `json:"feedbackFormAlias"`
	FeedbackAutoSend        *bool                 `json:"feedbackAutoSend"`
	NotifyTicketHolders     *bool                 `json:"notifyTicketHolders"`
} //	@name	EventPatchRequest

// pastEventsPage is GET /v1/events?period=past's answer, for the document:
// the ended Events, newest first, and the next page's cursor (null on the
// last page).
type pastEventsPage struct {
	Items []event.Event `json:"items"`
	Next  *string       `json:"next"`
} //	@name	PastEventsPage

func eventError(c fiber.Ctx, err error) error {
	if handled, problemErr := linkProblem(c, err); handled {
		return problemErr
	}
	var incomplete *event.IncompleteError
	var inUse *event.FormInUseError
	var owner *event.OwnerTeamError
	var staff *event.DoorStaffError
	var invalid *event.InvalidError
	switch {
	case errors.Is(err, ownerteam.ErrUnavailable):
		return directoryUnavailable(c)
	case errors.As(err, &owner):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Bad Request", "event_owner_team_invalid",
			fiber.Map{"reason": owner.Reason})
	case errors.As(err, &staff):
		// Whom to take off the list (docs/door-staff.md): the screen has
		// the name.
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Bad Request", "door_staff_invalid",
			fiber.Map{"reason": event.DoorStaffInactivePerson, "userId": staff.ID})
	case errors.As(err, &incomplete):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Bad Request", "event_incomplete",
			fiber.Map{"missing": incomplete.Missing})
	case errors.As(err, &inUse):
		return problemWithFields(c, fiber.StatusConflict, "Conflict", "Conflict", "form_in_use", formInUseFields(inUse))
	case errors.Is(err, event.ErrFormsAccessDenied):
		// A form the caller is not on the team of in Forms: nothing written.
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "forms_access_denied")
	case errors.Is(err, event.ErrFormsUnavailable):
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "forms_unavailable")
	case errors.Is(err, fiber.ErrUnauthorized):
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	case errors.Is(err, teamaudit.ErrUnavailable):
		// A copy's Co-organizer rows could not be opened: no copy was made.
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", auditUnavailableCode)
	case errors.Is(err, event.ErrCoOrganizerPersonDates):
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "co_organizer_person_dates")
	case errors.Is(err, event.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, event.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, event.ErrConflict):
		return problemCode(c, fiber.StatusConflict, "Conflict", eventStatusCode(err))
	case errors.Is(err, event.ErrAttendeeNoteInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "event_attendee_note_invalid")
	case errors.Is(err, event.ErrTicketNoteInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "event_ticket_note_invalid")
	case errors.Is(err, event.ErrLocationInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "event_location_invalid")
	case errors.Is(err, event.ErrExternalRegistrationURLInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "external_registration_url_invalid")
	case errors.Is(err, event.ErrThemeUnknown):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "event_theme_unknown")
	case errors.Is(err, event.ErrTicketAccentColorInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "event_ticket_accent_color_invalid")
	case errors.As(err, &invalid):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Bad Request", invalid.Code, fiber.Map(invalid.Fields))
	case errors.Is(err, event.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "event_invalid")
	default:
		return err
	}
}

// formInUseFields says which form a form_in_use refusal is about and, when
// the caller may see it, the current Event that holds it (ADR 0069,
// addendum of 2026-11-22): the panel names it and offers a new form.
func formInUseFields(inUse *event.FormInUseError) fiber.Map {
	fields := fiber.Map{}
	if inUse.FormID != uuid.Nil {
		fields["formId"] = inUse.FormID
	}
	if h := inUse.Holder; h != nil {
		fields["event"] = fiber.Map{"id": h.ID, "name": h.Name, "status": h.Status}
	}
	return fields
}

func (b eventBody) asEvent() event.Event {
	e := event.Event{
		Name:            b.Name,
		Description:     b.Description,
		Location:        b.Location,
		LocationLat:     b.LocationLat,
		LocationLng:     b.LocationLng,
		LocationAddress: b.LocationAddress,
		OwnerTeam:       b.OwnerTeam,
		FormURL:         b.FormURL,
		Capacity:        b.Capacity,

		ExternalRegistrationURL: b.ExternalRegistrationURL,

		WaitlistEnabled: b.WaitlistEnabled,
		EntryMode:       b.EntryMode,

		AttendanceWelcomeMail:   b.AttendanceWelcomeMail,
		AttendanceRecordedMail:  b.AttendanceRecordedMail,
		AttendanceSummaryMail:   b.AttendanceSummaryMail,
		FormResponsesAutoTicket: b.FormResponsesAutoTicket,
		AttendeeNote:            b.AttendeeNote,
		TicketNote:              b.TicketNote,
		Theme:                   b.Theme,
		TicketAccentColor:       b.TicketAccentColor,
		StartDate:               b.StartDate,
		EndDate:                 b.EndDate,
		Linkedin:                b.Linkedin,
		Status:                  event.Status(b.Status),
		Ranked:                  b.Ranked,
		PrizeInfo:               b.PrizeInfo,
		CoverImageID:            b.CoverImageID,
		AttendanceRule:          b.AttendanceRule,
		AttendanceRatio:         b.AttendanceRatio,

		AttendanceMinCount:     b.AttendanceMinCount,
		AttendanceAutoFinalize: b.AttendanceAutoFinalize != nil && *b.AttendanceAutoFinalize,

		RegistrationClosed:   b.RegistrationClosed,
		RegistrationClosesAt: b.RegistrationClosesAt,

		FeedbackMode:      event.FeedbackMode(b.FeedbackMode),
		FeedbackFormURL:   strings.TrimSpace(b.FeedbackFormURL),
		FeedbackFormAlias: strings.TrimSpace(b.FeedbackFormAlias),
		FeedbackAutoSend:  b.FeedbackAutoSend == nil || *b.FeedbackAutoSend,
	}
	if b.FormAlias != nil {
		e.FormAlias = *b.FormAlias
	}
	if b.ExtraFormURLs != nil {
		e.ExtraFormURLs = *b.ExtraFormURLs
	}
	if b.ID != nil {
		e.ID = *b.ID
	}
	if b.DoorStaffIDs != nil {
		e.DoorStaffIDs = *b.DoorStaffIDs
	}
	return e
}

// draftsQuery reads ?drafts=: include adds the drafts the caller may see
// (ADR 0066); none or exclude leaves them out.
func draftsQuery(c fiber.Ctx) (bool, error) {
	switch c.Query("drafts") {
	case "", "exclude":
		return false, nil
	case "include":
		return true, nil
	default:
		return false, event.ErrInvalid
	}
}

// eventListFilterInvalid refuses a list whose ?team= or ?managed= cannot
// be read or meets a filter it does not go with (docs/co-organizers.md).
const eventListFilterInvalid = "event_list_filter_invalid"

// teamFilters reads ?team= (an Event whose Owner team or shown
// Co-organizer team it is) and ?managed= (true: the Events the caller may
// edit). Neither goes with the archive (?lifecycle= other than current),
// and ?team= not with ?ownerTeam=.
func teamFilters(c fiber.Ctx, owner string, visibility lifecycle.Visibility) (team string, managed bool, err error) {
	team = strings.TrimSpace(c.Query("team"))
	switch c.Query("managed") {
	case "", "false":
	case "true":
		managed = true
	default:
		return "", false, event.ErrInvalid
	}
	if (team != "" || managed) && visibility != lifecycle.CurrentOnly {
		return "", false, event.ErrInvalid
	}
	if team != "" && strings.TrimSpace(owner) != "" {
		return "", false, event.ErrInvalid
	}
	return team, managed, nil
}

// withoutCurrentDrafts leaves out the drafts that are not archived:
// lifecycle=all is the current list and the archive together, and the
// current list carries a draft only with ?drafts=include (ADR 0066). An
// archived draft stays: the archive (lifecycle=inactive) is where a deleted
// draft is restored from.
func withoutCurrentDrafts(events []event.Event) []event.Event {
	out := make([]event.Event, 0, len(events))
	for _, e := range events {
		if e.Status == event.StatusDraft && e.ArchivedAt == nil {
			continue
		}
		out = append(out, e)
	}
	return out
}

// List is GET /v1/events: the panel's and the apps' lists, and the sites'
// ended Events (?period=past).
//
//	@Summary		Etkinlikleri listele
//	@Description	Etkinlik listesi. Token'sız istek yalnız etkin (yayımlanmış, bitmemiş) etkinlikleri alır; girişli kişi bütün güncel etkinlikleri alır (active=true ile yalnız etkinleri), drafts=include ile görebildiği taslakları da. ownerTeam Owner team'e göre süzer. team bir ekibin etkinlikleri: Owner team'i ya da görünür Ortak düzenleyici ekibi olduğu; ownerTeam ile birlikte gönderilmez. managed=true kişinin düzenleyebildiği etkinlikler (giriş gerekir). lifecycle=inactive ya da all arşivi de verir (giriş gerekir): yalnız kişinin silip geri alabildiği etkinlikler; ownerTeam verilirse o ekipte silme yetkisi gerekir. team ve managed arşivle gönderilmez. period=past sitelerin herkese açık okuması: bitmiş etkinlikler, en yenisi önce, {items, next} sayfası; yalnız team, season, before ve limit ile gönderilir, herkese aynı yanıtı verir. İstemci adresi başına dakikada 120 istek bütçesi, ETag ve Cache-Control (public, max-age=300) yalnız period=past'ta. Yanıt kişiye göre süzülür: bilet sayılarını, kapı görevlilerini, Ortak düzenleyici listesini ve katılımcı notunu yalnız düzenleyebilen görür; viewer kişinin etkinlikte yapabildiklerini söyler.
//	@ID				listEvents
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Security
//	@Produce		json
//	@Param			lifecycle		query		string	false	"current: güncel; inactive: arşiv; all: ikisi (giriş gerekir)"	Enums(current,inactive,all)	default(current)
//	@Param			drafts			query		string	false	"include: görülebilen taslaklar da"								Enums(include,exclude)		default(exclude)
//	@Param			ownerTeam		query		string	false	"Owner team kodu"
//	@Param			active			query		bool	false	"true: yalnız etkin etkinlikler (girişli kişi için)"
//	@Param			team			query		string	false	"Ekip kodu: Owner team'i ya da görünür Ortak düzenleyici ekibi olduğu etkinlikler"
//	@Param			managed			query		bool	false	"true: kişinin düzenleyebildiği etkinlikler (giriş gerekir)"
//	@Param			period			query		string	false	"past: bitmiş etkinliklerin herkese açık sayfası"	Enums(past)
//	@Param			season			query		string	false	"period=past: yıl kimliği"						format(uuid)
//	@Param			before			query		string	false	"period=past: önceki sayfanın next değeri"
//	@Param			limit			query		int		false	"period=past: sayfa boyu; 50'den büyüğü 50 sayılır"	minimum(1)	default(20)
//	@Param			If-None-Match	header		string	false	"period=past: önceki yanıtın ETag'i"
//	@Success		200				{array}		event.Event		"Etkinlikler; period=past ise bitmiş etkinliklerin sayfası"
//	@Success		200				{object}	pastEventsPage	"Etkinlikler; period=past ise bitmiş etkinliklerin sayfası"
//	@Header			200				{string}	ETag			"period=past: yanıtın sürümü"
//	@Success		304				"period=past: If-None-Match'teki sürüm değişmedi"
//	@Failure		400				{object}	openapi.Problem	"lifecycle ya da drafts geçersiz; team, managed, period, season, before ya da limit geçersiz ya da birbiriyle gönderilemez (event_list_filter_invalid)"
//	@Failure		401				{object}	openapi.Problem	"Gönderilen token geçersiz; managed=true ya da arşiv token'sız istendi"
//	@Failure		403				{object}	openapi.Problem	"Arşivde ownerTeam'in etkinliklerini silme yetkisi yok"
//	@Failure		429	{object}	openapi.Problem	"period=past: istemci adresi başına dakikada 120 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Router			/events [get]
func (h *EventHandler) List(c fiber.Ctx) error {
	visibility, err := lifecycleVisibility(c)
	if err != nil {
		return badQuery(c, "lifecycle")
	}
	drafts, err := draftsQuery(c)
	if err != nil {
		return badQuery(c, "drafts")
	}
	owner := c.Query("ownerTeam")
	activeOnly := c.Query("active") == "true"
	team, managed, err := teamFilters(c, owner, visibility)
	if err != nil {
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", eventListFilterInvalid)
	}
	switch c.Query("period") {
	case "":
	case "past":
		// The ended Events (docs/public-events.md): the panel's filters do
		// not go with it.
		if visibility != lifecycle.CurrentOnly || drafts || managed || activeOnly || owner != "" {
			return problemCode(c, fiber.StatusBadRequest, "Bad Request", eventListFilterInvalid)
		}
		return h.listPast(c, team)
	default:
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", eventListFilterInvalid)
	}
	p, callerErr := caller(c)
	if managed {
		if callerErr != nil {
			return eventError(c, callerErr)
		}
		events, err := h.svc.ListManaged(c.Context(), p, owner, team, activeOnly)
		if err != nil {
			return eventError(c, err)
		}
		return c.JSON(h.svc.ProjectAllFor(&p, events))
	}
	if team != "" {
		if callerErr != nil {
			events, err := h.svc.ListTeam(c.Context(), nil, team, true, false)
			if err != nil {
				return eventError(c, err)
			}
			return c.JSON(h.svc.ProjectAllFor(nil, events))
		}
		events, err := h.svc.ListTeam(c.Context(), &p, team, activeOnly, drafts)
		if err != nil {
			return eventError(c, err)
		}
		return c.JSON(h.svc.ProjectAllFor(&p, events))
	}
	if visibility != lifecycle.CurrentOnly {
		if callerErr != nil {
			return eventError(c, callerErr)
		}
		events, err := h.svc.ListLifecycle(c.Context(), p, owner, visibility)
		if err != nil {
			return eventError(c, err)
		}
		if visibility == lifecycle.All && !drafts {
			events = withoutCurrentDrafts(events)
		}
		return c.JSON(h.svc.ProjectAllFor(&p, events))
	}
	if callerErr != nil {
		events, err := h.svc.List(c.Context(), nil, owner, true, false)
		if err != nil {
			return eventError(c, err)
		}
		return c.JSON(h.svc.ProjectAllFor(nil, events))
	}
	events, err := h.svc.List(c.Context(), &p, owner, activeOnly, drafts)
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(h.svc.ProjectAllFor(&p, events))
}

// Restore brings back an archived Event: POST /v1/events/{id}/restore.
//
//	@Summary		Silinmiş etkinliği geri al
//	@Description	Arşivlenmiş (silinmiş) etkinliği geri getirir; arşivde değilse olduğu gibi döner. Formlarından biri arşivdeyken başka bir yere bağlandıysa etkinlik arşivde kalır: 409 form_in_use (formId, görebilene etkinliği). Yetki: event:manage (ya da ADMIN, YK grubu) ya da Owner team'in Lideri (üstündeki ekibin Lideri de); Ortak düzenleyiciler ve ekip üyeleri geri alamaz. Arşivlenmiş taslağı bunlar, yayımlanmış ya da iptal edilmiş etkinliği yalnız event:manage geri alır (409 event_not_draft). Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				restoreEvent
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği silme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok; kişinin göremediği taslak etkinlik de 404"
//	@Failure		409	{object}	openapi.Problem	"Yayımlanmış ya da iptal edilmiş etkinliği yalnız event:manage geri alır (event_not_draft); formu başka yerde kullanılıyor (form_in_use: formId, görebilene event)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/events/{id}/restore [post]
func (h *EventHandler) Restore(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	restored, err := h.svc.Restore(c.Context(), p, id)
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(h.svc.ProjectFor(&p, restored))
}

// Places is GET /v1/events/places: the places Events were held at, for the
// panel's place field (docs/event-location.md). ownerTeam picks a team's;
// none is the club's, for event:manage. limit is 1–50, 20 by default.
//
//	@Summary		Etkinlik yerlerini listele
//	@Description	Etkinliklerin yapıldığı yerler (ad, adres, harita noktası), panelin yer alanı için; en son kullanılan önce. ownerTeam verilirse o ekibin etkinliklerinin (taslaklar dahil) yerleri: o ekipte etkinlik oluşturabilen okur (event:manage ya da ADMIN, YK grubu; ekibin Lideri; Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) üye). ownerTeam yoksa kulübün bütün yerleri: yalnız event:manage (ya da ADMIN, YK grubu).
//	@ID				listEventPlaces
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Produce		json
//	@Param			ownerTeam	query	string	false	"Owner team kodu"
//	@Param			limit		query	int		false	"Sonuç sayısı, 1–50"	minimum(1)	maximum(50)	default(20)
//	@Success		200			{array}		event.Place
//	@Failure		400			{object}	openapi.Problem	"limit geçersiz"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"ownerTeam'de etkinlik oluşturma yetkisi yok ya da ownerTeam'siz istekte event:manage yok"
//	@Router			/events/places [get]
func (h *EventHandler) Places(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	limit := 0
	if raw := c.Query("limit"); raw != "" {
		if limit, err = strconv.Atoi(raw); err != nil || limit < 1 {
			return badQuery(c, "limit")
		}
	}
	places, err := h.svc.Places(c.Context(), p, strings.TrimSpace(c.Query("ownerTeam")), limit)
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(places)
}

// ListActive is GET /v1/events/active: the published Events that have not
// ended, the same for everyone.
//
//	@Summary		Etkin etkinlikleri listele
//	@Description	Yayımlanmış ve bitmemiş etkinlikler. Token göndermeden de çağrılabilir; yanıt herkese aynıdır (token gönderilse de herkese açık görünüm: bilet sayıları, kapı görevlileri ve notlar yok, viewer yok).
//	@ID				listActiveEvents
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Security
//	@Produce		json
//	@Success		200	{array}		event.Event
//	@Failure		401	{object}	openapi.Problem	"Gönderilen token geçersiz"
//	@Router			/events/active [get]
func (h *EventHandler) ListActive(c fiber.Ctx) error {
	events, err := h.svc.List(c.Context(), nil, "", true, false)
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(h.svc.ProjectAllFor(nil, events))
}

// Get is GET /v1/events/{id}: the Event's detail, its files and videos
// included.
//
//	@Summary		Etkinliği getir
//	@Description	Arşivde olmayan etkinliğin ayrıntısı, dosyaları ve videolarıyla. Token göndermeden de çağrılabilir; taslak yalnız taslağı görebilene (düzenleyebilenler, Privileged okuyucu DK, global:read) döner, başkasına 404. Yanıt kişiye göre süzülür: bilet sayılarını, kapı görevlilerini, Ortak düzenleyici listesini, katılımcı ve bilet notunu ve sunulamayan dosyaları yalnız düzenleyebilen görür; viewer kişinin etkinlikte yapabildiklerini söyler.
//	@ID				getEvent
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Security
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Gönderilen token geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Router			/events/{id} [get]
func (h *EventHandler) Get(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	p := callerOrNil(c)
	ev, err := h.svc.Get(c.Context(), p, id)
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(h.svc.ProjectFor(p, ev))
}

// publishBody is the body of POST /v1/events/{id}/publish, optional.
type publishBody struct {
	// NotifyTicketHolders queues the "your ticket is ready" Notification
	// (event.ticket-created) of the Tickets written while the Event was a
	// draft. A body without it mails nobody: an
	// older client (sky-app) does not start a mail.
	NotifyTicketHolders bool `json:"notifyTicketHolders"`
} //	@name	EventPublishRequest

// Publish publishes a draft: POST /v1/events/{id}/publish (ADR 0066).
//
//	@Summary		Taslağı yayımla
//	@Description	Taslağı yayımlar; yayımlanmış etkinlik olduğu gibi döner. Adı, yeri ya da başlangıç tarihi eksik taslak 400 event_incomplete (missing: eksik alanların adları). İptal edilmiş etkinlik 409 event_cancelled. Gövde isteğe bağlı: notifyTicketHolders true ise taslakken yazılan biletlerin sahiplerine "biletin hazır" bildirimi kuyruğa alınır (yalnız taslak yayımlanınca); gövdesiz istek kimseye e-posta göndermez. Taslağı göremeyen 404 alır. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				publishEvent
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		publishBody	false	"İsteğe bağlı: bilet sahiplerine bildirim"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz; taslakta ad, yer ya da başlangıç tarihi eksik (event_incomplete: missing)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		409	{object}	openapi.Problem	"Etkinlik iptal edilmiş (event_cancelled) ya da yayımlanırken değişti (kodsuz)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/events/{id}/publish [post]
func (h *EventHandler) Publish(c fiber.Ctx) error {
	var body publishBody
	if len(bytes.TrimSpace(requestBody(c))) > 0 {
		if err := c.Bind().Body(&body); err != nil {
			return badBody(c)
		}
	}
	return h.statusChange(c, func(ctx context.Context, p authz.Principal, id uuid.UUID) (event.Event, error) {
		return h.svc.Publish(ctx, p, id, body.NotifyTicketHolders)
	})
}

// Unpublish makes a published Event without Tickets a draft again: POST
// /v1/events/{id}/unpublish.
//
//	@Summary		Etkinliği taslağa çevir
//	@Description	Bileti ve güncel yarışmacısı olmayan yayımlanmış etkinliği yeniden taslak yapar; taslak olduğu gibi döner. Bileti olan 409 event_has_tickets, yarışmacısı olan 409 event_has_competitors, iptal edilmiş 409 event_cancelled. Taslağı göremeyen 404 alır. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				unpublishEvent
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		409	{object}	openapi.Problem	"Bileti var (event_has_tickets), güncel yarışmacısı var (event_has_competitors) ya da iptal edilmiş (event_cancelled)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/events/{id}/unpublish [post]
func (h *EventHandler) Unpublish(c fiber.Ctx) error {
	return h.statusChange(c, h.svc.Unpublish)
}

// cancelBody is the body of POST /v1/events/{id}/cancel, both fields
// optional; no body is none of them.
type cancelBody struct {
	Reason string `json:"reason"`
	// NotifyTicketHolders queues the cancellation mail to the Ticket
	// holders. A body without it
	// mails nobody: an older client does not start a mail.
	NotifyTicketHolders bool `json:"notifyTicketHolders"`
} //	@name	EventCancelRequest

// Cancel cancels a published Event that has not ended: POST
// /v1/events/{id}/cancel (ADR 0066, ticket 04).
//
//	@Summary		Etkinliği iptal et
//	@Description	Bitmemiş yayımlanmış etkinliği iptal eder: iptal edilmiş olarak görünür kalır, yeni başvuru, yoklama ve sertifika almaz; hiçbir şey silinmez (POST /events/{id}/uncancel geri alır). İptal edilmemiş yarışmaları da iptal edilir. İptal edilmiş etkinlik olduğu gibi döner. Taslak 409 event_not_published (taslak silinir, iptal edilmez), bitmiş etkinlik 409 event_ended. Gövde isteğe bağlı: reason en çok 500 karakter, herkese açık gerekçe; notifyTicketHolders true ise bilet sahiplerine iptal e-postası kuyruğa alınır (gövdesiz istek kimseye göndermez). Taslağı göremeyen 404 alır. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				cancelEvent
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		cancelBody	false	"İsteğe bağlı: gerekçe ve bilet sahiplerine bildirim"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz; gerekçe 500 karakterden uzun (cancel_reason_too_long; max)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		409	{object}	openapi.Problem	"Taslak (event_not_published), bitmiş (event_ended) ya da iptal edilirken değişti (kodsuz)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/events/{id}/cancel [post]
func (h *EventHandler) Cancel(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	var body cancelBody
	if len(bytes.TrimSpace(requestBody(c))) > 0 {
		if err := c.Bind().Body(&body); err != nil {
			return badBody(c)
		}
	}
	cancelled, err := h.svc.Cancel(c.Context(), p, id, body.Reason, body.NotifyTicketHolders)
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(h.svc.ProjectFor(&p, cancelled))
}

// uncancelBody is the body of POST /v1/events/{id}/uncancel, optional.
type uncancelBody struct {
	// NotifyTicketHolders queues the mail that the Event is back to whom
	// the cancellation mail reached; without a cancellation
	// mail it does nothing.
	NotifyTicketHolders bool `json:"notifyTicketHolders"`
} //	@name	EventUncancelRequest

// Uncancel undoes a cancellation: POST /v1/events/{id}/uncancel (ticket 15).
//
//	@Summary		İptali geri al
//	@Description	İptali her zaman geri alır: etkinlik (bitmiş olsa da) yeniden yayımlanır ve iptalden önceki gibi çalışır; onunla iptal edilen yarışmalar önceki durumlarına döner. İptalin zamanı ve gerekçesi silinir. Yayımlanmış etkinlik olduğu gibi döner; taslak 409 event_not_cancelled. Gövde isteğe bağlı: notifyTicketHolders true ise iptal e-postası gitmişse aynı kişilere etkinliğin geri geldiği e-postası kuyruğa alınır. Taslağı göremeyen 404 alır. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				uncancelEvent
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		uncancelBody	false	"İsteğe bağlı: bilet sahiplerine bildirim"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		409	{object}	openapi.Problem	"Taslak (event_not_cancelled) ya da geri alınırken değişti (kodsuz)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/events/{id}/uncancel [post]
func (h *EventHandler) Uncancel(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	var body uncancelBody
	if len(bytes.TrimSpace(requestBody(c))) > 0 {
		if err := c.Bind().Body(&body); err != nil {
			return badBody(c)
		}
	}
	uncancelled, err := h.svc.Uncancel(c.Context(), p, id, body.NotifyTicketHolders)
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(h.svc.ProjectFor(&p, uncancelled))
}

// copyBody is the body of POST /v1/events/{id}/copy (ticket 06).
type copyBody struct {
	// ID is the copy's id, which the client makes: a retried request
	// answers the copy it made.
	ID                  *uuid.UUID `json:"id"`
	Name                string     `json:"name"`
	StartDate           *time.Time `json:"startDate"`
	IncludeDoorStaff    bool       `json:"includeDoorStaff"`
	IncludeCompetitions bool       `json:"includeCompetitions"`
	// IncludeExternalRegistration and IncludeAttendeeNote copy the
	// source's external registration link and attendee note; none copies
	// neither.
	IncludeExternalRegistration bool `json:"includeExternalRegistration"`
	IncludeAttendeeNote         bool `json:"includeAttendeeNote"`
	// OwnerTeam is the copy's Owner team; none is the
	// source's.
	OwnerTeam string `json:"ownerTeam"`
	// IncludeCoOrganizerPeople copies the source's Co-organizer people
	// (docs/co-organizers.md); its Co-organizer teams always come along.
	IncludeCoOrganizerPeople bool `json:"includeCoOrganizerPeople"`
	// IncludeCertificateTemplate false leaves the certificate template
	// out (its Event template and binding); none copies it.
	IncludeCertificateTemplate *bool `json:"includeCertificateTemplate"`
} //	@name	EventCopyRequest

// Copy copies an Event's structure into a new draft: POST
// /v1/events/{id}/copy (ADR 0066, ticket 06). 201 with the copy and the
// parts left out; 200 when the same id from the same source made it
// already.
//
//	@Summary		Etkinliği kopyala
//	@Description	Etkinliğin yapısını yeni bir taslağa kopyalar: günler, oturumlar ve tarihler yeni başlangıca kaydırılarak; istenirse kapı görevlileri, yarışmalar, dış kayıt bağlantısı, katılımcı notu, Ortak düzenleyici kişiler ve sertifika şablonu (includeCertificateTemplate false değilse). Ortak düzenleyici ekipler hep gelir. Kişiler ve geçmiş (bilet, yoklama, sertifika, yarışmacı, e-posta listesi), galeri, dosyalar, videolar ve formlar kopyalanmaz. Kopyalayanın yazamadığı ya da bir kuralın reddettiği parça yazılmaz ve skipped'da adı geçer. id kopyanın kimliğidir, istemci üretir; aynı id ile aynı kaynaktan aynı ekibe tekrar istek ilk kopyayı 200 ile döner, yeni kopya 201. id'yi başka bir etkinlik kullanıyorsa 409. id, name ve startDate zorunlu; ownerTeam boşsa kaynağınki. Yetki: kaynağı görebilen ve Owner team'de etkinlik oluşturabilen (event:manage ya da ADMIN, YK grubu; ekibin Lideri; Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) üye); başka Owner team'e kopyalamak için kaynağın ekibinde düzenleme ve hedef ekipte oluşturma yetkisi. Oluşturma yetkisi olmayan Ortak düzenleyici yalnız kaynağın Owner team'ine, kopyayı yönetmeye devam edecekse kopyalar. Kopyanın Ortak düzenleyicileri Ekip denetim kaydına yazılır.
//	@ID				copyEvent
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		copyBody	true	"Kopyanın kimliği, adı, başlangıcı ve alınacak parçalar"
//	@Success		200	{object}	event.Copied	"Aynı id ile yapılmış kopya"
//	@Success		201	{object}	event.Copied	"Kopya oluşturuldu"
//	@Failure		400	{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz; id, name ya da startDate eksik (copy_fields_required); başka ekibe kopyada ownerTeam ekip değil (event_owner_team_invalid: reason)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kaynak ya da hedef ekipte yetki yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		409	{object}	openapi.Problem	"id başka bir etkinliğin ya da bu kaynağın başka ekipteki kopyasının (kodsuz)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Ekip denetim kaydı yazılamadı, kopya yapılmadı (audit_unavailable) ya da sahip ekip denetlenemedi, Keycloak grupları okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/events/{id}/copy [post]
func (h *EventHandler) Copy(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	var body copyBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	if body.ID == nil {
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "copy_fields_required")
	}
	// The Co-organizers a copy carries are recorded (docs/co-organizers.md).
	copied, fresh, err := h.svc.Copy(auditContext(c, p), p, id, event.CopyInput{
		ID:                          *body.ID,
		Name:                        body.Name,
		StartDate:                   body.StartDate,
		IncludeDoorStaff:            body.IncludeDoorStaff,
		IncludeCompetitions:         body.IncludeCompetitions,
		OwnerTeam:                   body.OwnerTeam,
		SkipCertificateTemplate:     body.IncludeCertificateTemplate != nil && !*body.IncludeCertificateTemplate,
		IncludeExternalRegistration: body.IncludeExternalRegistration,
		IncludeAttendeeNote:         body.IncludeAttendeeNote,
		IncludeCoOrganizerPeople:    body.IncludeCoOrganizerPeople,
	})
	if err != nil {
		return eventError(c, err)
	}
	copied.Event = h.svc.ProjectFor(&p, copied.Event)
	status := fiber.StatusOK
	if fresh {
		status = fiber.StatusCreated
	}
	return c.Status(status).JSON(copied)
}

func (h *EventHandler) statusChange(c fiber.Ctx, change func(ctx context.Context, p authz.Principal, id uuid.UUID) (event.Event, error)) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	changed, err := change(c.Context(), p, id)
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(h.svc.ProjectFor(&p, changed))
}

// Create is POST /v1/events.
//
//	@Summary		Etkinlik oluştur
//	@Description	Yeni etkinlik. name ve location zorunlu; status draft ya da published (gönderilmezse published). Gönderilmezse waitlistEnabled, attendanceWelcomeMail, attendanceRecordedMail, attendanceSummaryMail, formResponsesAutoTicket ve feedbackAutoSend açık, attendanceAutoFinalize kapalı. ownerTeam bir ekibin kodudur (GET /owner-teams listesindekiler); boş ya da yönetim kökünün adı (YK, DK, ADMIN) kulübün kendi etkinliğidir; lider grubu, yönetim kökünün altındaki grup (ör. BASKAN) ya da bilinmeyen kod 400 event_owner_team_invalid. Ortak düzenleyiciler burada yazılmaz (PUT /events/{id}/organizers). Kapı görevlilerini yalnız atayabilen (event:manage ya da Owner team'in Lideri) yazar; başkasınınki yok sayılır. Hiç giriş yapmamış görevlinin core kaydı kulüp dizininden açılır. Formun Forms'ta ekibinde olmayan 403 forms_access_denied; form başka bir etkinlikte ya da oturumda kullanılıyorsa 409 form_in_use (formId, görebilene etkinliği). Yetki: Owner team'de etkinlik oluşturabilen: event:manage (ya da ADMIN, YK grubu), ekibin Lideri ya da Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) üye. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				createEvent
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		eventBody	true	"Etkinlik"
//	@Success		201	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Gövde geçersiz (invalid_body); ad ya da yer eksik (field_required; field), status (event_status_invalid), sertifika kuralı (certificate_rule_invalid; reason), feedbackMode (feedback_mode_invalid) ya da entryMode (entry_mode_invalid) geçersiz; bitiş başlangıçtan önce (event_dates_invalid); yer noktası ya da adresi (event_location_invalid), dış kayıt bağlantısı (external_registration_url_invalid), katılımcı notu (event_attendee_note_invalid), bilet notu (event_ticket_note_invalid), tema (event_theme_unknown) ya da bilet rengi (event_ticket_accent_color_invalid) geçersiz; ownerTeam ekip değil (event_owner_team_invalid, reason: privileged_team yönetim kökünün altındaki grup, ör. BASKAN; unknown_team ekip olmayan ya da bulunamayan grup, ör. LIDERLER; invalid_code yol); yeni kapı görevlisinin etkin hesabı yok (door_staff_invalid: userId, reason inactive_person)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Owner team'de oluşturma yetkisi yok; formun Forms'taki ekibinde değil (forms_access_denied); kapak görseli başka Owner team'in etkinliğinde kullanılıyor (media_team_mismatch)"
//	@Failure		409	{object}	openapi.Problem	"Form başka bir etkinlikte ya da oturumda kullanılıyor (form_in_use: formId, görebilene event)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 1 MiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Media bu rol için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Failure		503	{object}	openapi.Problem	"Forms okunamadı (forms_unavailable) ya da yeni sahip ekip ya da kapı görevlisi denetlenemedi, Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/events [post]
func (h *EventHandler) Create(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	var body eventBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	created, err := h.svc.Create(c.Context(), p, body.asEvent())
	if err != nil {
		return eventError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(h.svc.ProjectFor(&p, created))
}

// Update is PUT /v1/events/{id} (and PATCH under its other name, Patch).
//
//	@Summary		Etkinliği güncelle
//	@Description	Yalnız gövdede gönderilen alanları yazar, gönderilmeyen saklı değerini korur; null (metinde "" de) boş olabilen alanı temizler. name, location ve ownerTeam boşaltılamaz; ranked, registrationClosed, feedbackMode, feedbackAutoSend, attendanceAutoFinalize, waitlistEnabled, attendanceWelcomeMail, attendanceRecordedMail, attendanceSummaryMail, formResponsesAutoTicket ve notifyTicketHolders null olamaz. id, status ve active okunmaz: durum yalnız kendi uçlarıyla değişir. cancelReason yalnız iptal edilmiş etkinlikte yazılır. notifyTicketHolders false ise yayımlanmış etkinliğin başlangıç, bitiş ya da yer değişikliği bilet sahiplerine bildirilmez; gönderilmezse bildirilir. Owner team'i değiştirmek için iki ekipte de düzenleme yetkisi gerekir; etkinliğin görselleri, dosyaları ve videoları yeni ekibin kitaplığına uymalı. Kapı görevlilerini yalnız atayabilen (event:manage ya da Owner team'in Lideri) değiştirir; başkasınınki yok sayılır. Eklenen ve hiç giriş yapmamış görevlinin core kaydı kulüp dizininden açılır. Ortak düzenleyici kişi haklarının bitişini ileri alamaz (co_organizer_person_dates). Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz. PATCH /events/{id} ile aynı.
//	@ID				updateEvent
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		eventPatchRequest	true	"Değişecek alanlar"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz; boşaltılamaz alan boş (field_required; field) ya da null olamaz alan null (field_not_nullable; field); sertifika kuralı (certificate_rule_invalid; reason), feedbackMode (feedback_mode_invalid), entryMode (entry_mode_invalid) ya da iptal gerekçesi (cancel_reason_too_long; max) geçersiz; bitiş başlangıçtan önce (event_dates_invalid); yer noktası ya da adresi (event_location_invalid), dış kayıt bağlantısı (external_registration_url_invalid), katılımcı notu (event_attendee_note_invalid), bilet notu (event_ticket_note_invalid), tema (event_theme_unknown) ya da bilet rengi (event_ticket_accent_color_invalid) geçersiz; ownerTeam ekip değil (event_owner_team_invalid, reason: privileged_team yönetim kökünün altındaki grup, ör. BASKAN; unknown_team ekip olmayan ya da bulunamayan grup, ör. LIDERLER; invalid_code yol); yeni kapı görevlisinin etkin hesabı yok (door_staff_invalid: userId, reason inactive_person)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği ya da yeni Owner team'i düzenleme yetkisi yok; Ortak düzenleyici kişi haklarının bitişini ileri alıyor (co_organizer_person_dates); formun Forms'taki ekibinde değil (forms_access_denied); görsel başka Owner team'in etkinliğinde kullanılıyor (media_team_mismatch)"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok; kişinin göremediği taslak etkinlik de 404"
//	@Failure		409	{object}	openapi.Problem	"Form başka bir etkinlikte ya da oturumda kullanılıyor (form_in_use: formId, görebilene event); etkinlik bu sırada başkasınca art arda değiştirildi, hiçbir şey yazılmadı (event_changed): yeniden okuyup gönderin"
//	@Failure		413	{object}	openapi.Problem	"Gövde 1 MiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Media bu rol için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Failure		503	{object}	openapi.Problem	"Forms okunamadı (forms_unavailable) ya da yeni sahip ekip ya da kapı görevlisi denetlenemedi, Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/events/{id} [put]
func (h *EventHandler) Update(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	// PUT and PATCH alike write only the fields the body sends (ticket 13).
	var body event.Patch
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	updated, err := h.svc.Patch(c.Context(), p, id, body)
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(h.svc.ProjectFor(&p, updated))
}

// Patch is PATCH /v1/events/{id}: Update under its other name.
//
//	@Summary		Etkinliği güncelle (PATCH)
//	@Description	Yalnız gövdede gönderilen alanları yazar, gönderilmeyen saklı değerini korur; null (metinde "" de) boş olabilen alanı temizler. name, location ve ownerTeam boşaltılamaz; ranked, registrationClosed, feedbackMode, feedbackAutoSend, attendanceAutoFinalize, waitlistEnabled, attendanceWelcomeMail, attendanceRecordedMail, attendanceSummaryMail, formResponsesAutoTicket ve notifyTicketHolders null olamaz. id, status ve active okunmaz: durum yalnız kendi uçlarıyla değişir. cancelReason yalnız iptal edilmiş etkinlikte yazılır. notifyTicketHolders false ise yayımlanmış etkinliğin başlangıç, bitiş ya da yer değişikliği bilet sahiplerine bildirilmez; gönderilmezse bildirilir. Owner team'i değiştirmek için iki ekipte de düzenleme yetkisi gerekir; etkinliğin görselleri, dosyaları ve videoları yeni ekibin kitaplığına uymalı. Kapı görevlilerini yalnız atayabilen (event:manage ya da Owner team'in Lideri) değiştirir; başkasınınki yok sayılır. Eklenen ve hiç giriş yapmamış görevlinin core kaydı kulüp dizininden açılır. Ortak düzenleyici kişi haklarının bitişini ileri alamaz (co_organizer_person_dates). Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz. PUT /events/{id} ile aynı.
//	@ID				patchEvent
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		eventPatchRequest	true	"Değişecek alanlar"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz; boşaltılamaz alan boş (field_required; field) ya da null olamaz alan null (field_not_nullable; field); sertifika kuralı (certificate_rule_invalid; reason), feedbackMode (feedback_mode_invalid), entryMode (entry_mode_invalid) ya da iptal gerekçesi (cancel_reason_too_long; max) geçersiz; bitiş başlangıçtan önce (event_dates_invalid); yer noktası ya da adresi (event_location_invalid), dış kayıt bağlantısı (external_registration_url_invalid), katılımcı notu (event_attendee_note_invalid), bilet notu (event_ticket_note_invalid), tema (event_theme_unknown) ya da bilet rengi (event_ticket_accent_color_invalid) geçersiz; ownerTeam ekip değil (event_owner_team_invalid, reason: privileged_team yönetim kökünün altındaki grup, ör. BASKAN; unknown_team ekip olmayan ya da bulunamayan grup, ör. LIDERLER; invalid_code yol); yeni kapı görevlisinin etkin hesabı yok (door_staff_invalid: userId, reason inactive_person)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği ya da yeni Owner team'i düzenleme yetkisi yok; Ortak düzenleyici kişi haklarının bitişini ileri alıyor (co_organizer_person_dates); formun Forms'taki ekibinde değil (forms_access_denied); görsel başka Owner team'in etkinliğinde kullanılıyor (media_team_mismatch)"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok; kişinin göremediği taslak etkinlik de 404"
//	@Failure		409	{object}	openapi.Problem	"Form başka bir etkinlikte ya da oturumda kullanılıyor (form_in_use: formId, görebilene event); etkinlik bu sırada başkasınca art arda değiştirildi, hiçbir şey yazılmadı (event_changed): yeniden okuyup gönderin"
//	@Failure		413	{object}	openapi.Problem	"Gövde 1 MiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Media bu rol için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Failure		503	{object}	openapi.Problem	"Forms okunamadı (forms_unavailable) ya da yeni sahip ekip ya da kapı görevlisi denetlenemedi, Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/events/{id} [patch]
func (h *EventHandler) Patch(c fiber.Ctx) error { return h.Update(c) }

// Delete is DELETE /v1/events/{id}: the Event is archived.
//
//	@Summary		Etkinliği sil
//	@Description	Etkinliği arşivler (POST /events/{id}/restore geri alır); formlarının kısa bağlantıları serbest kalır. Yalnız taslak silinir; yayımlanmış ya da iptal edilmiş etkinliği yalnız event:manage (ya da ADMIN, YK grubu) arşivler, başkasına 409 event_not_draft. Arşivdeki etkinliği yeniden silmek 204. Yetki: event:manage (ya da ADMIN, YK grubu) ya da Owner team'in Lideri (üstündeki ekibin Lideri de); Ortak düzenleyiciler ve ekip üyeleri silemez. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				deleteEvent
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		204	"Arşivlendi"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği silme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok; kişinin göremediği taslak etkinlik de 404"
//	@Failure		409	{object}	openapi.Problem	"Taslak değil, yalnız event:manage arşivler (event_not_draft)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/events/{id} [delete]
func (h *EventHandler) Delete(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	if err := h.svc.Delete(c.Context(), p, id); err != nil {
		return eventError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// AddImages adds Media to the Event's gallery: POST /v1/events/{id}/images.
//
//	@Summary		Galeriye görsel ekle
//	@Description	Gövdedeki Media kimliklerini (JSON dizi) galeriye ekler; galeride olan ve boş kimlik atlanır. Görseller etkinlik görseli amacıyla yüklenmiş olmalı; başka Owner team'in etkinliğinde kullanılan Media eklenemez. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				addEventImages
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		[]string	true	"Media kimlikleri"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok; Media başka Owner team'in etkinliğinde kullanılıyor (media_team_mismatch)"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok; kişinin göremediği taslak etkinlik de 404"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Media bu rol için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Router			/events/{id}/images [post]
func (h *EventHandler) AddImages(c fiber.Ctx) error {
	return h.eventMediaChange(c, func(p authz.Principal, id uuid.UUID, ids []uuid.UUID) (event.Event, error) {
		return h.svc.AddImages(c.Context(), p, id, ids)
	})
}

// RemoveImages removes Media from the Event's gallery: DELETE
// /v1/events/{id}/images.
//
//	@Summary		Galeriden görsel çıkar
//	@Description	Gövdedeki Media kimliklerini (JSON dizi) galeriden çıkarır; galeride olmayan bir kimlik 404. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				removeEventImages
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		[]string	true	"Media kimlikleri"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da Media galeride değil; kişinin göremediği taslak etkinlik de 404"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Router			/events/{id}/images [delete]
func (h *EventHandler) RemoveImages(c fiber.Ctx) error {
	return h.eventMediaChange(c, func(p authz.Principal, id uuid.UUID, ids []uuid.UUID) (event.Event, error) {
		return h.svc.RemoveImages(c.Context(), p, id, ids)
	})
}

// eventMediaChange changes the Media an Event links (its gallery, files or
// videos) with the Media ids of the body, a JSON array, and answers the
// Event.
func (h *EventHandler) eventMediaChange(c fiber.Ctx, change func(p authz.Principal, id uuid.UUID, ids []uuid.UUID) (event.Event, error)) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	var ids []uuid.UUID
	if err := c.Bind().Body(&ids); err != nil {
		return badBody(c)
	}
	updated, err := change(p, id, ids)
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(h.svc.ProjectFor(&p, updated))
}

// AddFiles appends Media to the Event's list: POST /v1/events/{id}/files
// (club files) or /videos, with the Media ids in the order to add them.
func (h *EventHandler) AddFiles(list event.MediaList) fiber.Handler {
	return func(c fiber.Ctx) error {
		return h.eventMediaChange(c, func(p authz.Principal, id uuid.UUID, ids []uuid.UUID) (event.Event, error) {
			return h.svc.AddFiles(c.Context(), p, id, list, ids)
		})
	}
}

// RemoveFiles removes Media from the Event's list: DELETE
// /v1/events/{id}/files or /videos, with the Media ids.
func (h *EventHandler) RemoveFiles(list event.MediaList) fiber.Handler {
	return func(c fiber.Ctx) error {
		return h.eventMediaChange(c, func(p authz.Principal, id uuid.UUID, ids []uuid.UUID) (event.Event, error) {
			return h.svc.RemoveFiles(c.Context(), p, id, list, ids)
		})
	}
}

// OrderFiles orders the Event's list: PUT /v1/events/{id}/files/order or
// /videos/order, with every item's Media id in the new order.
func (h *EventHandler) OrderFiles(list event.MediaList) fiber.Handler {
	return func(c fiber.Ctx) error {
		return h.eventMediaChange(c, func(p authz.Principal, id uuid.UUID, ids []uuid.UUID) (event.Event, error) {
			return h.svc.OrderFiles(c.Context(), p, id, list, ids)
		})
	}
}

// AddEventFiles is POST /v1/events/{id}/files: AddFiles for the club files.
//
//	@Summary		Etkinliğe dosya ekle
//	@Description	Gövdedeki Media kimliklerini (JSON dizi, eklenecek sırayla) etkinliğin dosyalarının sonuna ekler; listede olan ve boş kimlik atlanır. Media bu liste için yüklenmiş olmalı; başka Owner team'in etkinliğinde kullanılan Media eklenemez; biri bağlanamazsa hiçbiri eklenmez. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				addEventFiles
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		[]string	true	"Media kimlikleri"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok; Media başka Owner team'in etkinliğinde kullanılıyor (media_team_mismatch)"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok; kişinin göremediği taslak etkinlik de 404"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Media bu rol için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Router			/events/{id}/files [post]
func (h *EventHandler) AddEventFiles(c fiber.Ctx) error { return h.AddFiles(event.Files)(c) }

// RemoveEventFiles is DELETE /v1/events/{id}/files: RemoveFiles for the club
// files.
//
//	@Summary		Etkinlikten dosya çıkar
//	@Description	Gövdedeki Media kimliklerini (JSON dizi) etkinliğin dosyalarının arasından çıkarır; listede olmayan bir kimlik 404, hiçbiri çıkarılmaz. Son bağlantısı giden Media ayrılır. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				removeEventFiles
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		[]string	true	"Media kimlikleri"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da Media listede değil; kişinin göremediği taslak etkinlik de 404"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Router			/events/{id}/files [delete]
func (h *EventHandler) RemoveEventFiles(c fiber.Ctx) error { return h.RemoveFiles(event.Files)(c) }

// OrderEventFiles is PUT /v1/events/{id}/files/order: OrderFiles for the club
// files.
//
//	@Summary		Dosya sırasını değiştir
//	@Description	Etkinliğin dosyalarının sırasını gövdedeki sıraya getirir: listenin (sunulabilen) her öğesinin Media kimliği tam bir kez. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				orderEventFiles
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		[]string	true	"Listenin bütün Media kimlikleri, yeni sırayla"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz; bir kimlik iki kez"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok; kişinin göremediği taslak etkinlik de 404"
//	@Failure		409	{object}	openapi.Problem	"Gövde listenin bütün öğelerini tam bir kez saymıyor (kodsuz)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Router			/events/{id}/files/order [put]
func (h *EventHandler) OrderEventFiles(c fiber.Ctx) error { return h.OrderFiles(event.Files)(c) }

// AddEventVideos is POST /v1/events/{id}/videos: AddFiles for the videos.
//
//	@Summary		Etkinliğe video ekle
//	@Description	Gövdedeki Media kimliklerini (JSON dizi, eklenecek sırayla) etkinliğin videolarının sonuna ekler; listede olan ve boş kimlik atlanır. Media bu liste için yüklenmiş olmalı; başka Owner team'in etkinliğinde kullanılan Media eklenemez; biri bağlanamazsa hiçbiri eklenmez. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				addEventVideos
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		[]string	true	"Media kimlikleri"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok; Media başka Owner team'in etkinliğinde kullanılıyor (media_team_mismatch)"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok; kişinin göremediği taslak etkinlik de 404"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Media bu rol için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Router			/events/{id}/videos [post]
func (h *EventHandler) AddEventVideos(c fiber.Ctx) error { return h.AddFiles(event.Videos)(c) }

// RemoveEventVideos is DELETE /v1/events/{id}/videos: RemoveFiles for the
// videos.
//
//	@Summary		Etkinlikten video çıkar
//	@Description	Gövdedeki Media kimliklerini (JSON dizi) etkinliğin videolarının arasından çıkarır; listede olmayan bir kimlik 404, hiçbiri çıkarılmaz. Son bağlantısı giden Media ayrılır. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				removeEventVideos
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		[]string	true	"Media kimlikleri"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da Media listede değil; kişinin göremediği taslak etkinlik de 404"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Router			/events/{id}/videos [delete]
func (h *EventHandler) RemoveEventVideos(c fiber.Ctx) error { return h.RemoveFiles(event.Videos)(c) }

// OrderEventVideos is PUT /v1/events/{id}/videos/order: OrderFiles for the
// videos.
//
//	@Summary		Video sırasını değiştir
//	@Description	Etkinliğin videolarının sırasını gövdedeki sıraya getirir: listenin (sunulabilen) her öğesinin Media kimliği tam bir kez. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				orderEventVideos
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		[]string	true	"Listenin bütün Media kimlikleri, yeni sırayla"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz; bir kimlik iki kez"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok; kişinin göremediği taslak etkinlik de 404"
//	@Failure		409	{object}	openapi.Problem	"Gövde listenin bütün öğelerini tam bir kez saymıyor (kodsuz)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Router			/events/{id}/videos/order [put]
func (h *EventHandler) OrderEventVideos(c fiber.Ctx) error { return h.OrderFiles(event.Videos)(c) }

// posterBody names a video's new poster: an image Media uploaded for an
// Event (event_cover or event_gallery).
type posterBody struct {
	PosterID *uuid.UUID `json:"posterId"`
} //	@name	EventVideoPosterRequest

// SetVideoPoster sets or replaces a video's poster: PUT
// /v1/events/{id}/videos/{mediaId}/poster with {"posterId": "…"}.
//
//	@Summary		Video kapağını ayarla
//	@Description	Etkinliğin videosuna kapak görseli verir ya da kapağını değiştirir: posterId, etkinlik için yüklenmiş bir görsel Media (event_cover ya da event_gallery). Yalnız yeni kapak denetlenir. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				setEventVideoPoster
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			mediaId	path		string	true	"Videonun Media kimliği"	format(uuid)
//	@Param			body	body		posterBody	true	"Kapak görselinin Media kimliği"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz, posterId yok"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok; görsel başka Owner team'in etkinliğinde kullanılıyor (media_team_mismatch)"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da video etkinliğin değil; kişinin göremediği taslak etkinlik de 404"
//	@Failure		409	{object}	openapi.Problem	"Kapak aynı anda başka istekle değişip duruyor (kodsuz)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Media bu rol için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Router			/events/{id}/videos/{mediaId}/poster [put]
func (h *EventHandler) SetVideoPoster(c fiber.Ctx) error {
	return h.videoPosterChange(c, func() (*uuid.UUID, error) {
		var body posterBody
		if err := c.Bind().Body(&body); err != nil {
			return nil, &event.InvalidError{Code: "invalid_body"}
		}
		if body.PosterID == nil {
			return nil, &event.InvalidError{Code: "field_required", Fields: map[string]any{"field": "posterId"}}
		}
		return body.PosterID, nil
	})
}

// ClearVideoPoster clears a video's poster: DELETE
// /v1/events/{id}/videos/{mediaId}/poster.
//
//	@Summary		Video kapağını kaldır
//	@Description	Etkinliğin videosunun kapak görselini kaldırır. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				clearEventVideoPoster
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			mediaId	path		string	true	"Videonun Media kimliği"	format(uuid)
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da video etkinliğin değil; kişinin göremediği taslak etkinlik de 404"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/events/{id}/videos/{mediaId}/poster [delete]
func (h *EventHandler) ClearVideoPoster(c fiber.Ctx) error {
	return h.videoPosterChange(c, func() (*uuid.UUID, error) { return nil, nil })
}

// videoPosterChange gives the video the path names the poster the request
// names (nil clears it), and answers the Event.
func (h *EventHandler) videoPosterChange(c fiber.Ctx, poster func() (*uuid.UUID, error)) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	videoID, err := uuid.Parse(c.Params("mediaId"))
	if err != nil {
		return badID(c, "mediaId")
	}
	posterID, err := poster()
	if err != nil {
		return eventError(c, err)
	}
	updated, err := h.svc.SetVideoPoster(c.Context(), p, id, videoID, posterID)
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(h.svc.ProjectFor(&p, updated))
}

// certificateRuleBody is the body of PUT /v1/events/{id}/certificate-rule
// (docs/certificate-rule.md): each listed Session says both of its marks.
type certificateRuleBody struct {
	Rule     string `json:"rule"`
	MinCount *int   `json:"minCount"`
	// AutoFinalize turns the automatic attendance finalization on or off;
	// left out (or null) keeps it.
	AutoFinalize *bool `json:"autoFinalize"`
	Sessions     []struct {
		ID       uuid.UUID `json:"id"`
		Counted  *bool     `json:"counted"`
		Required *bool     `json:"required"`
	} `json:"sessions"`
} //	@name	EventCertificateRuleRequest

// CertificateRule is GET /v1/events/{id}/certificate-rule.
//
//	@Summary		Sertifika kuralını getir
//	@Description	Etkinliğin sertifika kuralı (none, once, count; eski etkinliklerde ratio), eşiğin saklanan (minCount) ve bugün geçen değeri (effectiveMin, sayılan canlı oturum sayısı countedTotal üzerinden), otomatik yoklama kapanışı ve güncel günlerin oturumları programdaki sırayla (counted, required işaretleriyle). Canlı oturumu olmayan etkinlikte sessionless true: etkinliğin kendisi tek sayılan birimdir. Taslağı göremeyen 404 alır. Yetki: etkinliği düzenleyebilen ya da sertifikalarını ya da sertifika şablonunu okuyabilen (Privileged okuyucu DK, global:read dahil).
//	@ID				getEventCertificateRule
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{object}	event.CertificateRule
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kuralı okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Router			/events/{id}/certificate-rule [get]
func (h *EventHandler) CertificateRule(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	rule, err := h.svc.CertificateRule(c.Context(), p, id)
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(rule)
}

// SetCertificateRule is PUT /v1/events/{id}/certificate-rule.
//
//	@Summary		Sertifika kuralını yaz
//	@Description	Kuralı ve listelenen oturumların işaretlerini tek işlemde yazar (hepsi ya da hiçbiri) ve kuralı GET gibi döner. rule none, once ya da count (ratio seçilemez); minCount yalnız count'ta, en az 1 (oturum sayısından büyüğü oturum sayısı gibi uygulanır; null varsayılan, sayılanların dörtte üçü). autoFinalize gönderilmezse ya da null ise korunur. Listelenen her oturum counted ve required'ı birlikte verir; required olan counted olmalı; oturum iki kez ya da etkinliğin güncel oturumu olmayan oturum 400. Taslağı göremeyen 404 alır. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				setEventCertificateRule
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		certificateRuleBody	true	"Kural ve oturum işaretleri"
//	@Success		200	{object}	event.CertificateRule
//	@Failure		400	{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz; kural ya da eşik (certificate_rule_invalid; reason), oturum işaretleri (certificate_flags_invalid; reason) ya da oturum listesi (session_list_invalid; reason) geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/events/{id}/certificate-rule [put]
func (h *EventHandler) SetCertificateRule(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	var body certificateRuleBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	in := event.CertificateRuleInput{Rule: body.Rule, MinCount: body.MinCount, AutoFinalize: body.AutoFinalize, Sessions: make([]event.SessionCertificateFlags, 0, len(body.Sessions))}
	for _, sess := range body.Sessions {
		if sess.Counted == nil || sess.Required == nil {
			return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Bad Request", "certificate_flags_invalid", fiber.Map{"reason": "missing_flag"})
		}
		in.Sessions = append(in.Sessions, event.SessionCertificateFlags{ID: sess.ID, Counted: *sess.Counted, Required: *sess.Required})
	}
	rule, err := h.svc.SetCertificateRule(c.Context(), p, id, in)
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(rule)
}
