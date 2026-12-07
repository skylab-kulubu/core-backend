package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// UserAccountHandler answers the person card's account routes
// (docs/user-accounts.md): GET /v1/users/{id}/account and the writes under
// it. Every write's audit row carries the caller (auditContext).
type UserAccountHandler struct {
	svc *identity.UserAccounts
}

func NewUserAccountHandler(svc *identity.UserAccounts) *UserAccountHandler {
	return &UserAccountHandler{svc: svc}
}

var accountTitles = map[int]string{
	fiber.StatusForbidden:           "Forbidden",
	fiber.StatusNotFound:            "Not Found",
	fiber.StatusConflict:            "Conflict",
	fiber.StatusUnprocessableEntity: "Unprocessable Content",
	fiber.StatusBadGateway:          "Bad Gateway",
}

// accountProblem answers a refused account request with its status and
// code; anything else as the identity routes do.
func accountProblem(c fiber.Ctx, err error) error {
	var refused *identity.AccountError
	if errors.As(err, &refused) {
		title, ok := accountTitles[refused.Status]
		if !ok {
			title = "Conflict"
		}
		var fields fiber.Map
		if refused.Policy != "" {
			fields = fiber.Map{"policy": refused.Policy}
		}
		return problemWithFields(c, refused.Status, title, title, refused.Code, fields)
	}
	return identityError(c, err)
}

// target reads the person's id; a bad one is answered 400.
func (h *UserAccountHandler) target(c fiber.Ctx) (uuid.UUID, bool, error) {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return uuid.Nil, false, problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	return id, true, nil
}

// decode reads a JSON body strictly: unknown fields and trailing data are
// refused.
func decode(c fiber.Ctx, out any) bool {
	decoder := json.NewDecoder(bytes.NewReader(c.Body()))
	decoder.DisallowUnknownFields()
	return decoder.Decode(out) == nil && !decoder.More()
}

// userEnabledBody is PUT /v1/users/{id}/enabled's body, for the document.
type userEnabledBody struct {
	Enabled *bool `json:"enabled" validate:"required" example:"false"`
} //	@name	UserEnabledChange

// userPasswordBody is POST /v1/users/{id}/password's body, for the
// document: without a password core makes one up.
type userPasswordBody struct {
	Password string `json:"password,omitempty"`
} //	@name	TemporaryPasswordRequest

// userEmailChangeBody is PUT /v1/users/{id}/email's body, for the document.
type userEmailChangeBody struct {
	Address  string `json:"address" validate:"required" example:"ayse@example.com"`
	Verified bool   `json:"verified"`
	Primary  bool   `json:"primary"`
} //	@name	PersonalEmailChange

// userEmailVerifyBody is POST /v1/users/{id}/email/verify's body, for the
// document: no body is the Primary e-mail.
type userEmailVerifyBody struct {
	Kind string `json:"kind,omitempty" enums:"primary,personal"`
} //	@name	EmailVerifyRequest

// userPrimaryEmailBody is PUT /v1/users/{id}/email/primary's body, for the
// document.
type userPrimaryEmailBody struct {
	Kind string `json:"kind" validate:"required" enums:"school,personal"`
} //	@name	PrimaryEmailChange

// userRequiredActionsBody is PUT /v1/users/{id}/required-actions' body, for
// the document.
type userRequiredActionsBody struct {
	Actions []string `json:"actions" validate:"required" example:"UPDATE_PASSWORD"`
} //	@name	RequiredActionsChange

