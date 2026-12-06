package news

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// A removed Media is left out of every Media field of a version; the body
// keeps its text (a frozen version's body never changes), and what readers
// get leaves out the body's img at a removed address only.
func TestRemovalsLeaveTheMediaOut(t *testing.T) {
	t.Parallel()
	cover, photo, kept, shown, file := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	body := `<p>Metin</p><img src="https://cdn.example.test/shown-page.webp" alt="Sahne"><img src="https://cdn.example.test/kept.webp" alt="Salon">`
	v := Version{Content: Content{Body: body, Cover: &Cover{MediaID: cover, Alt: "Takım"},
		Gallery:     []GalleryImage{{MediaID: photo, Alt: "a"}, {MediaID: kept, Alt: "b"}},
		BodyImages:  []uuid.UUID{shown, kept},
		Attachments: []Attachment{{MediaID: file, Label: "Rapor"}},
		SEO:         &SEO{MetaTitle: "Başlık", OGImageMediaID: &cover}}}
	var r removals
	if !r.empty() {
		t.Fatal("no removal is empty")
	}
	r.apply(&v)
	if v.Cover == nil || len(v.Gallery) != 2 {
		t.Fatalf("no removal changed the version: %+v", v.Content)
	}
	r.add(cover, nil)
	r.add(photo, []string{""})
	r.add(shown, []string{"https://cdn.example.test/shown-page.webp"})
	r.add(file, nil)
	r.apply(&v)
	switch {
	case v.Cover != nil:
		t.Errorf("cover %+v", v.Cover)
	case len(v.Gallery) != 1 || v.Gallery[0].MediaID != kept:
		t.Errorf("gallery %+v", v.Gallery)
	case len(v.BodyImages) != 1 || v.BodyImages[0] != kept:
		t.Errorf("body images %v", v.BodyImages)
	case len(v.Attachments) != 0:
		t.Errorf("attachments %v", v.Attachments)
	case v.SEO == nil || v.SEO.OGImageMediaID != nil || v.SEO.MetaTitle != "Başlık":
		t.Errorf("seo %+v", v.SEO)
	case v.Body != body:
		t.Errorf("the version's body changed: %s", v.Body)
	}
	want := `<p>Metin</p><img src="https://cdn.example.test/kept.webp" alt="Salon">`
	if got := r.body(body); got != want {
		t.Errorf("readers' body %s, want %s", got, want)
	}
	// A body that shows no removed image is returned as it is: the
	// record's digest stays.
	other := `<p>Başka</p><img src="https://cdn.example.test/kept.webp" alt="Salon"/>`
	if got := r.body(other); got != other {
		t.Errorf("a body without a removed image changed: %s", got)
	}
	r.apply(nil)
	// An answer shows a copy without the img; the version keeps its text.
	answer := r.shown(&v)
	if answer.Body != want || v.Body != body || r.shown(nil) != nil {
		t.Errorf("shown %s, version %s", answer.Body, v.Body)
	}
	var none removals
	if none.shown(&v) != &v {
		t.Error("no removal copied the version")
	}
}

type fakeRemoved struct {
	fakeLinked
	removed map[uuid.UUID][]uuid.UUID
}

func (f fakeRemoved) RemovedMedia(_ context.Context, newsID uuid.UUID) ([]uuid.UUID, error) {
	return f.removed[newsID], nil
}

// A Media YK took off a News never comes back to it, from its uploader
// either; another News may still name it.
func TestMediaLookupLeavesOutRemovedMedia(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	me := uuid.New()
	newsID, otherNews := uuid.New(), uuid.New()
	mine := media.Media{ID: uuid.New(), Name: "foto.jpg", Purpose: media.PurposeNewsImage, UploadedBy: me, Status: media.StatusDetached,
		Visibility: media.VisibilityPublic, Kind: media.KindImage, Type: "image/jpeg"}
	mine.Key = "images/" + mine.ID.String() + ".jpg"
	l := MediaLookup{Media: fakeMediaStore{mine.ID: mine},
		Linked:    fakeRemoved{fakeLinked: fakeLinked{}, removed: map[uuid.UUID][]uuid.UUID{newsID: {mine.ID}}},
		Addresses: media.Addresses{Base: "https://cdn.example.test"}, Now: func() time.Time { return now }}
	p := authz.Principal{ID: me.String()}
	got, err := l.NewsMedia(context.Background(), MediaQuery{Principal: p, NewsID: &newsID, IDs: []uuid.UUID{mine.ID}})
	if err != nil || len(got) != 0 {
		t.Fatalf("the News it was removed from: %v %v", got, err)
	}
	got, err = l.NewsMedia(context.Background(), MediaQuery{Principal: p, NewsID: &otherNews, IDs: []uuid.UUID{mine.ID}})
	if err != nil || len(got) != 1 {
		t.Fatalf("another News: %v %v", got, err)
	}
}

// YK and ADMIN remove a Media (news:approve, news:manage); a Leader, a
// member and DK do not; nobody in the trash.
func TestCanRemoveMedia(t *testing.T) {
	t.Parallel()
	c := &caller{}
	open := News{}
	trashed := News{TrashedAt: new(time.Time)}
	for name, tc := range map[string]struct {
		a    Access
		n    News
		want bool
	}{
		"approver":       {Access{Read: true, Approve: true}, open, true},
		"manager":        {Access{Read: true, Manage: true, Write: true, Basis: BasisManager}, open, true},
		"leader":         {Access{Read: true, Write: true, Basis: BasisLeader, LeaderReview: true}, open, false},
		"member":         {Access{Read: true, Write: true, Basis: BasisMember}, open, false},
		"reader":         {Access{Read: true}, open, false},
		"approver/trash": {Access{Read: true, Approve: true}, trashed, false},
	} {
		if got := can(c, tc.n, tc.a)["removeMedia"]; got != tc.want {
			t.Errorf("%s: removeMedia %v, want %v", name, got, tc.want)
		}
	}
}

// The register lists every surface by key, name and root, in its order.
func TestSurfaceRegister(t *testing.T) {
	t.Parallel()
	surfaces, err := LoadSurfaces()
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{surfaces: surfaces}
	got := s.SurfaceRegister().Items
	if len(got) != len(surfaces) {
		t.Fatalf("%d surfaces, want %d", len(got), len(surfaces))
	}
	for i, x := range surfaces {
		if got[i].Key != x.Key || got[i].Name != x.Name || got[i].URL != x.URL {
			t.Errorf("surface %d: %+v, want %s %s %s", i, got[i], x.Key, x.Name, x.URL)
		}
	}
}
