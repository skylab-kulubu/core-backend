package news

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Restrictive and expansive (spec §7.3, ADR 0099 karar 8): what only
// narrows goes live without YK; everything else goes to YK. The change
// note is not content.
func TestClassify(t *testing.T) {
	t.Parallel()
	at := func(h int) *time.Time {
		v := time.Date(2026, 12, 10, h, 0, 0, 0, time.UTC)
		return &v
	}
	img := func(n byte) GalleryImage { return GalleryImage{MediaID: uuid.UUID{n}, Alt: "a"} }
	file := func(n byte) Attachment { return Attachment{MediaID: uuid.UUID{n}, Label: "l"} }
	email := &Email{Requested: true, Audience: EmailAudience{All: true}, Format: EmailFormatSummary}
	live := Content{
		Title: "Başlık", Summary: "Özet", Body: "<p>Gövde</p>", Cover: &Cover{MediaID: uuid.UUID{9}, Alt: "kapak"},
		Gallery: []GalleryImage{img(1), img(2), img(3)}, Attachments: []Attachment{file(4), file(5)},
		Links: []Link{{URL: "https://a.example", Label: "a"}}, Tags: []string{"ai"}, Surfaces: []string{"ana-site", "uygulama", "artlab"},
		PublishAt: at(9), ExpiresAt: at(20), FeaturedUntil: at(18), Email: email, BodyImages: []uuid.UUID{{11}, {12}},
	}
	for _, c := range []struct {
		name        string
		edit        func(*Content)
		restrictive []string
		expansive   []string
	}{
		{"nothing", func(*Content) {}, nil, nil},
		{"only the change note", func(c *Content) { c.ChangeNote = "not" }, nil, nil},
		{"a surface off", func(c *Content) { c.Surfaces = []string{"ana-site", "uygulama"} }, []string{"surfaces"}, nil},
		{"surfaces reordered", func(c *Content) { c.Surfaces = []string{"artlab", "ana-site", "uygulama"} }, nil, nil},
		{"a surface added", func(c *Content) { c.Surfaces = append(slices.Clone(c.Surfaces), "yildizjam") }, nil, []string{"surfaces"}},
		{"a surface swapped", func(c *Content) { c.Surfaces = []string{"ana-site", "uygulama", "yildizjam"} }, nil, []string{"surfaces"}},
		{"the end earlier", func(c *Content) { c.ExpiresAt = at(15) }, []string{"expiresAt"}, nil},
		{"the end later", func(c *Content) { c.ExpiresAt = at(22) }, nil, []string{"expiresAt"}},
		{"the end cleared", func(c *Content) { c.ExpiresAt = nil }, nil, []string{"expiresAt"}},
		{"the featuring ended", func(c *Content) { c.FeaturedUntil = nil }, []string{"featuredUntil"}, nil},
		{"the featuring shortened", func(c *Content) { c.FeaturedUntil = at(12) }, []string{"featuredUntil"}, nil},
		{"the featuring longer", func(c *Content) { c.FeaturedUntil = at(19) }, nil, []string{"featuredUntil"}},
		{"the cover off", func(c *Content) { c.Cover = nil }, []string{"cover"}, nil},
		{"the cover's alt", func(c *Content) { c.Cover = &Cover{MediaID: uuid.UUID{9}, Alt: "başka"} }, nil, []string{"cover"}},
		{"a photo off", func(c *Content) { c.Gallery = []GalleryImage{img(1), img(3)} }, []string{"gallery"}, nil},
		{"a body image off the list", func(c *Content) { c.BodyImages = []uuid.UUID{{11}} }, []string{"bodyImages"}, nil},
		{"a body image added", func(c *Content) { c.BodyImages = []uuid.UUID{{11}, {12}, {13}} }, nil, []string{"bodyImages"}},
		{"a photo added", func(c *Content) { c.Gallery = append(slices.Clone(c.Gallery), img(7)) }, nil, []string{"gallery"}},
		{"photos reordered", func(c *Content) { c.Gallery = []GalleryImage{img(3), img(1)} }, nil, []string{"gallery"}},
		{"a file off", func(c *Content) { c.Attachments = []Attachment{file(5)} }, []string{"attachments"}, nil},
		{"a file replaced", func(c *Content) { c.Attachments = []Attachment{file(4), file(6)} }, nil, []string{"attachments"}},
		{"the e-mail withdrawn", func(c *Content) { c.Email = nil }, []string{"email"}, nil},
		{"the e-mail not requested any more", func(c *Content) { c.Email = &Email{Requested: false} }, []string{"email"}, nil},
		{"the e-mail's subject", func(c *Content) {
			e := *email
			e.Subject = "Yeni"
			c.Email = &e
		}, nil, []string{"email"}},
		{"the title", func(c *Content) { c.Title = "Yeni" }, nil, []string{"title"}},
		{"the body", func(c *Content) { c.Body = "<p>Yeni</p>" }, nil, []string{"body"}},
		{"a link off (not listed as restrictive)", func(c *Content) { c.Links = nil }, nil, []string{"links"}},
		{"a tag", func(c *Content) { c.Tags = []string{"ai", "ml"} }, nil, []string{"tags"}},
		{"the publication time", func(c *Content) { c.PublishAt = at(10) }, nil, []string{"publishAt"}},
		{"narrow and widen at once", func(c *Content) {
			c.Surfaces = []string{"ana-site"}
			c.Title = "Yeni"
		}, []string{"surfaces"}, []string{"title"}},
		{"several narrowings", func(c *Content) {
			c.Surfaces = []string{"ana-site"}
			c.FeaturedUntil = nil
			c.Email = nil
		}, []string{"surfaces", "featuredUntil", "email"}, nil},
	} {
		next := live
		next.Gallery, next.Attachments, next.Surfaces = slices.Clone(live.Gallery), slices.Clone(live.Attachments), slices.Clone(live.Surfaces)
		next.BodyImages = slices.Clone(live.BodyImages)
		c.edit(&next)
		got := Classify(live, next)
		if !slices.Equal(got.Restrictive, c.restrictive) || !slices.Equal(got.Expansive, c.expansive) {
			t.Errorf("%s: restrictive %v expansive %v, want %v %v", c.name, got.Restrictive, got.Expansive, c.restrictive, c.expansive)
		}
		wantOnly := len(c.restrictive) > 0 && len(c.expansive) == 0
		if got.OnlyRestrictive() != wantOnly || got.None() != (len(c.restrictive)+len(c.expansive) == 0) {
			t.Errorf("%s: only restrictive %v none %v", c.name, got.OnlyRestrictive(), got.None())
		}
	}
}

