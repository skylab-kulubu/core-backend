package event

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/organizer"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

type Service interface {
	ProjectFor(p *authz.Principal, in Event) Event
	ProjectAllFor(p *authz.Principal, in []Event) []Event
	// VisibleTo reports whether p (nil when signed out) may see e: a draft
	// only its editors and Privileged readers (ADR 0066).
	VisibleTo(p *authz.Principal, e Event) bool
	// List reads the current Events, drafts left out. With drafts it adds
	// the drafts p may see (VisibleTo), every team's or ownerTeam's.
	List(ctx context.Context, p *authz.Principal, ownerTeam string, activeOnly, drafts bool) ([]Event, error)
	ListLifecycle(ctx context.Context, p authz.Principal, ownerTeam string, visibility lifecycle.Visibility) ([]Event, error)
	// ListTeam is List for a team's Events: those team names as their
	// Owner team or as one of their Co-organizer teams shown outside the
	// panel (a helper team is never matched; ?team=, docs/co-organizers.md).
	ListTeam(ctx context.Context, p *authz.Principal, team string, activeOnly, drafts bool) ([]Event, error)
	// ListManaged reads the current Events p may edit (Update, its
	// Co-organizers included), drafts included (?managed=true): every
	// team's, or ownerTeam's (as Owner team) or team's (as ListTeam) when
	// one is given.
	ListManaged(ctx context.Context, p authz.Principal, ownerTeam, team string, activeOnly bool) ([]Event, error)
	// ListPast is a page of the ended Events anyone may see, as the public
	// projection answers them, whoever asks (GET /v1/events?period=past,
	// docs/public-events.md).
	ListPast(ctx context.Context, q PastQuery) (PastPage, error)
	// ListCalendar is the Events of the calendar feed (GET
	// /v1/public/events.ics), as the public projection answers them.
	ListCalendar(ctx context.Context, q CalendarQuery) ([]Event, error)
	// Get reads the Event p may see: a draft that p may not see is
	// ErrNotFound, as are the reads of its days and Sessions below.
	Get(ctx context.Context, p *authz.Principal, id uuid.UUID) (Event, error)
	// Places are the places Events were held at, for the panel's place
	// field (docs/event-location.md).
	Places(ctx context.Context, p authz.Principal, ownerTeam string, limit int) ([]Place, error)
	// Publish publishes a draft; Unpublish makes a published Event without
	// Tickets a draft again. Whoever may edit the Event may; each is
	// idempotent and one conditional UPDATE. Publish with notifyTickets
	// also queues the "your ticket is ready" Notification of the Tickets
	// written while it was a draft, in the same transaction.
	Publish(ctx context.Context, p authz.Principal, id uuid.UUID, notifyTickets bool) (Event, error)
	Unpublish(ctx context.Context, p authz.Principal, id uuid.UUID) (Event, error)
	// Cancel cancels a published Event that has not ended;
	// idempotent, refused on a draft (ErrNotPublished) and once ended
	// (ErrEnded). The reason is optional and public.
	Cancel(ctx context.Context, p authz.Principal, id uuid.UUID, reason string, notify bool) (Event, error)
	// Uncancel undoes a cancellation, always: the Event is
	// published again; idempotent, refused on a draft (ErrNotCancelled).
	Uncancel(ctx context.Context, p authz.Principal, id uuid.UUID, notify bool) (Event, error)
	Create(ctx context.Context, p authz.Principal, in Event) (Event, error)
	// Copy copies an Event's structure into a new draft: fresh
	// is false when the same id from the same source answers the copy made
	// already.
	Copy(ctx context.Context, p authz.Principal, sourceID uuid.UUID, in CopyInput) (copied Copied, fresh bool, err error)
	// Update overwrites the Event's fields with in's; a nil season, door
	// staff, extra forms or mail list keeps the stored one.
	Update(ctx context.Context, p authz.Principal, id uuid.UUID, in Event) (Event, error)
	// Patch writes the fields patch sent and keeps every other (PUT and
	// PATCH /v1/events/{id}). Its form short links are bound
	// again only when it sends a form, an alias or the name.
	Patch(ctx context.Context, p authz.Principal, id uuid.UUID, patch Patch) (Event, error)
	Delete(ctx context.Context, p authz.Principal, id uuid.UUID) error
	Restore(ctx context.Context, p authz.Principal, id uuid.UUID) (Event, error)
	AddImages(ctx context.Context, p authz.Principal, id uuid.UUID, ids []uuid.UUID) (Event, error)
	RemoveImages(ctx context.Context, p authz.Principal, id uuid.UUID, ids []uuid.UUID) (Event, error)
	// AddFiles appends Media to one of the Event's lists (its files or its
	// videos), in the order given; those already in it stay where they are.
	// Whoever may edit the Event may.
	AddFiles(ctx context.Context, p authz.Principal, id uuid.UUID, list MediaList, ids []uuid.UUID) (Event, error)
	// RemoveFiles removes Media from one of the Event's lists: all of them,
	// or none when one is not in it (ErrNotFound).
	RemoveFiles(ctx context.Context, p authz.Principal, id uuid.UUID, list MediaList, ids []uuid.UUID) (Event, error)
	// OrderFiles orders one of the Event's lists: ids name each of its items
	// once (a repeated one is ErrInvalid; a list that is not the Event's
	// now, ErrConflict).
	OrderFiles(ctx context.Context, p authz.Principal, id uuid.UUID, list MediaList, ids []uuid.UUID) (Event, error)
	// SetVideoPoster sets or replaces the poster of one of the Event's
	// videos, or clears it (posterID nil).
	// Whoever may edit the Event may; ErrNotFound when the Event does not
	// list the video.
	SetVideoPoster(ctx context.Context, p authz.Principal, id, videoID uuid.UUID, posterID *uuid.UUID) (Event, error)
	ListDays(ctx context.Context, p *authz.Principal, eventID uuid.UUID) ([]Day, error)
	ListDaysLifecycle(ctx context.Context, p authz.Principal, eventID uuid.UUID, visibility lifecycle.Visibility) ([]Day, error)
	GetDay(ctx context.Context, p *authz.Principal, id uuid.UUID) (Day, error)
	CreateDay(ctx context.Context, p authz.Principal, d Day) (Day, error)
	UpdateDay(ctx context.Context, p authz.Principal, id uuid.UUID, d Day) (Day, error)
	DeleteDay(ctx context.Context, p authz.Principal, id uuid.UUID) error
	RestoreDay(ctx context.Context, p authz.Principal, id uuid.UUID) (Day, error)
	ListSessions(ctx context.Context, p *authz.Principal, eventDayID uuid.UUID) ([]Session, error)
	ListSessionsLifecycle(ctx context.Context, p authz.Principal, eventDayID uuid.UUID, visibility lifecycle.Visibility) ([]Session, error)
	GetSession(ctx context.Context, p *authz.Principal, id uuid.UUID) (Session, error)
	CurrentSession(ctx context.Context, p *authz.Principal, eventDayID uuid.UUID, at time.Time) (Current, error)
	CreateSession(ctx context.Context, p authz.Principal, sess Session) (Session, error)
	// UpdateSession overwrites the Session's fields; a nil cancelled keeps
	// the stored cancel, and each nil field of feedback the stored one.
	UpdateSession(ctx context.Context, p authz.Principal, id uuid.UUID, sess Session, cancelled *bool, feedback SessionFeedback) (Session, error)
	DeleteSession(ctx context.Context, p authz.Principal, id uuid.UUID) error
	RestoreSession(ctx context.Context, p authz.Principal, id uuid.UUID) (Session, error)
	// CertificateRule reads the Event's certificate rule and its Sessions'
	// marks; SetCertificateRule writes them in one transaction
	// (docs/certificate-rule.md).
	CertificateRule(ctx context.Context, p authz.Principal, eventID uuid.UUID) (CertificateRule, error)
	SetCertificateRule(ctx context.Context, p authz.Principal, eventID uuid.UUID, in CertificateRuleInput) (CertificateRule, error)
	// Organizers reads the Event's Owner team and Co-organizers, for who
	// may edit it; SetOrganizers replaces the Co-organizer lists
	// (docs/co-organizers.md).
	Organizers(ctx context.Context, p authz.Principal, id uuid.UUID) (Organizers, error)
	SetOrganizers(ctx context.Context, p authz.Principal, id uuid.UUID, in OrganizersInput) (Organizers, error)
	// ListBySeason reads the Season's Events, drafts left out.
	ListBySeason(ctx context.Context, seasonID uuid.UUID) ([]Event, error)
	AssignSeason(ctx context.Context, p authz.Principal, eventID uuid.UUID, seasonID *uuid.UUID) (Event, error)
}

