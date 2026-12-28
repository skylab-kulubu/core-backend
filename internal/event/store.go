package event

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
)

var (
	ErrNotFound  = errors.New("event: not found")
	ErrForbidden = errors.New("event: forbidden")
	ErrInvalid   = errors.New("event: invalid")
	ErrConflict  = errors.New("event: conflict")
	// ErrMediaTeamMismatch refuses a Media another Owner team's Event uses
	// (Team media library). It comes in a *media.LinkRefusal.
	ErrMediaTeamMismatch = fmt.Errorf("event: the Media is used on another Owner team's Event: %w", ErrForbidden)
)

type Store interface {
	// List reads the current Events, drafts left out (ADR 0066): a list
	// that may show a draft reads ListIncludingDrafts and decides who sees
	// each one (VisibleTo).
	List(ctx context.Context, ownerTeam string, activeOnly bool) ([]Event, error)
	// ListIncludingDrafts reads the current Events in every status.
	ListIncludingDrafts(ctx context.Context, ownerTeam string) ([]Event, error)
	// ListLifecycle reads Events by their lifecycle, in every status.
	ListLifecycle(ctx context.Context, ownerTeam string, visibility lifecycle.Visibility) ([]Event, error)
	// ListTeam reads the current Events team names as their Owner team or
	// as one of their Co-organizer teams shown outside the panel
	// (visibility co_organizer; a helper team is never matched), drafts
	// only with drafts (docs/co-organizers.md, ?team=).
	ListTeam(ctx context.Context, team string, activeOnly, drafts bool) ([]Event, error)
	// ListPast reads the ended Events anyone may see (published or
	// cancelled, current, EndsAt not after now), of q's team and Season,
	// newest first by start (end when there is none) and then id, after
	// q.Before, at most q.Limit (docs/public-events.md).
	ListPast(ctx context.Context, q PastQuery) ([]Event, error)
	// ListCalendar reads the Events of the calendar feed: anyone may see
	// them (published or cancelled, current), they have a start and have
	// not ended, or ended within CalendarPastWindow; of q's team and
	// Season, by start, at most limit. Beyond limit the ones not ended stay
	// (the nearest first) and the ended ones go (the oldest first).
	ListCalendar(ctx context.Context, q CalendarQuery, limit int) ([]Event, error)
	Get(ctx context.Context, id uuid.UUID) (Event, error)
	GetIncludingArchived(ctx context.Context, id uuid.UUID) (Event, error)
	Create(ctx context.Context, e Event) (Event, error)
	Update(ctx context.Context, e Event) (Event, error)
	// Copy writes the plan's copy in one transaction: the Event, its door
	// staff, days, Sessions, Event template binding and Competitions, and
	// its cover. It answers the parts it left out (skipped). ErrConflict
	// when the copy's id is taken.
	Copy(ctx context.Context, plan CopyPlan) (Event, []string, error)
	Archive(ctx context.Context, id uuid.UUID, actorID *uuid.UUID) error
	// ArchiveDraft archives the Event only while it is a draft, in one
	// conditional write: ErrNotDraft when it is published or cancelled (an
	// Event archived already stays as it is, as with Archive).
	ArchiveDraft(ctx context.Context, id uuid.UUID, actorID *uuid.UUID) error
	// Restore brings the archived Event back. With a guard (the service's;
	// nil for none) it applies the one-place rule again inside its write,
	// under each form's lock, as Create and Update do.
	Restore(ctx context.Context, id uuid.UUID, guard *formGuard) error
	AddImages(ctx context.Context, eventID uuid.UUID, ids []uuid.UUID) (Event, error)
	RemoveImages(ctx context.Context, eventID uuid.UUID, ids []uuid.UUID) (Event, error)
	// ListFiles reads the Event's files and videos, each list in its
	// organizers' order (empty lists, never nil). Get leaves them out: it
	// answers their counts alone.
	ListFiles(ctx context.Context, eventID uuid.UUID) (files, videos []MediaItem, err error)
	// AddFiles appends the Media to the Event's list, in the order given,
	// leaving out those already in it.
	AddFiles(ctx context.Context, eventID uuid.UUID, list MediaList, ids []uuid.UUID) (Event, error)
	// RemoveFiles removes the Media from the Event's list: all of them, or,
	// when one is not in it, none (ErrNotFound).
	RemoveFiles(ctx context.Context, eventID uuid.UUID, list MediaList, ids []uuid.UUID) (Event, error)
	// OrderFiles puts the Event's list in the order of ids, which name each
	// of its items once: ErrConflict when they are not the list's items.
	OrderFiles(ctx context.Context, eventID uuid.UUID, list MediaList, ids []uuid.UUID) (Event, error)
	// SetVideoPoster links the poster Media to the Event's video, in place
	// of the one it had, or clears it (nil): ErrNotFound when the Event
	// does not list the video. A poster is written only while the video's
	// poster, read under the Event's lock, is still was: the one (nil for
	// none) the caller decided the poster's checks against. ErrConflict
	// when it changed meanwhile.
	SetVideoPoster(ctx context.Context, eventID, videoID uuid.UUID, posterID, was *uuid.UUID) (Event, error)
	// TeamsUsingMedia returns the Owner teams of the Events, archived ones
	// included, that use the Media as their cover, in their gallery, among
	// their files or videos, or as a video's poster, leaving out the Event
	// except.
	TeamsUsingMedia(ctx context.Context, mediaID, except uuid.UUID) ([]string, error)
	GetDay(ctx context.Context, id uuid.UUID) (Day, error)
	GetDayIncludingArchived(ctx context.Context, id uuid.UUID) (Day, error)
	CreateDay(ctx context.Context, d Day) (Day, error)
	ListDays(ctx context.Context, eventID uuid.UUID) ([]Day, error)
	ListDaysLifecycle(ctx context.Context, eventID uuid.UUID, visibility lifecycle.Visibility) ([]Day, error)
	UpdateDay(ctx context.Context, d Day) (Day, error)
	ArchiveDay(ctx context.Context, id uuid.UUID, actorID *uuid.UUID) error
	RestoreDay(ctx context.Context, id uuid.UUID) error
	// ListBySeason reads the Season's current Events, drafts left out.
	ListBySeason(ctx context.Context, seasonID uuid.UUID) ([]Event, error)
	// Publish publishes the draft (published_at/by, by nil when unknown):
	// one UPDATE that changes it only while it is a current draft with a
	// name, a location and a start date. False when it changed nothing.
	// With notifyTickets, while the new Ticket's Notification is on, the
	// same transaction queues the Notification of each of the Event's
	// Tickets (ticket_notifications; a row already queued stays). The
	// memory store keeps no Tickets and queues nothing.
	Publish(ctx context.Context, id uuid.UUID, by *uuid.UUID, notifyTickets bool) (bool, error)
	// Unpublish makes the published Event a draft again: one UPDATE that
	// changes it only while it is current, published, and has no Ticket
	// (check-ins hang off Tickets) and no current Competitor. When it is
	// still current and published it says why: ErrHasTickets or
	// ErrHasCompetitors. False when it changed nothing.
	Unpublish(ctx context.Context, id uuid.UUID) (bool, error)
	// Cancel cancels the published Event (cancelled_at/by, by nil when
	// unknown, and the reason): one UPDATE that changes it only while it is
	// current, published and not ended, and in the same transaction cancels
	// its current Competitions not cancelled already, keeping their earlier
	// status. False when it changed nothing.
	// With notify it queues the Ticket holders' mail in the same
	// transaction and marks the cancellation notified.
	Cancel(ctx context.Context, id uuid.UUID, by *uuid.UUID, reason string, notify bool) (bool, error)
	// Uncancel publishes the cancelled Event again: one UPDATE that changes
	// it only while it is current and cancelled, clears the cancellation,
	// and in the same transaction brings back the Competitions its
	// cancellation cancelled to their earlier status. False when it changed
	// nothing.
	// With notify, and only when the cancellation was mailed, it queues
	// the reinstated mail after the cancellation's; it always clears the
	// mark. by goes to those Competitions' lifecycle record.
	Uncancel(ctx context.Context, id uuid.UUID, by *uuid.UUID, notify bool) (bool, error)
	SetSeason(ctx context.Context, eventID uuid.UUID, seasonID *uuid.UUID) (Event, error)
	SetMailListID(ctx context.Context, eventID, listID uuid.UUID) (Event, error)
	GetSession(ctx context.Context, id uuid.UUID) (Session, error)
	GetSessionIncludingArchived(ctx context.Context, id uuid.UUID) (Session, error)
	ListSessions(ctx context.Context, eventDayID uuid.UUID) ([]Session, error)
	ListSessionsLifecycle(ctx context.Context, eventDayID uuid.UUID, visibility lifecycle.Visibility) ([]Session, error)
	CreateSession(ctx context.Context, s Session) (Session, error)
	UpdateSession(ctx context.Context, s Session) (Session, error)
	// ListSessionFeedbackForms reads the Session feedback forms of the
	// Event's current days' current Sessions (the Event archived or not),
	// or, for uuid.Nil, of every current Event's.
	ListSessionFeedbackForms(ctx context.Context, eventID uuid.UUID) ([]SessionFeedbackForm, error)
	// ListPlaces reads the places current Events with a point were held at,
	// one per name and point (the address of its latest Event), the latest
	// used first, at most limit: the Owner team's (every team's for "") and
	// drafts only with drafts.
	ListPlaces(ctx context.Context, ownerTeam string, drafts bool, limit int) ([]Place, error)
	ArchiveSession(ctx context.Context, id uuid.UUID, actorID *uuid.UUID) error
	RestoreSession(ctx context.Context, id uuid.UUID) error
	// SetCertificateRule writes the Event's certificate rule and threshold
	// and the listed Sessions' marks in one transaction: ErrNotFound when
	// the Event is not current, ErrInvalid (nothing written) when a listed
	// Session is not a current Session of the Event on a current day.
	// autoFinalize nil keeps the automatic finalization switch.
	SetCertificateRule(ctx context.Context, eventID uuid.UUID, rule string, minCount *int, autoFinalize *bool, flags []SessionCertificateFlags) error
	// SetCoOrganizers replaces the Event's Co-organizer teams and people
	// with w's in one transaction, under the Event's row lock, and answers
	// the Event (docs/co-organizers.md): ErrNotFound when it is not
	// current, ErrConflict when its Owner team is no longer w.OwnerTeam or
	// (with w.Expect) its lists are no longer w.WasTeams and w.WasPeople, an
	// *InactivePersonError for a person who is no active account. While the
	// Co-organizer mail is on (PostgresStore.NotifyCoOrganizers) it queues
	// the mail of each team and person added or removed in the same
	// transaction.
	SetCoOrganizers(ctx context.Context, w CoOrganizersWrite) (Event, error)
	// CoOrganizerPeople reads the Event's Co-organizer people with their
	// names and e-mails, by name.
	CoOrganizerPeople(ctx context.Context, eventID uuid.UUID) ([]OrganizerPerson, error)
}
