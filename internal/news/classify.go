package news

import (
	"encoding/json"
	"reflect"
	"slices"

	"github.com/google/uuid"
)

// Terms are what a version shows its readers once it may go out: its
// content with YK's terms in place of the content's own (the surfaces and
// the e-mail YK kept, the publication time and the featuring YK set), less
// the sites whose Leaders took it off while it waited for its time. A
// version not approved shows its content.
func (v Version) Terms() Content {
	c := v.Content.normalized()
	if v.Approval == "" {
		return c
	}
	if v.ApprovedSurfaces != nil {
		c.Surfaces = withoutRemoved(v.ApprovedSurfaces, v.SurfaceRequests)
	}
	c.Email = v.ApprovedEmail
	c.PublishAt = v.ApprovedPublishAt
	if c.PublishAt == nil {
		c.PublishAt = v.PublishedAt
	}
	c.FeaturedUntil = v.ApprovedFeaturedUntil
	if v.FeaturedEndedAt != nil {
		c.FeaturedUntil = nil
	}
	return c
}

// Change is how a new version differs from the live one (spec §7.3): the
// fields that only narrow what readers see (Restrictive) and those that
// widen or change it (Expansive), by their JSON names.
type Change struct {
	Restrictive []string `json:"restrictive"`
	Expansive   []string `json:"expansive"`
}

// None reports that nothing readers see changed.
func (c Change) None() bool { return len(c.Restrictive) == 0 && len(c.Expansive) == 0 }

// OnlyRestrictive reports a change that only narrows: it goes live without
// YK (spec §7.3, ADR 0099).
func (c Change) OnlyRestrictive() bool { return len(c.Restrictive) > 0 && len(c.Expansive) == 0 }

// Classify sorts the change from live (its Terms) to next (spec §7.3).
// Restrictive: a surface taken off, the end brought earlier (or set where
// there was none), the featuring ended or shortened, a cover, photo, body
// image or file taken off, an e-mail request withdrawn. Every other difference is
// expansive: a text, a link, a call to action, an image or file added or
// changed, a surface added, the end moved later or cleared, an e-mail
// request made or changed, the publication time moved. The change note is
// not content. core decides; nothing the client says about the change is
// read.
func Classify(live, next Content) Change {
	live, next = live.normalized(), next.normalized()
	var out Change
	narrow := func(field string) { out.Restrictive = append(out.Restrictive, field) }
	widen := func(field string) { out.Expansive = append(out.Expansive, field) }
	same := func(a, b any) bool { return reflect.DeepEqual(a, b) }

	for _, f := range []struct {
		name string
		a, b any
	}{
		{"title", live.Title, next.Title}, {"summary", live.Summary, next.Summary}, {"body", live.Body, next.Body},
		{"links", live.Links, next.Links}, {"cta", live.CTA, next.CTA}, {"eventId", live.EventID, next.EventID},
		{"seasonId", live.SeasonID, next.SeasonID}, {"formUrl", live.FormURL, next.FormURL},
		{"relatedTeamIds", live.RelatedTeamIDs, next.RelatedTeamIDs}, {"tags", live.Tags, next.Tags},
		{"seo", live.SEO, next.SEO}, {"credits", live.Credits, next.Credits},
	} {
		if !sameJSON(f.a, f.b) {
			widen(f.name)
		}
	}

	switch {
	case live.Cover != nil && next.Cover == nil:
		narrow("cover")
	case !same(live.Cover, next.Cover):
		widen("cover")
	}
	// The body's images go with the body: one taken off with its img
	// changes the body (expansive above); the list alone narrowing is a
	// removal.
	if c := subsequence(live.BodyImages, next.BodyImages); c != 0 {
		if c < 0 {
			narrow("bodyImages")
		} else {
			widen("bodyImages")
		}
	}
	if c := subsequence(live.Gallery, next.Gallery); c != 0 {
		if c < 0 {
			narrow("gallery")
		} else {
			widen("gallery")
		}
	}
	if c := subsequence(live.Attachments, next.Attachments); c != 0 {
		if c < 0 {
			narrow("attachments")
		} else {
			widen("attachments")
		}
	}

	switch {
	case slices.Equal(sortedCopy(live.Surfaces), sortedCopy(next.Surfaces)):
	case subset(next.Surfaces, live.Surfaces):
		narrow("surfaces")
	default:
		widen("surfaces")
	}

	if !sameTime(live.PublishAt, next.PublishAt) {
		widen("publishAt")
	}
	switch {
	case sameTime(live.ExpiresAt, next.ExpiresAt):
	case next.ExpiresAt != nil && (live.ExpiresAt == nil || next.ExpiresAt.Before(*live.ExpiresAt)):
		narrow("expiresAt")
	default:
		widen("expiresAt")
	}
	switch {
	case sameTime(live.FeaturedUntil, next.FeaturedUntil):
	case live.FeaturedUntil != nil && (next.FeaturedUntil == nil || next.FeaturedUntil.Before(*live.FeaturedUntil)):
		narrow("featuredUntil")
	default:
		widen("featuredUntil")
	}

	liveMail, nextMail := requested(live.Email), requested(next.Email)
	switch {
	case liveMail == nil && nextMail == nil:
	case liveMail != nil && nextMail == nil:
		narrow("email")
	case !same(liveMail, nextMail):
		widen("email")
	}
	return out
}