type service struct {
	store     Store
	authz     authz.Authorizer
	addresses media.Addresses // of the Event's images: base and address mode
	formLinks FormLinkSync
	media     media.Linker
	// policy is the authorization policy: the Owner teams' rules, the
	// Privileged roots and leader subgroups the Co-organizer checks read.
	policy authz.Policy
	// teams finds a Co-organizer team's Group; nil finds none.
	teams authz.TeamTree
	// coOrganizersWrite lets SetOrganizers write (EVENT_CO_ORGANIZERS_WRITE).
	coOrganizersWrite bool
	// now is the clock a Co-organizer person's end is read against; nil is
	// time.Now.
	now func() time.Time
	// formsLinked hears of the forms a write linked (ServiceOptions.FormsLinked).
	formsLinked FormsLinkedHook
	// formAccess tells whether the person may see a form it newly links
	// (ServiceOptions.FormAccess); nil asks nothing.
	formAccess FormAccess
	// openAccount opens the account of a new door staff
	// (ServiceOptions.OpenAccount); nil opens none.
	openAccount AccountOpener
	// audit records the changes of the Co-organizer list in the Team audit
	// record; nil records none (a test). groups finds the Event's Owner
	// team's Group, the row's target.
	audit  teamaudit.Writer
	groups TeamGroups
}

func NewService(store Store, az authz.Authorizer, publicBase ...string) Service {
	base := ""
	if len(publicBase) > 0 {
		base = publicBase[0]
	}
	return &service{store: store, authz: az, addresses: media.Addresses{Base: base}, policy: authz.DefaultPolicy()}
}

func (s *service) publish(e Event) Event {
	return withPublicMedia(e, s.addresses)
}

func (s *service) publishAll(events []Event) []Event {
	return withPublicMediaAll(events, s.addresses)
}

// resource is an Owner team's Event decision alone, without an Event's
// Co-organizers: creating an Event in it, moving an Event to or from it, a
// team's own lists. A decision on an existing Event reads eventResource.
func resource(ownerTeam string) authz.Resource {
	return authz.Resource{Type: authz.TypeEvent, OwnerTeam: ownerTeam}
}

// eventResource is e's decision of type t, its Co-organizers included
// (AuthzResource), at the service's now.
func (s *service) eventResource(e Event, t authz.Type) authz.Resource {
	return AuthzResource(e, t, s.clock())
}

// clock is the service's now: its now, or time.Now without one.
func (s *service) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// readsAttendeeNote reports whether p may read e's attendee note: who may
// edit it, and who reads its Tickets.
func (s *service) readsAttendeeNote(p authz.Principal, e Event) bool {
	return s.authz.Allow(p, s.eventResource(e, authz.TypeEvent), authz.Update) ||
		s.authz.Allow(p, s.eventResource(e, authz.TypeTicket), authz.Read)
}

// ProjectFor answers the Event as p may see it: its door staff only to who
// may assign them; its files and videos in full (waiting for their malware
// scan, or rejected by it with the reason) only to who may edit it, and to
// anyone else only the ones they can download.
//
// The Event's Ticket counts (ticketCount, waitlistCount) only to who may
// edit it; anyone sees whether it is full (docs/event-capacity.md).
func (s *service) ProjectFor(p *authz.Principal, in Event) Event {
	in.Viewer = nil
	if p != nil {
		in.Viewer = s.viewer(*p, in)
	}
	if p == nil || !s.authz.Allow(*p, s.eventResource(in, authz.TypeEvent), authz.Assign) {
		in.DoorStaffIDs = nil
	}
	in.TicketCount, in.WaitlistCount = nil, nil
	// The Co-organizers in full (helper teams and people) only to who may
	// edit the Event; anyone sees the teams shown as Co-organizer.
	in.CoOrganizersView, in.CoOrganizerIDsView = nil, nil
	in.CoOrganizerTeams = PublicCoOrganizerTeams(in)
	in.CoOrganizerNames = organizer.CoNames(in.CoOrganizerTeams)
	if p != nil && len(in.CoOrganizers)+len(in.CoOrganizerIDs) > 0 && s.authz.Allow(*p, s.eventResource(in, authz.TypeEvent), authz.Update) {
		in.CoOrganizersView = slices.Clone(in.CoOrganizers)
		in.CoOrganizerIDsView = slices.Clone(in.CoOrganizerIDs)
	}
	// The attendee note (the venue's Wi-Fi) only to who may edit the Event,
	// and to who reads its Tickets (DK), read-only.
	in.AttendeeNoteView = nil
	if p != nil && s.readsAttendeeNote(*p, in) {
		note := ""
		if in.AttendeeNote != nil {
			note = *in.AttendeeNote
		}
		in.AttendeeNoteView = &note
	}
	// The ticket note goes to the Ticket holders by mail; in an answer, to
	// the same readers as the attendee note.
	in.TicketNoteView = nil
	if p != nil && s.readsAttendeeNote(*p, in) {
		note := ""
		if in.TicketNote != nil {
			note = *in.TicketNote
		}
		in.TicketNoteView = &note
	}
	if p == nil || !s.authz.Allow(*p, s.eventResource(in, authz.TypeEvent), authz.Update) {
		in.Files = servableItems(in.Files)
		in.Videos = servableItems(in.Videos)
	} else {
		tickets, waitlist := in.ticketCount, in.waitlistCount
		in.TicketCount, in.WaitlistCount = &tickets, &waitlist
	}
	if in.WaitlistEnabled == nil {
		on := true
		in.WaitlistEnabled = &on
	}
	in.AttendanceWelcomeMail = onUnlessOff(in.AttendanceWelcomeMail)
	in.AttendanceRecordedMail = onUnlessOff(in.AttendanceRecordedMail)
	in.AttendanceSummaryMail = onUnlessOff(in.AttendanceSummaryMail)
	in.FormResponsesAutoTicket = onUnlessOff(in.FormResponsesAutoTicket)
	return in
}

