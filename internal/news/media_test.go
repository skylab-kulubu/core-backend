package news

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

type fakeMediaStore map[uuid.UUID]media.Media

func (f fakeMediaStore) GetMany(_ context.Context, ids []uuid.UUID) ([]media.Media, error) {
	var out []media.Media
	for _, id := range ids {
		if m, ok := f[id]; ok && m.DeletedAt == nil {
			out = append(out, m)
		}
	}
	return out, nil
}

type fakeLinked map[uuid.UUID][]uuid.UUID

func (f fakeLinked) LinkedMedia(_ context.Context, newsID uuid.UUID) ([]uuid.UUID, error) {
	return f[newsID], nil
}

// The check answers a writer only the News Media they uploaded, or that a
// version of the same News links already, that can still be linked; an
// image with its page address, a file with its address once clean.
func TestMediaLookup(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	me, other := uuid.New(), uuid.New()
	newsID, otherNews := uuid.New(), uuid.New()
	past := now.Add(-time.Hour)
	mk := func(purpose string, by uuid.UUID, change func(*media.Media)) media.Media {
		m := media.Media{ID: uuid.New(), Name: "foto.jpg", Purpose: purpose, UploadedBy: by, Status: media.StatusPending,
			Visibility: media.VisibilityPublic, Kind: media.KindImage, Type: "image/jpeg"}
		m.Key = "images/" + m.ID.String() + ".jpg"
		if purpose == media.PurposeNewsFile {
			m.Kind, m.Type, m.Name, m.Key = "file", "application/pdf", "rapor.pdf", "files/"+m.ID.String()
		}
		if change != nil {
			change(&m)
		}
		return m
	}
	mine := mk(media.PurposeNewsImage, me, nil)
	myFile := mk(media.PurposeNewsFile, me, nil)
	scanning := mk(media.PurposeNewsFile, me, func(m *media.Media) { m.Status = media.StatusScanning; m.Key = "pending/x" })
	rejected := mk(media.PurposeNewsFile, me, func(m *media.Media) { m.Status = media.StatusRejected; m.BlobPurgedAt = &past })
	theirs := mk(media.PurposeNewsImage, other, nil)
	theirsLinked := mk(media.PurposeNewsImage, other, nil)
	theirsElsewhere := mk(media.PurposeNewsImage, other, nil)
	eventCover := mk(media.PurposeEventCover, me, nil)
	legacy := mk(media.PurposeLegacy, me, nil)
	expired := mk(media.PurposeNewsImage, me, func(m *media.Media) { m.ExpiresAt = &past })
	archived := mk(media.PurposeNewsImage, me, func(m *media.Media) { m.DeletedAt = &past })
	purged := mk(media.PurposeNewsImage, me, func(m *media.Media) { m.BlobPurgeStartedAt = &past })
	store := fakeMediaStore{}
	for _, m := range []media.Media{mine, myFile, scanning, rejected, theirs, theirsLinked, theirsElsewhere, eventCover, legacy, expired, archived, purged} {
		store[m.ID] = m
	}
	l := MediaLookup{Media: store, Linked: fakeLinked{newsID: {theirsLinked.ID}, otherNews: {theirsElsewhere.ID}},
		Addresses: media.Addresses{Base: "https://cdn.example.test"}, Now: func() time.Time { return now }}
	all := []uuid.UUID{mine.ID, myFile.ID, scanning.ID, rejected.ID, theirs.ID, theirsLinked.ID, theirsElsewhere.ID, eventCover.ID,
		legacy.ID, expired.ID, archived.ID, purged.ID, uuid.New()}
	got, err := l.NewsMedia(context.Background(), MediaQuery{Principal: authz.Principal{ID: me.String()}, NewsID: &newsID, IDs: all})
	if err != nil {
		t.Fatal(err)
	}
	want := map[uuid.UUID]bool{mine.ID: true, myFile.ID: true, scanning.ID: true, rejected.ID: true, theirsLinked.ID: true}
	if len(got) != len(want) {
		t.Fatalf("answered %d, want %d: %v", len(got), len(want), got)
	}
	for id := range want {
		if _, ok := got[id]; !ok {
			t.Errorf("%s left out", store[id].Purpose)
		}
	}
	if r := got[mine.ID]; !r.Image || r.URL != "https://cdn.example.test/"+mine.Key || r.Name != "foto.jpg" {
		t.Errorf("my image %+v", r)
	}
	if r := got[myFile.ID]; r.Image || r.URL != "https://cdn.example.test/files/"+myFile.ID.String() || r.Scanning || r.Rejected {
		t.Errorf("my file %+v", r)
	}
	if r := got[scanning.ID]; !r.Scanning || r.URL != "" {
		t.Errorf("a file being scanned %+v", r)
	}
	if r := got[rejected.ID]; !r.Rejected || r.URL != "" {
		t.Errorf("a rejected file %+v", r)
	}
	// A new News links nothing yet: another's image is no one's to name.
	got, err = l.NewsMedia(context.Background(), MediaQuery{Principal: authz.Principal{ID: me.String()}, IDs: []uuid.UUID{theirsLinked.ID, mine.ID}})
	if err != nil || len(got) != 1 || got[mine.ID].ID != mine.ID {
		t.Fatalf("a new News: %v %v", got, err)
	}
	// A service account names nothing, even its own.
	got, _ = l.NewsMedia(context.Background(), MediaQuery{Principal: authz.Principal{ID: me.String(), ServiceAccount: true}, IDs: []uuid.UUID{mine.ID}})
	if len(got) != 0 {
		t.Fatalf("a service account: %v", got)
	}
}

