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
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/season"
)

// Events reads the Events a News links (event.Store).
type Events interface {
	Get(ctx context.Context, id uuid.UUID) (event.Event, error)
}

// Seasons reads the Seasons a News links, and those its measures are summed
// up by (season.Store).
type Seasons interface {
	Get(ctx context.Context, id uuid.UUID) (season.Season, error)
	List(ctx context.Context, activeOnly bool) ([]season.Season, error)
}

// MediaRef is a Media a version names, as the check answers it for the
// caller.
type MediaRef struct {
	ID uuid.UUID
	// Image: a news_image; else a news_file.
	Image bool
	// Name is the file's name as uploaded (an alternative text that only
	// repeats it is a warning).
	Name string
	// URL is an image's page-size address (what a body's img names), a
	// file's address once its malware scan found it clean; empty while
	// none is served.
	URL string
	// Scanning: a file still waiting for its malware scan. Rejected: the
	// scan rejected it (it is never served).
	Scanning bool
	Rejected bool
}

// MediaQuery is what a version's write asks of the check: the caller, the
// News's owner Team (nil: the club's), the News (nil: a new one) and the
// Media ids the version names.
type MediaQuery struct {
	Principal authz.Principal
	OwnerTeam *uuid.UUID
	NewsID    *uuid.UUID
	IDs       []uuid.UUID
}

// MediaCheck answers the Media of the query the caller may put on a
// version (MediaLookup): a news_image or news_file Media they
// uploaded themselves, or one a version of the same News already links. A
// Media it leaves out of its answer is refused (422 news_media_invalid),
// whatever the reason: the answer tells nothing of another's Media.
// Without one (Options.Media nil) a version names no Media at all.
type MediaCheck interface {
	NewsMedia(ctx context.Context, q MediaQuery) (map[uuid.UUID]MediaRef, error)
}

// check is one write's validation: what the caller may set and what was
// there before.
type check struct {
	s    *Service
	c    *caller
	kind string
	// basis is what the caller writes on (Access.Basis).
	basis string
	owner *identity.WorkspaceGroup
	// news is the News being written; nil for a new one (the Media of
	// its other versions may be named again).
	news   *uuid.UUID
	before Content
	now    time.Time
	// history: an imported News (source import, Imported): a duyuru's end
	// is what the post said, or none, and may have passed.
	history bool
	// removed are the addresses of the Media YK took off the News
	// ("Görseli kaldır"): the body keeps its img at one of them as it is,
	// so a draft's body stays the version's it came from (the narrowing's
	// comparison) and readers never get it (removals.body).
	removed map[string]bool
}

// validate cleans next and checks every field (spec §4.1, §4.4, §5): the
// limits, the surfaces the caller may target, the links' schemes, a
// published Event, a Season, Teams that are Teams, the schedule, a
// duyuru's end, and the Media. What the caller may
// not set (another surface, a featured time, a past publication) is
// refused only when they change it: a Leader's edit keeps what YK set.
func (k check) validate(ctx context.Context, next Content) (Content, []Warning, error) {
	next = next.normalized()
	// Every count and length a loop below walks is checked first.
	if err := counts(next); err != nil {
		return Content{}, nil, err
	}
	var err error
	if next.Title, err = plainText("title", next.Title, MaxTitle, false); err != nil {
		return Content{}, nil, err
	}
	if next.Title == "" {
		return Content{}, nil, fieldProblem(422, CodeFieldInvalid, "title", "a News has a title")
	}
	if next.Summary, err = plainText("summary", next.Summary, MaxSummary, true); err != nil {
		return Content{}, nil, err
	}
	if next.Credits, err = plainText("credits", next.Credits, MaxCredits, false); err != nil {
		return Content{}, nil, err
	}
	if next.ChangeNote, err = plainText("changeNote", next.ChangeNote, MaxChangeNote, true); err != nil {
		return Content{}, nil, err
	}
	if err := k.links(&next); err != nil {
		return Content{}, nil, err
	}
	if next.Tags, err = tags(next.Tags); err != nil {
		return Content{}, nil, err
	}
	if err := k.surfaces(ctx, next.Surfaces); err != nil {
		return Content{}, nil, err
	}
	if err := k.linked(ctx, &next); err != nil {
		return Content{}, nil, err
	}
	if err := k.schedule(&next); err != nil {
		return Content{}, nil, err
	}
	if err := k.seo(&next); err != nil {
		return Content{}, nil, err
	}
	if err := k.email(ctx, &next); err != nil {
		return Content{}, nil, err
	}
	refs, warnings, err := k.media(ctx, &next)
	if err != nil {
		return Content{}, nil, err
	}
	images := map[string]bool{}
	for _, r := range refs {
		if r.Image && r.URL != "" {
			images[r.URL] = true
		}
	}
	var dropped int
	next.Body, dropped = sanitizeBody(next.Body, func(src string) bool { return images[src] || k.removed[src] })
	if utf8.RuneCountInString(next.Body) > MaxBody {
		return Content{}, nil, fieldProblem(422, CodeFieldInvalid, "body", "the body is too long")
	}
	next.BodyImages = shownImages(next.Body, next.BodyImages, refs)
	if dropped > 0 {
		warnings = append([]Warning{{Code: WarnBodyImagesRemoved, Field: "body", Count: dropped,
			Detail: "the body shows only this version's own News images, each with an alternative text"}}, warnings...)
	}
	return next, warnings, nil
}