func (s *service) ProjectAllFor(p *authz.Principal, in []Event) []Event {
	for i := range in {
		in[i] = s.ProjectFor(p, in[i])
	}
	return in
}

// withLists is e with its files and videos, which the store reads apart
// from the Event: the Event summaries of tickets, competitors and the door
// read the Event once per item and need only its counts.
func (s *service) withLists(ctx context.Context, e Event) (Event, error) {
	var err error
	e.Files, e.Videos, err = s.store.ListFiles(ctx, e.ID)
	return e, err
}

// detail answers e, as a store call returned it, as an Event's detail: with
// its files and videos, at their addresses.
func (s *service) detail(ctx context.Context, e Event, err error) (Event, error) {
	if err != nil {
		return Event{}, err
	}
	if e, err = s.withLists(ctx, e); err != nil {
		return Event{}, err
	}
	return s.publish(e), nil
}

func (s *service) List(ctx context.Context, p *authz.Principal, ownerTeam string, activeOnly, drafts bool) ([]Event, error) {
	// A draft is never active: an active list has none to add.
	if !drafts || activeOnly || p == nil {
		events, err := s.store.List(ctx, ownerTeam, activeOnly)
		if err != nil {
			return nil, err
		}
		return s.publishAll(events), nil
	}
	events, err := s.store.ListIncludingDrafts(ctx, ownerTeam)
	if err != nil {
		return nil, err
	}
	return s.publishAll(s.visibleOnly(p, events)), nil
}

func (s *service) ListTeam(ctx context.Context, p *authz.Principal, team string, activeOnly, drafts bool) ([]Event, error) {
	if !drafts || activeOnly || p == nil {
		events, err := s.store.ListTeam(ctx, team, activeOnly, false)
		if err != nil {
			return nil, err
		}
		return s.publishAll(events), nil
	}
	events, err := s.store.ListTeam(ctx, team, false, true)
	if err != nil {
		return nil, err
	}
	return s.publishAll(s.visibleOnly(p, events)), nil
}

// ListManaged decides each Event on the Event itself (AuthzResource): a
// Co-organizer team's or person's Events come with the Owner team's, and a
// Leader of a Team above with the Team's. It reads the candidates of the
// whole club, as the dashboard does: the token alone cannot name the Teams
// below the ones p leads.
func (s *service) ListManaged(ctx context.Context, p authz.Principal, ownerTeam, team string, activeOnly bool) ([]Event, error) {
	var (
		events []Event
		err    error
	)
	if team != "" {
		events, err = s.store.ListTeam(ctx, team, activeOnly, true)
	} else {
		events, err = s.store.ListIncludingDrafts(ctx, ownerTeam)
	}
	if err != nil {
		return nil, err
	}
	now := s.clock()
	out := make([]Event, 0, len(events))
	for _, e := range events {
		if ownerTeam != "" && e.OwnerTeam != ownerTeam {
			continue
		}
		if activeOnly && !e.ActiveAt(now) {
			continue
		}
		if s.authz.Allow(p, s.eventResource(e, authz.TypeEvent), authz.Update) {
			out = append(out, e)
		}
	}
	return s.publishAll(out), nil
}

// visibleOnly are the events p may see, decided per Event: its
// Co-organizers are its own (docs/co-organizers.md).
func (s *service) visibleOnly(p *authz.Principal, events []Event) []Event {
	out := make([]Event, 0, len(events))
	for _, e := range events {
		if e.Status == StatusDraft && !s.VisibleTo(p, e) {
			continue
		}
		out = append(out, e)
	}
	return out
}

func (s *service) ListLifecycle(ctx context.Context, p authz.Principal, ownerTeam string, visibility lifecycle.Visibility) ([]Event, error) {
	if ownerTeam != "" && !s.authz.Allow(p, resource(ownerTeam), authz.Delete) {
		return nil, ErrForbidden
	}
	events, err := s.store.ListLifecycle(ctx, ownerTeam, visibility)
	if err != nil {
		return nil, err
	}
	visible := make([]Event, 0, len(events))
	for _, item := range events {
		if s.authz.Allow(p, s.eventResource(item, authz.TypeEvent), authz.Delete) && s.mayRestore(p, item) {
			visible = append(visible, item)
		}
	}
	return s.publishAll(s.visibleOnly(&p, visible)), nil
}

func (s *service) Get(ctx context.Context, p *authz.Principal, id uuid.UUID) (Event, error) {
	e, err := s.visible(ctx, p, id)
	return s.detail(ctx, e, err)
}

// Whole Event writes check for empty strings. Patch separately rejects
// explicit whitespace-only replacements.
func validateNameAndLocation(name, location string) error {
	if name == "" {
		return fieldRequired("name")
	}
	if location == "" {
		return fieldRequired("location")
	}
	return nil
}

func (e *Event) normalizeModes() error {
	e.FeedbackMode = feedbackMode(e.FeedbackMode)
	if !e.FeedbackMode.Valid() {
		return &InvalidError{Code: "feedback_mode_invalid"}
	}
	if !validEntryMode(e.EntryMode) {
		return &InvalidError{Code: "entry_mode_invalid"}
	}
	return nil
}