// Account answers GET /v1/users/{id}/account.
//
//	@Summary		Kişinin hesabını getir
//	@Description	Kişinin Keycloak hesabını döner: girişin açık olup olmadığı, e-postalar (Birincil, Okul, Kişisel), gerekli işlemler, kimlik bilgileri (gizli değerleri olmadan), bağlı kimlik sağlayıcıları, oturumlar, kaba kuvvet kilidi, son girişler (okunamazsa logins null) ve çağıranın hesabı değiştirip değiştiremeyeceği (can; değiştiremiyorsa nedeni). Silinmiş ya da silinmekte olan kişide yalnız id, status ve boş listeler döner.
//	@Description
//	@Description	Yetki: users:manage ya da global:read rolü; ADMIN, YK ya da DK grubu. users:read yetmez.
//	@ID				getUserAccount
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Success		200	{object}	identity.Account
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Hesabı okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Kişinin Keycloak hesabı yok"
//	@Router			/users/{id}/account [get]
func (h *UserAccountHandler) Account(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	id, ok, err := h.target(c)
	if !ok {
		return err
	}
	account, err := h.svc.Account(c.Context(), p, id)
	if err != nil {
		return accountProblem(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(account)
}

// run reads the caller and the person, runs do with the caller in the
// audit context, and answers 204 for its success.
func (h *UserAccountHandler) run(c fiber.Ctx, do func(context.Context, authz.Principal, uuid.UUID) error) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	id, ok, err := h.target(c)
	if !ok {
		return err
	}
	if err := do(auditContext(c, p), p, id); err != nil {
		return accountProblem(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// SetEnabled answers PUT /v1/users/{id}/enabled {enabled}.
//
//	@Summary		Kişinin girişini aç ya da kapat
//	@Description	Hesabın girişini açar ya da kapatır; kapatmak bütün oturumları da sonlandırır, hesap ve içindekiler silinmez. Hesap zaten o durumdaysa değişiklik olmaz (204).
//	@Description
//	@Description	Yetki: users:manage rolü, ADMIN ya da YK grubu. ADMIN, YK ya da DK grubundaki ya da yönetim rolü taşıyan kişinin hesabını yalnız ADMIN grubu değiştirir.
//	@ID				setUserEnabled
//	@Tags			Kişiler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Param			body	body	userEnabledBody	true	"enabled zorunlu; bilinmeyen alan reddedilir"
//	@Success		204	"Giriş açıldı ya da kapandı"
//	@Failure		400	{object}	openapi.Problem	"id ya da gövde geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage rolü yok ya da kişi yönetim yetkisi taşıyor ve çağıran ADMIN grubunda değil (privileged_target)"
//	@Failure		404	{object}	openapi.Problem	"Kişi yok"
//	@Failure		409	{object}	openapi.Problem	"Çağıranın kendi hesabı (own_account), servis hesabı (service_account) ya da silinmiş kişi (account_not_active)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/users/{id}/enabled [put]
func (h *UserAccountHandler) SetEnabled(c fiber.Ctx) error {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if !decode(c, &body) || body.Enabled == nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	return h.run(c, func(ctx context.Context, p authz.Principal, id uuid.UUID) error {
		return h.svc.SetEnabled(ctx, p, id, *body.Enabled)
	})
}

// SetPassword answers POST /v1/users/{id}/password {password?}: a temporary
// password, made up by core when none is given and then answered once.
// The answer is never stored by a cache.
//
//	@Summary		Geçici parola ver
//	@Description	Geçici parola verir: password verilmezse core 16 karakterlik bir parola üretir ve yalnız bu yanıtta gösterir. Kişi sonraki girişte parolasını değiştirir ve bütün oturumları kapanır (kapanamazsa sessionsClosed false). Parola en çok 128 karakterdir ve parola politikasına uymalıdır.
//	@Description
//	@Description	Yetki: users:manage rolü, ADMIN ya da YK grubu. ADMIN, YK ya da DK grubundaki ya da yönetim rolü taşıyan kişinin hesabını yalnız ADMIN grubu değiştirir.
//	@ID				setUserTemporaryPassword
//	@Tags			Kişiler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Param			body	body	userPasswordBody	false	"İsteğe bağlı; gövdesiz de gönderilir"
//	@Success		200	{object}	identity.PasswordResult
//	@Failure		400	{object}	openapi.Problem	"id ya da gövde geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage rolü yok ya da kişi yönetim yetkisi taşıyor ve çağıran ADMIN grubunda değil (privileged_target)"
//	@Failure		404	{object}	openapi.Problem	"Kişi yok"
//	@Failure		409	{object}	openapi.Problem	"Çağıranın kendi hesabı (own_account), servis hesabı (service_account) ya da silinmiş kişi (account_not_active)"
//	@Failure		422	{object}	openapi.Problem	"Parola politikaya uymuyor (password_policy; policy alanı politikanın adını verir)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/users/{id}/password [post]
func (h *UserAccountHandler) SetPassword(c fiber.Ctx) error {
	var body struct {
		Password string `json:"password"`
	}
	if len(c.Body()) > 0 && !decode(c, &body) {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	id, ok, err := h.target(c)
	if !ok {
		return err
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	result, err := h.svc.SetTemporaryPassword(auditContext(c, p), p, id, body.Password)
	if err != nil {
		return accountProblem(c, err)
	}
	return c.JSON(result)
}

// SendPasswordMail answers POST /v1/users/{id}/password-reset-mail.
//
//	@Summary		Parola sıfırlama e-postası gönder
//	@Description	Keycloak, kişinin Birincil e-postasına yeni parola seçme bağlantısı gönderir. Birincil e-posta kulüp alan adındaysa e-posta gönderilmez.
//	@Description
//	@Description	Yetki: users:manage rolü, ADMIN ya da YK grubu. ADMIN, YK ya da DK grubundaki ya da yönetim rolü taşıyan kişinin hesabını yalnız ADMIN grubu değiştirir.
//	@ID				sendUserPasswordResetMail
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Success		204	"E-posta gönderildi"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage rolü yok ya da kişi yönetim yetkisi taşıyor ve çağıran ADMIN grubunda değil (privileged_target)"
//	@Failure		404	{object}	openapi.Problem	"Kişi yok"
//	@Failure		409	{object}	openapi.Problem	"Çağıranın kendi hesabı (own_account), servis hesabı (service_account), silinmiş kişi (account_not_active) ya da Birincil e-posta yok (no_email)"
//	@Failure		422	{object}	openapi.Problem	"Birincil e-posta kulüp alan adında (club_domain)"
//	@Failure		502	{object}	openapi.Problem	"E-posta gönderilemedi (mail_not_sent)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/users/{id}/password-reset-mail [post]
func (h *UserAccountHandler) SendPasswordMail(c fiber.Ctx) error {
	return h.run(c, func(ctx context.Context, p authz.Principal, id uuid.UUID) error {
		return h.svc.SendPasswordMail(ctx, p, id)
	})
}

// SendVerificationMail answers POST /v1/users/{id}/email/verification-mail.
//
//	@Summary		Doğrulama e-postası gönder
//	@Description	Keycloak, kişinin Birincil e-postasına adresi doğrulayan bağlantıyı gönderir. Birincil e-posta kulüp alan adındaysa e-posta gönderilmez.
//	@Description
//	@Description	Yetki: users:manage rolü, ADMIN ya da YK grubu. ADMIN, YK ya da DK grubundaki ya da yönetim rolü taşıyan kişinin hesabını yalnız ADMIN grubu değiştirir.
//	@ID				sendUserVerificationMail
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Success		204	"E-posta gönderildi"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage rolü yok ya da kişi yönetim yetkisi taşıyor ve çağıran ADMIN grubunda değil (privileged_target)"
//	@Failure		404	{object}	openapi.Problem	"Kişi yok"
//	@Failure		409	{object}	openapi.Problem	"Çağıranın kendi hesabı (own_account), servis hesabı (service_account), silinmiş kişi (account_not_active) ya da Birincil e-posta yok (no_email)"
//	@Failure		422	{object}	openapi.Problem	"Birincil e-posta kulüp alan adında (club_domain)"
//	@Failure		502	{object}	openapi.Problem	"E-posta gönderilemedi (mail_not_sent)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/users/{id}/email/verification-mail [post]
func (h *UserAccountHandler) SendVerificationMail(c fiber.Ctx) error {
	return h.run(c, func(ctx context.Context, p authz.Principal, id uuid.UUID) error {
		return h.svc.SendVerificationMail(ctx, p, id)
	})
}

// ChangeEmail answers PUT /v1/users/{id}/email {address, verified, primary}.
//
//	@Summary		Kişisel e-postayı değiştir
//	@Description	Kişiye yeni Kişisel e-posta verir; verified true ise adres çağıranın beyanıyla doğrulanmış sayılır. primary true ise ve önceki Kişisel e-posta Birincil idiyse ya da Birincil e-posta yoksa yeni adres Birincil e-posta da olur. Okul ve kulüp alan adındaki adresler kabul edilmez; Okul e-postası bu uçla yazılmaz, YTÜ hesabından gelir.
//	@Description
//	@Description	Yetki: users:manage rolü, ADMIN ya da YK grubu. ADMIN, YK ya da DK grubundaki ya da yönetim rolü taşıyan kişinin hesabını yalnız ADMIN grubu değiştirir.
//	@ID				changeUserEmail
//	@Tags			Kişiler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Param			body	body	userEmailChangeBody	true	"Yeni Kişisel e-posta; bilinmeyen alan reddedilir"
//	@Success		204	"E-posta değişti"
//	@Failure		400	{object}	openapi.Problem	"id ya da gövde geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage rolü yok ya da kişi yönetim yetkisi taşıyor ve çağıran ADMIN grubunda değil (privileged_target)"
//	@Failure		404	{object}	openapi.Problem	"Kişi yok"
//	@Failure		409	{object}	openapi.Problem	"Çağıranın kendi hesabı (own_account), servis hesabı (service_account), silinmiş kişi (account_not_active) ya da adres başka hesapta (email_taken)"
//	@Failure		422	{object}	openapi.Problem	"Adres geçersiz (email_invalid), okul alan adında (school_domain) ya da kulüp alan adında (club_domain)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/users/{id}/email [put]
func (h *UserAccountHandler) ChangeEmail(c fiber.Ctx) error {
	var body struct {
		Address  string `json:"address"`
		Verified bool   `json:"verified"`
		Primary  bool   `json:"primary"`
	}
	if !decode(c, &body) {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	return h.run(c, func(ctx context.Context, p authz.Principal, id uuid.UUID) error {
		return h.svc.ChangeEmail(ctx, p, id, identity.EmailChange{
			Address: body.Address, Verified: body.Verified, Primary: body.Primary,
		})
	})
}

// VerifyEmail answers POST /v1/users/{id}/email/verify {kind?}: the
// Primary e-mail without a body, the Personal e-mail with kind "personal".
//
//	@Summary		E-postayı doğrulanmış işaretle
//	@Description	Bir adresi çağıranın beyanıyla doğrulanmış işaretler: gövdesiz ya da kind primary ise Birincil e-postayı, kind personal ise Kişisel e-postayı. Adres zaten doğrulanmışsa değişiklik olmaz (204); kulüp alan adındaki adres işaretlenmez.
//	@Description
//	@Description	Yetki: users:manage rolü, ADMIN ya da YK grubu. ADMIN, YK ya da DK grubundaki ya da yönetim rolü taşıyan kişinin hesabını yalnız ADMIN grubu değiştirir.
//	@ID				verifyUserEmail
//	@Tags			Kişiler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Param			body	body	userEmailVerifyBody	false	"İsteğe bağlı; gövdesiz istek Birincil e-postayı işaretler"
//	@Success		204	"Doğrulanmış işaretlendi"
//	@Failure		400	{object}	openapi.Problem	"id ya da gövde geçersiz, kind bilinmiyor"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage rolü yok ya da kişi yönetim yetkisi taşıyor ve çağıran ADMIN grubunda değil (privileged_target)"
//	@Failure		404	{object}	openapi.Problem	"Kişi yok"
//	@Failure		409	{object}	openapi.Problem	"Çağıranın kendi hesabı (own_account), servis hesabı (service_account), silinmiş kişi (account_not_active) ya da adres yok (no_email, no_address)"
//	@Failure		422	{object}	openapi.Problem	"Adres kulüp alan adında (club_domain)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/users/{id}/email/verify [post]
func (h *UserAccountHandler) VerifyEmail(c fiber.Ctx) error {
	var body struct {
		Kind string `json:"kind"`
	}
	if len(c.Body()) > 0 && !decode(c, &body) {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	return h.run(c, func(ctx context.Context, p authz.Principal, id uuid.UUID) error {
		return h.svc.VerifyEmail(ctx, p, id, body.Kind)
	})
}

// SetPrimary answers PUT /v1/users/{id}/email/primary {kind}.
//
//	@Summary		Birincil e-postayı seç
//	@Description	Okul ya da Kişisel e-postayı Birincil e-posta yapar. Kişisel e-posta önce doğrulanmış olmalıdır; kulüp alan adındaki adres Birincil olamaz. Zaten Birincil ise değişiklik olmaz (204).
//	@Description
//	@Description	Yetki: users:manage rolü, ADMIN ya da YK grubu. ADMIN, YK ya da DK grubundaki ya da yönetim rolü taşıyan kişinin hesabını yalnız ADMIN grubu değiştirir.
//	@ID				setUserPrimaryEmail
//	@Tags			Kişiler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Param			body	body	userPrimaryEmailBody	true	"Birincil olacak e-posta"
//	@Success		204	"Birincil e-posta seçildi"
//	@Failure		400	{object}	openapi.Problem	"id ya da gövde geçersiz, kind school ya da personal değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage rolü yok ya da kişi yönetim yetkisi taşıyor ve çağıran ADMIN grubunda değil (privileged_target)"
//	@Failure		404	{object}	openapi.Problem	"Kişi yok"
//	@Failure		409	{object}	openapi.Problem	"Çağıranın kendi hesabı (own_account), servis hesabı (service_account), silinmiş kişi (account_not_active), adres yok (no_address) ya da Kişisel e-posta doğrulanmamış (email_not_verified)"
//	@Failure		422	{object}	openapi.Problem	"Adres kulüp alan adında (club_domain)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/users/{id}/email/primary [put]
func (h *UserAccountHandler) SetPrimary(c fiber.Ctx) error {
	var body struct {
		Kind string `json:"kind"`
	}
	if !decode(c, &body) {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	return h.run(c, func(ctx context.Context, p authz.Principal, id uuid.UUID) error {
		return h.svc.SetPrimary(ctx, p, id, body.Kind)
	})
}

// SetRequiredActions answers PUT /v1/users/{id}/required-actions {actions}.
//
//	@Summary		Gerekli işlemleri ayarla
//	@Description	Bu uçla yönetilen gerekli işlemleri (UPDATE_PASSWORD, CONFIGURE_TOTP, webauthn-register-passwordless, VERIFY_EMAIL) tam olarak verilen liste yapar; hesabın taşıdığı başka işlemler kalır. actions boş liste olabilir ama verilmelidir.
//	@Description
//	@Description	Yetki: users:manage rolü, ADMIN ya da YK grubu. ADMIN, YK ya da DK grubundaki ya da yönetim rolü taşıyan kişinin hesabını yalnız ADMIN grubu değiştirir.
//	@ID				setUserRequiredActions
//	@Tags			Kişiler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Param			body	body	userRequiredActionsBody	true	"Yönetilen gerekli işlemlerin tamamı"
//	@Success		204	"Gerekli işlemler ayarlandı"
//	@Failure		400	{object}	openapi.Problem	"id ya da gövde geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage rolü yok ya da kişi yönetim yetkisi taşıyor ve çağıran ADMIN grubunda değil (privileged_target)"
//	@Failure		404	{object}	openapi.Problem	"Kişi yok"
//	@Failure		409	{object}	openapi.Problem	"Çağıranın kendi hesabı (own_account), servis hesabı (service_account) ya da silinmiş kişi (account_not_active)"
//	@Failure		422	{object}	openapi.Problem	"Bilinmeyen işlem (unknown_required_action)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/users/{id}/required-actions [put]
func (h *UserAccountHandler) SetRequiredActions(c fiber.Ctx) error {
	var body struct {
		Actions []string `json:"actions"`
	}
	if !decode(c, &body) || body.Actions == nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	return h.run(c, func(ctx context.Context, p authz.Principal, id uuid.UUID) error {
		return h.svc.SetRequiredActions(ctx, p, id, body.Actions)
	})
}

// DeleteCredential answers DELETE /v1/users/{id}/credentials/{credentialId}.
//
//	@Summary		Kimlik bilgisini sil
//	@Description	Kişinin bir parola, doğrulayıcı uygulama ya da geçiş anahtarı (passkey) kimlik bilgisini siler.
//	@Description
//	@Description	Yetki: users:manage rolü, ADMIN ya da YK grubu. ADMIN, YK ya da DK grubundaki ya da yönetim rolü taşıyan kişinin hesabını yalnız ADMIN grubu değiştirir.
//	@ID				deleteUserCredential
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Param			credentialId	path	string	true	"Kimlik bilgisinin kimliği; GET /users/{id}/account yanıtında bulunur"	format(uuid)
//	@Success		204	"Silindi"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage rolü yok ya da kişi yönetim yetkisi taşıyor ve çağıran ADMIN grubunda değil (privileged_target)"
//	@Failure		404	{object}	openapi.Problem	"Kişi yok, kimlik bilgisi yok ya da silinebilen bir türden değil (credential_not_found)"
//	@Failure		409	{object}	openapi.Problem	"Çağıranın kendi hesabı (own_account), servis hesabı (service_account) ya da silinmiş kişi (account_not_active)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/users/{id}/credentials/{credentialId} [delete]
func (h *UserAccountHandler) DeleteCredential(c fiber.Ctx) error {
	return h.run(c, func(ctx context.Context, p authz.Principal, id uuid.UUID) error {
		return h.svc.DeleteCredential(ctx, p, id, c.Params("credentialId"))
	})
}

// UnlinkIdentity answers DELETE /v1/users/{id}/identity-providers/{provider}.
//
//	@Summary		Kimlik sağlayıcı bağını kaldır
//	@Description	Hesabın bir kimlik sağlayıcıyla bağını kaldırır. YTÜ bağı kaldırılırsa hesabın Doğrulanmış YTÜ hesabı kilidi kalkar; core'daki YTÜ bağlı işareti (ytuLinked) kalır ve kişinin sonraki YTÜ girişine göre güncellenir.
//	@Description
//	@Description	Yetki: users:manage rolü, ADMIN ya da YK grubu. ADMIN, YK ya da DK grubundaki ya da yönetim rolü taşıyan kişinin hesabını yalnız ADMIN grubu değiştirir.
//	@ID				unlinkUserIdentityProvider
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Param			provider	path	string	true	"Kimlik sağlayıcının takma adı (ör. OBS)"
//	@Success		204	"Bağ kaldırıldı"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage rolü yok ya da kişi yönetim yetkisi taşıyor ve çağıran ADMIN grubunda değil (privileged_target)"
//	@Failure		404	{object}	openapi.Problem	"Kişi yok ya da bu sağlayıcıyla bağı yok (provider_not_found)"
//	@Failure		409	{object}	openapi.Problem	"Çağıranın kendi hesabı (own_account), servis hesabı (service_account) ya da silinmiş kişi (account_not_active)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/users/{id}/identity-providers/{provider} [delete]
func (h *UserAccountHandler) UnlinkIdentity(c fiber.Ctx) error {
	return h.run(c, func(ctx context.Context, p authz.Principal, id uuid.UUID) error {
		return h.svc.UnlinkIdentity(ctx, p, id, c.Params("provider"))
	})
}

// ClearLockout answers DELETE /v1/users/{id}/lockout.
//
//	@Summary		Hesap kilidini kaldır
//	@Description	Kaba kuvvet korumasının hesaba koyduğu geçici kilidi kaldırır.
//	@Description
//	@Description	Yetki: users:manage rolü, ADMIN ya da YK grubu. ADMIN, YK ya da DK grubundaki ya da yönetim rolü taşıyan kişinin hesabını yalnız ADMIN grubu değiştirir.
//	@ID				clearUserLockout
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Success		204	"Kilit kaldırıldı"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage rolü yok ya da kişi yönetim yetkisi taşıyor ve çağıran ADMIN grubunda değil (privileged_target)"
//	@Failure		404	{object}	openapi.Problem	"Kişi yok"
//	@Failure		409	{object}	openapi.Problem	"Çağıranın kendi hesabı (own_account), servis hesabı (service_account) ya da silinmiş kişi (account_not_active)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/users/{id}/lockout [delete]
func (h *UserAccountHandler) ClearLockout(c fiber.Ctx) error {
	return h.run(c, func(ctx context.Context, p authz.Principal, id uuid.UUID) error {
		return h.svc.ClearLockout(ctx, p, id)
	})
}
