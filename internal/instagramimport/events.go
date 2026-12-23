package instagramimport

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// EventService is what the import asks of the Event service: the same
// writes the panel's routes make.
type EventService interface {
	Create(ctx context.Context, p authz.Principal, in event.Event) (event.Event, error)
	AddImages(ctx context.Context, p authz.Principal, id uuid.UUID, ids []uuid.UUID) (event.Event, error)
	Organizers(ctx context.Context, p authz.Principal, id uuid.UUID) (event.Organizers, error)
	SetOrganizers(ctx context.Context, p authz.Principal, id uuid.UUID, in event.OrganizersInput) (event.Organizers, error)
	Publish(ctx context.Context, p authz.Principal, id uuid.UUID, notifyTickets bool) (event.Event, error)
}

// EventReader reads an Event as stored, archived or not (the event store).
type EventReader interface {
	GetIncludingArchived(ctx context.Context, id uuid.UUID) (event.Event, error)
}

// MediaReader reads a Media's record (the media store): a gallery image's
// name.
type MediaReader interface {
	Get(ctx context.Context, id uuid.UUID) (media.Media, error)
}

// EventImport writes the plan's Events. Each new Event is created as a
// draft (nobody outside its editors sees it), gets its gallery and
// Co-organizer teams, and is published last: a run cut off halfway leaves a
// draft, which the next run finishes. An Event already published or
// cancelled, or deleted since, is left as it is: what the panel changed
// after the import stays.
type EventImport struct {
	Events EventService
	Stored EventReader
	Media  MediaReader
	// Upload uploads the images; a dry run never calls it.
	Upload *Uploader
	// Actor is the importing person: the Events' publisher and the Media's
	// uploader.
	Actor authz.Principal
	// CoOrganizers writes the Co-organizer teams. Off
	// (EVENT_CO_ORGANIZERS_WRITE off), they are counted as left out.
	CoOrganizers bool
	// KnownTeam tells whether a Co-organizer team is a Team of the realm.
	// Every team of the plan is checked before anything is written, whether
	// the teams are written or not: an unknown one stops the run, never
	// dropped quietly. Nil (no Keycloak) refuses a plan that names a team.
	KnownTeam func(code string) bool
	// OptionalTeams are Co-organizer codes (upper case) that, when not a
	// Team of the realm, are left out with a warning instead of stopping the
	// run: a team whose Group may not exist (Biz Bize,
	// SOCILAB). Any other unknown code stops it.
	OptionalTeams map[string]bool
	// Since leaves out the Events that start before it; zero leaves out none.
	Since time.Time
	// Logf hears one line per Event written: its id and counts, never its
	// name, text or place.
	Logf func(format string, args ...any)
}

// EventReport counts what a run did, or a dry run would do.
type EventReport struct {
	// Plan is the plan's Events; BeforeSince those left out by Since.
	Plan        int
	BeforeSince int
	// Create are the Events not in core yet; Finish the drafts an earlier
	// run left, finished now.
	Create int
	Finish int
	// Done are already published or cancelled, Archived deleted since:
	// both left as they are.
	Done     int
	Archived int
	// Images are the images to upload (a dry run) or uploaded.
	Images int
	// Teams are the Co-organizer teams to write or written; TeamsLeftOut
	// those not written while EVENT_CO_ORGANIZERS_WRITE is off.
	Teams        int
	TeamsLeftOut int
	// TeamsUnknown are the optional teams left out because they are not
	// Teams of the realm, UnknownCodes their codes.
	TeamsUnknown int
	UnknownCodes []string
	// FoundCodes are the plan's Co-organizer codes that are Teams of the
	// realm (checked live), each once.
	FoundCodes []string
}