func (s *service) Create(ctx context.Context, p authz.Principal, in Event) (_ Event, err error) {
	defer func() { err = s.shownTo(ctx, &p, err) }()
	if err := validateNameAndLocation(in.Name, in.Location); err != nil {
		return Event{}, err
	}
	if err := validateDates(in); err != nil {
		return Event{}, err
	}
	// A client that sends no status (sky-app, the panel before ADR 0066)
	// creates a published Event, as it did before there was a status.
	if in.Status == "" {
		in.Status = StatusPublished
	}
	if !creatable(in.Status) {
		return Event{}, &InvalidError{Code: "event_status_invalid"}
	}
	// What only the status endpoints write.
	in.PublishedAt, in.PublishedBy = nil, nil
	in.CancelledAt, in.CancelledBy, in.CancelReason = nil, nil, ""
	in.CopiedFromEventID = nil
	// Only SetOrganizers writes the Co-organizers.
	in.CoOrganizers, in.CoOrganizerIDs = nil, nil
	if in.Status == StatusPublished {
		in.PublishedBy = lifecycle.ActorID(p.ID)
	}
	in, err = normalizeAttendance(in, nil)
	if err != nil {
		return Event{}, err
	}
	if in, err = normalizeLocation(in); err != nil {
		return Event{}, err
	}
	if in, err = normalizeExternalRegistration(in); err != nil {
		return Event{}, err
	}
	if in, err = normalizeAttendeeNote(in); err != nil {
		return Event{}, err
	}
	if in, err = normalizeTicketNote(in); err != nil {
		return Event{}, err
	}
	if in, err = normalizeTheme(in); err != nil {
		return Event{}, err
	}
	if err := in.normalizeModes(); err != nil {
		return Event{}, err
	}
	if in.OwnerTeam, err = s.ownerTeam(in.OwnerTeam); err != nil {
		return Event{}, err
	}
	if !s.authz.Allow(p, resource(in.OwnerTeam), authz.Create) {
		return Event{}, ErrForbidden
	}
	if err := s.checkFormAccess(ctx, p, in, nil); err != nil {
		return Event{}, err
	}
	if err := s.checkFormPlaces(ctx, in, false, nil); err != nil {
		return Event{}, err
	}
	s.guardForms(&in, nil)
	if !s.authz.Allow(p, resource(in.OwnerTeam), authz.Assign) {
		in.DoorStaffIDs = nil
	}
	if in.CoverImageID != nil {
		if err := s.checkMedia(ctx, in.ID, in.OwnerTeam, *in.CoverImageID, media.RoleEventCover); err != nil {
			return Event{}, err
		}
	}
	if err := s.openDoorStaff(ctx, in.DoorStaffIDs, nil); err != nil {
		return Event{}, err
	}
	created, err := s.store.Create(ctx, in)
	if err == nil {
		s.syncEventForms(ctx, created)
		s.linkedForms(ctx, created, nil)
	}
	return s.detail(ctx, created, err)
}

func (s *service) Update(ctx context.Context, p authz.Principal, id uuid.UUID, in Event) (Event, error) {
	return s.update(ctx, p, id, func(existing Event) (Event, error) {
		in := in // what is kept is read again when the update starts over
		if in.SeasonID == nil {
			in.SeasonID = existing.SeasonID
		}
		if in.DoorStaffIDs == nil {
			in.DoorStaffIDs = existing.DoorStaffIDs
		}
		if in.ExtraFormURLs == nil {
			in.ExtraFormURLs = existing.ExtraFormURLs
			if in.FormAlias == "" {
				in.FormAlias = existing.FormAlias
			}
		}
		if in.MailListID == nil {
			in.MailListID = existing.MailListID
		}
		// A whole Event without a point (a client from before the point)
		// keeps the stored one and its address.
		if in.LocationLat == nil && in.LocationLng == nil && in.LocationAddress == "" {
			in.LocationLat, in.LocationLng, in.LocationAddress = existing.LocationLat, existing.LocationLng, existing.LocationAddress
		}
		if in.FeedbackMode == "" {
			in.FeedbackMode, in.FeedbackFormURL = existing.FeedbackMode, existing.FeedbackFormURL
			in.FeedbackFormAlias, in.FeedbackAutoSend = existing.FeedbackFormAlias, existing.FeedbackAutoSend
		}
		return in, nil
	}, in.DoorStaffIDs, true)
}

// updateAttempts bounds how often an update starts over because another
// write changed the Event while it was being decided.
const updateAttempts = 3

// update writes the Event build makes of the stored one, once p may edit
// it. doorStaff is the door staff the caller asks for, nil when they name
// none: new people's accounts are opened first, once (openNewDoorStaff).
// syncForms re-binds the Event's form short links after the write.
// The write takes effect only on the Event it was decided on: when another
// one got there first (Forms may be asked in between, with no lock held),
// the update starts over from the Event as it is now, so build puts only
// what the client sent over the other's change.
func (s *service) update(ctx context.Context, p authz.Principal, id uuid.UUID, build func(existing Event) (Event, error), doorStaff []uuid.UUID, syncForms bool) (_ Event, err error) {
	defer func() { err = s.shownTo(ctx, &p, err) }()
	if err := s.openNewDoorStaff(ctx, p, id, doorStaff); err != nil {
		return Event{}, err
	}
	for range updateAttempts {
		updated, err := s.updateRead(ctx, p, id, build, syncForms)
		if !errors.Is(err, ErrChanged) {
			return updated, err
		}
	}
	return Event{}, ErrChanged
}