// Terms: an approved version shows YK's surfaces, e-mail, time and
// featuring; an ended featuring is none; a version not approved shows its
// content.
func TestTerms(t *testing.T) {
	t.Parallel()
	publish := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	featured := publish.Add(48 * time.Hour)
	v := Version{Content: Content{Title: "x", Surfaces: []string{"ana-site", "artlab"}, Email: &Email{Requested: true}}}
	if got := v.Terms(); !slices.Equal(got.Surfaces, []string{"ana-site", "artlab"}) || got.Email == nil {
		t.Errorf("not approved: %+v", got)
	}
	v.Approval = ApprovalApproved
	v.ApprovedSurfaces = []string{"ana-site"}
	v.PublishedAt = &publish
	v.ApprovedFeaturedUntil = &featured
	got := v.Terms()
	if !slices.Equal(got.Surfaces, []string{"ana-site"}) || got.Email != nil || !got.PublishAt.Equal(publish) || !got.FeaturedUntil.Equal(featured) {
		t.Errorf("approved: %+v", got)
	}
	v.FeaturedEndedAt = &featured
	if v.Terms().FeaturedUntil != nil {
		t.Error("an ended featuring")
	}
}

// The day's digest goes at 09:00 Istanbul: the next one after now.
func TestNextDigest(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"2026-12-03T05:59:00Z": "2026-12-03T06:00:00Z",
		"2026-12-03T06:00:00Z": "2026-12-04T06:00:00Z",
		"2026-12-03T21:30:00Z": "2026-12-04T06:00:00Z",
	} {
		now, _ := time.Parse(time.RFC3339, in)
		if got := nextDigest(now).Format(time.RFC3339); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

// Every field of a version's content is seen (read from the struct, so a
// field added later fails here until it is placed): a change of each is
// classified (but the change note, which is no content) and listed by the
// difference.
func TestEveryContentFieldIsCompared(t *testing.T) {
	t.Parallel()
	at := func(h int) *time.Time {
		v := time.Date(2026, 12, 10, h, 0, 0, 0, time.UTC)
		return &v
	}
	id := func(n byte) *uuid.UUID { v := uuid.UUID{n}; return &v }
	form := "https://forms.example/a"
	base := Content{Title: "t", Summary: "s", Body: "<p>b</p>", BodyImages: []uuid.UUID{{1}}, Cover: &Cover{MediaID: uuid.UUID{2}, Alt: "a"},
		Gallery: []GalleryImage{{MediaID: uuid.UUID{3}}}, Attachments: []Attachment{{MediaID: uuid.UUID{4}, Label: "l"}},
		Links: []Link{{URL: "https://a.example", Label: "a"}}, Tags: []string{"x"}, Surfaces: []string{"ana-site"},
		PublishAt: at(9), ExpiresAt: at(20), Credits: "c", ChangeNote: "n"}
	edits := map[string]func(*Content){
		"title": func(c *Content) { c.Title = "t2" }, "summary": func(c *Content) { c.Summary = "s2" },
		"body":       func(c *Content) { c.Body = "<p>c</p>" },
		"bodyImages": func(c *Content) { c.BodyImages = []uuid.UUID{{1}, {9}} },
		"cover":      func(c *Content) { c.Cover = &Cover{MediaID: uuid.UUID{2}, Alt: "b"} },
		"gallery":    func(c *Content) { c.Gallery = []GalleryImage{{MediaID: uuid.UUID{3}}, {MediaID: uuid.UUID{8}}} },
		"attachments": func(c *Content) {
			c.Attachments = []Attachment{{MediaID: uuid.UUID{4}, Label: "l"}, {MediaID: uuid.UUID{7}, Label: "m"}}
		},
		"links":          func(c *Content) { c.Links = nil },
		"cta":            func(c *Content) { c.CTA = &CTA{Href: "https://b.example", Label: "b"} },
		"eventId":        func(c *Content) { c.EventID = id(5) },
		"seasonId":       func(c *Content) { c.SeasonID = id(6) },
		"formUrl":        func(c *Content) { c.FormURL = &form },
		"relatedTeamIds": func(c *Content) { c.RelatedTeamIDs = []uuid.UUID{{7}} },
		"tags":           func(c *Content) { c.Tags = []string{"y"} },
		"surfaces":       func(c *Content) { c.Surfaces = []string{"ana-site", "uygulama"} },
		"publishAt":      func(c *Content) { c.PublishAt = at(10) },
		"expiresAt":      func(c *Content) { c.ExpiresAt = at(21) },
		"featuredUntil":  func(c *Content) { c.FeaturedUntil = at(12) },
		"seo":            func(c *Content) { c.SEO = &SEO{MetaTitle: "m"} },
		"credits":        func(c *Content) { c.Credits = "d" },
		"email": func(c *Content) {
			c.Email = &Email{Requested: true, Audience: EmailAudience{All: true}, Format: EmailFormatFull}
		},
		"changeNote": func(c *Content) { c.ChangeNote = "o" },
	}
	typ := reflect.TypeOf(Content{})
	var names []string
	for i := range typ.NumField() {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		names = append(names, name)
		edit, ok := edits[name]
		if !ok {
			t.Errorf("Content.%s (%s): no edit here; place it in Classify, contentFields and this table", typ.Field(i).Name, name)
			continue
		}
		next := base
		edit(&next)
		if change := Classify(base, next); change.None() != (name == "changeNote") {
			t.Errorf("%s: classified %+v", name, change)
		}
		changes, err := fieldChanges(base, next)
		if err != nil || len(changes) != 1 || changes[0].Field != name {
			t.Errorf("%s: difference %+v %v", name, changes, err)
		}
	}
	if !slices.Equal(names, contentFields) {
		t.Errorf("contentFields %v, want the struct's %v", contentFields, names)
	}
}

// A Media gone is left out of a copy: cover, photos, body images, files,
// the share image.
func TestKeepMedia(t *testing.T) {
	t.Parallel()
	og := uuid.UUID{5}
	c := Content{Cover: &Cover{MediaID: uuid.UUID{1}}, Gallery: []GalleryImage{{MediaID: uuid.UUID{2}}, {MediaID: uuid.UUID{3}}},
		BodyImages: []uuid.UUID{{2}, {4}}, Attachments: []Attachment{{MediaID: uuid.UUID{6}}}, SEO: &SEO{MetaTitle: "m", OGImageMediaID: &og}}
	if got := mediaIDs(c); len(got) != 6 {
		t.Errorf("ids %v", got)
	}
	kept := keepMedia(c, map[uuid.UUID]bool{{2}: true, {4}: true})
	if kept.Cover != nil || len(kept.Gallery) != 1 || len(kept.BodyImages) != 2 || len(kept.Attachments) != 0 ||
		kept.SEO.OGImageMediaID != nil || kept.SEO.MetaTitle != "m" || c.SEO.OGImageMediaID == nil || len(c.Gallery) != 2 {
		t.Errorf("kept %+v (the original %+v)", kept, c)
	}
}