// Run imports plan's Events, or with apply false only counts what it would
// do and writes nothing. The first error stops it; the same run again goes
// on from there.
func (im *EventImport) Run(ctx context.Context, plan Plan, apply bool) (EventReport, error) {
	r := EventReport{Plan: len(plan.Events)}
	if apply && im.Upload == nil {
		return r, errors.New("instagram import: no uploader to apply with")
	}
	var events []Event
	for _, e := range plan.Events {
		if !im.Since.IsZero() && e.Start.Before(im.Since) {
			r.BeforeSince++
			continue
		}
		events = append(events, e)
	}
	events, err := im.checkTeams(events, &r)
	if err != nil {
		return r, err
	}
	for _, e := range events {
		stored, err := im.Stored.GetIncludingArchived(ctx, e.ID)
		switch {
		case errors.Is(err, event.ErrNotFound):
			r.Create++
			r.Images += len(e.Images())
			im.countTeams(&r, e)
			if apply {
				if err := im.create(ctx, e); err != nil {
					return r, err
				}
			}
		case err != nil:
			return r, fmt.Errorf("event %s: read: %w", e.ID, err)
		case stored.ArchivedAt != nil:
			r.Archived++
		case stored.Status != event.StatusDraft:
			r.Done++
		default:
			missing, err := im.missingGallery(ctx, e, stored)
			if err != nil {
				return r, err
			}
			r.Finish++
			r.Images += len(missing)
			im.countTeams(&r, e)
			if apply {
				if err := im.Upload.Reserve(ctx, len(missing)); err != nil {
					return r, fmt.Errorf("event %s: pace: %w", e.ID, err)
				}
				if err := im.finish(ctx, e, "finished", missing, stored.CoverImageID != nil); err != nil {
					return r, err
				}
			}
		}
	}
	return r, nil
}

func (im *EventImport) countTeams(r *EventReport, e Event) {
	if im.CoOrganizers {
		r.Teams += len(e.Teams)
	} else {
		r.TeamsLeftOut += len(e.Teams)
	}
}

// ErrUnknownTeam refuses a plan naming a Co-organizer team that is not a
// Team of the realm (or that cannot be checked).
var ErrUnknownTeam = fmt.Errorf("%w: unknown co-organizer team", ErrPlan)

// checkTeams refuses the run before anything is written when a
// Co-organizer team of the plan is not a Team of the realm, unless it is an
// optional one: that one is taken out of the Events (counted in r) and the
// Events answered are those to write.
func (im *EventImport) checkTeams(events []Event, r *EventReport) ([]Event, error) {
	var unknown []string
	out := make([]Event, 0, len(events))
	for _, e := range events {
		var teams []string
		for _, code := range e.Teams {
			if im.KnownTeam != nil && im.KnownTeam(code) {
				teams = append(teams, code)
				if !slices.Contains(r.FoundCodes, code) {
					r.FoundCodes = append(r.FoundCodes, code)
				}
				continue
			}
			if im.OptionalTeams[strings.ToUpper(code)] {
				r.TeamsUnknown++
				if !slices.Contains(r.UnknownCodes, code) {
					r.UnknownCodes = append(r.UnknownCodes, code)
				}
				continue
			}
			if im.KnownTeam == nil {
				unknown = append(unknown, fmt.Sprintf("event %s: co-organizer team %s cannot be checked (no Keycloak)", e.ID, code))
			} else {
				unknown = append(unknown, fmt.Sprintf("event %s: co-organizer team %s is not a Team of the realm", e.ID, code))
			}
		}
		e.Teams = teams
		out = append(out, e)
	}
	if len(unknown) > 0 {
		return nil, fmt.Errorf("%w (%d problems):\n  %s", ErrUnknownTeam, len(unknown), strings.Join(unknown, "\n  "))
	}
	return out, nil
}

// create creates e as a draft with its cover, then finishes it. The pace
// for all its images is waited for first: the draft is not left waiting
// for the window halfway through its gallery.
func (im *EventImport) create(ctx context.Context, e Event) error {
	if err := im.Upload.Reserve(ctx, len(e.Images())); err != nil {
		return fmt.Errorf("event %s: pace: %w", e.ID, err)
	}
	var cover *uuid.UUID
	if e.Cover != nil {
		id, err := im.Upload.Upload(ctx, media.PurposeEventCover, *e.Cover)
		if err != nil {
			return fmt.Errorf("event %s: cover: %w", e.ID, err)
		}
		cover = &id
	}
	start := e.Start
	welcome, recorded, summary := false, false, false
	_, err := im.Events.Create(ctx, im.Actor, event.Event{
		ID:          e.ID,
		Name:        e.Name,
		Description: e.Description,
		Location:    e.Location,
		OwnerTeam:   OwnerTeam,
		// A draft until its gallery and teams are in: published last.
		Status:    event.StatusDraft,
		StartDate: &start,
		EndDate:   e.End,
		// No mail of any kind: no feedback request, no attendance mails.
		// The Event has no form, no capacity and no Ticket.
		FeedbackAutoSend:       false,
		AttendanceWelcomeMail:  &welcome,
		AttendanceRecordedMail: &recorded,
		AttendanceSummaryMail:  &summary,
		CoverImageID:           cover,
	})
	if err != nil {
		return fmt.Errorf("event %s: create: %w", e.ID, err)
	}
	return im.finish(ctx, e, "created", e.Gallery, cover != nil)
}