type fakeCheck map[uuid.UUID]MediaRef

func (f fakeCheck) NewsMedia(_ context.Context, q MediaQuery) (map[uuid.UUID]MediaRef, error) {
	out := map[uuid.UUID]MediaRef{}
	for _, id := range q.IDs {
		if r, ok := f[id]; ok {
			out[id] = r
		}
	}
	return out, nil
}

func wantProblem(t *testing.T, name string, err error, code, field string) {
	t.Helper()
	var p *ProblemError
	if !errors.As(err, &p) || p.Code != code || p.Field != field || p.Status != 422 {
		t.Errorf("%s: %v, want 422 %s on %s", name, err, code, field)
	}
}

// A version names each Media where it fits: an image as the cover, a
// gallery photo, a body image or the share image, a file as an attachment;
// one the check does not answer is refused, a rejected file too.
func TestVersionMedia(t *testing.T) {
	t.Parallel()
	img, img2, file, scanning, rejected, unknown := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	refs := fakeCheck{
		img:      {ID: img, Image: true, Name: "takim_fotografi.jpg", URL: "https://cdn.example.test/images/a/page.webp"},
		img2:     {ID: img2, Image: true, Name: "b.png", URL: "https://cdn.example.test/images/b/page.webp"},
		file:     {ID: file, Name: "rapor.pdf", URL: "https://cdn.example.test/files/f"},
		scanning: {ID: scanning, Name: "x.pdf", Scanning: true},
		rejected: {ID: rejected, Name: "virus.pdf", Rejected: true},
	}
	k := check{s: &Service{media: refs}, c: &caller{p: authz.Principal{ID: uuid.NewString()}}}
	run := func(c Content) (Content, []Warning, error) {
		_, warnings, err := k.media(context.Background(), &c)
		return c, warnings, err
	}
	for name, c := range map[string]struct {
		content     Content
		code, field string
	}{
		"an unknown cover":        {Content{Cover: &Cover{MediaID: unknown, Alt: "a"}}, CodeMediaInvalid, "cover"},
		"a file as the cover":     {Content{Cover: &Cover{MediaID: file, Alt: "a"}}, CodeMediaInvalid, "cover"},
		"a file in the gallery":   {Content{Gallery: []GalleryImage{{MediaID: file}}}, CodeMediaInvalid, "gallery"},
		"a file in the body":      {Content{BodyImages: []uuid.UUID{file}}, CodeMediaInvalid, "bodyImages"},
		"a file as share image":   {Content{SEO: &SEO{OGImageMediaID: &file}}, CodeMediaInvalid, "seo"},
		"an image as attachment":  {Content{Attachments: []Attachment{{MediaID: img, Label: "x"}}}, CodeMediaInvalid, "attachments"},
		"an unknown attachment":   {Content{Attachments: []Attachment{{MediaID: unknown, Label: "x"}}}, CodeMediaInvalid, "attachments"},
		"a rejected attachment":   {Content{Attachments: []Attachment{{MediaID: rejected, Label: "x"}}}, CodeMediaRejected, "attachments"},
		"an attachment unlabeled": {Content{Attachments: []Attachment{{MediaID: file}}}, CodeFieldInvalid, "attachments"},
	} {
		_, _, err := run(c.content)
		wantProblem(t, name, err, c.code, c.field)
	}
	got, warnings, err := run(Content{
		Cover:       &Cover{MediaID: img, Alt: "Takım fotoğrafı"},
		Gallery:     []GalleryImage{{MediaID: img2}, {MediaID: img, Alt: "takim-fotografi"}},
		BodyImages:  []uuid.UUID{img2, img2},
		Attachments: []Attachment{{MediaID: file, Label: "Rapor"}, {MediaID: scanning, Label: "Ek"}},
		SEO:         &SEO{OGImageMediaID: &img},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.BodyImages) != 1 {
		t.Errorf("body images %v, want each once", got.BodyImages)
	}
	counts := map[string]int{}
	for _, w := range warnings {
		counts[w.Code] = w.Count
	}
	if counts[WarnAltMissing] != 1 || counts[WarnAltIsFileName] != 1 || counts[WarnFileScanning] != 1 || len(counts) != 3 {
		t.Errorf("warnings %v", warnings)
	}
	// Without a check a version names no Media.
	k.s.media = nil
	_, _, err = run(Content{Cover: &Cover{MediaID: img, Alt: "a"}})
	wantProblem(t, "no check", err, CodeMediaInvalid, "cover")
	if _, warnings, err := run(Content{}); err != nil || warnings != nil {
		t.Errorf("no Media: %v %v", warnings, err)
	}
}

// The body keeps the images it shows, and a write keeps in bodyImages only
// those the cleaned body still shows.
func TestShownImages(t *testing.T) {
	t.Parallel()
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	refs := map[uuid.UUID]MediaRef{
		a: {ID: a, Image: true, URL: "https://cdn.example.test/a/page"},
		b: {ID: b, Image: true, URL: "https://cdn.example.test/b/page"},
		c: {ID: c, Image: true},
	}
	body := `<p>x</p><img src="https://cdn.example.test/a/page" alt="A"><p>https://cdn.example.test/b/page</p>`
	got := shownImages(body, []uuid.UUID{a, b, c}, refs)
	if len(got) != 1 || got[0] != a {
		t.Fatalf("shown %v, want only a", got)
	}
}

func TestAltTexts(t *testing.T) {
	t.Parallel()
	for alt, want := range map[string]bool{
		"takim_fotografi.jpg": true, "TAKIM FOTOGRAFI": true, "takim-fotografi": true,
		"Takımın sahnedeki fotoğrafı": false, "": false,
	} {
		if got := sameAsName(alt, "takim_fotografi.jpg"); got != want {
			t.Errorf("%q: %v, want %v", alt, got, want)
		}
	}
	if err := AltRequired(Content{Cover: &Cover{MediaID: uuid.New(), Alt: " "}}); err == nil {
		t.Error("a cover without alt submitted")
	} else {
		var p *ProblemError
		if !errors.As(err, &p) || p.Code != CodeAltRequired {
			t.Errorf("cover without alt: %v", err)
		}
	}
	if err := AltRequired(Content{Cover: &Cover{MediaID: uuid.New(), Alt: "Sahne"}}); err != nil {
		t.Error(err)
	}
	if err := AltRequired(Content{}); err != nil {
		t.Error(err)
	}
}
