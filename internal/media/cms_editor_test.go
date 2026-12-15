package media_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// everyoneEditsASite is a media.CMSEditors for tests that are not about who
// may upload a CMS image.
type everyoneEditsASite struct{}

func (everyoneEditsASite) CMSEditor(context.Context, authz.Principal) (bool, error) { return true, nil }

// siteEditors answers each person (Principal.ID) from a list; anyone else is
// an error: not known.
type siteEditors map[string]bool

func (e siteEditors) CMSEditor(_ context.Context, p authz.Principal) (bool, error) {
	editor, known := e[p.ID]
	if !known {
		return false, errors.New("keycloak is away")
	}
	return editor, nil
}

// A CMS image is a site editor's to upload. Someone who edits none is told
// so; while core cannot tell, nobody is told they are none.
func TestService_OnlyACMSEditorUploadsACMSImage(t *testing.T) {
	t.Parallel()
	editor, member, unread := uuid.NewString(), uuid.NewString(), uuid.NewString()
	editors := siteEditors{editor: true, member: false, "svc": true}

	for name, tc := range map[string]struct {
		editors media.CMSEditors
		p       authz.Principal
		want    error
	}{
		"an editor":            {editors, authz.Principal{ID: editor}, nil},
		"someone else":         {editors, authz.Principal{ID: member}, media.ErrPurposeForbidden},
		"an admin, no editor":  {editors, authz.Principal{ID: member, Groups: []string{"/UYELER/ADMIN"}}, media.ErrPurposeForbidden},
		"Keycloak unread":      {editors, authz.Principal{ID: unread}, media.ErrCMSEditorsUnknown},
		"no site configured":   {nil, authz.Principal{ID: editor}, media.ErrCMSEditorsUnknown},
		"a service account":    {editors, authz.Principal{ID: "svc", ServiceAccount: true}, media.ErrPurposeForbidden},
		"a product's, unasked": {nil, authz.Principal{ID: "svc", ServiceAccount: true, Product: authz.ProductCMS, Roles: []string{"media:attach"}}, media.ErrPurposeForbidden},
	} {
		blobs := media.NewMemoryBlob()
		svc := media.NewServiceWithOptions(media.NewMemoryStore(), blobs, authz.NewAuthorizer(authz.DefaultPolicy()), "",
			media.ServiceOptions{CMSEditors: tc.editors})
		_, err := svc.UploadForPurpose(context.Background(), tc.p, media.PurposeCMSImage, uploaded("logo.png", "image/png", pngDot()))
		if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
		if errors.Is(tc.want, media.ErrPurposeForbidden) && errors.Is(err, media.ErrPurposeNotAvailable) {
			t.Errorf("%s: %v also reads as not available", name, err)
		}
		if tc.want != nil && len(blobs.Keys()) != 0 {
			t.Errorf("%s: refused, but stored %v", name, blobs.Keys())
		}
	}
}

// Media uploaded without a purpose stay open to any signed-in person.
func TestService_AMemberStillUploadsWithoutAPurpose(t *testing.T) {
	t.Parallel()
	member := uuid.NewString()
	svc := media.NewServiceWithOptions(media.NewMemoryStore(), media.NewMemoryBlob(), authz.NewAuthorizer(authz.DefaultPolicy()), "",
		media.ServiceOptions{CMSEditors: siteEditors{member: false}})
	if _, err := svc.Upload(context.Background(), authz.Principal{ID: member}, "logo.png", "image/png", pngDot()); err != nil {
		t.Fatal(err)
	}
}
