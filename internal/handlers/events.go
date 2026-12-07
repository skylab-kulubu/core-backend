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
	// The place's point and address: locationLat and locationLng together
	// or neither.
	LocationLat     *float64               `json:"locationLat"`
	LocationLng     *float64               `json:"locationLng"`
	LocationAddress string                 `json:"locationAddress"`
	OwnerTeam       string                 `json:"ownerTeam"`
	FormURL         string                 `json:"formUrl"`
	FormAlias       *string                `json:"formAlias"`
	ExtraFormURLs   *[]event.EventFormLink `json:"extraFormUrls"`
	// An outside registration page where people sign up: an https address,
	// left out for none.
	ExternalRegistrationURL string `json:"externalRegistrationUrl"`
	Capacity                int    `json:"capacity"`
	// Whether a full Event takes people onto its waiting list; left out, on.
	WaitlistEnabled *bool `json:"waitlistEnabled"`
	// attendanceWelcomeMail (on the day's first entry) and
	// attendanceRecordedMail (on each session check-in) turn the door's
	// e-mails on or off; left out, each is on.
	AttendanceWelcomeMail  *bool `json:"attendanceWelcomeMail"`
	AttendanceRecordedMail *bool `json:"attendanceRecordedMail"`
	// On, an accepted answer to the Event's form gets its ticket at once;
	// off, the respondent waits in the unticketed list. Left out, on.
	FormResponsesAutoTicket *bool `json:"formResponsesAutoTicket"`
	// The organizer's note for whoever enters; left out, it is kept.
	AttendeeNote *string `json:"attendeeNote"`
	// The announcement the ticket e-mails carry; left out, it is kept.
	TicketNote *string `json:"ticketNote"`
	// A theme key from GET /event-themes (left out, "" or "kurumsal" is
	// Kurumsal); ticketAccentColor is #RRGGBB, left out for none.
	Theme             *string `json:"theme"`
	TicketAccentColor *string `json:"ticketAccentColor"`
	// What a door scan records: per_session or venue; left out, it is
	// chosen automatically.
	EntryMode *event.EntryMode `json:"entryMode"`
	StartDate *time.Time       `json:"startDate"`
	EndDate   *time.Time       `json:"endDate"`
	Linkedin  string           `json:"linkedin"`
	// draft or published, read on create alone; left out, published. An
	// update reads neither status nor active: sending the whole Event back
	// does not change its status.
	Status          string     `json:"status"`
	Ranked          bool       `json:"ranked"`
	PrizeInfo       string     `json:"prizeInfo"`
	CoverImageID    *uuid.UUID `json:"coverImageId"`
	AttendanceRule  string     `json:"attendanceRule"`
	AttendanceRatio *float64   `json:"attendanceRatio"`
	// The count rule's threshold; left out, the default.
	AttendanceMinCount *int `json:"attendanceMinCount"`
	// Whether attendance is finalized automatically; left out, off, and
	// certificates are sent by hand.
	AttendanceAutoFinalize *bool        `json:"attendanceAutoFinalize"`
	DoorStaffIDs           *[]uuid.UUID `json:"doorStaffIds"`
	// Whether registration is closed; left out, it is open.
	RegistrationClosed   bool       `json:"registrationClosed"`
	RegistrationClosesAt *time.Time `json:"registrationClosesAt"`
	// The Event's feedback form: feedbackMode left out is event,
	// feedbackAutoSend left out is true.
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
	switch {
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
	case errors.Is(err, event.ErrInvalid):
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Güncel etkinlikleri döner. Token'sız istek yalnız yayımlanmış ve bitmemiş etkinlikleri alır; token gönderen kişi bütün güncel etkinlikleri, drafts=include ile görebildiği taslakları da alır. Yanıt kişiye göre süzülür: bilet sayılarını, kapı görevlilerini, ortak düzenleyenleri ve katılımcı notunu yalnız etkinliği düzenleyebilen görür; viewer kişinin etkinlikte yapabildiklerini söyler.
//	@Description
//	@Description	lifecycle=inactive ya da all arşivi de verir: yalnız kişinin silip geri alabildiği etkinlikler gelir, ownerTeam verilirse o ekipte silme yetkisi gerekir. team ve managed arşivle, team ownerTeam ile birlikte gönderilmez.
//	@Description
//	@Description	period=past bitmiş etkinliklerin herkese açık sayfasıdır: en yenisi önce, {items, next}; yalnız team, season, before ve limit ile gönderilir ve herkese aynı yanıtı verir. Bu kipte istemci adresi başına dakikada 120 istek sınırı vardır; yanıt ETag ve Cache-Control (public, max-age=300) taşır.
//	@Description
//	@Description	Yetki: gerekmez. managed=true ve arşiv token ister.
//	@ID				listEvents
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Security
//	@Produce		json
//	@Param			lifecycle		query		string	false	"current: güncel; inactive: arşiv; all: ikisi (token gerekir)"	Enums(current,inactive,all)	default(current)
//	@Param			drafts			query		string	false	"include: kişinin görebildiği taslaklar da"								Enums(include,exclude)		default(exclude)
//	@Param			ownerTeam		query		string	false	"Sahip ekip kodu"
//	@Param			active			query		bool	false	"true: yalnız yayımlanmış ve bitmemiş etkinlikler (token gönderen kişi için)"
//	@Param			team			query		string	false	"Ekip kodu: sahip ekibi ya da görünür ortak düzenleyen ekibi bu olan etkinlikler"
//	@Param			managed			query		bool	false	"true: kişinin düzenleyebildiği etkinlikler (token gerekir)"
//	@Param			period			query		string	false	"past: bitmiş etkinliklerin herkese açık sayfası"	Enums(past)
//	@Param			season			query		string	false	"period=past: dönem kimliği"						format(uuid)
//	@Param			before			query		string	false	"period=past: önceki sayfanın next değeri"
//	@Param			limit			query		int		false	"period=past: sayfa boyutu, en az 1; 50'den büyüğü 50 sayılır"	minimum(1)	default(20)
//	@Param			If-None-Match	header		string	false	"period=past: önceki yanıtın ETag'i"
//	@Success		200				{array}		event.Event		"Etkinlikler; period=past ise bitmiş etkinliklerin sayfası"
//	@Success		200				{object}	pastEventsPage	"Etkinlikler; period=past ise bitmiş etkinliklerin sayfası"
//	@Header			200				{string}	ETag			"period=past: yanıtın sürümü"
//	@Success		304				"period=past: If-None-Match'teki sürüm değişmedi"
//	@Failure		400				{object}	openapi.Problem	"lifecycle ya da drafts geçersiz; team, managed, period, season, before ya da limit geçersiz ya da birlikte gönderilemez (event_list_filter_invalid)"
//	@Failure		401				{object}	openapi.Problem	"Gönderilen token geçersiz; managed=true ya da arşiv token'sız istendi"
//	@Failure		403				{object}	openapi.Problem	"Arşivde ownerTeam'in etkinliklerini silme yetkisi yok"
//	@Failure		429	{object}	openapi.Problem	"period=past: istemci adresi başına dakikada 120 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Router			/events [get]
func (h *EventHandler) List(c fiber.Ctx) error {
	visibility, err := lifecycleVisibility(c)
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	drafts, err := draftsQuery(c)
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Arşivlenmiş (silinmiş) etkinliği geri getirir; arşivde değilse olduğu gibi döner. Formlarından biri bu arada başka bir etkinliğe ya da oturuma bağlandıysa etkinlik arşivde kalır.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; taslakta ayrıca sahip ekibin ya da üst ekibinin lideri. Ortak düzenleyenler ve ekip üyeleri geri alamaz.
//	@ID				restoreEvent
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği silme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		409	{object}	openapi.Problem	"Yayımlanmış ya da iptal edilmiş etkinliği yalnız event:manage rolü, ADMIN ya da YK grubu geri alır (event_not_draft); formu başka yerde kullanılıyor (form_in_use: formId; görebilene event)"
//	@Router			/events/{id}/restore [post]
func (h *EventHandler) Restore(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Etkinliklerin yapıldığı yerleri (ad, adres, harita noktası) en son kullanılan önce döner. ownerTeam verilirse o ekibin etkinliklerinin (taslaklar dahil) yerleri, verilmezse kulübün bütün yerleri gelir.
//	@Description
//	@Description	Yetki: ownerTeam ile o ekipte etkinlik oluşturabilen kişi: event:manage rolü, ADMIN ya da YK grubu; ekibin lideri; üyelerinin etkinlik oluşturabildiği ekipte (GECEKODU) üye. ownerTeam olmadan yalnız event:manage rolü, ADMIN ya da YK grubu.
//	@ID				listEventPlaces
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Produce		json
//	@Param			ownerTeam	query	string	false	"Sahip ekip kodu"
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
			return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Yayımlanmış ve bitmemiş etkinlikleri döner. Yanıt herkese aynıdır: token gönderilse de bilet sayıları, kapı görevlileri, notlar ve viewer yer almaz.
//	@Description
//	@Description	Yetki: gerekmez.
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
//	@Description	Arşivde olmayan etkinliği dosyaları ve videolarıyla döner; taslak yalnız onu görebilene döner, başkasına 404. Yanıt kişiye göre süzülür: bilet sayılarını, kapı görevlilerini, ortak düzenleyenleri, katılımcı ve bilet notunu ve sunulamayan dosyaları yalnız etkinliği düzenleyebilen görür; viewer kişinin etkinlikte yapabildiklerini söyler.
//	@Description
//	@Description	Yetki: gerekmez. Taslağı etkinliği düzenleyebilenler ile DK grubu ya da global:read rolü (yalnız okur) görür.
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
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
	// True queues the "your ticket is ready" e-mail to the holders of the
	// tickets written while the Event was a draft. Left out, nobody is
	// e-mailed.
	NotifyTicketHolders bool `json:"notifyTicketHolders"`
} //	@name	EventPublishRequest

// Publish publishes a draft: POST /v1/events/{id}/publish (ADR 0066).
//
//	@Summary		Taslağı yayımla
//	@Description	Taslağı yayımlar; yayımlanmış etkinlik olduğu gibi döner. Taslakta ad, yer ve başlangıç tarihi dolu olmalıdır. Gövde isteğe bağlıdır: notifyTicketHolders true ise taslakken yazılan biletlerin sahiplerine biletin hazır olduğunu bildiren e-posta kuyruğa alınır; gövdesiz istek e-posta göndermez.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi.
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
//	@Router			/events/{id}/publish [post]
func (h *EventHandler) Publish(c fiber.Ctx) error {
	var body publishBody
	if len(bytes.TrimSpace(c.Body())) > 0 {
		if err := c.Bind().Body(&body); err != nil {
			return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Bileti ve güncel yarışmacısı olmayan yayımlanmış etkinliği yeniden taslak yapar; taslak olduğu gibi döner.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi.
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
//	@Router			/events/{id}/unpublish [post]
func (h *EventHandler) Unpublish(c fiber.Ctx) error {
	return h.statusChange(c, h.svc.Unpublish)
}

// cancelBody is the body of POST /v1/events/{id}/cancel, both fields
// optional; no body is none of them.
type cancelBody struct {
	Reason string `json:"reason"`
	// True queues the cancellation e-mail to the ticket holders. Left out,
	// nobody is e-mailed.
	NotifyTicketHolders bool `json:"notifyTicketHolders"`
} //	@name	EventCancelRequest

// Cancel cancels a published Event that has not ended: POST
// /v1/events/{id}/cancel (ADR 0066, ticket 04).
//
//	@Summary		Etkinliği iptal et
//	@Description	Bitmemiş yayımlanmış etkinliği ve iptal edilmemiş yarışmalarını iptal eder; iptal edilmiş etkinlik olduğu gibi döner. Etkinlik görünür kalır ama yeni başvuru, yoklama ve sertifika almaz; hiçbir şey silinmez ve POST /events/{id}/uncancel iptali geri alır. Gövde isteğe bağlıdır: reason en çok 500 karakterlik herkese açık gerekçedir; notifyTicketHolders true ise bilet sahiplerine iptal e-postası kuyruğa alınır, gönderilmezse e-posta gitmez.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi.
//	@ID				cancelEvent
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		cancelBody	false	"İsteğe bağlı: gerekçe ve bilet sahiplerine bildirim"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz; gerekçe 500 karakterden uzun"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		409	{object}	openapi.Problem	"Taslak: iptal edilmez, silinir (event_not_published); bitmiş (event_ended) ya da iptal edilirken değişti (kodsuz)"
//	@Router			/events/{id}/cancel [post]
func (h *EventHandler) Cancel(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	var body cancelBody
	if len(bytes.TrimSpace(c.Body())) > 0 {
		if err := c.Bind().Body(&body); err != nil {
			return problem(c, fiber.StatusBadRequest, "Bad Request")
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
	// True queues an e-mail that the Event is back to whom the
	// cancellation e-mail reached; without a cancellation e-mail it does
	// nothing.
	NotifyTicketHolders bool `json:"notifyTicketHolders"`
} //	@name	EventUncancelRequest

// Uncancel undoes a cancellation: POST /v1/events/{id}/uncancel (ticket 15).
//
//	@Summary		İptali geri al
//	@Description	İptali geri alır: etkinlik, bitmiş olsa da, yeniden yayımlanır ve iptalden önceki gibi çalışır; onunla iptal edilen yarışmalar önceki durumlarına döner. İptalin zamanı ve gerekçesi silinir; yayımlanmış etkinlik olduğu gibi döner. Gövde isteğe bağlıdır: notifyTicketHolders true ise iptal e-postasını almış kişilere etkinliğin geri geldiğini bildiren e-posta kuyruğa alınır.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi.
//	@ID				uncancelEvent
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		uncancelBody	false	"İsteğe bağlı: bilet sahiplerine bildirim"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		409	{object}	openapi.Problem	"Taslak (event_not_cancelled) ya da geri alınırken değişti (kodsuz)"
//	@Router			/events/{id}/uncancel [post]
func (h *EventHandler) Uncancel(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	var body uncancelBody
	if len(bytes.TrimSpace(c.Body())) > 0 {
		if err := c.Bind().Body(&body); err != nil {
			return problem(c, fiber.StatusBadRequest, "Bad Request")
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
	// The copy's id, made by the client: a retried request answers the
	// copy it made.
	ID                  *uuid.UUID `json:"id"`
	Name                string     `json:"name"`
	StartDate           *time.Time `json:"startDate"`
	IncludeDoorStaff    bool       `json:"includeDoorStaff"`
	IncludeCompetitions bool       `json:"includeCompetitions"`
	// includeExternalRegistration and includeAttendeeNote copy the
	// source's external registration link and attendee note; left out,
	// neither is copied.
	IncludeExternalRegistration bool `json:"includeExternalRegistration"`
	IncludeAttendeeNote         bool `json:"includeAttendeeNote"`
	// The copy's owner team; left out, the source's.
	OwnerTeam string `json:"ownerTeam"`
	// Copies the source's co-organizer people; its co-organizer teams
	// always come along.
	IncludeCoOrganizerPeople bool `json:"includeCoOrganizerPeople"`
	// False leaves the certificate template and its binding out; left out,
	// they are copied.
	IncludeCertificateTemplate *bool `json:"includeCertificateTemplate"`
} //	@name	EventCopyRequest

// Copy copies an Event's structure into a new draft: POST
// /v1/events/{id}/copy (ADR 0066, ticket 06). 201 with the copy and the
// parts left out; 200 when the same id from the same source made it
// already.
//
//	@Summary		Etkinliği kopyala
//	@Description	Etkinliğin yapısını yeni bir taslağa kopyalar: günler ve oturumlar tarihleri yeni başlangıca kaydırılarak, ortak düzenleyen ekipler her zaman gelir; kapı görevlileri, yarışmalar, dış kayıt bağlantısı, katılımcı notu ve ortak düzenleyen kişiler istenirse, sertifika şablonu includeCertificateTemplate false değilse kopyalanır. Biletler, yoklamalar, sertifikalar, yarışmacılar, e-posta listesi, galeri, dosyalar, videolar ve formlar kopyalanmaz; kopyalayanın yazamadığı ya da bir kuralın reddettiği parça atlanır ve skipped içinde adı geçer. id, name ve startDate zorunlu, ownerTeam boşsa kaynağınki kullanılır; id'yi istemci üretir ve aynı id ile aynı kaynaktan aynı ekibe gelen tekrar istek ilk kopyayı 200 ile döner.
//	@Description
//	@Description	Yetki: kaynağı görebilen ve sahip ekipte etkinlik oluşturabilen kişi: event:manage rolü, ADMIN ya da YK grubu; ekibin lideri; üyelerinin etkinlik oluşturabildiği ekipte (GECEKODU) üye. Başka bir sahip ekibe kopyalamak için kaynağın ekibinde düzenleme, hedef ekipte oluşturma yetkisi gerekir. Oluşturma yetkisi olmayan ortak düzenleyen, yalnız kaynağın sahip ekibine ve kopyayı yönetmeye devam edecekse kopyalayabilir.
//	@ID				copyEvent
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		copyBody	true	"Kopyanın kimliği, adı, başlangıcı ve alınacak parçalar"
//	@Success		200	{object}	event.Copied	"Aynı id ile yapılmış kopya"
//	@Success		201	{object}	event.Copied	"Kopya oluşturuldu"
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz; id, name ya da startDate eksik"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kaynak ya da hedef ekipte yetki yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		409	{object}	openapi.Problem	"id başka bir etkinliğin ya da bu kaynağın başka ekipteki kopyasının (kodsuz)"
//	@Failure		503	{object}	openapi.Problem	"Ekip denetim kaydı yazılamadı, kopya yapılmadı (audit_unavailable)"
//	@Router			/events/{id}/copy [post]
func (h *EventHandler) Copy(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	var body copyBody
	if err := c.Bind().Body(&body); err != nil || body.ID == nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Yeni etkinlik oluşturur. name ve location zorunlu; status draft ya da published olur, gönderilmezse published. Gönderilmezse waitlistEnabled, attendanceWelcomeMail, attendanceRecordedMail, formResponsesAutoTicket ve feedbackAutoSend açık, attendanceAutoFinalize kapalıdır; ortak düzenleyenler burada değil PUT /events/{id}/organizers ile yazılır.
//	@Description
//	@Description	Yetki: sahip ekipte etkinlik oluşturabilen kişi: event:manage rolü, ADMIN ya da YK grubu; ekibin lideri; üyelerinin etkinlik oluşturabildiği ekipte (GECEKODU) üye. Kapı görevlilerini yalnız event:manage rolü ya da sahip ekibin lideri yazar; başkasının gönderdiği yok sayılır. Form bağlayan kişi formun Forms'taki ekibinde olmalıdır.
//	@ID				createEvent
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		eventBody	true	"Etkinlik"
//	@Success		201	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Gövde geçersiz; ad ya da yer eksik, status, sertifika kuralı, feedbackMode ya da entryMode geçersiz; yer noktası ya da adresi (event_location_invalid), dış kayıt bağlantısı (external_registration_url_invalid), katılımcı notu (event_attendee_note_invalid), bilet notu (event_ticket_note_invalid), tema (event_theme_unknown) ya da bilet rengi (event_ticket_accent_color_invalid) geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Sahip ekipte oluşturma yetkisi yok; formun Forms'taki ekibinde değil (forms_access_denied); kapak görseli başka sahip ekibin etkinliğinde kullanılıyor (media_team_mismatch)"
//	@Failure		409	{object}	openapi.Problem	"Form başka bir etkinlikte ya da oturumda kullanılıyor (form_in_use: formId; görebilene event)"
//	@Failure		422	{object}	openapi.Problem	"Medya bu alan için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Failure		503	{object}	openapi.Problem	"Forms okunamadı (forms_unavailable)"
//	@Router			/events [post]
func (h *EventHandler) Create(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	var body eventBody
	if err := c.Bind().Body(&body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Yalnız gövdede gönderilen alanları yazar, gönderilmeyen alan değerini korur; null (metinde "" de) boş olabilen alanı temizler. name, location ve ownerTeam boşaltılamaz; ranked, registrationClosed, feedbackMode, feedbackAutoSend, attendanceAutoFinalize, waitlistEnabled, attendanceWelcomeMail, attendanceRecordedMail, formResponsesAutoTicket ve notifyTicketHolders null olamaz; id, status ve active okunmaz, durum yalnız kendi uçlarıyla değişir. cancelReason yalnız iptal edilmiş etkinlikte yazılır; notifyTicketHolders false değilse yayımlanmış etkinliğin başlangıç, bitiş ya da yer değişikliği bilet sahiplerine bildirilir. PUT ile PATCH aynı işi yapar.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi. Sahip ekibi değiştirmek için iki ekipte de düzenleme yetkisi gerekir ve etkinliğin görselleri, dosyaları ve videoları yeni ekibin kitaplığına uymalıdır. Kapı görevlilerini yalnız event:manage rolü ya da sahip ekibin lideri değiştirir; başkasının gönderdiği yok sayılır. Ortak düzenleyen kişi, tarihleri temizleyerek ya da bitişi ileri alarak kendi haklarını uzatamaz.
//	@ID				updateEvent
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		eventPatchRequest	true	"Değişecek alanlar"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz; boşaltılamaz alan boş ya da null olamaz alan null; sertifika kuralı, feedbackMode, entryMode ya da iptal gerekçesi geçersiz; yer noktası ya da adresi (event_location_invalid), dış kayıt bağlantısı (external_registration_url_invalid), katılımcı notu (event_attendee_note_invalid), bilet notu (event_ticket_note_invalid), tema (event_theme_unknown) ya da bilet rengi (event_ticket_accent_color_invalid) geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği ya da yeni sahip ekibi düzenleme yetkisi yok; ortak düzenleyen kişi kendi haklarını uzatıyor (co_organizer_person_dates); formun Forms'taki ekibinde değil (forms_access_denied); görsel başka sahip ekibin etkinliğinde kullanılıyor (media_team_mismatch)"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		409	{object}	openapi.Problem	"Form başka bir etkinlikte ya da oturumda kullanılıyor (form_in_use: formId; görebilene event)"
//	@Failure		422	{object}	openapi.Problem	"Medya bu alan için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Failure		503	{object}	openapi.Problem	"Forms okunamadı (forms_unavailable)"
//	@Router			/events/{id} [put]
func (h *EventHandler) Update(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	// PUT and PATCH alike write only the fields the body sends (ticket 13).
	var body event.Patch
	if err := c.Bind().Body(&body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Yalnız gövdede gönderilen alanları yazar, gönderilmeyen alan değerini korur; null (metinde "" de) boş olabilen alanı temizler. name, location ve ownerTeam boşaltılamaz; ranked, registrationClosed, feedbackMode, feedbackAutoSend, attendanceAutoFinalize, waitlistEnabled, attendanceWelcomeMail, attendanceRecordedMail, formResponsesAutoTicket ve notifyTicketHolders null olamaz; id, status ve active okunmaz, durum yalnız kendi uçlarıyla değişir. cancelReason yalnız iptal edilmiş etkinlikte yazılır; notifyTicketHolders false değilse yayımlanmış etkinliğin başlangıç, bitiş ya da yer değişikliği bilet sahiplerine bildirilir. PUT ile PATCH aynı işi yapar.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi. Sahip ekibi değiştirmek için iki ekipte de düzenleme yetkisi gerekir ve etkinliğin görselleri, dosyaları ve videoları yeni ekibin kitaplığına uymalıdır. Kapı görevlilerini yalnız event:manage rolü ya da sahip ekibin lideri değiştirir; başkasının gönderdiği yok sayılır. Ortak düzenleyen kişi, tarihleri temizleyerek ya da bitişi ileri alarak kendi haklarını uzatamaz.
//	@ID				patchEvent
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		eventPatchRequest	true	"Değişecek alanlar"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz; boşaltılamaz alan boş ya da null olamaz alan null; sertifika kuralı, feedbackMode, entryMode ya da iptal gerekçesi geçersiz; yer noktası ya da adresi (event_location_invalid), dış kayıt bağlantısı (external_registration_url_invalid), katılımcı notu (event_attendee_note_invalid), bilet notu (event_ticket_note_invalid), tema (event_theme_unknown) ya da bilet rengi (event_ticket_accent_color_invalid) geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği ya da yeni sahip ekibi düzenleme yetkisi yok; ortak düzenleyen kişi kendi haklarını uzatıyor (co_organizer_person_dates); formun Forms'taki ekibinde değil (forms_access_denied); görsel başka sahip ekibin etkinliğinde kullanılıyor (media_team_mismatch)"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		409	{object}	openapi.Problem	"Form başka bir etkinlikte ya da oturumda kullanılıyor (form_in_use: formId; görebilene event)"
//	@Failure		422	{object}	openapi.Problem	"Medya bu alan için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Failure		503	{object}	openapi.Problem	"Forms okunamadı (forms_unavailable)"
//	@Router			/events/{id} [patch]
func (h *EventHandler) Patch(c fiber.Ctx) error { return h.Update(c) }

// Delete is DELETE /v1/events/{id}: the Event is archived.
//
//	@Summary		Etkinliği sil
//	@Description	Etkinliği arşivler; POST /events/{id}/restore geri alır. Formlarının kısa bağlantıları serbest kalır; arşivdeki etkinliği yeniden silmek de 204 döner.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; taslakta ayrıca sahip ekibin ya da üst ekibinin lideri. Ortak düzenleyenler ve ekip üyeleri silemez.
//	@ID				deleteEvent
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		204	"Arşivlendi"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği silme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		409	{object}	openapi.Problem	"Taslak değil; yalnız event:manage rolü, ADMIN ya da YK grubu arşivler (event_not_draft)"
//	@Router			/events/{id} [delete]
func (h *EventHandler) Delete(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	if err := h.svc.Delete(c.Context(), p, id); err != nil {
		return eventError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// AddImages adds Media to the Event's gallery: POST /v1/events/{id}/images.
//
//	@Summary		Galeriye görsel ekle
//	@Description	Gövdedeki medya kimliklerini (JSON dizi) galeriye ekler; galeride olan ve boş kimlik atlanır. Görseller etkinlik görseli olarak yüklenmiş olmalı ve başka sahip ekibin etkinliğinde kullanılmamalıdır.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi.
//	@ID				addEventImages
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		[]string	true	"Medya kimlikleri"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok; medya başka sahip ekibin etkinliğinde kullanılıyor (media_team_mismatch)"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		422	{object}	openapi.Problem	"Medya bu alan için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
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
//	@Description	Gövdedeki medya kimliklerini (JSON dizi) galeriden çıkarır.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi.
//	@ID				removeEventImages
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		[]string	true	"Medya kimlikleri"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok, medya galeride değil ya da görülemeyen taslak"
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
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	var ids []uuid.UUID
	if err := c.Bind().Body(&ids); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Gövdedeki medya kimliklerini (JSON dizi, eklenecek sırayla) etkinliğin dosyalarının sonuna ekler; listede olan ve boş kimlik atlanır. Medya etkinlik dosyası olarak yüklenmiş olmalı ve başka sahip ekibin etkinliğinde kullanılmamalıdır; biri bağlanamazsa hiçbiri eklenmez.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi.
//	@ID				addEventFiles
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		[]string	true	"Medya kimlikleri"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok; medya başka sahip ekibin etkinliğinde kullanılıyor (media_team_mismatch)"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		422	{object}	openapi.Problem	"Medya bu alan için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Router			/events/{id}/files [post]
func (h *EventHandler) AddEventFiles(c fiber.Ctx) error { return h.AddFiles(event.Files)(c) }

// RemoveEventFiles is DELETE /v1/events/{id}/files: RemoveFiles for the club
// files.
//
//	@Summary		Etkinlikten dosya çıkar
//	@Description	Gövdedeki medya kimliklerini (JSON dizi) etkinliğin dosyalarının arasından çıkarır; biri listede yoksa hiçbiri çıkarılmaz. Başka hiçbir kayda bağlı kalmayan medya serbest kalır.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi.
//	@ID				removeEventFiles
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		[]string	true	"Medya kimlikleri"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok, medya listede değil ya da görülemeyen taslak"
//	@Router			/events/{id}/files [delete]
func (h *EventHandler) RemoveEventFiles(c fiber.Ctx) error { return h.RemoveFiles(event.Files)(c) }

// OrderEventFiles is PUT /v1/events/{id}/files/order: OrderFiles for the club
// files.
//
//	@Summary		Dosya sırasını değiştir
//	@Description	Etkinliğin dosyalarını gövdedeki sıraya dizer. Gövde, listedeki (sunulabilen) her öğenin medya kimliğini tam bir kez içermelidir.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi.
//	@ID				orderEventFiles
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		[]string	true	"Listenin bütün medya kimlikleri, yeni sırayla"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz; bir kimlik iki kez"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		409	{object}	openapi.Problem	"Gövde listenin bütün öğelerini tam bir kez saymıyor (kodsuz)"
//	@Router			/events/{id}/files/order [put]
func (h *EventHandler) OrderEventFiles(c fiber.Ctx) error { return h.OrderFiles(event.Files)(c) }

// AddEventVideos is POST /v1/events/{id}/videos: AddFiles for the videos.
//
//	@Summary		Etkinliğe video ekle
//	@Description	Gövdedeki medya kimliklerini (JSON dizi, eklenecek sırayla) etkinliğin videolarının sonuna ekler; listede olan ve boş kimlik atlanır. Medya etkinlik videosu olarak yüklenmiş olmalı ve başka sahip ekibin etkinliğinde kullanılmamalıdır; biri bağlanamazsa hiçbiri eklenmez.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi.
//	@ID				addEventVideos
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		[]string	true	"Medya kimlikleri"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok; medya başka sahip ekibin etkinliğinde kullanılıyor (media_team_mismatch)"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		422	{object}	openapi.Problem	"Medya bu alan için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Router			/events/{id}/videos [post]
func (h *EventHandler) AddEventVideos(c fiber.Ctx) error { return h.AddFiles(event.Videos)(c) }

// RemoveEventVideos is DELETE /v1/events/{id}/videos: RemoveFiles for the
// videos.
//
//	@Summary		Etkinlikten video çıkar
//	@Description	Gövdedeki medya kimliklerini (JSON dizi) etkinliğin videolarının arasından çıkarır; biri listede yoksa hiçbiri çıkarılmaz. Başka hiçbir kayda bağlı kalmayan medya serbest kalır.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi.
//	@ID				removeEventVideos
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		[]string	true	"Medya kimlikleri"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok, medya listede değil ya da görülemeyen taslak"
//	@Router			/events/{id}/videos [delete]
func (h *EventHandler) RemoveEventVideos(c fiber.Ctx) error { return h.RemoveFiles(event.Videos)(c) }

// OrderEventVideos is PUT /v1/events/{id}/videos/order: OrderFiles for the
// videos.
//
//	@Summary		Video sırasını değiştir
//	@Description	Etkinliğin videolarını gövdedeki sıraya dizer. Gövde, listedeki (sunulabilen) her öğenin medya kimliğini tam bir kez içermelidir.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi.
//	@ID				orderEventVideos
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		[]string	true	"Listenin bütün medya kimlikleri, yeni sırayla"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz; bir kimlik iki kez"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Failure		409	{object}	openapi.Problem	"Gövde listenin bütün öğelerini tam bir kez saymıyor (kodsuz)"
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
//	@Description	Etkinliğin videosuna kapak görseli verir ya da kapağını değiştirir. posterId, etkinlik için yüklenmiş bir görselin (event_cover ya da event_gallery) medya kimliğidir.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi.
//	@ID				setEventVideoPoster
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			mediaId	path		string	true	"Videonun medya kimliği"	format(uuid)
//	@Param			body	body		posterBody	true	"Kapak görselinin medya kimliği"
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz ya da posterId yok"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok; görsel başka sahip ekibin etkinliğinde kullanılıyor (media_team_mismatch)"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok, video etkinliğin değil ya da görülemeyen taslak"
//	@Failure		409	{object}	openapi.Problem	"Kapak aynı anda başka isteklerle değişti (kodsuz)"
//	@Failure		422	{object}	openapi.Problem	"Medya bu alan için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Router			/events/{id}/videos/{mediaId}/poster [put]
func (h *EventHandler) SetVideoPoster(c fiber.Ctx) error {
	return h.videoPosterChange(c, func() (*uuid.UUID, bool) {
		var body posterBody
		if err := c.Bind().Body(&body); err != nil || body.PosterID == nil {
			return nil, false
		}
		return body.PosterID, true
	})
}

// ClearVideoPoster clears a video's poster: DELETE
// /v1/events/{id}/videos/{mediaId}/poster.
//
//	@Summary		Video kapağını kaldır
//	@Description	Etkinliğin videosunun kapak görselini kaldırır.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi.
//	@ID				clearEventVideoPoster
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			mediaId	path		string	true	"Videonun medya kimliği"	format(uuid)
//	@Success		200	{object}	event.Event
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok, video etkinliğin değil ya da görülemeyen taslak"
//	@Router			/events/{id}/videos/{mediaId}/poster [delete]
func (h *EventHandler) ClearVideoPoster(c fiber.Ctx) error {
	return h.videoPosterChange(c, func() (*uuid.UUID, bool) { return nil, true })
}

// videoPosterChange gives the video the path names the poster the request
// names (nil clears it), and answers the Event.
func (h *EventHandler) videoPosterChange(c fiber.Ctx, poster func() (*uuid.UUID, bool)) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	videoID, err := uuid.Parse(c.Params("mediaId"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	posterID, ok := poster()
	if !ok {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
	// Turns the automatic attendance finalization on or off; left out (or
	// null) keeps it.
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
//	@Description	Etkinliğin sertifika kuralını döner: rule (none, once ya da count; ratio yalnız önceden bu kuralı almış etkinliklerde görülür), eşiğin saklanan değeri (minCount) ve bugün uygulanan değeri (effectiveMin, sayılan canlı oturum sayısı countedTotal üzerinden), otomatik yoklama kapanışı ve güncel günlerin oturumları programdaki sırayla, counted ve required işaretleriyle. Canlı oturumu olmayan etkinlikte sessionless true olur ve etkinliğin kendisi tek sayılan birimdir.
//	@Description
//	@Description	Yetki: etkinliği düzenleyebilen ya da sertifikalarını veya sertifika şablonunu okuyabilen kişi; DK grubu ya da global:read rolü (yalnız okur).
//	@ID				getEventCertificateRule
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{object}	event.CertificateRule
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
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
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Kuralı ve listelenen oturumların işaretlerini tek işlemde yazar (hepsi ya da hiçbiri) ve kuralı GET gibi döner. rule none, once ya da count olabilir; minCount yalnız count kuralında kullanılır, en az 1'dir, oturum sayısından büyüğü oturum sayısı gibi uygulanır ve null varsayılandır (sayılan oturumların dörtte üçü); autoFinalize gönderilmezse ya da null ise korunur. Listelenen her oturum counted ve required'ı birlikte verir ve required olan counted da olmalıdır; bir oturum iki kez geçemez ve etkinliğin güncel oturumu olmalıdır.
//	@Description
//	@Description	Yetki: event:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da ortak düzenleyen bir ekibin lideri; üyelerinin etkinlik düzenleyebildiği sahip ekipte (GECEKODU) ya da yönetimi üyelere açık ortak düzenleyen ekipte üye; ortak düzenleyen kişi.
//	@ID				setEventCertificateRule
//	@Tags			Etkinlikler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		certificateRuleBody	true	"Kural ve oturum işaretleri"
//	@Success		200	{object}	event.CertificateRule
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da gövde geçersiz; kural, eşik ya da oturum işaretleri geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliği düzenleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da görülemeyen taslak"
//	@Router			/events/{id}/certificate-rule [put]
func (h *EventHandler) SetCertificateRule(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	var body certificateRuleBody
	if err := c.Bind().Body(&body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	in := event.CertificateRuleInput{Rule: body.Rule, MinCount: body.MinCount, AutoFinalize: body.AutoFinalize, Sessions: make([]event.SessionCertificateFlags, 0, len(body.Sessions))}
	for _, sess := range body.Sessions {
		if sess.Counted == nil || sess.Required == nil {
			return problem(c, fiber.StatusBadRequest, "Bad Request")
		}
		in.Sessions = append(in.Sessions, event.SessionCertificateFlags{ID: sess.ID, Counted: *sess.Counted, Required: *sess.Required})
	}
	rule, err := h.svc.SetCertificateRule(c.Context(), p, id, in)
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(rule)
}