// counts refuses, before any loop walks them, lists longer than a version
// takes and a body longer than it reads.
func counts(c Content) error {
	switch {
	case len(c.Body) > MaxBodyInput:
		return fieldProblem(422, CodeFieldInvalid, "body", "the body is too long")
	case len(c.Tags) > MaxTags:
		return fieldProblem(422, CodeFieldInvalid, "tags", "at most 8 tags")
	case len(c.Links) > MaxLinks:
		return fieldProblem(422, CodeFieldInvalid, "links", "at most 10 links")
	case len(c.Gallery) > MaxGallery:
		return fieldProblem(422, CodeFieldInvalid, "gallery", "at most 40 photos")
	case len(c.BodyImages) > MaxBodyImages:
		return fieldProblem(422, CodeFieldInvalid, "bodyImages", "at most 40 body images")
	case len(c.Attachments) > MaxAttachments:
		return fieldProblem(422, CodeFieldInvalid, "attachments", "at most 10 files")
	case len(c.RelatedTeamIDs) > MaxRelatedTeams:
		return fieldProblem(422, CodeFieldInvalid, "relatedTeamIds", "at most 10 Teams")
	case len(c.Surfaces) > MaxSurfaces:
		return fieldProblem(422, CodeFieldInvalid, "surfaces", "too many surfaces")
	case c.Email != nil && len(c.Email.Audience.TeamIDs) > MaxEmailTeams:
		return fieldProblem(422, CodeFieldInvalid, "email", "at most 20 Teams")
	}
	return nil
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
	if len(in) > MaxTags {
		return nil, fieldProblem(422, CodeFieldInvalid, "tags", "at most 8 tags")
	}
	out := []string{}
	seen := map[string]bool{}
	for _, t := range in {
		t, err := plainText("tags", t, MaxTag, false)
		if err != nil {
			return nil, err
		}
		key := strings.ToLower(t)
		if t == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, t)
	}
	return out, nil
}

// targetable are the surfaces the caller may add without asking: every one with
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

