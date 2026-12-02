package news

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/season"
)

// Events reads the Events a News links (event.Store).
type Events interface {
	Get(ctx context.Context, id uuid.UUID) (event.Event, error)
}

// Seasons reads the Seasons a News links (season.Store).
type Seasons interface {
	Get(ctx context.Context, id uuid.UUID) (season.Season, error)
}

// MediaRef is a Media a version names, as the Media service answers it
// for the caller (ticket 11).
type MediaRef struct {
	ID uuid.UUID
	// Image: a news_image; else a news_file.
	Image bool
	// URL is the image's page-size address (what a body's img names).
	URL string
}

// MediaCheck answers the News Media of ids the caller may put on a
// version of the Team (ticket 11: the purposes news_image and news_file,
// the caller's own uploads or the Team's library). A Media it leaves out
// of its answer is refused. Until ticket 11 wires one, a version names no
// Media at all.
type MediaCheck interface {
	NewsMedia(ctx context.Context, ownerTeam *uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]MediaRef, error)
}

// check is one write's validation: what the caller may set and what was
// there before.
type check struct {
	s      *Service
	c      *caller
	kind   string
	owner  *identity.WorkspaceGroup
	before Content
	now    time.Time
}

// validate cleans next and checks every field (spec §4.1, §4.4, §5): the
// limits, the surfaces the caller may target, the links' schemes, a
// published Event, a Season, Teams that are Teams, the schedule, a
// duyuru's end, and the Media (none before ticket 11). What the caller may
// not set (another surface, a featured time, a past publication) is
// refused only when they change it: a Leader's edit keeps what YK set.
func (k check) validate(ctx context.Context, next Content) (Content, error) {
	next = next.normalized()
	var err error
	if next.Title, err = plainText("title", next.Title, MaxTitle, false); err != nil {
		return Content{}, err
	}
	if next.Title == "" {
		return Content{}, fieldProblem(422, CodeFieldInvalid, "title", "a News has a title")
	}
	if next.Summary, err = plainText("summary", next.Summary, MaxSummary, true); err != nil {
		return Content{}, err
	}
	if next.Credits, err = plainText("credits", next.Credits, MaxCredits, false); err != nil {
		return Content{}, err
	}
	if next.ChangeNote, err = plainText("changeNote", next.ChangeNote, MaxChangeNote, true); err != nil {
		return Content{}, err
	}
	if err := k.links(&next); err != nil {
		return Content{}, err
	}
	if next.Tags, err = tags(next.Tags); err != nil {
		return Content{}, err
	}
	if err := k.surfaces(next.Surfaces); err != nil {
		return Content{}, err
	}
	if err := k.linked(ctx, &next); err != nil {
		return Content{}, err
	}
	if err := k.schedule(&next); err != nil {
		return Content{}, err
	}
	if err := k.seo(&next); err != nil {
		return Content{}, err
	}
	if err := email(next.Email); err != nil {
		return Content{}, err
	}
	images, err := k.media(ctx, &next)
	if err != nil {
		return Content{}, err
	}
	if len(next.Body) > MaxBodyInput {
		return Content{}, fieldProblem(422, CodeFieldInvalid, "body", "the body is too long")
	}
	next.Body = SanitizeBody(next.Body, func(src string) bool { return images[src] })
	if utf8.RuneCountInString(next.Body) > MaxBody {
		return Content{}, fieldProblem(422, CodeFieldInvalid, "body", "the body is too long")
	}
	return next, nil
}

// plainText trims a text field and refuses one too long or with control
// characters (a new line only where lines allows).
func plainText(field, v string, max int, lines bool) (string, error) {
	v = strings.TrimSpace(v)
	if !utf8.ValidString(v) || utf8.RuneCountInString(v) > max {
		return "", fieldProblem(422, CodeFieldInvalid, field, "too long or not text")
	}
	for _, r := range v {
		if unicode.IsControl(r) && !(lines && (r == '\n' || r == '\r' || r == '\t')) {
			return "", fieldProblem(422, CodeFieldInvalid, field, "a control character")
		}
	}
	return v, nil
}

