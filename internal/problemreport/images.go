package problemreport

import (
	"context"
	"reflect"
	"slices"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// NewTeamServiceWithImages enables report-scoped access to private images.
func NewTeamServiceWithImages(store TeamStore, auth *Authorizer, images media.ProblemReportImages) *TeamService {
	return &TeamService{store: store, auth: auth, images: images}
}

type imageStore interface {
	reportImages(context.Context, uuid.UUID, reportRef) ([]uuid.UUID, error)
}

// A typed nil inside a dependency interface must not enable private routes.
func wired(dep any) bool {
	v := reflect.ValueOf(dep)
	switch v.Kind() {
	case reflect.Invalid:
		return false
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return !v.IsNil()
	}
	return true
}

// WithoutImages is the same service taking no screenshots, for a core that
// cannot serve them: a report with mediaIds is refused as with
// PROBLEM_REPORT_IMAGES off, together with its other invalid fields.
func (s *Service) WithoutImages() *Service {
	if s == nil {
		return nil
	}
	text := *s
	text.images = false
	return &text
}

// ImagesEnabled reports local submission readiness. The HTTP layer also
// checks the reader and the private Media service before enabling images.
func (s *Service) ImagesEnabled() bool {
	return s != nil && s.images && wired(s.store) && wired(s.owners)
}

// ImagesEnabled checks the complete set of readers, including the current
// principal and team membership providers used by RecordAccess.
func (s *TeamService) ImagesEnabled() bool {
	return s.imageSource() != nil
}

func (s *TeamService) imageSource() imageStore {
	if s == nil || s.auth == nil || !wired(s.images) || !wired(s.auth.owners) ||
		!wired(s.auth.people) || !wired(s.auth.teams) {
		return nil
	}
	store, _ := s.store.(imageStore)
	if !wired(store) {
		return nil
	}
	return store
}

// Recheck the stored app, owner and reporter with the attachments after
// the fresh directory decision. A disappearing report grants nothing.
func (s *TeamService) readableImages(ctx context.Context, p authz.Principal, id uuid.UUID) (uuid.UUID, []uuid.UUID, error) {
	store := s.imageSource()
	if store == nil {
		return uuid.Nil, nil, media.ErrPrivateMediaDisabled
	}
	person, ref, err := s.readableReport(ctx, p, id)
	if err != nil {
		return uuid.Nil, nil, err
	}
	if ref.app != media.ProblemReportImageApp {
		return person, nil, nil
	}
	ids, err := store.reportImages(ctx, id, ref)
	if err != nil {
		return uuid.Nil, nil, err
	}
	if !validMediaIDs(ids) {
		return uuid.Nil, nil, ErrUnavailable
	}
	return person, ids, nil
}

// ImageLinks issues short-lived links only for this report's images, in
// submission order. An empty report gets an empty array.
func (s *TeamService) ImageLinks(ctx context.Context, p authz.Principal, reportID uuid.UUID) ([]media.ReadLink, error) {
	person, ids, err := s.readableImages(ctx, p, reportID)
	if err != nil {
		return nil, err
	}
	links := make([]media.ReadLink, 0, len(ids))
	for _, id := range ids {
		link, err := s.images.IssueProblemReportImageLink(ctx, reportID, id, person)
		if err != nil {
			return nil, err
		}
		links = append(links, link)
	}
	return links, nil
}

// OpenImage applies the current report decision before Media verifies
// the link's report, image, person and expiry. The caller closes Body.
func (s *TeamService) OpenImage(ctx context.Context, p authz.Principal, reportID, mediaID uuid.UUID, token, clientIP string) (media.Content, error) {
	person, ids, err := s.readableImages(ctx, p, reportID)
	if err != nil {
		return media.Content{}, err
	}
	if !slices.Contains(ids, mediaID) {
		return media.Content{}, ErrNotFound
	}
	return s.images.OpenProblemReportImage(ctx, reportID, mediaID, person, token, clientIP)
}
