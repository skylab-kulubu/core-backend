package securitynotice

import "github.com/skylab-kulubu/core-backend/internal/identity"

// change is what a notice says happened: account_security_notices.change.
// An administrator's changes are identity.AccountChange's.
type change string

const (
	passwordSet                  change = "password_set"
	passkeyAdded                 change = "passkey_added"
	passkeyRemoved               change = "passkey_removed"
	securityKeyAdded             change = "security_key_added"
	securityKeyRemoved           change = "security_key_removed"
	authenticatorAdded           change = "authenticator_added"
	authenticatorRemoved         change = "authenticator_removed"
	signInAccountLinked          change = "sign_in_account_linked"
	signInAccountRemoved         change = "sign_in_account_removed"
	personalEmailAdded           change = "personal_email_added"
	personalEmailChanged         change = "personal_email_changed"
	personalEmailRemoved         change = "personal_email_removed"
	primaryEmailChanged          change = "primary_email_changed"
	primaryChangedPersonalAdded  change = "primary_email_changed_personal_added"
	primaryAndPersonalChanged    change = "primary_email_changed_personal_changed"
	primaryChangedPersonalRemove change = "primary_email_changed_personal_removed"
)

// The titles are SkyNotify's (skynotify-frontend emails/account-security-alert.tsx),
// word for word: the template words an administrator's change by its title.
const (
	passkeyAddedTitle   = "Geçiş anahtarı eklendi"
	passkeyRemovedTitle = "Geçiş anahtarı kaldırıldı"
	primaryTitle        = "Birincil e-postan değişti"
	administratorTitle  = "Bir yönetici hesabını değiştirdi"
)

// text is a notice's EventTitle and its one sentence, EventDetail. Neither
// may hold a password, an address, a key's name or a person's name.
type text struct{ title, detail string }

var texts = map[change]text{
	passwordSet:          {"Yeni parola belirlendi", "Hesabın için yeni bir parola belirlendi."},
	passkeyAdded:         {passkeyAddedTitle, "Hesabına yeni bir geçiş anahtarı (passkey) eklendi."},
	passkeyRemoved:       {passkeyRemovedTitle, "Hesabından bir geçiş anahtarı (passkey) kaldırıldı."},
	securityKeyAdded:     {passkeyAddedTitle, "Hesabına yeni bir güvenlik anahtarı eklendi."},
	securityKeyRemoved:   {passkeyRemovedTitle, "Hesabından bir güvenlik anahtarı kaldırıldı."},
	authenticatorAdded:   {"Doğrulama uygulaması eklendi", "Hesabına bir doğrulama uygulaması eklendi."},
	authenticatorRemoved: {"Doğrulama uygulaması kaldırıldı", "Hesabından bir doğrulama uygulaması kaldırıldı."},
	// The event does not say which identity provider's account it is.
	signInAccountLinked:  {"Giriş hesabı bağlandı", "Hesabına bir giriş hesabı (Microsoft gibi) bağlandı, artık onunla da giriş yapılabilir."},
	signInAccountRemoved: {"Giriş hesabı kaldırıldı", "Hesabına bağlı giriş hesaplarından biri kaldırıldı, artık onunla giriş yapılamaz."},

	personalEmailAdded:   {"Kişisel e-postan eklendi", "Hesabına kişisel e-posta adresi eklendi."},
	personalEmailChanged: {"Kişisel e-postan değişti", "Hesabının kişisel e-posta adresi değişti."},
	personalEmailRemoved: {"Kişisel e-postan kaldırıldı", "Hesabından kişisel e-posta adresi kaldırıldı."},
	primaryEmailChanged:  {primaryTitle, "Hesabının birincil e-posta adresi değişti."},
	// One change of both addresses is one notice.
	primaryChangedPersonalAdded:  {primaryTitle, "Birincil e-postan değişti, kişisel e-posta adresin de eklendi."},
	primaryAndPersonalChanged:    {primaryTitle, "Hem birincil hem kişisel e-posta adresin değişti."},
	primaryChangedPersonalRemove: {primaryTitle, "Birincil e-postan değişti, kişisel e-posta adresin de kaldırıldı."},

	change(identity.AccountChangePassword):             {administratorTitle, "Parolan yönetici tarafından yenilendi."},
	change(identity.AccountChangePersonalEmail):        {administratorTitle, "Kişisel e-postan yönetici tarafından değiştirildi."},
	change(identity.AccountChangePrimaryEmail):         {administratorTitle, "Birincil e-postan yönetici tarafından değiştirildi."},
	change(identity.AccountChangeBothEmails):           {administratorTitle, "Kişisel ve birincil e-postan yönetici tarafından değiştirildi."},
	change(identity.AccountChangeEmailVerified):        {administratorTitle, "E-posta adresin yönetici tarafından doğrulandı."},
	change(identity.AccountChangePasswordRemoved):      {administratorTitle, "Parolan yönetici tarafından kaldırıldı."},
	change(identity.AccountChangeAuthenticatorRemoved): {administratorTitle, "Doğrulama uygulaman yönetici tarafından kaldırıldı."},
	change(identity.AccountChangePasskeyRemoved):       {administratorTitle, "Geçiş anahtarın (passkey) yönetici tarafından kaldırıldı."},
	change(identity.AccountChangeSecurityKeyRemoved):   {administratorTitle, "Güvenlik anahtarın yönetici tarafından kaldırıldı."},
	change(identity.AccountChangeCredentialRemoved):    {administratorTitle, "Giriş yöntemlerinden biri yönetici tarafından kaldırıldı."},
	change(identity.AccountChangeIdentityLinked):       {administratorTitle, "Hesabına yönetici tarafından bir giriş hesabı (Microsoft gibi) bağlandı, artık onunla da giriş yapılabilir."},
	change(identity.AccountChangeIdentityRemoved):      {administratorTitle, "Hesabına bağlı giriş hesaplarından biri yönetici tarafından kaldırıldı."},
	change(identity.AccountChangeClosed):               {administratorTitle, "Hesabın yönetici tarafından kapatıldı."},
	change(identity.AccountChangeOpened):               {administratorTitle, "Hesabın yönetici tarafından yeniden açıldı."},
}
