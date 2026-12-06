package news

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// MediaStore reads Media in one query (media.PostgresStore).
type MediaStore interface {
	GetMany(ctx context.Context, ids []uuid.UUID) ([]media.Media, error)
}

// LinkedMedia reads the Media a News's versions link (PostgresStore).
type LinkedMedia interface {
	LinkedMedia(ctx context.Context, newsID uuid.UUID) ([]uuid.UUID, error)
}

// MediaLookup is core's MediaCheck (ticket 11, docs/news-workflow.md
// "Media"): a version may name a Media of the purpose news_image (cover,
// gallery, body, share image) or news_file (attachment) that can still be
// linked, and that the caller uploaded themselves or that a version of the
// same News already links (a restore, an edit of another's version: the
// Team's Leader edits the member's draft). Anything else is left out of
// the answer: another person's Media, a Media of another purpose, an
// archived, purged or expired one, one that does not exist. The answer
// never says which.
type MediaLookup struct {
	Media     MediaStore
	Linked    LinkedMedia
	Addresses media.Addresses
	Now       func() time.Time
}

// NewsMedia answers MediaCheck.
func (l MediaLookup) NewsMedia(ctx context.Context, q MediaQuery) (map[uuid.UUID]MediaRef, error) {
	out := map[uuid.UUID]MediaRef{}
	caller, err := uuid.Parse(q.Principal.ID)
	if err != nil || q.Principal.ServiceAccount || q.Principal.Product != "" || len(q.IDs) == 0 {
		return out, nil
	}
	linked := map[uuid.UUID]bool{}
	removed := map[uuid.UUID]bool{}
	if q.NewsID != nil && l.Linked != nil {
		ids, err := l.Linked.LinkedMedia(ctx, *q.NewsID)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			linked[id] = true
		}
		// A Media YK took off the News never comes back to it, even
		// from the person who uploaded it ("Görseli kaldır").
		if r, ok := l.Linked.(RemovedMediaReader); ok {
			ids, err := r.RemovedMedia(ctx, *q.NewsID)
			if err != nil {
				return nil, err
			}
			for _, id := range ids {
				removed[id] = true
			}
		}
	}
	found, err := l.Media.GetMany(ctx, q.IDs)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if l.Now != nil {
		now = l.Now()
	}
	for _, m := range found {
		if m.Purpose != media.PurposeNewsImage && m.Purpose != media.PurposeNewsFile {
			continue
		}
		if m.UploadedBy != caller && !linked[m.ID] || removed[m.ID] {
			continue
		}
		ref := MediaRef{ID: m.ID, Image: m.Purpose == media.PurposeNewsImage, Name: m.Name,
			Scanning: m.Status == media.StatusScanning, Rejected: m.Status == media.StatusRejected}
		// A file the scan rejected is answered as such (its object is
		// gone, so it is no longer linkable): the writer is told why.
		if !ref.Rejected && !m.Linkable(now) {
			continue
		}
		switch {
		case !m.Servable() || m.Key == "":
		case ref.Image:
			if page, ok := l.Addresses.LinkedSizes(media.LinkedImageOf(m))[media.SizePage]; ok {
				ref.URL = page.URL
			}
		default:
			ref.URL = l.Addresses.Object(m.Key)
		}
		out[m.ID] = ref
	}
	return out, nil
}

// PageAddress answers PageAddresser: the page-size address an image of
// the News purposes has, whatever its state now (a body named it while it
// could be served).
func (l MediaLookup) PageAddress(ctx context.Context, id uuid.UUID) (string, error) {
	found, err := l.Media.GetMany(ctx, []uuid.UUID{id})
	if err != nil {
		return "", err
	}
	for _, m := range found {
		if m.Purpose != media.PurposeNewsImage || m.Key == "" {
			continue
		}
		if page, ok := l.Addresses.LinkedSizes(media.LinkedImageOf(m))[media.SizePage]; ok {
			return page.URL, nil
		}
	}
	return "", nil
}

// NewsAuthor answers media.NewsAuthors: whether p writes News now (the
// News purposes' upload rule, authz.MediaUploaderNewsAuthor). A person
// with news:manage, or who writes some Team's News (Capabilities'
// writableTeams: a Leader, or a member of a Team that lets its members
// write); never while NEWS_WORKFLOW is off, never a service account, and
// not when Keycloak cannot be read.
func (s *Service) NewsAuthor(ctx context.Context, p authz.Principal) bool {
	if !s.Enabled() {
		return false
	}
	caps, err := s.CapabilitiesFor(ctx, p)
	if err != nil {
		return caps.CanManage
	}
	return caps.CanManage || len(caps.WritableTeams) > 0
}
