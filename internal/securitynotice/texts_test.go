package securitynotice

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/keycloakevents"
)

// The titles skynotify-frontend emails/account-security-alert.tsx lists. A
// title one letter off is a different one to the template.
var templateTitles = []string{
	"Yeni parola belirlendi",
	"Geçiş anahtarı eklendi",
	"Geçiş anahtarı kaldırıldı",
	"Doğrulama uygulaması eklendi",
	"Doğrulama uygulaması kaldırıldı",
	"Giriş hesabı bağlandı",
	"Giriş hesabı kaldırıldı",
	"Kişisel e-postan eklendi",
	"Kişisel e-postan değişti",
	"Kişisel e-postan kaldırıldı",
	"Birincil e-postan değişti",
	"Bir yönetici hesabını değiştirdi",
}

var administratorChanges = []identity.AccountChange{
	identity.AccountChangePassword, identity.AccountChangePersonalEmail, identity.AccountChangePrimaryEmail,
	identity.AccountChangeBothEmails, identity.AccountChangeEmailVerified, identity.AccountChangePasswordRemoved,
	identity.AccountChangeAuthenticatorRemoved, identity.AccountChangePasskeyRemoved, identity.AccountChangeSecurityKeyRemoved,
	identity.AccountChangeCredentialRemoved, identity.AccountChangeIdentityLinked, identity.AccountChangeIdentityRemoved,
	identity.AccountChangeClosed, identity.AccountChangeOpened,
}

func TestTitlesAreTheTemplates(t *testing.T) {
	// The template tells an administrator's change by this title alone: any
	// other one would tell the person to secure an account nobody took over.
	if administratorTitle != "Bir yönetici hesabını değiştirdi" {
		t.Fatalf("the administrator's title is %q", administratorTitle)
	}
	used := map[string]bool{}
	for what, text := range texts {
		if !slices.Contains(templateTitles, text.title) {
			t.Errorf("%s: %q is not a title of the template", what, text.title)
		}
		used[text.title] = true
		administrators := slices.Contains(administratorChanges, identity.AccountChange(what))
		if administrators != (text.title == administratorTitle) || administrators != strings.Contains(text.detail, "yönetici tarafından") {
			t.Errorf("%s: an administrator's change %v is told as %q, %q", what, administrators, text.title, text.detail)
		}
		if !strings.HasSuffix(text.detail, ".") || strings.Count(text.detail, ".") != 1 || strings.Contains(text.detail, "@") {
			t.Errorf("%s: %q is not one plain sentence", what, text.detail)
		}
		if !regexp.MustCompile(`^[a-z][a-z_]{0,63}$`).MatchString(string(what)) {
			t.Errorf("%q does not fit the table's check", what)
		}
	}
	for _, title := range templateTitles {
		if !used[title] {
			t.Errorf("no change is told as %q", title)
		}
	}
	for _, what := range administratorChanges {
		if _, ok := texts[change(what)]; !ok {
			t.Errorf("%s has no text", what)
		}
	}
}

func TestCredentialTitles(t *testing.T) {
	for credential, want := range map[string][2]string{
		keycloakevents.CredentialPassword:    {"Yeni parola belirlendi", ""},
		keycloakevents.CredentialOTP:         {"Doğrulama uygulaması eklendi", "Doğrulama uygulaması kaldırıldı"},
		keycloakevents.CredentialPasskey:     {"Geçiş anahtarı eklendi", "Geçiş anahtarı kaldırıldı"},
		keycloakevents.CredentialSecurityKey: {"Geçiş anahtarı eklendi", "Geçiş anahtarı kaldırıldı"},
		keycloakevents.CredentialOther:       {"", ""},
	} {
		got := credentialChanges[credential]
		if texts[got.added].title != want[0] || texts[got.removed].title != want[1] {
			t.Errorf("%s: added %q, removed %q", credential, texts[got.added].title, texts[got.removed].title)
		}
	}
}