// updateRead is one attempt of update: ErrChanged when the Event changed
// after it was read, with nothing written.
func (s *service) updateRead(ctx context.Context, p authz.Principal, id uuid.UUID, build func(existing Event) (Event, error), syncForms bool) (Event, error) {
	existing, err := s.store.Get(ctx, id)
	if err != nil {
		return Event{}, err
	}
	if err := s.hidden(p, existing); err != nil {
		return Event{}, err
	}
	if !s.authz.Allow(p, s.eventResource(existing, authz.TypeEvent), authz.Update) {
		return Event{}, ErrForbidden
	}
	in, err := build(existing)
	if err != nil {
		return Event{}, err
	}
	// A new Owner team is checked as a new Event's; the stored one is kept
	// as it is, whatever the rule says of it now.
	if strings.TrimSpace(in.OwnerTeam) == existing.OwnerTeam {
		in.OwnerTeam = existing.OwnerTeam
	} else if in.OwnerTeam, err = s.ownerTeam(in.OwnerTeam); err != nil {
		return Event{}, err
	}
	// Moving the Event to another Owner team is the Owner team's: who may
	// edit both teams' Events, a Co-organizer seat on this one aside
	// (docs/co-organizers.md).
	if in.OwnerTeam != existing.OwnerTeam &&
		(!s.authz.Allow(p, resource(existing.OwnerTeam), authz.Update) || !s.authz.Allow(p, resource(in.OwnerTeam), authz.Update)) {
		return Event{}, ErrForbidden
	}
	if err := s.checkCoOrganizerPersonDates(p, existing, in); err != nil {
		return Event{}, err
	}
	// Dates stored the wrong way round are refused only when they are
	// written: a client that sends them back unchanged edits the rest.
	if !sameTime(in.StartDate, existing.StartDate) || !sameTime(in.EndDate, existing.EndDate) {
		if err := validateDates(in); err != nil {
			return Event{}, err
		}
	}
	if err := validateNameAndLocation(in.Name, in.Location); err != nil {
		return Event{}, err
	}
	in, err = normalizeAttendance(in, &existing)
	if err != nil {
		return Event{}, err
	}
	if in, err = normalizeLocation(in); err != nil {
		return Event{}, err
	}
	if in, err = normalizeExternalRegistration(in); err != nil {
		return Event{}, err
	}
	if in, err = normalizeAttendeeNote(in); err != nil {
		return Event{}, err
	}
	if in, err = normalizeTicketNote(in); err != nil {
		return Event{}, err
	}
	if in, err = normalizeTheme(in); err != nil {
		return Event{}, err
	}
	if err := in.normalizeModes(); err != nil {
		return Event{}, err
	}
	in.ID = existing.ID
	in.formGuard = nil
	in.changedBy = lifecycle.ActorID(p.ID)
	readUpdatedAt := existing.UpdatedAt
	in.readUpdatedAt = &readUpdatedAt
	if syncForms {
		kept := listedForms(existing)
		if err := s.checkFormAccess(ctx, p, in, kept); err != nil {
			return Event{}, err
		}
		if err := s.checkFormPlaces(ctx, in, false, kept); err != nil {
			return Event{}, err
		}
		s.guardForms(&in, kept)
	}
	if !s.authz.Allow(p, s.eventResource(existing, authz.TypeEvent), authz.Assign) {
		in.DoorStaffIDs = existing.DoorStaffIDs
	}
	newCover := in.CoverImageID != nil && (existing.CoverImageID == nil || *existing.CoverImageID != *in.CoverImageID)
	if newCover {
		if err := s.checkMedia(ctx, in.ID, in.OwnerTeam, *in.CoverImageID, media.RoleEventCover); err != nil {
			return Event{}, err
		}
	}
	if in.OwnerTeam != existing.OwnerTeam {
		// The Event's photos, files and videos move with it: each must
		// still fit the Team media library under the new Owner team.
		if in.CoverImageID != nil && !newCover {
			if err := s.checkTeam(ctx, in.ID, in.OwnerTeam, *in.CoverImageID, media.RoleEventCover); err != nil {
				return Event{}, err
			}
		}
		for _, image := range existing.Images {
			if err := s.checkTeam(ctx, in.ID, in.OwnerTeam, image.ID, media.RoleEventGallery); err != nil {
				return Event{}, err
			}
		}
		if existing, err = s.withLists(ctx, existing); err != nil {
			return Event{}, err
		}
		for _, list := range mediaLists {
			for _, item := range existing.list(list) {
				for _, link := range list.links(item) {
					if err := s.checkTeam(ctx, in.ID, in.OwnerTeam, link.id, link.role); err != nil {
						return Event{}, err
					}
				}
			}
		}
	}
	updated, err := s.store.Update(ctx, in)
	if err == nil && syncForms {
		s.syncEventForms(ctx, updated)
		s.linkedForms(ctx, updated, listedForms(existing))
	}
	return s.detail(ctx, updated, err)
}

func (s *service) Delete(ctx context.Context, p authz.Principal, id uuid.UUID) error {
	existing, err := s.store.GetIncludingArchived(ctx, id)
	if err != nil {
		return err
	}
	if err := s.hidden(p, existing); err != nil {
		return err
	}
	if !s.authz.Allow(p, s.eventResource(existing, authz.TypeEvent), authz.Delete) {
		return ErrForbidden
	}
	// Only a draft is deleted (ADR 0066); a published or
	// cancelled Event only by who holds event:manage (YK, ADMIN). The
	// draft check is the write's own, so a publish racing the delete is
	// not archived.
	archive := s.store.ArchiveDraft
	if s.authz.Permitted(p, authz.RoleEventManage) {
		archive = s.store.Archive
	}
	if err := archive(ctx, id, lifecycle.ActorID(p.ID)); err != nil {
		return err
	}
	s.syncFormLinks(ctx, id, nil)
	return nil
}

// mayRestore: an archived published or cancelled Event is brought back,
// and listed among the archived, only by who holds event:manage (YK,
// ADMIN), as only they archive it (ADR 0066); an archived
// draft by its editors. An Event not archived is no one's to restore.
func (s *service) mayRestore(p authz.Principal, e Event) bool {
	return e.ArchivedAt == nil || e.Status == StatusDraft || s.authz.Permitted(p, authz.RoleEventManage)
}

func (s *service) Restore(ctx context.Context, p authz.Principal, id uuid.UUID) (_ Event, err error) {
	defer func() { err = s.shownTo(ctx, &p, err) }()
	existing, err := s.store.GetIncludingArchived(ctx, id)
	if err != nil {
		return Event{}, err
	}
	if err := s.hidden(p, existing); err != nil {
		return Event{}, err
	}
	if !s.authz.Allow(p, s.eventResource(existing, authz.TypeEvent), authz.Delete) {
		return Event{}, ErrForbidden
	}
	if !s.mayRestore(p, existing) {
		return Event{}, ErrNotDraft
	}
	// Its forms were released when it was archived: one taken since by
	// another place keeps it archived (one place per form).
	if err := s.checkFormPlaces(ctx, existing, true, nil); err != nil {
		return Event{}, err
	}
	guard, err := s.guardRestore(ctx, existing)
	if err != nil {
		return Event{}, err
	}
	if err := s.store.Restore(ctx, id, guard); err != nil {
		return Event{}, err
	}
	restored, err := s.Get(ctx, &p, id)
	if err == nil {
		s.syncEventForms(ctx, restored)
	}
	return restored, err
}

func (s *service) AddImages(ctx context.Context, p authz.Principal, id uuid.UUID, ids []uuid.UUID) (Event, error) {
	existing, err := s.store.Get(ctx, id)
	if err != nil {
		return Event{}, err
	}
	if err := s.hidden(p, existing); err != nil {
		return Event{}, err
	}
	if !s.authz.Allow(p, s.eventResource(existing, authz.TypeEvent), authz.Update) {
		return Event{}, ErrForbidden
	}
	inGallery := make(map[uuid.UUID]bool, len(existing.Images))
	for _, image := range existing.Images {
		inGallery[image.ID] = true
	}
	for _, mediaID := range ids {
		if mediaID == uuid.Nil || inGallery[mediaID] {
			continue
		}
		if err := s.checkMedia(ctx, id, existing.OwnerTeam, mediaID, media.RoleEventGallery); err != nil {
			return Event{}, err
		}
	}
	updated, err := s.store.AddImages(ctx, id, ids)
	return s.detail(ctx, updated, err)
}

func (s *service) AddFiles(ctx context.Context, p authz.Principal, id uuid.UUID, list MediaList, ids []uuid.UUID) (Event, error) {
	existing, err := s.editableForFiles(ctx, p, id, list)
	if err != nil {
		return Event{}, err
	}
	if existing, err = s.withLists(ctx, existing); err != nil {
		return Event{}, err
	}
	listed := make(map[uuid.UUID]bool, len(existing.list(list)))
	for _, item := range existing.list(list) {
		listed[item.ID] = true
	}
	for _, mediaID := range ids {
		if mediaID == uuid.Nil || listed[mediaID] {
			continue
		}
		if err := s.checkMedia(ctx, id, existing.OwnerTeam, mediaID, list.Role()); err != nil {
			return Event{}, err
		}
	}
	updated, err := s.store.AddFiles(ctx, id, list, ids)
	return s.detail(ctx, updated, err)
}

