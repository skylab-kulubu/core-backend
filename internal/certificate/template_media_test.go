package certificate_test

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestTemplateDraftRefusesMediaOfAnotherPurpose(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	store := certificate.NewMemoryStore()
	mediaStore := media.NewMemoryStore()
	service := certificate.NewServiceWithOptions(store, ticket.NewMemoryStore(), event.NewMemoryStore(), user.NewMemoryStore(), az, nil, nil,
		certificate.Options{Templates: store, Media: media.NewLinker(mediaStore)})
	admin := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/YK"}}
	uploads := media.NewService(mediaStore, media.NewMemoryBlob(), az, "")
	cover, err := uploads.UploadForPurpose(ctx, admin, "event_cover", media.UploadedFile{Name: "cover.png", Data: pngDot()})
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := uploads.Upload(ctx, admin, "background.png", "image/png", pngDot())
	if err != nil {
		t.Fatal(err)
	}
	draft := func(background uuid.UUID) certificate.TemplateDraft {
		layout := versionedLayout("MEDIA")
		layout.BackgroundMediaID = &background
		return certificate.TemplateDraft{Name: "WEBLAB", OwnerTeam: "WEBLAB", SourceKind: "upload", Layout: layout}
	}

	_, err = service.CreateTemplate(ctx, admin, draft(cover.ID))
	var refusal *media.LinkRefusal
	if !errors.Is(err, media.ErrPurposeMismatch) || !errors.As(err, &refusal) || refusal.MediaID != cover.ID || refusal.Role != media.RoleCertificateAsset {
		t.Fatalf("event cover as certificate background: err = %v", err)
	}

	// Transition rule: a legacy Media is still accepted.
	created, err := service.CreateTemplate(ctx, admin, draft(legacy.ID))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.UpdateTemplate(ctx, admin, created.ID, draft(cover.ID)); !errors.Is(err, media.ErrPurposeMismatch) {
		t.Fatalf("event cover on an update: err = %v", err)
	}
}

func pngDot() []byte {
	b, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==")
	if err != nil {
		panic(err)
	}
	return b
}

// A layout links only an asset its sender may use: one they uploaded, or
// one a template they may read links already. Another person's private
// asset is refused as if it did not exist, on a new template and on an
// update; otherwise the template would answer its preview to them.
func TestTemplateDraftRefusesAnotherPersonsAsset(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := newPlacedCertificates(t, &gotenbergContract{pages: 1}, nil)
	weblab := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	artlab := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/ARTLAB/LIDERLER"}}
	sealed, err := c.storage.Seal(ctx, media.PrivateObjectKey("files/imza"), onePagePDF())
	if err != nil {
		t.Fatal(err)
	}
	asset, err := c.mediaStore.Create(ctx, media.Media{
		Name: "imza.pdf", Type: "application/pdf", Kind: media.KindFile, Key: sealed.Key, UploadedBy: uuid.MustParse(weblab.ID),
		Purpose: media.PurposeCertificateAsset, Visibility: media.VisibilityPrivate, Encryption: &sealed.Encryption,
	})
	if err != nil {
		t.Fatal(err)
	}
	draft := func(team string, background *uuid.UUID) certificate.TemplateDraft {
		layout := versionedLayout("MEDIA")
		layout.BackgroundMediaID = background
		return certificate.TemplateDraft{Name: team, OwnerTeam: team, SourceKind: "upload", Layout: layout}
	}
	refused := func(name string, err error) {
		t.Helper()
		var refusal *media.LinkRefusal
		if !errors.Is(err, media.ErrNotLinkable) || !errors.As(err, &refusal) || refusal.MediaID != asset.ID || refusal.Role != media.RoleCertificateAsset {
			t.Fatalf("%s: err = %v", name, err)
		}
	}

	_, err = c.service.CreateTemplate(ctx, artlab, draft("ARTLAB", &asset.ID))
	refused("another team's leader creating", err)
	own, err := c.service.CreateTemplate(ctx, artlab, draft("ARTLAB", nil))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.service.UpdateTemplate(ctx, artlab, own.ID, draft("ARTLAB", &asset.ID))
	refused("another team's leader updating", err)
	_, err = c.service.CreateTemplate(ctx, c.admin, draft("WEBLAB", &asset.ID))
	refused("YK before any template links it", err)

	// Its uploader links it; then whoever reads that template may too.
	if _, err := c.service.CreateTemplate(ctx, weblab, draft("WEBLAB", &asset.ID)); err != nil {
		t.Fatalf("uploader: %v", err)
	}
	if _, err := c.service.CreateTemplate(ctx, c.admin, draft("WEBLAB", &asset.ID)); err != nil {
		t.Fatalf("YK reading a template that links it: %v", err)
	}
	_, err = c.service.UpdateTemplate(ctx, artlab, own.ID, draft("ARTLAB", &asset.ID))
	refused("another team's leader after it is linked", err)
}