// finish uploads and adds the gallery images missing, writes the
// Co-organizer teams and publishes the draft.
func (im *EventImport) finish(ctx context.Context, e Event, what string, missing []Image, cover bool) error {
	// Each image joins the gallery as soon as it is stored: a run cut off
	// halfway leaves no image behind that the next run would upload again.
	added := 0
	for _, img := range missing {
		id, err := im.Upload.Upload(ctx, media.PurposeEventGallery, img)
		if err != nil {
			return fmt.Errorf("event %s: gallery: %w", e.ID, err)
		}
		if _, err := im.Events.AddImages(ctx, im.Actor, e.ID, []uuid.UUID{id}); err != nil {
			return fmt.Errorf("event %s: gallery: %w", e.ID, err)
		}
		added++
	}
	teams := 0
	if im.CoOrganizers && len(e.Teams) > 0 {
		current, err := im.Events.Organizers(ctx, im.Actor, e.ID)
		if err != nil {
			return fmt.Errorf("event %s: co-organizers: %w", e.ID, err)
		}
		if !sameTeams(current.Teams, e.Teams) {
			in := event.OrganizersInput{}
			for _, code := range e.Teams {
				visibility := event.VisibilityCoOrganizer
				in.Teams = append(in.Teams, event.OrganizerTeamInput{Code: code, Visibility: &visibility})
			}
			for _, person := range current.People {
				in.People = append(in.People, person.ID)
			}
			if _, err := im.Events.SetOrganizers(ctx, im.Actor, e.ID, in); err != nil {
				return fmt.Errorf("event %s: co-organizers: %w", e.ID, err)
			}
		}
		teams = len(e.Teams)
	}
	// notifyTickets false: there is no Ticket, and nothing is queued.
	if _, err := im.Events.Publish(ctx, im.Actor, e.ID, false); err != nil {
		return fmt.Errorf("event %s: publish: %w", e.ID, err)
	}
	if im.Logf != nil {
		coverCount := 0
		if cover {
			coverCount = 1
		}
		im.Logf("event %s %s: cover %d, gallery +%d, co-organizer teams %d", e.ID, what, coverCount, added, teams)
	}
	return nil
}

// missingGallery are e's gallery images a draft of an earlier run does not
// have yet, found by their Media's names.
func (im *EventImport) missingGallery(ctx context.Context, e Event, stored event.Event) ([]Image, error) {
	have := make(map[string]bool, len(stored.Images))
	for _, g := range stored.Images {
		m, err := im.Media.Get(ctx, g.ID)
		if err != nil {
			return nil, fmt.Errorf("event %s: gallery image %s: %w", e.ID, g.ID, err)
		}
		have[m.Name] = true
	}
	var missing []Image
	for _, img := range e.Gallery {
		if !have[img.Name] {
			missing = append(missing, img)
		}
	}
	return missing, nil
}

// sameTeams reports whether the Event's Co-organizer teams are the plan's,
// all shown as co_organizer.
func sameTeams(current []event.OrganizerTeam, planned []string) bool {
	if len(current) != len(planned) {
		return false
	}
	have := make([]string, 0, len(current))
	for _, t := range current {
		if t.Visibility != event.VisibilityCoOrganizer {
			return false
		}
		have = append(have, strings.ToUpper(t.Code))
	}
	want := make([]string, 0, len(planned))
	for _, code := range planned {
		want = append(want, strings.ToUpper(code))
	}
	sort.Strings(have)
	sort.Strings(want)
	for i := range have {
		if have[i] != want[i] {
			return false
		}
	}
	return true
}