func (s *service) RemoveFiles(ctx context.Context, p authz.Principal, id uuid.UUID, list MediaList, ids []uuid.UUID) (Event, error) {
	if _, err := s.editableForFiles(ctx, p, id, list); err != nil {
		return Event{}, err
	}
	updated, err := s.store.RemoveFiles(ctx, id, list, ids)
	return s.detail(ctx, updated, err)
}

func (s *service) OrderFiles(ctx context.Context, p authz.Principal, id uuid.UUID, list MediaList, ids []uuid.UUID) (Event, error) {
	if _, err := s.editableForFiles(ctx, p, id, list); err != nil {
		return Event{}, err
	}
	updated, err := s.store.OrderFiles(ctx, id, list, ids)
	return s.detail(ctx, updated, err)
}

// posterAttempts is how often SetVideoPoster decides a poster's checks
// again when the video's poster changed while they ran.
const posterAttempts = 3

func (s *service) SetVideoPoster(ctx context.Context, p authz.Principal, id, videoID uuid.UUID, posterID *uuid.UUID) (Event, error) {
	existing, err := s.editableForFiles(ctx, p, id, Videos)
	if err != nil {
		return Event{}, err
	}
	if posterID == nil {
		updated, err := s.store.SetVideoPoster(ctx, id, videoID, nil, nil)
		return s.detail(ctx, updated, err)
	}
	if *posterID == uuid.Nil {
		return Event{}, fieldRequired("posterId")
	}
	for range posterAttempts {
		listed, err := s.withLists(ctx, existing)
		if err != nil {
			return Event{}, err
		}
		video, ok := listed.item(Videos, videoID)
		if !ok {
			return Event{}, ErrNotFound
		}
		// Only a new link is checked, as for the cover: a video keeping its
		// poster is not refused for it. The store writes it only while the
		// video's poster is still the one this was decided against, read
		// under the Event's lock, so a racing replace cannot skip the checks.
		was := video.posterID()
		if !sameID(was, posterID) {
			if err := s.checkMedia(ctx, id, existing.OwnerTeam, *posterID, media.RoleEventVideoPoster); err != nil {
				return Event{}, err
			}
		}
		updated, err := s.store.SetVideoPoster(ctx, id, videoID, posterID, was)
		if errors.Is(err, ErrConflict) {
			continue
		}
		return s.detail(ctx, updated, err)
	}
	return Event{}, ErrConflict
}

// editableForFiles is the Event whose list p is about to change, when p may
// edit the Event.
func (s *service) editableForFiles(ctx context.Context, p authz.Principal, id uuid.UUID, list MediaList) (Event, error) {
	if !list.known() {
		return Event{}, ErrInvalid
	}
	existing, err := s.store.Get(ctx, id)
	if err != nil {
		return Event{}, err
	}
	if err := s.hidden(p, existing); err != nil {
		return Event{}, err
	}
	if !s.authz.Allow(p, s.eventResource(existing, authz.TypeEvent), authz.Update) {
		return Event{}, ErrForbidden
	}
	return existing, nil
}

// checkMedia checks a Media the Event is about to link in role: the Media's
// own rules through the Linker, then the Team media library.
func (s *service) checkMedia(ctx context.Context, eventID uuid.UUID, ownerTeam string, mediaID uuid.UUID, role media.Role) error {
	if s.media != nil {
		if err := s.media.CheckLink(ctx, mediaID, role); err != nil {
			return err
		}
	}
	return s.checkTeam(ctx, eventID, ownerTeam, mediaID, role)
}

// checkTeam applies the Team media library: an Event of ownerTeam may use a
// Media another Event uses only when both have the same Owner team.
func (s *service) checkTeam(ctx context.Context, eventID uuid.UUID, ownerTeam string, mediaID uuid.UUID, role media.Role) error {
	teams, err := s.store.TeamsUsingMedia(ctx, mediaID, eventID)
	if err != nil {
		return err
	}
	for _, team := range teams {
		if team != ownerTeam {
			return &media.LinkRefusal{Err: ErrMediaTeamMismatch, MediaID: mediaID, Role: role}
		}
	}
	return nil
}

func (s *service) RemoveImages(ctx context.Context, p authz.Principal, id uuid.UUID, ids []uuid.UUID) (Event, error) {
	existing, err := s.store.Get(ctx, id)
	if err != nil {
		return Event{}, err
	}
	if err := s.hidden(p, existing); err != nil {
		return Event{}, err
	}
	if !s.authz.Allow(p, s.eventResource(existing, authz.TypeEvent), authz.Update) {
		return Event{}, ErrForbidden
	}
	updated, err := s.store.RemoveImages(ctx, id, ids)
	return s.detail(ctx, updated, err)
}

// eventOf is the current Event a day or Session's decision is made on.
func (s *service) eventOf(ctx context.Context, eventID uuid.UUID) (Event, error) {
	return s.store.Get(ctx, eventID)
}

func (s *service) ListDays(ctx context.Context, p *authz.Principal, eventID uuid.UUID) ([]Day, error) {
	if _, err := s.visible(ctx, p, eventID); err != nil {
		return nil, err
	}
	return s.store.ListDays(ctx, eventID)
}

func (s *service) ListDaysLifecycle(ctx context.Context, p authz.Principal, eventID uuid.UUID, visibility lifecycle.Visibility) ([]Day, error) {
	ev, err := s.store.GetIncludingArchived(ctx, eventID)
	if err != nil {
		return nil, err
	}
	if !s.authz.Allow(p, s.eventResource(ev, authz.TypeEventDay), authz.Delete) {
		return nil, ErrForbidden
	}
	return s.store.ListDaysLifecycle(ctx, eventID, visibility)
}

func (s *service) GetDay(ctx context.Context, p *authz.Principal, id uuid.UUID) (Day, error) {
	day, err := s.store.GetDay(ctx, id)
	if err != nil {
		return Day{}, err
	}
	if err := s.parentVisible(ctx, p, day.EventID); err != nil {
		return Day{}, err
	}
	return day, nil
}

func (s *service) CreateDay(ctx context.Context, p authz.Principal, d Day) (Day, error) {
	if d.EventID == uuid.Nil {
		return Day{}, fieldRequired("eventId")
	}
	ev, err := s.eventOf(ctx, d.EventID)
	if err != nil {
		return Day{}, err
	}
	if err := s.hidden(p, ev); err != nil {
		return Day{}, err
	}
	if !s.authz.Allow(p, s.eventResource(ev, authz.TypeEventDay), authz.Create) {
		return Day{}, ErrForbidden
	}
	return s.store.CreateDay(ctx, d)
}

