package media_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// The News purposes (ADR-0052's 2026-12-02 addendum): a News image is a
// public, re-encoded raster image with the card and page sizes; a News
// file is a public PDF sent by Direct upload and scanned; both uploaded by
// whoever writes News and attached by core.
func TestCatalogue_NewsPurposes(t *testing.T) {
	t.Parallel()
	catalogue, err := media.LoadCatalogue()
	if err != nil {
		t.Fatal(err)
	}
	image, ok := catalogue.Lookup(media.PurposeNewsImage)
	if !ok {
		t.Fatal("no news_image")
	}
	if image.Uploader != authz.MediaUploaderNewsAuthor || image.Visibility != media.VisibilityPublic || image.Scan ||
		image.Transport != media.TransportSingleStep || image.Attach != media.AttachCore || image.MaxBytes != 10<<20 ||
		!image.Image.Reencode || image.Image.Sizes[media.SizeCard] != 400 || image.Image.Sizes[media.SizePage] != 1200 ||
		!slices.Equal(image.Types, []string{"image/jpeg", "image/png", "image/webp", "image/gif"}) {
		t.Fatalf("news_image %+v", image)
	}
	file, ok := catalogue.Lookup(media.PurposeNewsFile)
	if !ok {
		t.Fatal("no news_file")
	}
	if file.Uploader != authz.MediaUploaderNewsAuthor || file.Visibility != media.VisibilityPublic || !file.Scan ||
		file.Transport != media.TransportDirect || file.Attach != media.AttachCore || file.MaxBytes != 50<<20 ||
		!slices.Equal(file.Types, []string{"application/pdf"}) {
		t.Fatalf("news_file %+v", file)
	}
}

// A News file stays a scanned PDF and a News image a re-encoded raster
// image, whatever the file says: an Office document, a ZIP, an SVG or an
// unscanned file stops core at startup.
func TestCatalogue_NewsCeilings(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		purpose string
		change  func(entry map[string]any)
		want    error
	}{
		"a DOCX file":       {"news_file", func(e map[string]any) { e["types"] = []any{"application/pdf", docxType} }, media.ErrCeilingNewsFile},
		"a ZIP file":        {"news_file", func(e map[string]any) { e["types"] = []any{"application/pdf", "application/zip"} }, media.ErrCeilingNewsFile},
		"an unscanned file": {"news_file", func(e map[string]any) { e["scan"] = false }, media.ErrCeilingNewsFile},
		"an SVG image":      {"news_image", func(e map[string]any) { e["types"] = append(e["types"].([]any), "image/svg+xml") }, media.ErrCeilingNewsImage},
		"a PDF image":       {"news_image", func(e map[string]any) { e["types"] = append(e["types"].([]any), "application/pdf") }, media.ErrCeilingNewsImage},
		"no re-encoding": {"news_image", func(e map[string]any) {
			e["image"] = map[string]any{"reencode": false}
		}, media.ErrCeilingNewsImage},
	} {
		data := reviewedCatalogueWith(t, func(purposes purposeEntries) { c.change(purposes[c.purpose]) })
		if _, err := media.ParseCatalogue(data); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", name, err, c.want)
		}
	}
}

// A News image or file fits only its own roles of a News version, and a
// News version's roles take no other purpose and no legacy Media.
func TestNewsRolesTakeOnlyTheNewsPurposes(t *testing.T) {
	t.Parallel()
	for _, role := range []media.Role{media.RoleNewsCover, media.RoleNewsGallery, media.RoleNewsBody, media.RoleNewsOG} {
		if !media.FitsForTest(authz.ProductCore, role, media.PurposeNewsImage) {
			t.Errorf("%s does not take news_image", role)
		}
		for _, other := range []string{media.PurposeNewsFile, media.PurposeEventCover, media.PurposeLegacy, media.PurposeCMSImage} {
			if media.FitsForTest(authz.ProductCore, role, other) {
				t.Errorf("%s takes %s", role, other)
			}
		}
	}
	if !media.FitsForTest(authz.ProductCore, media.RoleNewsAttachment, media.PurposeNewsFile) {
		t.Error("news_attachment does not take news_file")
	}
	for _, other := range []string{media.PurposeNewsImage, media.PurposeClubFile, media.PurposeLegacy, media.PurposeCMSFile} {
		if media.FitsForTest(authz.ProductCore, media.RoleNewsAttachment, other) {
			t.Errorf("news_attachment takes %s", other)
		}
	}
	for _, role := range []media.Role{media.RoleEventCover, media.RoleEventFile, media.RoleTeamSubmission} {
		for _, purpose := range []string{media.PurposeNewsImage, media.PurposeNewsFile} {
			if media.FitsForTest(authz.ProductCore, role, purpose) {
				t.Errorf("%s takes %s", role, purpose)
			}
		}
	}
}
