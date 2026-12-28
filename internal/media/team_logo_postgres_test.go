package media_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// A Team's logo in the database: the link attaches the Media, only the logo
// its Group names is shown, and a logo the Group lets go is detached.
func TestPostgresTeamLogos(t *testing.T) {
	d := newMediaDatabase(t)
	ctx := context.Background()
	logos := media.NewTeamLogos(d.store, media.Addresses{Base: "https://cdn.example.test"})
	uploader := uuid.MustParse(d.organizer.ID)
	first, second, cover := d.upload(t, media.PurposeTeamLogo), d.upload(t, media.PurposeTeamLogo), d.upload(t, media.PurposeEventCover)
	web, mobile := uuid.NewString(), uuid.NewString()

	refused := func(name string, err, want error) {
		t.Helper()
		var refusal *media.LinkRefusal
		if !errors.As(err, &refusal) || !errors.Is(err, want) || refusal.Role != media.RoleTeamLogo {
			t.Errorf("%s: %v, want %v", name, err, want)
		}
	}
	if err := logos.Check(ctx, first.ID, uploader); err != nil {
		t.Fatal(err)
	}
	refused("someone else's", logos.Check(ctx, first.ID, uuid.New()), media.ErrNotLinkable)
	refused("nobody's", logos.Check(ctx, first.ID, uuid.Nil), media.ErrNotLinkable)
	refused("no such Media", logos.Check(ctx, uuid.New(), uploader), media.ErrNotLinkable)
	refused("a cover", logos.Check(ctx, cover.ID, uploader), media.ErrPurposeMismatch)
	// The database refuses it too, whoever checked.
	refused("a cover, linked unchecked", logos.Attach(ctx, web, cover.ID), media.ErrNotLinkable)
	refused("no such Media, linked unchecked", logos.Attach(ctx, web, uuid.New()), media.ErrNotLinkable)

	for range 2 { // again is the same link
		if err := logos.Attach(ctx, web, first.ID); err != nil {
			t.Fatal(err)
		}
	}
	attached(t, d.get(t, first.ID))
	if err := logos.Attach(ctx, web, second.ID); err != nil {
		t.Fatal(err)
	}

	shown, err := logos.Shown(ctx, map[string]uuid.UUID{web: first.ID, mobile: second.ID})
	if err != nil {
		t.Fatal(err)
	}
	// second is linked to the other Team: the one that names it shows none.
	if logo := shown[web]; len(shown) != 1 || logo.URL != "https://cdn.example.test/"+first.Key || len(logo.Sizes) != 2 {
		t.Fatalf("shown %+v", shown)
	}
	linked, err := d.store.AttachedTo(ctx, "group", media.RoleTeamLogo, []string{web, mobile})
	if err != nil {
		t.Fatal(err)
	}
	var ids []uuid.UUID
	for _, link := range linked {
		if link.Attachment.MediaID != link.Media.ID || link.Attachment.Owner != (media.Owner{Service: authz.ProductCore, Type: "group", ID: web}) {
			t.Errorf("link %+v", link.Attachment)
		}
		ids = append(ids, link.Media.ID)
	}
	if !slices.Equal(ids, []uuid.UUID{first.ID, second.ID}) {
		t.Fatalf("linked %v", ids)
	}

	if err := logos.Keep(ctx, web, second.ID); err != nil {
		t.Fatal(err)
	}
	attached(t, d.get(t, second.ID))
	if got := d.get(t, first.ID); got.Status != media.StatusDetached || got.ExpiresAt == nil {
		t.Fatalf("the replaced logo is %s, expires %v", got.Status, got.ExpiresAt)
	}
	if err := logos.Forget(ctx, []string{web, mobile}); err != nil {
		t.Fatal(err)
	}
	if got := d.get(t, second.ID); got.Status != media.StatusDetached {
		t.Fatalf("a deleted Team's logo is %s", got.Status)
	}
}