// webURL checks an address a reader follows: https, http or (where mail is
// true) mailto, absolute, at most MaxURL long. core never fetches it.
func webURL(field, raw string, mail bool) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || len(raw) > MaxURL || strings.ContainsAny(raw, " \t\r\n") {
		return "", fieldProblem(422, CodeLinkInvalid, field, "not an address")
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "http":
		if u.Host == "" || u.User != nil {
			return "", fieldProblem(422, CodeLinkInvalid, field, "not an absolute http(s) address")
		}
	case "mailto":
		if !mail || u.Opaque == "" {
			return "", fieldProblem(422, CodeLinkInvalid, field, "a mailto address is not taken here")
		}
	default:
		return "", fieldProblem(422, CodeLinkInvalid, field, "only https, http and mailto")
	}
	return raw, nil
}

func (k check) links(c *Content) error {
	if len(c.Links) > MaxLinks {
		return fieldProblem(422, CodeFieldInvalid, "links", "at most 10 links")
	}
	for i := range c.Links {
		l := &c.Links[i]
		var err error
		if l.URL, err = webURL("links", l.URL, true); err != nil {
			return err
		}
		if l.Label, err = plainText("links", l.Label, MaxLabel, false); err != nil {
			return err
		}
		if l.Label == "" {
			return fieldProblem(422, CodeFieldInvalid, "links", "a link has a label")
		}
	}
	if c.CTA != nil {
		var err error
		if c.CTA.Href, err = webURL("cta", c.CTA.Href, true); err != nil {
			return err
		}
		if c.CTA.Label, err = plainText("cta", c.CTA.Label, MaxCTALabel, false); err != nil {
			return err
		}
		if c.CTA.Label == "" {
			return fieldProblem(422, CodeFieldInvalid, "cta", "a call to action has a label")
		}
	}
	if c.FormURL != nil && strings.TrimSpace(*c.FormURL) == "" {
		c.FormURL = nil
	}
	if c.FormURL != nil {
		v, err := webURL("formUrl", *c.FormURL, false)
		if err != nil {
			return err
		}
		c.FormURL = &v
	}
	return nil
}

func tags(in []string) ([]string, error) {
	out := []string{}
	for _, t := range in {
		t, err := plainText("tags", t, MaxTag, false)
		if err != nil {
			return nil, err
		}
		if t == "" || slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, t) }) {
			continue
		}
		out = append(out, t)
	}
	if len(out) > MaxTags {
		return nil, fieldProblem(422, CodeFieldInvalid, "tags", "at most 8 tags")
	}
	return out, nil
}

// targetable are the surfaces the caller may add: every one with
// news:manage, else the owner Team's own and those open to everyone.
func (k check) targetable() []string {
	if k.c.manage {
		return k.s.surfaces.Keys()
	}
	path := ""
	if k.owner != nil {
		path = k.owner.Path
	}
	return k.s.surfaces.TeamSurfaces(path)
}

func (k check) surfaces(keys []string) error {
	if len(keys) > MaxSurfaces {
		return fieldProblem(422, CodeFieldInvalid, "surfaces", "too many surfaces")
	}
	allowed := k.targetable()
	seen := map[string]bool{}
	for _, key := range keys {
		if seen[key] {
			return fieldProblem(422, CodeFieldInvalid, "surfaces", "a surface named twice")
		}
		seen[key] = true
		if _, ok := k.s.surfaces.Get(key); !ok {
			return fieldProblem(422, CodeSurfaceNotAllowed, "surfaces", "no such surface: "+key)
		}
		if !slices.Contains(allowed, key) && !slices.Contains(k.before.Surfaces, key) {
			return fieldProblem(422, CodeSurfaceNotAllowed, "surfaces", "this News may not target "+key)
		}
	}
	return nil
}