func (s *service) UpdateDay(ctx context.Context, p authz.Principal, id uuid.UUID, d Day) (Day, error) {
	existing, err := s.store.GetDay(ctx, id)
	if err != nil {
		return Day{}, err
	}
	ev, err := s.eventOf(ctx, existing.EventID)
	if err != nil {
		return Day{}, err
	}
	if err := s.hidden(p, ev); err != nil {
		return Day{}, err
	}
	if !s.authz.Allow(p, s.eventResource(ev, authz.TypeEventDay), authz.Update) {
		return Day{}, ErrForbidden
	}
	d.ID = existing.ID
	d.EventID = existing.EventID
	return s.store.UpdateDay(ctx, d)
}

func (s *service) DeleteDay(ctx context.Context, p authz.Principal, id uuid.UUID) error {
	existing, err := s.store.GetDayIncludingArchived(ctx, id)
	if err != nil {
		return err
	}
	ev, err := s.store.GetIncludingArchived(ctx, existing.EventID)
	if err != nil {
		return err
	}
	if err := s.hidden(p, ev); err != nil {
		return err
	}
	if !s.authz.Allow(p, s.eventResource(ev, authz.TypeEventDay), authz.Delete) {
		return ErrForbidden
	}
	withForms, err := s.daySessionForms(ctx, id)
	if err != nil {
		return err
	}
	if err := s.store.ArchiveDay(ctx, id, lifecycle.ActorID(p.ID)); err != nil {
		return err
	}
	// The day's Sessions release their forms' links with it.
	if existing.ArchivedAt == nil && len(withForms) > 0 {
		s.syncEventFormsOf(ctx, ev.ID)
	}
	return nil
}

// daySessionForms are the day's current Sessions that have a feedback
// form, the day archived or not.
func (s *service) daySessionForms(ctx context.Context, dayID uuid.UUID) ([]Session, error) {
	sessions, err := s.store.ListSessionsLifecycle(ctx, dayID, lifecycle.CurrentOnly)
	if err != nil {
		return nil, err
	}
	out := sessions[:0:0]
	for _, sess := range sessions {
		if sess.FeedbackFormURL != "" {
			out = append(out, sess)
		}
	}
	return out, nil
}

func (s *service) RestoreDay(ctx context.Context, p authz.Principal, id uuid.UUID) (_ Day, err error) {
	defer func() { err = s.shownTo(ctx, &p, err) }()
	existing, err := s.store.GetDayIncludingArchived(ctx, id)
	if err != nil {
		return Day{}, err
	}
	ev, err := s.store.GetIncludingArchived(ctx, existing.EventID)
	if err != nil {
		return Day{}, err
	}
	if err := s.hidden(p, ev); err != nil {
		return Day{}, err
	}
	if !s.authz.Allow(p, s.eventResource(ev, authz.TypeEventDay), authz.Delete) {
		return Day{}, ErrForbidden
	}
	if ev.ArchivedAt != nil {
		return Day{}, ErrConflict
	}
	withForms, err := s.daySessionForms(ctx, id)
	if err != nil {
		return Day{}, err
	}
	if existing.ArchivedAt != nil {
		for _, sess := range withForms {
			if err := s.checkSessionFormPlace(ctx, sess); err != nil {
				return Day{}, err
			}
		}
	}
	if err := s.store.RestoreDay(ctx, id); err != nil {
		return Day{}, err
	}
	if len(withForms) > 0 {
		s.syncEventFormsOf(ctx, ev.ID)
	}
	return s.store.GetDay(ctx, id)
}

func (s *service) ListSessions(ctx context.Context, p *authz.Principal, eventDayID uuid.UUID) ([]Session, error) {
	if _, err := s.GetDay(ctx, p, eventDayID); err != nil {
		return nil, err
	}
	return s.store.ListSessions(ctx, eventDayID)
}

func (s *service) ListSessionsLifecycle(ctx context.Context, p authz.Principal, eventDayID uuid.UUID, visibility lifecycle.Visibility) ([]Session, error) {
	day, err := s.store.GetDayIncludingArchived(ctx, eventDayID)
	if err != nil {
		return nil, err
	}
	ev, err := s.store.GetIncludingArchived(ctx, day.EventID)
	if err != nil {
		return nil, err
	}
	if !s.authz.Allow(p, s.eventResource(ev, authz.TypeSession), authz.Delete) {
		return nil, ErrForbidden
	}
	return s.store.ListSessionsLifecycle(ctx, eventDayID, visibility)
}

func (s *service) GetSession(ctx context.Context, p *authz.Principal, id uuid.UUID) (Session, error) {
	sess, err := s.store.GetSession(ctx, id)
	if err != nil {
		return Session{}, err
	}
	day, err := s.store.GetDayIncludingArchived(ctx, sess.EventDayID)
	if err != nil {
		return Session{}, err
	}
	if err := s.parentVisible(ctx, p, day.EventID); err != nil {
		return Session{}, err
	}
	return sess, nil
}

func (s *service) CurrentSession(ctx context.Context, p *authz.Principal, eventDayID uuid.UUID, at time.Time) (Current, error) {
	if _, err := s.GetDay(ctx, p, eventDayID); err != nil {
		return Current{}, err
	}
	sessions, err := s.store.ListSessions(ctx, eventDayID)
	if err != nil {
		return Current{}, err
	}
	return ResolveCurrent(sessions, at), nil
}

func (s *service) sessionEvent(ctx context.Context, eventDayID uuid.UUID) (Event, error) {
	day, err := s.store.GetDay(ctx, eventDayID)
	if err != nil {
		return Event{}, err
	}
	return s.eventOf(ctx, day.EventID)
}

func (s *service) CreateSession(ctx context.Context, p authz.Principal, sess Session) (_ Session, err error) {
	defer func() { err = s.shownTo(ctx, &p, err) }()
	if err := validateSession(sess); err != nil {
		return Session{}, err
	}
	ev, err := s.sessionEvent(ctx, sess.EventDayID)
	if err != nil {
		return Session{}, err
	}
	if err := s.hidden(p, ev); err != nil {
		return Session{}, err
	}
	if !s.authz.Allow(p, s.eventResource(ev, authz.TypeSession), authz.Create) {
		return Session{}, ErrForbidden
	}
	if sess, err = sess.certificateMarks(CountedByDefault(sess.SessionType), false); err != nil {
		return Session{}, err
	}
	sess.FeedbackFormURL, sess.FeedbackFormAlias = strings.TrimSpace(sess.FeedbackFormURL), strings.TrimSpace(sess.FeedbackFormAlias)
	if err := s.checkSessionFormPlace(ctx, sess); err != nil {
		return Session{}, err
	}
	s.guardSessionForm(&sess)
	created, err := s.store.CreateSession(ctx, sess)
	if err == nil && created.FeedbackFormURL != "" {
		s.syncSessionForms(ctx, created.EventDayID)
	}
	return created, err
}