func (k check) surfaces(ctx context.Context, keys []string) error {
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
		x, ok := k.s.surfaces.Get(key)
		if !ok {
			return fieldProblem(422, CodeSurfaceNotAllowed, "surfaces", "no such surface: "+key)
		}
		if slices.Contains(allowed, key) || slices.Contains(k.before.Surfaces, key) {
			continue
		}
		if !x.site() {
			return fieldProblem(422, CodeSurfaceNotAllowed, "surfaces", "this News may not target "+key)
		}
		// Another Team's site: its Leaders are asked once the version waits
		// for YK (siteAsks).
		if _, found, err := k.s.siteTeam(ctx, k.c, key); err != nil {
			return err
		} else if !found {
			return siteClosed(key)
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
	if k.kind == KindDuyuru && c.ExpiresAt == nil && !k.history {
		return fieldProblem(422, CodeExpiresRequired, "expiresAt", "a duyuru ends")
	}
	if c.ExpiresAt != nil && !sameTime(c.ExpiresAt, k.before.ExpiresAt) && !c.ExpiresAt.After(start) && !k.history {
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

// email checks a request's shape.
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
	chosen := 0
	for _, named := range []bool{e.Audience.All, len(e.Audience.TeamIDs) > 0, e.Audience.YearMembers} {
		if named {
			chosen++
		}
	}
	if chosen > 1 || len(e.Audience.TeamIDs) > MaxEmailTeams {
		return fieldProblem(422, CodeFieldInvalid, "email", "everyone registered, the year's members, or at most 20 Teams")
	}
	if e.Audience.SeasonID != nil && !e.Audience.YearMembers {
		return fieldProblem(422, CodeFieldInvalid, "email", "only the year's members name a year")
	}
	return nil
}

// mediaTexts checks the texts beside the Media: alternative texts,
// captions, labels. A missing cover alt is the submission's refusal
// (news_alt_required), not a draft's.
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

// media checks every Media the version names (cover, gallery, body
// images, attachments, share image) and answers them with the warnings
// they give: a gallery photo without an alternative text, an alternative
// text that repeats the file's name, a file still being scanned. A Media
// the check does not answer is 422 news_media_invalid, a file the malware
// scan rejected 422 news_media_rejected. Without a MediaCheck a version
// names none.
func (k check) media(ctx context.Context, c *Content) (map[uuid.UUID]MediaRef, []Warning, error) {
	if err := mediaTexts(c); err != nil {
		return nil, nil, err
	}
	var ids []uuid.UUID
	seen := map[uuid.UUID]bool{}
	add := func(id uuid.UUID) {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if c.Cover != nil {
		add(c.Cover.MediaID)
	}
	for _, g := range c.Gallery {
		add(g.MediaID)
	}
	var body []uuid.UUID
	for _, id := range c.BodyImages {
		if !slices.Contains(body, id) {
			body = append(body, id)
			add(id)
		}
	}
	c.BodyImages = body
	for _, a := range c.Attachments {
		add(a.MediaID)
	}
	if c.SEO != nil && c.SEO.OGImageMediaID != nil {
		add(*c.SEO.OGImageMediaID)
	}
	if len(ids) == 0 {
		return map[uuid.UUID]MediaRef{}, nil, nil
	}
	if k.s.media == nil {
		return nil, nil, fieldProblem(422, CodeMediaInvalid, "cover", "a News names no Media here")
	}
	var owner *uuid.UUID
	if k.owner != nil {
		if id, err := uuid.Parse(k.owner.ID); err == nil {
			owner = &id
		}
	}
	refs, err := k.s.media.NewsMedia(ctx, MediaQuery{Principal: k.c.p, OwnerTeam: owner, NewsID: k.news, IDs: ids})
	if err != nil {
		return nil, nil, err
	}
	image := func(field string, id uuid.UUID) error {
		if r, ok := refs[id]; !ok || !r.Image {
			return fieldProblem(422, CodeMediaInvalid, field, "not a News image you may use here")
		}
		return nil
	}
	if c.Cover != nil {
		if err := image("cover", c.Cover.MediaID); err != nil {
			return nil, nil, err
		}
	}
	for _, g := range c.Gallery {
		if err := image("gallery", g.MediaID); err != nil {
			return nil, nil, err
		}
	}
	for _, id := range c.BodyImages {
		if err := image("bodyImages", id); err != nil {
			return nil, nil, err
		}
	}
	if c.SEO != nil && c.SEO.OGImageMediaID != nil {
		if err := image("seo", *c.SEO.OGImageMediaID); err != nil {
			return nil, nil, err
		}
	}
	scanning := 0
	for _, a := range c.Attachments {
		r, ok := refs[a.MediaID]
		switch {
		case !ok || r.Image:
			return nil, nil, fieldProblem(422, CodeMediaInvalid, "attachments", "not a News file you may use here")
		case r.Rejected:
			return nil, nil, fieldProblem(422, CodeMediaRejected, "attachments", "the malware scan rejected this file")
		case r.Scanning:
			scanning++
		}
	}
	var warnings []Warning
	missing, named := 0, 0
	for _, g := range c.Gallery {
		if g.Alt == "" {
			missing++
		} else if sameAsName(g.Alt, refs[g.MediaID].Name) {
			named++
		}
	}
	if c.Cover != nil && c.Cover.Alt != "" && sameAsName(c.Cover.Alt, refs[c.Cover.MediaID].Name) {
		named++
	}
	if missing > 0 {
		warnings = append(warnings, Warning{Code: WarnAltMissing, Field: "gallery", Count: missing,
			Detail: "photos without an alternative text: screen readers say nothing of them"})
	}
	if named > 0 {
		warnings = append(warnings, Warning{Code: WarnAltIsFileName, Field: "gallery", Count: named,
			Detail: "an alternative text that only repeats the file's name says nothing of the photo"})
	}
	if scanning > 0 {
		warnings = append(warnings, Warning{Code: WarnFileScanning, Field: "attachments", Count: scanning,
			Detail: "files still being scanned for malware: no reader gets them until they are found clean"})
	}
	return refs, warnings, nil
}

// sameAsName reports whether an alternative text only repeats a file's
// name, with or without its extension, case and separators aside.
func sameAsName(alt, name string) bool {
	if name == "" {
		return false
	}
	fold := func(v string) string {
		v = strings.ToLower(strings.TrimSpace(v))
		return strings.Map(func(r rune) rune {
			if r == '_' || r == '-' || r == '.' || unicode.IsSpace(r) {
				return -1
			}
			return r
		}, v)
	}
	base := name
	if i := strings.LastIndex(base, "."); i > 0 {
		base = base[:i]
	}
	a := fold(alt)
	return a != "" && (a == fold(name) || a == fold(base))
}

// shownImages keeps the body images the cleaned body still shows: their
// addresses are in it. An image the body no longer shows is not linked as
// a body image any more.
func shownImages(body string, ids []uuid.UUID, refs map[uuid.UUID]MediaRef) []uuid.UUID {
	shown := imageSources(body)
	out := []uuid.UUID{}
	for _, id := range ids {
		if r, ok := refs[id]; ok && r.URL != "" && shown[r.URL] {
			out = append(out, id)
		}
	}
	return out
}

// AltRequired refuses a version whose cover has no alternative text
// (spec §4.1; 422 news_alt_required): the submission's check,
// never a draft's.
func AltRequired(c Content) error {
	if c.Cover != nil && strings.TrimSpace(c.Cover.Alt) == "" {
		return fieldProblem(422, CodeAltRequired, "cover", "a cover has an alternative text")
	}
	return nil
}