// requested is an e-mail request that asks for a send, else nil.
func requested(e *Email) *Email {
	if e == nil || !e.Requested {
		return nil
	}
	return e
}

func sameJSON(a, b any) bool {
	x, errA := json.Marshal(a)
	y, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(x) == string(y)
}

// subsequence compares two lists of Media items: 0 the same, -1 next keeps
// some of live's items in their order and adds none (a removal), 1
// anything else (an item added, changed or moved).
func subsequence[T any](live, next []T) int {
	if reflect.DeepEqual(live, next) {
		return 0
	}
	if len(next) >= len(live) {
		return 1
	}
	i := 0
	for _, item := range live {
		if i < len(next) && reflect.DeepEqual(item, next[i]) {
			i++
		}
	}
	if i == len(next) {
		return -1
	}
	return 1
}

func subset(small, big []string) bool {
	for _, s := range small {
		if !slices.Contains(big, s) {
			return false
		}
	}
	return true
}

func sortedCopy(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}

// mediaIDs are every Media a content names, each once.
func mediaIDs(c Content) []uuid.UUID {
	var out []uuid.UUID
	add := func(id uuid.UUID) {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	if c.Cover != nil {
		add(c.Cover.MediaID)
	}
	for _, g := range c.Gallery {
		add(g.MediaID)
	}
	for _, id := range c.BodyImages {
		add(id)
	}
	for _, a := range c.Attachments {
		add(a.MediaID)
	}
	if c.SEO != nil && c.SEO.OGImageMediaID != nil {
		add(*c.SEO.OGImageMediaID)
	}
	return out
}

// keepMedia is c with only the Media keep holds.
func keepMedia(c Content, keep map[uuid.UUID]bool) Content {
	if c.Cover != nil && !keep[c.Cover.MediaID] {
		c.Cover = nil
	}
	c.Gallery = slices.DeleteFunc(slices.Clone(c.Gallery), func(g GalleryImage) bool { return !keep[g.MediaID] })
	c.BodyImages = slices.DeleteFunc(slices.Clone(c.BodyImages), func(id uuid.UUID) bool { return !keep[id] })
	c.Attachments = slices.DeleteFunc(slices.Clone(c.Attachments), func(a Attachment) bool { return !keep[a.MediaID] })
	if c.SEO != nil && c.SEO.OGImageMediaID != nil && !keep[*c.SEO.OGImageMediaID] {
		seo := *c.SEO
		seo.OGImageMediaID = nil
		c.SEO = &seo
	}
	return c
}