// syncSessionForms syncs the form links of the Event the day belongs to.
func (s *service) syncSessionForms(ctx context.Context, eventDayID uuid.UUID) {
	day, err := s.store.GetDayIncludingArchived(ctx, eventDayID)
	if err != nil {
		return
	}
	s.syncEventFormsOf(ctx, day.EventID)
}

func (s *service) UpdateSession(ctx context.Context, p authz.Principal, id uuid.UUID, sess Session, cancelled *bool, feedback SessionFeedback) (_ Session, err error) {
	defer func() { err = s.shownTo(ctx, &p, err) }()
	existing, err := s.store.GetSession(ctx, id)
	if err != nil {
		return Session{}, err
	}
	ev, err := s.sessionEvent(ctx, existing.EventDayID)
	if err != nil {
		return Session{}, err
	}
	if err := s.hidden(p, ev); err != nil {
		return Session{}, err
	}
	if !s.authz.Allow(p, s.eventResource(ev, authz.TypeSession), authz.Update) {
		return Session{}, ErrForbidden
	}
	sess.ID = existing.ID
	sess.EventDayID = existing.EventDayID
	sess.Cancelled = existing.Cancelled
	if cancelled != nil {
		sess.Cancelled = *cancelled
	}
	if sess, err = feedback.apply(sess, existing); err != nil {
		return Session{}, err
	}
	if sess, err = sess.certificateMarks(existing.CertificateCounted, existing.CertificateRequired); err != nil {
		return Session{}, err
	}
	if err := validateSession(sess); err != nil {
		return Session{}, err
	}
	formChanged := sess.FeedbackFormURL != existing.FeedbackFormURL || sess.FeedbackFormAlias != existing.FeedbackFormAlias
	sess.formGuard = nil
	if formChanged {
		if err := s.checkSessionFormPlace(ctx, sess); err != nil {
			return Session{}, err
		}
		s.guardSessionForm(&sess)
	}
	updated, err := s.store.UpdateSession(ctx, sess)
	// The title labels the Session's link.
	if err == nil && (formChanged || (sess.FeedbackFormURL != "" && sess.Title != existing.Title)) {
		s.syncSessionForms(ctx, updated.EventDayID)
	}
	return updated, err
}

func (s *service) DeleteSession(ctx context.Context, p authz.Principal, id uuid.UUID) error {
	existing, err := s.store.GetSessionIncludingArchived(ctx, id)
	if err != nil {
		return err
	}
	day, err := s.store.GetDayIncludingArchived(ctx, existing.EventDayID)
	if err != nil {
		return err
	}
	ev, err := s.store.GetIncludingArchived(ctx, day.EventID)
	if err != nil {
		return err
	}
	if err := s.hidden(p, ev); err != nil {
		return err
	}
	if !s.authz.Allow(p, s.eventResource(ev, authz.TypeSession), authz.Delete) {
		return ErrForbidden
	}
	if err := s.store.ArchiveSession(ctx, id, lifecycle.ActorID(p.ID)); err != nil {
		return err
	}
	// An archived Session releases its form's link.
	if existing.FeedbackFormURL != "" && existing.ArchivedAt == nil {
		s.syncEventFormsOf(ctx, ev.ID)
	}
	return nil
}

func (s *service) RestoreSession(ctx context.Context, p authz.Principal, id uuid.UUID) (_ Session, err error) {
	defer func() { err = s.shownTo(ctx, &p, err) }()
	existing, err := s.store.GetSessionIncludingArchived(ctx, id)
	if err != nil {
		return Session{}, err
	}
	day, err := s.store.GetDayIncludingArchived(ctx, existing.EventDayID)
	if err != nil {
		return Session{}, err
	}
	ev, err := s.store.GetIncludingArchived(ctx, day.EventID)
	if err != nil {
		return Session{}, err
	}
	if err := s.hidden(p, ev); err != nil {
		return Session{}, err
	}
	if !s.authz.Allow(p, s.eventResource(ev, authz.TypeSession), authz.Delete) {
		return Session{}, ErrForbidden
	}
	if ev.ArchivedAt != nil || day.ArchivedAt != nil {
		return Session{}, ErrConflict
	}
	// The archived row is not the caller's input: a Session written before
	// today's rules (its end before its start) conflicts with them, as an
	// archived parent does.
	if validateSession(existing) != nil {
		return Session{}, ErrConflict
	}
	// Its form was released when it was archived: one taken since by
	// another place keeps it archived.
	if existing.ArchivedAt != nil {
		if err := s.checkSessionFormPlace(ctx, existing); err != nil {
			return Session{}, err
		}
	}
	if err := s.store.RestoreSession(ctx, id); err != nil {
		return Session{}, err
	}
	if existing.FeedbackFormURL != "" {
		s.syncEventFormsOf(ctx, ev.ID)
	}
	return s.store.GetSession(ctx, id)
}

// fieldRequired names the body's field that was left empty.
func fieldRequired(field string) error {
	return &InvalidError{Code: "field_required", Fields: map[string]any{"field": field}}
}

// validateDates refuses an Event that ends before it starts.
func validateDates(e Event) error {
	if e.StartDate != nil && e.EndDate != nil && e.EndDate.Before(*e.StartDate) {
		return &InvalidError{Code: "event_dates_invalid"}
	}
	return nil
}

func sameTime(a, b *time.Time) bool {
	return a == b || (a != nil && b != nil && a.Equal(*b))
}

func validateSession(sess Session) error {
	switch {
	case sess.EventDayID == uuid.Nil:
		return fieldRequired("eventDayId")
	case sess.Title == "":
		return fieldRequired("title")
	case sess.SpeakerName == "":
		return fieldRequired("speakerName")
	case sess.SessionType == "":
		return fieldRequired("sessionType")
	case sess.StartTime != nil && sess.EndTime != nil && !sess.EndTime.After(*sess.StartTime):
		return &InvalidError{Code: "session_times_invalid"}
	}
	return nil
}

func (s *service) ListBySeason(ctx context.Context, seasonID uuid.UUID) ([]Event, error) {
	events, err := s.store.ListBySeason(ctx, seasonID)
	if err != nil {
		return nil, err
	}
	return s.publishAll(events), nil
}

func (s *service) AssignSeason(ctx context.Context, p authz.Principal, eventID uuid.UUID, seasonID *uuid.UUID) (Event, error) {
	existing, err := s.store.Get(ctx, eventID)
	if err != nil {
		return Event{}, err
	}
	if err := s.hidden(p, existing); err != nil {
		return Event{}, err
	}
	if !s.authz.Allow(p, s.eventResource(existing, authz.TypeEvent), authz.Update) {
		return Event{}, ErrForbidden
	}
	updated, err := s.store.SetSeason(ctx, eventID, seasonID)
	return s.detail(ctx, updated, err)
}

// onUnlessOff is a switch that is on unless it says off: nil is on.
func onUnlessOff(v *bool) *bool {
	on := v == nil || *v
	return &on
}
