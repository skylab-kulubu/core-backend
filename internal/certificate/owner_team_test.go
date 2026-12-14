package certificate_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ownerteam"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// ownerTree is a Group tree: each code's one path.
type ownerTree map[string]string

func (t ownerTree) TeamPath(team string) (string, bool) {
	path, ok := t[strings.ToUpper(strings.TrimSpace(team))]
	return path, ok
}

func (ownerTree) SubTeams(string) []string { return nil }

func wantOwnerRefused(t *testing.T, what string, err error, reason string) {
	t.Helper()
	var refused *ownerteam.Error
	if !errors.As(err, &refused) || refused.Reason != reason {
		t.Fatalf("%s: %v, want %s", what, err, reason)
	}
}

// A template's new Owner team, a new team binding's key and a new font's
// team follow the Owner team rule, as an Event's; a stored one the rule
// refuses now is kept while it does not change.
func TestCertificateOwnerTeamRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := certificate.NewMemoryStore()
	rule := ownerteam.New(ownerTree{
		"WEBLAB": "/UYELER/ARGE/WEBLAB", "BASKAN": "/UYELER/YK/BASKAN", "LIDERLER": "/UYELER/ARGE/WEBLAB/LIDERLER",
	}, authz.DefaultPolicy())
	service := certificate.NewServiceWithOptions(store, ticket.NewMemoryStore(), event.NewMemoryStore(), user.NewMemoryStore(),
		authz.NewAuthorizer(authz.DefaultPolicy()), &recRender{}, &recMail{}, certificate.Options{Templates: store, OwnerTeams: rule})
	yk := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/YK"}}
	draft := func(owner string) certificate.TemplateDraft {
		return certificate.TemplateDraft{Name: "Şablon", OwnerTeam: owner, SourceKind: "sky", Layout: versionedLayout("T")}
	}

	_, err := service.CreateTemplate(ctx, yk, draft("BASKAN"))
	wantOwnerRefused(t, "template of BASKAN", err, ownerteam.PrivilegedTeam)
	_, err = service.CreateTemplate(ctx, yk, draft("LIDERLER"))
	wantOwnerRefused(t, "template of LIDERLER", err, ownerteam.UnknownTeam)
	web, err := service.CreateTemplate(ctx, yk, draft("weblab"))
	if err != nil || web.OwnerTeam != "WEBLAB" {
		t.Fatalf("template of WEBLAB: %q %v", web.OwnerTeam, err)
	}
	if club, err := service.CreateTemplate(ctx, yk, draft("")); err != nil || club.OwnerTeam != "" {
		t.Fatalf("club template: %q %v", club.OwnerTeam, err)
	}

	old, err := store.CreateTemplate(ctx, certificate.Template{ID: uuid.New(), Name: "Eski", OwnerTeam: "BASKAN", SourceKind: "sky", DraftLayout: versionedLayout("E")})
	if err != nil {
		t.Fatal(err)
	}
	if kept, err := service.UpdateTemplate(ctx, yk, old.ID, draft("BASKAN")); err != nil || kept.OwnerTeam != "BASKAN" {
		t.Fatalf("an old template saved as it is: %q %v", kept.OwnerTeam, err)
	}
	_, err = service.UpdateTemplate(ctx, yk, old.ID, draft("LIDERLER"))
	wantOwnerRefused(t, "a move to LIDERLER", err, ownerteam.UnknownTeam)

	_, err = service.SetBinding(ctx, yk, certificate.Binding{Scope: certificate.ScopeOwnerTeam, ScopeKey: "BASKAN", TemplateID: web.ID})
	wantOwnerRefused(t, "a new BASKAN binding", err, ownerteam.PrivilegedTeam)
	if _, err := store.SetBinding(ctx, certificate.Binding{ID: uuid.New(), Scope: certificate.ScopeOwnerTeam, ScopeKey: "LIDERLER", TemplateID: old.ID}); err != nil {
		t.Fatal(err)
	}
	// A team that has a binding already is not refused by the rule (the
	// template's own checks still run: it has no published version here).
	_, err = service.SetBinding(ctx, yk, certificate.Binding{Scope: certificate.ScopeOwnerTeam, ScopeKey: "LIDERLER", TemplateID: old.ID})
	var refused *ownerteam.Error
	if errors.As(err, &refused) {
		t.Fatalf("an existing LIDERLER binding: %v", err)
	}

	_, err = service.CreateFont(ctx, yk, certificate.FontInput{MediaID: uuid.New(), OwnerTeam: "BASKAN"})
	wantOwnerRefused(t, "a BASKAN font", err, ownerteam.PrivilegedTeam)
}