// linked checks the linked Event, Season and Teams that changed.
func (k check) linked(ctx context.Context, c *Content) error {
	if c.EventID != nil && !sameID(c.EventID, k.before.EventID) {
		e, err := k.s.events.Get(ctx, *c.EventID)
		if errors.Is(err, event.ErrNotFound) || err == nil && e.Status == event.StatusDraft {
			return fieldProblem(422, CodeEventNotPublished, "eventId", "the Event is not published")
		}
		if err != nil {
			return err
		}
	}
	if c.SeasonID != nil && !sameID(c.SeasonID, k.before.SeasonID) {
		if _, err := k.s.seasons.Get(ctx, *c.SeasonID); errors.Is(err, season.ErrNotFound) {
			return fieldProblem(422, CodeSeasonInvalid, "seasonId", "no such Season")
		} else if err != nil {
			return err
		}
	}
	if len(c.RelatedTeamIDs) > MaxRelatedTeams {
		return fieldProblem(422, CodeFieldInvalid, "relatedTeamIds", "at most 10 Teams")
	}
	var related []uuid.UUID
	for _, id := range c.RelatedTeamIDs {
		if slices.Contains(related, id) {
			continue
		}
		related = append(related, id)
		if slices.Contains(k.before.RelatedTeamIDs, id) {
			continue
		}
		if _, found, err := k.c.team(ctx, id); err != nil {
			return err
		} else if !found {
			return fieldProblem(422, CodeTeamInvalid, "relatedTeamIds", "a related Team is no Team")
		}
	}
	c.RelatedTeamIDs = related
	return nil
}

func sameID(a, b *uuid.UUID) bool { return a != nil && b != nil && *a == *b }

func sameTime(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}

// schedule checks the times (spec §4.1, §7.4): publishAt at most 90 days
// ahead, in the past only for news:manage; a duyuru ends (expiresAt) after
// it is published; featuredUntil is YK's (news:approve), at most 30 days.
func (k check) schedule(c *Content) error {
	for _, t := range []**time.Time{&c.PublishAt, &c.ExpiresAt, &c.FeaturedUntil} {
		if *t != nil {
			u := (*t).UTC().Truncate(time.Second)
			*t = &u
		}
	}
	if c.PublishAt != nil && !sameTime(c.PublishAt, k.before.PublishAt) {
		if c.PublishAt.After(k.now.Add(MaxPublishAhead)) {
			return fieldProblem(422, CodeScheduleInvalid, "publishAt", "at most 90 days ahead")
		}
		if c.PublishAt.Before(k.now.Add(-time.Minute)) && !k.c.manage {
			return fieldProblem(422, CodeScheduleInvalid, "publishAt", "a past publication is YK's")
		}
	}
	start := k.now
	if c.PublishAt != nil && c.PublishAt.After(start) {
		start = *c.PublishAt
	}
	if k.kind == KindDuyuru && c.ExpiresAt == nil {
		return fieldProblem(422, CodeExpiresRequired, "expiresAt", "a duyuru ends")
	}
	if c.ExpiresAt != nil && !sameTime(c.ExpiresAt, k.before.ExpiresAt) && !c.ExpiresAt.After(start) {
		return fieldProblem(422, CodeScheduleInvalid, "expiresAt", "the end is after the publication")
	}
	if c.ExpiresAt != nil && c.PublishAt != nil && !c.ExpiresAt.After(*c.PublishAt) {
		return fieldProblem(422, CodeScheduleInvalid, "expiresAt", "the end is after the publication")
	}
	if c.FeaturedUntil != nil && !sameTime(c.FeaturedUntil, k.before.FeaturedUntil) {
		if !k.c.approve {
			return fieldProblem(403, CodeFeaturedNotAllowed, "featuredUntil", "featuring is YK's")
		}
		if !c.FeaturedUntil.After(k.now) || c.FeaturedUntil.After(start.Add(MaxFeatured)) {
			return fieldProblem(422, CodeScheduleInvalid, "featuredUntil", "within 30 days of the publication")
		}
	}
	return nil
}

func (k check) seo(c *Content) error {
	if c.SEO == nil {
		return nil
	}
	var err error
	if c.SEO.MetaTitle, err = plainText("seo", c.SEO.MetaTitle, MaxMetaTitle, false); err != nil {
		return err
	}
	if c.SEO.MetaDescription, err = plainText("seo", c.SEO.MetaDescription, MaxMetaDescription, false); err != nil {
		return err
	}
	if c.SEO.MetaTitle == "" && c.SEO.MetaDescription == "" && c.SEO.OGImageMediaID == nil {
		c.SEO = nil
	}
	return nil
}

func email(e *Email) error {
	if e == nil {
		return nil
	}
	var err error
	if e.Subject, err = plainText("email", e.Subject, MaxEmailSubject, false); err != nil {
		return err
	}
	if e.Preheader, err = plainText("email", e.Preheader, MaxEmailPreheader, false); err != nil {
		return err
	}
	if e.Format != "" && e.Format != EmailFormatFull && e.Format != EmailFormatSummary {
		return fieldProblem(422, CodeFieldInvalid, "email", "format is full or summary")
	}
	if len(e.Audience.TeamIDs) > MaxEmailTeams || e.Audience.All && len(e.Audience.TeamIDs) > 0 {
		return fieldProblem(422, CodeFieldInvalid, "email", "every member, or at most 20 Teams")
	}
	if e.Requested && (e.Format == "" || !e.Audience.All && len(e.Audience.TeamIDs) == 0) {
		return fieldProblem(422, CodeFieldInvalid, "email", "a request names its audience and format")
	}
	return nil
}

// mediaTexts checks the texts beside the Media: alternative texts,
// captions, labels. A missing cover alt is the submission's refusal
// (news_alt_required, ticket 09), not a draft's.
func mediaTexts(c *Content) error {
	var err error
	if c.Cover != nil {
		if c.Cover.Alt, err = plainText("cover", c.Cover.Alt, MaxAlt, false); err != nil {
			return err
		}
		if c.Cover.Focus, err = plainText("cover", c.Cover.Focus, 16, false); err != nil {
			return err
		}
	}
	for i := range c.Gallery {
		if c.Gallery[i].Alt, err = plainText("gallery", c.Gallery[i].Alt, MaxAlt, false); err != nil {
			return err
		}
		if c.Gallery[i].Caption, err = plainText("gallery", c.Gallery[i].Caption, MaxCaption, false); err != nil {
			return err
		}
	}
	for i := range c.Attachments {
		if c.Attachments[i].Label, err = plainText("attachments", c.Attachments[i].Label, MaxLabel, false); err != nil {
			return err
		}
		if c.Attachments[i].Label == "" {
			return fieldProblem(422, CodeFieldInvalid, "attachments", "a file has a label")
		}
	}
	return nil
}

// media checks every Media the version names and answers the addresses of
// its images (what a body's img may name). Without a MediaCheck (before
// ticket 11) a version names none.
func (k check) media(ctx context.Context, c *Content) (map[string]bool, error) {
	var ids []uuid.UUID
	add := func(id uuid.UUID) {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if c.Cover != nil {
		add(c.Cover.MediaID)
	}
	for _, g := range c.Gallery {
		add(g.MediaID)
	}
	for _, a := range c.Attachments {
		add(a.MediaID)
	}
	if c.SEO != nil && c.SEO.OGImageMediaID != nil {
		add(*c.SEO.OGImageMediaID)
	}
	if len(c.Gallery) > MaxGallery || len(c.Attachments) > MaxAttachments {
		return nil, fieldProblem(422, CodeFieldInvalid, "gallery", "at most 40 photos and 10 files")
	}
	if err := mediaTexts(c); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return map[string]bool{}, nil
	}
	if k.s.media == nil {
		return nil, fieldProblem(422, CodeMediaInvalid, "cover", "a News names no Media yet")
	}
	var owner *uuid.UUID
	if k.owner != nil {
		id, err := uuid.Parse(k.owner.ID)
		if err == nil {
			owner = &id
		}
	}
	refs, err := k.s.media.NewsMedia(ctx, owner, ids)
	if err != nil {
		return nil, err
	}
	image := func(id uuid.UUID) bool { r, ok := refs[id]; return ok && r.Image }
	file := func(id uuid.UUID) bool { r, ok := refs[id]; return ok && !r.Image }
	if c.Cover != nil && !image(c.Cover.MediaID) {
		return nil, fieldProblem(422, CodeMediaInvalid, "cover", "not a News image of yours")
	}
	for _, g := range c.Gallery {
		if !image(g.MediaID) {
			return nil, fieldProblem(422, CodeMediaInvalid, "gallery", "not a News image of yours")
		}
	}
	for _, a := range c.Attachments {
		if !file(a.MediaID) {
			return nil, fieldProblem(422, CodeMediaInvalid, "attachments", "not a News file of yours")
		}
	}
	if c.SEO != nil && c.SEO.OGImageMediaID != nil && !image(*c.SEO.OGImageMediaID) {
		return nil, fieldProblem(422, CodeMediaInvalid, "seo", "not a News image of yours")
	}
	out := map[string]bool{}
	for _, r := range refs {
		if r.Image && r.URL != "" {
			out[r.URL] = true
		}
	}
	return out, nil
}
