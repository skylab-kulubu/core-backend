package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/middlewares"
	"github.com/skylab-kulubu/core-backend/internal/optional"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/teamcode"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"github.com/skylab-kulubu/skykit-go/obs"
)

type IdentityHandler struct {
	svc identity.Service
	// accounts, when set, writes the names PatchUser is given to the
	// person's Keycloak account too (docs/user-accounts.md).
	accounts *identity.UserAccounts
}

func NewIdentityHandler(svc identity.Service) *IdentityHandler {
	return &IdentityHandler{svc: svc}
}

// WithAccounts makes PatchUser write names to the Keycloak account as well.
func (h *IdentityHandler) WithAccounts(accounts *identity.UserAccounts) *IdentityHandler {
	h.accounts = accounts
	return h
}

type addMemberBody struct {
	UserID uuid.UUID `json:"userId" validate:"required"`
	// UnverifiedAck: the caller confirmed the warning that the person is not
	// YTÜ-linked. Optional; it never decides the add.
	UnverifiedAck bool `json:"unverifiedAck"`
} //	@name	GroupMemberAdd

// groupCreateBody is POST /v1/groups's body, for the document.
type groupCreateBody struct {
	Name     string `json:"name" validate:"required" example:"WEBLAB"`
	ParentID string `json:"parentId" example:"5f7c2a8e-0000-4000-8000-000000000001"`
} //	@name	GroupCreate

// groupUpdateBody is PATCH /v1/groups/{groupId}'s body, for the document.
type groupUpdateBody struct {
	Name       string            `json:"name" example:"WEBLAB"`
	Attributes map[string]string `json:"attributes"`
} //	@name	GroupUpdate

// subTeamCreateBody is POST /v1/groups/{groupId}/children's body, for the
// document.
type subTeamCreateBody struct {
	Code          string `json:"code" validate:"required" example:"FRONT"`
	DisplayNameTr string `json:"displayNameTr" validate:"required" example:"Ön yüz"`
	DisplayNameEn string `json:"displayNameEn" example:"Front end"`
} //	@name	SubTeamCreate

// teamCodeBody is PUT /v1/groups/{groupId}/code's body, for the document.
type teamCodeBody struct {
	Code string `json:"code" validate:"required" example:"FRONT"`
} //	@name	TeamCodeChange

// teamLeaderAddBody is POST /v1/groups/{groupId}/leaders's body, for the
// document.
type teamLeaderAddBody struct {
	UserID uuid.UUID `json:"userId" validate:"required"`
	Kind   string    `json:"kind" enums:"LIDERLER,KOORDINATORLER" example:"LIDERLER"`
} //	@name	TeamLeaderAdd

// teamMoveBody is POST /v1/groups/{groupId}/move's body, for the document.
type teamMoveBody struct {
	ParentID string `json:"parentId" validate:"required" example:"5f7c2a8e-0000-4000-8000-000000000001"`
} //	@name	TeamMove

// A duplicate choice is ambiguous, and null must not silently keep the
// old value in a request that changes several settings.
type reportAccessChoice struct{ value *string }

func (choice *reportAccessChoice) UnmarshalJSON(raw []byte) error {
	if choice.value != nil {
		return identity.ErrInvalid
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	choice.value = &value
	return nil
}

// teamSettingsBody is PUT /v1/groups/{groupId}/settings's body, for the
// document: a field left out keeps its value.
type teamSettingsBody struct {
	CompetitionManagers  *string `json:"competitionManagers" enums:"leaders,members"`
	ProblemReportAccess  *string `json:"problemReportAccess" enums:"leaders,members"`
	NewsMemberAuthoring  *string `json:"newsMemberAuthoring" enums:"leaders,members"`
	MeetingLateMinutes   *int    `json:"meetingLateMinutes" minimum:"0" maximum:"240"`
	AbsenceNoticeExcused *bool   `json:"absenceNoticeExcused"`
	MemberResources      *bool   `json:"memberResources"`
} //	@name	TeamSettingsChange

// teamProfileBody is PATCH /v1/groups/{groupId}/profile's body, for the
// document: a field left out keeps its value, null or "" clears it.
type teamProfileBody struct {
	DisplayNameTr *string    `json:"displayNameTr" maxLength:"64" example:"Web Laboratuvarı"`
	DisplayNameEn *string    `json:"displayNameEn" maxLength:"64" example:"Web Lab"`
	DescriptionTr *string    `json:"descriptionTr" maxLength:"255" example:"Kulübün web ürünlerini geliştirir."`
	DescriptionEn *string    `json:"descriptionEn" maxLength:"255" example:"Builds the club's web products."`
	LogoMediaID   *uuid.UUID `json:"logoMediaId"`
} //	@name	TeamProfileChange

type createUserBody struct {
	Email     string `json:"email" validate:"required" example:"ayse@example.com"`
	FirstName string `json:"firstName" example:"Ayşe"`
	LastName  string `json:"lastName" example:"Işık"`
} //	@name	UserCreate

// userPatchBody is PATCH /v1/users/{id}'s body, for the document: a field
// left out keeps its value.
type userPatchBody struct {
	FirstName  *string `json:"firstName" example:"Ayşe"`
	LastName   *string `json:"lastName" example:"Işık"`
	Linkedin   *string `json:"linkedin"`
	University *string `json:"university"`
	Faculty    *string `json:"faculty"`
	Department *string `json:"department"`
	Phone      *string `json:"phone" example:"+905550000000"`
} //	@name	UserPatch

func caller(c fiber.Ctx) (authz.Principal, error) {
	ident, ok := c.Locals(authn.LocalsIdentity).(authn.Identity)
	if !ok {
		return authz.Principal{}, fiber.ErrUnauthorized
	}
	return authz.Principal{
		ID: ident.ID.String(), Groups: ident.Groups, Roles: ident.Roles,
		Product: ident.Product, Client: ident.Client, ServiceAccount: ident.ServiceAccount,
		Route: routePattern(c),
	}, nil
}

// routePattern is the method and pattern of the route c matched
// ("DELETE /v1/events/:id"): the role mode's disagreement count names the
// endpoint by it, never by the path asked for, which can carry ids.
func routePattern(c fiber.Ctx) string {
	route := c.Route()
	if route == nil || route.Path == "" {
		return ""
	}
	return c.Method() + " " + route.Path
}

// auditUnavailableCode answers a Group write whose audit row could not be
// opened: the change was not made (docs/team-audit.md).
const auditUnavailableCode = "audit_unavailable"

// auditContext carries the caller of a Group write to the Team audit record
// (docs/team-audit.md): their subject, the client their token was issued to
// and the request's id, as Privileged; a delegated write names its Leader
// basis itself (docs/team-delegation.md). A caller whose subject is not an
// id carries no actor, and the write is refused (503).
func auditContext(c fiber.Ctx, p authz.Principal) context.Context {
	id, err := uuid.Parse(p.ID)
	if err != nil {
		return c.Context()
	}
	return teamaudit.WithActor(c.Context(), teamaudit.Actor{
		ID: id, Basis: teamaudit.BasisPrivileged, Client: p.Client, CorrelationID: obs.RequestID(c),
	})
}

// callerOrNil is the signed-in caller, nil when signed out: who a read that
// hides drafts answers.
func callerOrNil(c fiber.Ctx) *authz.Principal {
	p, err := caller(c)
	if err != nil {
		return nil
	}
	return &p
}

// optionalCaller is the signed-in caller, or the zero Principal when the
// request carries no identity.
func optionalCaller(c fiber.Ctx) authz.Principal {
	p, err := caller(c)
	if err != nil {
		return authz.Principal{}
	}
	return p
}

func identityError(c fiber.Ctx, err error) error {
	if handled, answer := linkProblem(c, err); handled {
		return answer
	}
	var profile *identity.TeamProfileError
	var attribute *identity.GroupAttributeError
	var deletion *identity.GroupDeleteError
	var name *teamcode.Error
	var refused *identity.DelegationError
	var rule *identity.RoleRuleError
	var structure *identity.TeamStructureError
	var invalid *identity.InvalidError
	switch {
	case errors.As(err, &profile):
		fields := fiber.Map{"field": profile.Field, "reason": profile.Reason}
		if profile.Max > 0 {
			fields["max"] = profile.Max
		}
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "A profile text cannot be stored.", "team_profile_invalid", fields)
	case errors.As(err, &attribute):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "An attribute value is too long to store.", "group_attribute_too_long",
			fiber.Map{"attribute": attribute.Attribute, "max": identity.MaxGroupAttribute})
	case errors.As(err, &deletion):
		if deletion.Status == fiber.StatusServiceUnavailable {
			c.Set(fiber.HeaderCacheControl, "no-store")
			c.Set(fiber.HeaderRetryAfter, "1")
		}
		fields := fiber.Map{"members": deletion.Members, "children": deletion.Children}
		if len(deletion.Records) > 0 {
			fields["records"] = deletion.Records
		}
		return problemWithFields(c, deletion.Status, delegationTitles[deletion.Status], deletion.Detail, deletion.Code, fields)
	case errors.As(err, &structure):
		var fields fiber.Map
		if len(structure.Records) > 0 {
			fields = fiber.Map{"records": structure.Records}
		}
		return problemWithFields(c, structure.Status, delegationTitles[structure.Status], structure.Detail, structure.Code, fields)
	case errors.As(err, &rule):
		return roleRuleError(c, rule)
	case errors.As(err, &name):
		return groupNameError(c, name)
	case errors.As(err, &refused):
		return delegationError(c, refused)
	case errors.Is(err, fiber.ErrUnauthorized):
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	case errors.Is(err, identity.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, identity.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, identity.ErrAccountErasureDisabled), errors.Is(err, identity.ErrAccountAccessUnavailable):
		c.Set(fiber.HeaderCacheControl, "no-store")
		c.Set(fiber.HeaderRetryAfter, "1")
		code := "account_access_unavailable"
		if errors.Is(err, identity.ErrAccountErasureDisabled) {
			code = "account_erasure_disabled"
		}
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", code)
	case errors.As(err, &invalid):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Bad Request", invalid.Code, invalid.Fields)
	case errors.Is(err, identity.ErrInvalid), errors.Is(err, user.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "identity_invalid")
	case errors.Is(err, user.ErrConflict):
		return problemCode(c, fiber.StatusConflict, "Conflict", "user_conflict")
	case errors.Is(err, user.ErrAccountBlocked):
		return problemCode(c, fiber.StatusConflict, "Conflict", middlewares.CodeAccountBlocked)
	case errors.Is(err, user.ErrYTUManaged):
		// Admins do not override the YTÜ values either: the person's next
		// YTÜ login would silently put them back.
		return problemCode(c, fiber.StatusConflict, "Conflict", ytuManagedCode)
	case errors.Is(err, user.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, identity.ErrProblemReportOwnerUnverified):
		// Nothing was written. The owner may be readable on the next try.
		c.Set(fiber.HeaderCacheControl, "no-store")
		c.Set(fiber.HeaderRetryAfter, "1")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "problem_report_unavailable")
	case errors.Is(err, teamaudit.ErrUnavailable), errors.Is(err, teamcode.ErrUnavailable):
		// The change was not made: without its audit row there is none.
		c.Set(fiber.HeaderCacheControl, "no-store")
		c.Set(fiber.HeaderRetryAfter, "1")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", auditUnavailableCode)
	default:
		return err
	}
}

// delegationTitles are the titles of a delegated refusal's statuses.
var delegationTitles = map[int]string{
	fiber.StatusForbidden:          "Forbidden",
	fiber.StatusConflict:           "Conflict",
	fiber.StatusTooManyRequests:    "Too Many Requests",
	fiber.StatusServiceUnavailable: "Service Unavailable",
}

// delegationError answers a delegated request core refused
// (docs/team-delegation.md) with its status and problem code.
func delegationError(c fiber.Ctx, err *identity.DelegationError) error {
	title, ok := delegationTitles[err.Status]
	if !ok {
		return err
	}
	if err.RetryAfter > 0 {
		c.Set(fiber.HeaderRetryAfter, strconv.Itoa(err.RetryAfter))
	}
	if err.Status == fiber.StatusServiceUnavailable {
		c.Set(fiber.HeaderCacheControl, "no-store")
	}
	return problemCode(c, err.Status, title, err.Code)
}

// roleRuleError answers a request a role rule refused (docs/team-delegation.md,
// "Role rules"): 403 direct_role_not_allowed or keycloak_admin_group, 409
// role_placement with the placement's reason.
func roleRuleError(c fiber.Ctx, err *identity.RoleRuleError) error {
	title, ok := delegationTitles[err.Status]
	if !ok {
		return err
	}
	var fields fiber.Map
	if err.Reason != "" {
		fields = fiber.Map{"reason": err.Reason}
	}
	return problemWithFields(c, err.Status, title, err.Detail, err.Code, fields)
}

// groupNameError answers a Group name the Team code rule refused
// (docs/team-codes.md): a name that is not a code or is reserved cannot be
// processed (422), one that is taken or would move a Privileged root
// conflicts with what exists (409).
func groupNameError(c fiber.Ctx, err *teamcode.Error) error {
	switch err.Code {
	case teamcode.NameTaken, teamcode.PrivilegedRoot:
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", err.Detail, err.Code)
	default:
		return problemDetailCode(c, fiber.StatusUnprocessableEntity, "Unprocessable Content", err.Detail, err.Code)
	}
}

// ListGroups answers GET /v1/groups: every Group of the realm.
//
//	@Summary		Grupları listele
//	@Description	Keycloak'taki bütün gruplar, yollarıyla ve öznitelikleriyle. Yetki: groups:manage ya da Privileged okuyucu (global:read); Lider de liste okumaz. Yalnız kişiler çağırır; servis hesabı 403.
//	@ID				listGroups
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}	identity.Group
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Grupları okuma yetkisi yok"
//	@Router			/groups [get]
func (h *IdentityHandler) ListGroups(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	groups, err := h.svc.ListGroups(c.Context(), p)
	if err != nil {
		return identityError(c, err)
	}
	return c.JSON(groups)
}

// GetGroup answers GET /v1/groups/{groupId}: the Group and its attributes.
//
//	@Summary		Grubu getir
//	@Description	Grup, yolu ve öznitelikleriyle (ekip ayarları da öznitelikte). Yetki: groups:manage ya da Privileged okuyucu (global:read). Ekip yetkilendirmesi (TEAM_DELEGATION) açıkken grubu yöneten Lider de okur (ekibi ya da üstündeki bir ekibin Lideri); Lidere bilinmeyen grup da 403. Grubun kimlik zinciri yollarla uyuşmazsa 409 group_tree_mismatch.
//	@ID				getGroup
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği (Privileged kişi grubun adını da verebilir; Lider yalnız kimlikle)"
//	@Success		200	{object}	identity.Group
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Grubu okuma yetkisi yok ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup yok"
//	@Failure		409	{object}	openapi.Problem	"Grubun üst zinciri yollarla uyuşmuyor (group_tree_mismatch)"
//	@Router			/groups/{groupId} [get]
func (h *IdentityHandler) GetGroup(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	g, err := h.svc.GetGroup(c.Context(), p, c.Params("groupId"))
	if err != nil {
		return identityError(c, err)
	}
	return c.JSON(g)
}

// CreateGroup answers POST /v1/groups {name, parentId}.
//
//	@Summary		Grup oluştur
//	@Description	parentId'nin altında (yoksa realm'in en üstünde) name adlı bir grup açar. Ad Ekip kodu kuralından geçer (geçersiz 422 invalid_name, ayrılmış 422 reserved_name; kullanımda 409 name_taken, Privileged kökü taşıyacaksa 409 privileged_root). Ekip yetkilendirmesi (TEAM_DELEGATION) açıkken Lider grubu adı (LIDERLER, KOORDINATORLER) 422 reserved_name (Lider grubu Lider atanarak açılır) ve Lider grubunun altına grup açılmaz (400). Rol grubunun (/ROLLER/<X>) altına grup 409 role_placement (reason roles_group_not_leaf). Değişiklik Ekip denetim kaydına yazılır; kayıt açılamazsa değişiklik yapılmaz (503 audit_unavailable). Yetki: groups:manage (Privileged okuyucu ve global:read değiştiremez); Lider bu rotayı kullanmaz.
//	@ID				createGroup
//	@Tags			Gruplar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body	groupCreateBody	true	"Yeni grup"
//	@Success		201	{object}	identity.Group
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, name boş, üst grup Lider grubu ya da Keycloak grubu reddetti"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"groups:manage yok"
//	@Failure		404	{object}	openapi.Problem	"Üst grup yok"
//	@Failure		409	{object}	openapi.Problem	"Ad kullanımda (name_taken), Privileged kök (privileged_root) ya da rol grubunun altı (role_placement; reason alanında neden)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Ad Ekip kodu değil (invalid_name) ya da ayrılmış (reserved_name)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı ya da Ekip kodu kilidi açılamadı; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/groups [post]
func (h *IdentityHandler) CreateGroup(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var body struct {
		Name     string `json:"name"`
		ParentID string `json:"parentId"`
	}
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	created, err := h.svc.CreateGroup(auditContext(c, p), p, body.ParentID, body.Name)
	if err != nil {
		return identityError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

// UpdateGroup answers PATCH /v1/groups/{groupId} {name, attributes}.
//
//	@Summary		Grubu değiştir
//	@Description	Grubun adını ve özniteliklerini yazar. attributes verilirse team_problem_report_access dışındaki özniteliklerin yerine geçer. Verilmezse öznitelikler kalır. Bir öznitelik değeri en çok 255 karakterdir (400 group_attribute_too_long; attribute, max). Sorun bildirimlerine erişim yalnız ekip ayarlarından değiştirilir. logo_media_id değişiyorsa yeni logo çağıranın kendi yüklediği kare bir team_logo Medyası olmalıdır (422 media_not_linkable, media_purpose_mismatch, media_not_square); verilmezse logo kalkar. Yeni ad Ekip kodu kuralından geçer (422 invalid_name, reserved_name; 409 name_taken, privileged_root) ve eski kod emekli edilir; aynı ad (boşluk ve harf büyüklüğü dışında) yeniden adlandırma sayılmaz. core kayıtları (etkinlik, sertifika, sertifika şablonu ve eşleşmesi, etkinlik ortak düzenleyeni, sertifika yazı tipi) ya da sorun bildirimi uygulama kaydı eski kodu anıyorsa ad değişmez: 409 code_in_use (records alanında kayıt türleri), ekip olmayan gruplarda da. Yalnız harf büyüklüğü değişiyorsa kod aynı kalır ve bu sorulmaz. Grubun client rollerini izin verilmeyen bir yere taşıyacak ad 409 role_placement (reason alanında neden). Ekip yetkilendirmesi (TEAM_DELEGATION) açıkken Lider grubu adı 422 reserved_name. Değişiklik Ekip denetim kaydına yazılır; kayıt açılamazsa değişiklik yapılmaz (503 audit_unavailable). Yetki: groups:manage (Privileged okuyucu ve global:read değiştiremez); Lider bu rotayı kullanmaz.
//	@ID				updateGroup
//	@Tags			Gruplar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği (Privileged kişi grubun adını da verebilir; Lider yalnız kimlikle)"
//	@Param			body	body	groupUpdateBody	true	"Yeni ad ve öznitelikler"
//	@Success		200	{object}	identity.Group
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, bir öznitelik değeri uzun (group_attribute_too_long; attribute, max) ya da Keycloak değişikliği reddetti"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"groups:manage yok"
//	@Failure		404	{object}	openapi.Problem	"Grup yok"
//	@Failure		409	{object}	openapi.Problem	"Ad kullanımda (name_taken), Privileged kök (privileged_root), eski kod kayıtlarda (code_in_use; records) ya da rol yerleşimi (role_placement; reason)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Ad Ekip kodu değil (invalid_name) ya da ayrılmış (reserved_name) ya da logo bağlanamaz (media_not_linkable, media_purpose_mismatch, media_not_square; mediaId, role)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı ya da Ekip kodu kilidi açılamadı; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/groups/{groupId} [patch]
func (h *IdentityHandler) UpdateGroup(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var body struct {
		Name       string            `json:"name"`
		Attributes map[string]string `json:"attributes"`
	}
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	updated, err := h.svc.UpdateGroup(auditContext(c, p), p, c.Params("groupId"), body.Name, body.Attributes)
	if err != nil {
		return identityError(c, err)
	}
	return c.JSON(updated)
}

// DeleteGroup answers DELETE /v1/groups/{groupId}.
//
//	@Summary		Grubu sil
//	@Description	Boş grubu siler. Ekip yetkilendirmesi (TEAM_DELEGATION) açıkken bir ekip altındaki bütün gruplarla birlikte silinir: hepsi alt ekip ya da Lider grubu olmalı, hiçbirinde üye olmamalı (409 not_empty; members ve children alanlarında sayılar), hiçbiri rol taşımamalı (403 group_delete_protected) ya da korunan olmamalı (403 protected_group), core kayıtları ya da sorun bildirimi uygulama kaydı kodlarından birini anmamalı (409 code_in_use; records alanında kayıt türleri: event, certificate, certificate_template, certificate_template_binding, event_co_organizer, certificate_font, problem_report_app). Kapalıyken altında grup olan ekip 409 not_empty. Yapı, rol ya da Lider grupları ve bunların altı 403 group_delete_protected; Privileged kök, üstü ya da altı 409 privileged_root; ağaç doğrulanamazsa 409 group_tree_mismatch; rol eşlemeleri okunamazsa 503 protection_unverified (Retry-After). Bırakılan kodlar emekli edilir. Değişiklik Ekip denetim kaydına yazılır; kayıt açılamazsa değişiklik yapılmaz (503 audit_unavailable). Yetki: groups:manage (Privileged okuyucu ve global:read değiştiremez). Ekip yetkilendirmesi (TEAM_DELEGATION) açıkken alt ekibi kesin yöneten Lider de siler (kendi ekibini ve üst ekibi değil). Lider yazması: kişi başına dakikada 60 ve aynı anda bir yazma (429 rate_limited, Retry-After); koruma doğrulanamazsa 503 protection_unverified; reddedilen istek de Ekip denetim kaydına denied satırı olarak yazılır.
//	@ID				deleteGroup
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği"
//	@Success		204	"Grup silindi"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Silme yetkisi yok, korunan grup (protected_group) ya da silinemeyen grup (group_delete_protected)"
//	@Failure		404	{object}	openapi.Problem	"Grup yok"
//	@Failure		409	{object}	openapi.Problem	"Grup boş değil (not_empty; members, children), kod kullanımda (code_in_use; records), Privileged kök (privileged_root) ya da ağaç uyuşmuyor (group_tree_mismatch)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"Lider yazma bütçesi aşıldı (rate_limited)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı (audit_unavailable) ya da koruma doğrulanamadı (protection_unverified)"
//	@Router			/groups/{groupId} [delete]
func (h *IdentityHandler) DeleteGroup(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	if err := h.svc.DeleteGroup(auditContext(c, p), p, c.Params("groupId")); err != nil {
		return identityError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// CreateSubTeam answers POST /v1/groups/{id}/children: a Sub-team under
// the Team, with its display names (docs/team-delegation.md "Team
// structure").
//
//	@Summary		Alt ekip aç
//	@Description	Ekibin altında code kodlu bir alt ekip açar, görünen adlarıyla (displayNameTr zorunlu, her biri en çok 80 karakter). Üst grup ekip olmalı (alan, kök, Lider grubu ya da /UYELER dışı 400). Kod Ekip kodu kuralından geçer ve her yerde boş olmalı (422 invalid_name; LIDERLER, KOORDINATORLER ve onlar gibi başlayan adlar 422 reserved_name; kullanımda 409 name_taken). Yapı sınırları herkes için: üst ekibin altında en çok 2 alt ekip katmanı ve 128 karakter yol (409 depth_limit), ekip başına en çok 20 alt ekip (409 children_limit). Yanıt açılan gruptur. Değişiklik Ekip denetim kaydına yazılır; kayıt açılamazsa değişiklik yapılmaz (503 audit_unavailable). Yetki: groups:manage (Privileged okuyucu açamaz); Ekip yetkilendirmesi (TEAM_DELEGATION) açıkken ekibi yöneten Lider de açar. Lider yazması: kişi başına dakikada 60 ve aynı anda bir yazma (429 rate_limited, Retry-After); koruma doğrulanamazsa 503 protection_unverified; reddedilen istek de Ekip denetim kaydına denied satırı olarak yazılır.
//	@ID				createSubTeam
//	@Tags			Gruplar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği"
//	@Param			body	body	subTeamCreateBody	true	"Alt ekibin kodu ve görünen adları"
//	@Success		201	{object}	identity.Group
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, code ya da displayNameTr boş, görünen ad 80 karakteri aşıyor ya da üst grup ekip değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Alt ekip açma yetkisi yok ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Üst grup yok"
//	@Failure		409	{object}	openapi.Problem	"Kod kullanımda (name_taken), Privileged kök (privileged_root), yapı sınırı (depth_limit, children_limit) ya da ağaç uyuşmuyor (group_tree_mismatch)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Kod geçersiz (invalid_name) ya da ayrılmış (reserved_name)"
//	@Failure		429	{object}	openapi.Problem	"Lider yazma bütçesi aşıldı (rate_limited)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı ya da Ekip kodu kilidi açılamadı (audit_unavailable) ya da koruma doğrulanamadı (protection_unverified)"
//	@Router			/groups/{groupId}/children [post]
func (h *IdentityHandler) CreateSubTeam(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var body struct {
		Code          string `json:"code"`
		DisplayNameTr string `json:"displayNameTr"`
		DisplayNameEn string `json:"displayNameEn"`
	}
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	created, err := h.svc.CreateSubTeam(auditContext(c, p), p, c.Params("groupId"), identity.NewSubTeam{
		Code: body.Code, DisplayNameTr: body.DisplayNameTr, DisplayNameEn: body.DisplayNameEn,
	})
	if err != nil {
		return identityError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

// ChangeTeamCode answers PUT /v1/groups/{id}/code: the Team's new code
// (docs/team-delegation.md "Team structure").
//
//	@Summary		Ekibin kodunu değiştir
//	@Description	Ekibin kodunu (Keycloak'taki adını) değiştirir; altındaki bütün gruplar onunla taşınır ve eski kod emekli edilir (renamed). Yalnız ekip (öteki gruplar 400). Aynı kod değişiklik yapmadan 200. Kod Ekip kodu kuralından geçer (422 invalid_name, reserved_name; 409 name_taken, privileged_root); daha uzun yollar yapı sınırını aşarsa 409 depth_limit. core kayıtları ya da sorun bildirimi uygulama kaydı eski kodu anıyorsa 409 code_in_use (records alanında kayıt türleri). Değişiklik Ekip denetim kaydına yazılır; kayıt açılamazsa değişiklik yapılmaz (503 audit_unavailable). Yetki: groups:manage (Privileged okuyucu değiştiremez). Lider varsayılan olarak 403 team_code_privileged_only alır; TEAM_DELEGATION_LEADER_CODES açıkken alt ekibi kesin yöneten Lider değiştirir (kendi ekibini ve üst ekibi değil). Lider yazması: kişi başına dakikada 60 ve aynı anda bir yazma (429 rate_limited, Retry-After); koruma doğrulanamazsa 503 protection_unverified; reddedilen istek de Ekip denetim kaydına denied satırı olarak yazılır.
//	@ID				changeTeamCode
//	@Tags			Gruplar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği"
//	@Param			body	body	teamCodeBody	true	"Yeni kod"
//	@Success		200	{object}	identity.Group
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, code boş ya da grup ekip değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kod değiştirme yetkisi yok (team_code_privileged_only) ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup yok"
//	@Failure		409	{object}	openapi.Problem	"Kod kullanımda (name_taken), Privileged kök (privileged_root), eski kod kayıtlarda (code_in_use; records), yapı sınırı (depth_limit) ya da ağaç uyuşmuyor (group_tree_mismatch)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Kod geçersiz (invalid_name) ya da ayrılmış (reserved_name)"
//	@Failure		429	{object}	openapi.Problem	"Lider yazma bütçesi aşıldı (rate_limited)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı ya da Ekip kodu kilidi açılamadı (audit_unavailable) ya da koruma doğrulanamadı (protection_unverified)"
//	@Router			/groups/{groupId}/code [put]
func (h *IdentityHandler) ChangeTeamCode(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var body struct {
		Code string `json:"code"`
	}
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	updated, err := h.svc.ChangeTeamCode(auditContext(c, p), p, c.Params("groupId"), body.Code)
	if err != nil {
		return identityError(c, err)
	}
	return c.JSON(updated)
}

// TeamLeaders answers GET /v1/groups/{id}/leaders (docs/team-delegation.md
// "Leaders").
//
//	@Summary		Ekibin Liderlerini listele
//	@Description	Ekibin Liderleri ve koordinatörleri: önce LIDERLER, sonra KOORDINATORLER, her biri kullanıcı adına göre; kind kişinin Lider grubunu, groupId o grubu verir. Yalnız ekip (öteki gruplar 400). Yetki: groups:manage ya da Privileged okuyucu (global:read) kişinin bütün kaydını görür; Ekip yetkilendirmesi (TEAM_DELEGATION) açıkken ekibi yöneten Lider de okur ve kişinin yalnız kimliğini, adını, e-postasını ve fotoğrafını görür. Yanıt önbelleğe alınmaz.
//	@ID				listTeamLeaders
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği"
//	@Success		200	{array}	identity.TeamLeader
//	@Failure		400	{object}	openapi.Problem	"Grup ekip değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Ekibi okuma yetkisi yok ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup yok"
//	@Failure		409	{object}	openapi.Problem	"Grubun üst zinciri yollarla uyuşmuyor (group_tree_mismatch)"
//	@Router			/groups/{groupId}/leaders [get]
func (h *IdentityHandler) TeamLeaders(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	leaders, err := h.svc.TeamLeaders(c.Context(), p, c.Params("groupId"))
	if err != nil {
		return identityError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(leaders)
}

// AddTeamLeader answers POST /v1/groups/{id}/leaders {userId, kind?}.
//
//	@Summary		Ekibe Lider ata
//	@Description	Kişiyi ekibin Lider grubuna ekler: kind LIDERLER (varsayılan) ya da KOORDINATORLER. Ekibin o Lider grubu yoksa ekibin hemen altında açılır (ekip yetkilendirmesi açıkken Lider grubunun açıldığı tek yol). Yalnız ekip (öteki gruplar 400). Kişi core'da etkin bir hesap olmalı (404). Tekrar atama değişiklik yapmaz. Değişiklik Ekip denetim kaydına yazılır; kayıt açılamazsa değişiklik yapılmaz (503 audit_unavailable). Yetki: groups:manage (Privileged okuyucu atayamaz); Ekip yetkilendirmesi (TEAM_DELEGATION) açıkken alt ekibi kesin yöneten Lider de atar (kendi ekibine, kendini ya da eş Lider atayamaz; üst ekibin Liderleri yalnız Privileged'ın). Lider ataması kişiyi en çok TEAM_DELEGATION_GROUP_LIMIT (25) gruba doğrudan koyar (409 group_limit); yoldaki bir grup adı başka bir grupla çakışıyorsa 409 team_code_not_unique; korunan Lider grubu 403 protected_group. Lider yazması: kişi başına dakikada 60 ve aynı anda bir yazma (429 rate_limited, Retry-After); koruma doğrulanamazsa 503 protection_unverified; reddedilen istek de Ekip denetim kaydına denied satırı olarak yazılır.
//	@ID				addTeamLeader
//	@Tags			Gruplar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği"
//	@Param			body	body	teamLeaderAddBody	true	"Atanacak kişi ve Lider grubu"
//	@Success		204	"Lider atandı"
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, userId yok, kind geçersiz ya da grup ekip değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Lider atama yetkisi yok ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup yok ya da kişi core'da etkin hesap değil"
//	@Failure		409	{object}	openapi.Problem	"Grup sınırı (group_limit), ad çakışması (team_code_not_unique) ya da ağaç uyuşmuyor (group_tree_mismatch)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"Lider yazma bütçesi aşıldı (rate_limited)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı ya da Ekip kodu kilidi açılamadı (audit_unavailable) ya da koruma doğrulanamadı (protection_unverified)"
//	@Router			/groups/{groupId}/leaders [post]
func (h *IdentityHandler) AddTeamLeader(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var body struct {
		UserID uuid.UUID `json:"userId"`
		Kind   string    `json:"kind"`
	}
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	if body.UserID == uuid.Nil {
		return missingField(c, "userId")
	}
	if err := h.svc.AddTeamLeader(auditContext(c, p), p, c.Params("groupId"), body.UserID, body.Kind); err != nil {
		return identityError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// RemoveTeamLeader answers DELETE /v1/groups/{id}/leaders/{userId} with
// whether the Team has no Leader left.
//
//	@Summary		Ekipten Lideri çıkar
//	@Description	Kişiyi ekibin doğrudan içinde olduğu bütün Lider gruplarından çıkarır (hiçbirinde değilse 404). lastLeader true: ekipte Lider ya da koordinatör kalmadı (ekibi üstteki ekip yönetmeye devam eder). Yalnız ekip (öteki gruplar 400). Değişiklik Ekip denetim kaydına yazılır; kayıt açılamazsa değişiklik yapılmaz (503 audit_unavailable). Yetki: groups:manage (Privileged okuyucu çıkaramaz); Ekip yetkilendirmesi (TEAM_DELEGATION) açıkken alt ekibi kesin yöneten Lider de çıkarır (kendi ekibinden değil); korunan Lider grubu 403 protected_group. Lider yazması: kişi başına dakikada 60 ve aynı anda bir yazma (429 rate_limited, Retry-After); koruma doğrulanamazsa 503 protection_unverified; reddedilen istek de Ekip denetim kaydına denied satırı olarak yazılır.
//	@ID				removeTeamLeader
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği"
//	@Param			userId	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Success		200	{object}	identity.LeaderRemoval
//	@Failure		400	{object}	openapi.Problem	"userId uuid değil ya da grup ekip değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Lider çıkarma yetkisi yok ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup yok ya da kişi ekibin Lider gruplarında değil"
//	@Failure		409	{object}	openapi.Problem	"Ağaç uyuşmuyor (group_tree_mismatch)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"Lider yazma bütçesi aşıldı (rate_limited)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı ya da Ekip kodu kilidi açılamadı (audit_unavailable) ya da koruma doğrulanamadı (protection_unverified)"
//	@Router			/groups/{groupId}/leaders/{userId} [delete]
func (h *IdentityHandler) RemoveTeamLeader(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	userID, err := uuid.Parse(c.Params("userId"))
	if err != nil {
		return badID(c, "userId")
	}
	removal, err := h.svc.RemoveTeamLeader(auditContext(c, p), p, c.Params("groupId"), userID)
	if err != nil {
		return identityError(c, err)
	}
	return c.JSON(removal)
}

// MoveTeam answers POST /v1/groups/{id}/move {parentId} (docs/team-delegation.md
// "Moving a Team").
//
//	@Summary		Ekibi taşı
//	@Description	Ekibi altındaki her şeyle parentId'nin altına taşır (Keycloak'ın kendi taşıması: kimliği, üyeleri ve rol eşlemeleri kalır). parentId yalnız Keycloak kimliği (ad ya da yol 400). Kurallar: 403 protected_group (iki tarafı yönetmeyen Lider, korunan yeni üst grup); 409 privileged_root (Privileged kök, üstü ya da altı taşınır, yeni üst grup odur ya da altındadır; herkes için), invalid_move_source (grup ekip değil; Lider yalnız alt ekip taşır), cycle (yeni üst grup kendisi ya da altında), leader_group_target (yeni üst grup Lider grubu), invalid_move_target (yeni üst grup ekip değil; Privileged için alan da olur), same_parent (zaten onun altında), depth_limit, children_limit (yapı sınırları), role_placement (taşınan grupların client rolleri yeni yerde izin verilmiyor; reason). Yanıt taşınan gruptur. Değişiklik Ekip denetim kaydına yazılır; kayıt açılamazsa değişiklik yapılmaz (503 audit_unavailable). Yetki: groups:manage (Privileged okuyucu taşıyamaz) her ekibi, üst ekibi başka alana da taşır; Ekip yetkilendirmesi (TEAM_DELEGATION) açıkken Lider, kesin yönettiği bir alt ekibi yönettiği bir ekibin altına taşır. Lider yazması: kişi başına dakikada 60 ve aynı anda bir yazma (429 rate_limited, Retry-After); koruma doğrulanamazsa 503 protection_unverified; reddedilen istek de Ekip denetim kaydına denied satırı olarak yazılır.
//	@ID				moveTeam
//	@Tags			Gruplar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği"
//	@Param			body	body	teamMoveBody	true	"Yeni üst grup"
//	@Success		200	{object}	identity.Group
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı ya da parentId kimlik değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Taşıma yetkisi yok ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup ya da yeni üst grup yok"
//	@Failure		409	{object}	openapi.Problem	"Taşıma kuralı (privileged_root, invalid_move_source, cycle, leader_group_target, invalid_move_target, same_parent, depth_limit, children_limit, role_placement) ya da ağaç uyuşmuyor (group_tree_mismatch)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"Lider yazma bütçesi aşıldı (rate_limited)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı ya da Ekip kodu kilidi açılamadı (audit_unavailable) ya da koruma doğrulanamadı (protection_unverified)"
//	@Router			/groups/{groupId}/move [post]
func (h *IdentityHandler) MoveTeam(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var body struct {
		ParentID string `json:"parentId"`
	}
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	moved, err := h.svc.MoveTeam(auditContext(c, p), p, c.Params("groupId"), body.ParentID)
	if err != nil {
		return identityError(c, err)
	}
	return c.JSON(moved)
}

// MoveTeamPreview answers GET /v1/groups/{id}/move-preview?parentId=.
//
//	@Summary		Ekip taşımasını önizle
//	@Description	Taşımanın kararını değişiklik yapmadan verir: allowed ve taşımanın bozduğu kuralın kodu (refusal; kodlar POST /groups/{groupId}/move'daki gibi), eski ve yeni yol, ekipteki ve altındaki kişi sayısı (members, her kişi bir kez), üst grupların taşımadan sonra verdiği (rolesGained) ve artık vermediği (rolesLost) client rolleri (client:role) ve yeni üst grubun Lider sayısı. Yetki taşımanınki: groups:manage; Privileged okuyucu (DK) Lider gibi önizler ya da 403 alır; Ekip yetkilendirmesi (TEAM_DELEGATION) açıkken Lider, kesin yönettiği alt ekibi yönettiği bir ekibin altına önizler. Yanıt önbelleğe alınmaz.
//	@ID				previewTeamMove
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği"
//	@Param			parentId	query	string	true	"Yeni üst grubun Keycloak kimliği"	format(uuid)
//	@Success		200	{object}	identity.MovePreview
//	@Failure		400	{object}	openapi.Problem	"parentId kimlik değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Taşıma yetkisi yok ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup ya da yeni üst grup yok"
//	@Failure		409	{object}	openapi.Problem	"Ağaç uyuşmuyor (group_tree_mismatch)"
//	@Router			/groups/{groupId}/move-preview [get]
func (h *IdentityHandler) MoveTeamPreview(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	preview, err := h.svc.MoveTeamPreview(c.Context(), p, c.Params("groupId"), c.Query("parentId"))
	if err != nil {
		return identityError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(preview)
}

// Members answers GET /v1/groups/{groupId}/members: the Group's roster.
//
//	@Summary		Grubun üyelerini listele
//	@Description	Grubun ve altındaki grupların üyeleri; her kişi bir kez, oturduğu grupla (sourceGroupId, sourceGroupPath). Yetki: groups:manage ya da Privileged okuyucu (global:read) kişinin bütün kaydını görür; Ekip yetkilendirmesi (TEAM_DELEGATION) açıkken grubu yöneten Lider de okur ve kişinin yalnız kimliğini, adını, e-postasını ve fotoğrafını görür. yearMember kişinin bugünün üyelik yılında üye olup olmadığıdır: yalnız Privileged okuyuculara (YK, DK, ADMIN) ve ekibin ya da üst ekibinin Liderine gelir; başkasında ve bugünü içeren yıl yokken anahtar yanıtta hiç yoktur. Üyelik kaydetme yetkisi (membership:record) bu alanı vermez.
//	@ID				listGroupMembers
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği (Privileged kişi grubun adını da verebilir; Lider yalnız kimlikle)"
//	@Success		200	{array}	identity.GroupMember
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Grubu okuma yetkisi yok ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup yok"
//	@Failure		409	{object}	openapi.Problem	"Grubun üst zinciri yollarla uyuşmuyor (group_tree_mismatch)"
//	@Router			/groups/{groupId}/members [get]
func (h *IdentityHandler) Members(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	members, err := h.svc.Members(c.Context(), p, c.Params("groupId"))
	if err != nil {
		return identityError(c, err)
	}
	if members == nil {
		members = []identity.GroupMember{}
	}
	return c.JSON(members)
}

// ManagedGroups answers GET /v1/users/me/managed-groups: the Teams the
// caller manages, as a tree (docs/team-delegation.md).
//
//	@Summary		Yönettiğim ekipleri getir
//	@Description	Girişli kişinin yönettiği ekipler, ağaç olarak: Privileged kişiye bütün ekipler (Privileged okuyucuya yalnız okuma kararıyla), ekip yetkilendirmesi açıksa Lidere kendi ekipleri, başkasına ve servis hesabına boş liste. Her düğümde kişinin o ekipteki kararları (can: group.read, members.write, leaders.write). Yalnız arayüz ipucudur; her istek yeniden karar verilir.
//	@ID				listMyManagedGroups
//	@Tags			Hesabım
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}	identity.ManagedNode
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Router			/users/me/managed-groups [get]
func (h *IdentityHandler) ManagedGroups(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	nodes, err := h.svc.ManagedGroups(c.Context(), p)
	if err != nil {
		return identityError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(nodes)
}

// SetTeamSettings answers PUT /v1/groups/{id}/settings: a Team's own
// settings, written by its manager or Privileged (docs/team-delegation.md
// "Team settings"). A field left out keeps its value; at least one is given,
// and an unknown one is 400: the attributes that stay Privileged's
// (team_door_scan, public_listing, public_leaders) are not written here, nor
// the retired membersManageCompetitors (2026-11-23).
//
//	@Summary		Ekibin ayarlarını yaz
//	@Description	Ekibin kendi ayarlarını grubun özniteliklerine yazar. Verilmeyen alan kalır; en az biri verilir; bilinmeyen alan ya da değer 400 (Privileged'ın öznitelikleri public_listing, public_leaders, team_door_scan ve emekli membersManageCompetitors burada yazılmaz). competitionManagers yarışmaları kimin yönettiğini (leaders ya da members), newsMemberAuthoring ekibin haberlerini kimin yazdığını (NEWS_WORKFLOW açıkken; kapalıyken yanıtta yok) söyler. problemReportAccess yalnız PROBLEM_REPORTS açıkken uygulamanın sahibi ekipte alınır. İstekte verilmezse kayıtlı seçim korunur ve bu alan yanıtta yer almaz. leaders (varsayılan) lider ve koordinatörlere, members tüm ekibe sorun bildirimlerini okuma, yanıtlama ve kapatma yetkisi verir. Başka bir ekip veya kapalı özellik için bu alanı içeren istek 400 döner. Sahip ekip o an okunamazsa hiçbir şey yazılmaz ve 503 problem_report_unavailable döner. meetingLateMinutes (0–240), absenceNoticeExcused ve memberResources (üyeler kaynak ekleyebilir mi) ekip çalışma alanınındır: yalnız çalışma alanı açık üst ekipte alınır ve döner; başka yerde yok sayılır ve yalnız onları değiştiren istek 400. Yalnız ekip (Lider grubu, alan, kök 400). Değişiklik Ekip denetim kaydına yazılır; kayıt açılamazsa değişiklik yapılmaz (503 audit_unavailable). Yetki: groups:manage (Privileged okuyucu yazamaz); Ekip yetkilendirmesi (TEAM_DELEGATION) açıkken ekibin Lideri ya da üst ekibin Lideri de yazar; korunan grup yalnız Privileged'ın (403 protected_group). Lider yazması: kişi başına dakikada 60 ve aynı anda bir yazma (429 rate_limited, Retry-After); koruma doğrulanamazsa 503 protection_unverified; reddedilen istek de Ekip denetim kaydına denied satırı olarak yazılır.
//	@ID				setTeamSettings
//	@Tags			Gruplar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği (Privileged kişi grubun adını da verebilir; Lider yalnız kimlikle)"
//	@Param			body	body	teamSettingsBody	true	"Değişecek ayarlar"
//	@Success		200	{object}	identity.TeamSettings
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, alan bilinmiyor, değer geçersiz, hiçbir ayar verilmedi ya da grup ekip değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Ayar yazma yetkisi yok ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup yok"
//	@Failure		409	{object}	openapi.Problem	"Ağaç uyuşmuyor (group_tree_mismatch)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"Lider yazma bütçesi aşıldı (rate_limited)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı (audit_unavailable), koruma doğrulanamadı (protection_unverified) ya da sorun bildirimi sahibi ekip okunamadı (problem_report_unavailable)"
//	@Router			/groups/{groupId}/settings [put]
func (h *IdentityHandler) SetTeamSettings(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var body struct {
		CompetitionManagers  *string            `json:"competitionManagers"`
		ProblemReportAccess  reportAccessChoice `json:"problemReportAccess"`
		NewsMemberAuthoring  *string            `json:"newsMemberAuthoring"`
		MeetingLateMinutes   *int               `json:"meetingLateMinutes"`
		AbsenceNoticeExcused *bool              `json:"absenceNoticeExcused"`
		MemberResources      *bool              `json:"memberResources"`
	}
	decoder := json.NewDecoder(bytes.NewReader(c.Body()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return badBody(c)
	}
	if body.ProblemReportAccess.value == nil && body.CompetitionManagers == nil && body.NewsMemberAuthoring == nil && body.MeetingLateMinutes == nil && body.AbsenceNoticeExcused == nil &&
		body.MemberResources == nil {
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "team_settings_empty")
	}
	settings, err := h.svc.SetTeamSettings(auditContext(c, p), p, c.Params("groupId"), identity.TeamSettingsChange{
		ProblemReportAccess: body.ProblemReportAccess.value,
		CompetitionManagers: body.CompetitionManagers, NewsMemberAuthoring: body.NewsMemberAuthoring,
		MeetingLateMinutes:   body.MeetingLateMinutes,
		AbsenceNoticeExcused: body.AbsenceNoticeExcused,
		MemberResources:      body.MemberResources,
	})
	if err != nil {
		return identityError(c, err)
	}
	return c.JSON(settings)
}

// SetTeamProfile answers PATCH /v1/groups/{id}/profile: a Team's names,
// short description and logo, written by its manager or Privileged
// (docs/team-delegation.md "Team profile"). A field left out keeps its
// value, null or "" clears it; at least one is given, and an unknown one is
// 400: no other attribute of the Group is written here.
//
//	@Summary		Ekibin profilini yaz
//	@Description	Ekibin görünen adını, kısa açıklamasını ve logosunu grubun özniteliklerine yazar. Verilmeyen alan kalır; null ya da boş metin alanı boşaltır (logoMediaId null logoyu kaldırır); en az bir alan verilir; bilinmeyen alan 400 (public_listing, public_leaders ve team_door_scan gibi Privileged'ın öznitelikleri burada yazılmaz ve değişmez). Ad en çok 64, açıklama en çok 255 karakterdir; baştaki ve sondaki boşluk atılır; bugünkü değerle aynı gönderilen metin denetlenmez, olduğu gibi kalır; satır sonu, denetim karakteri ve < > alınmaz (400 team_profile_invalid; field, reason too_long ya da invalid_characters, max). Logo önce POST /media ile team_logo amacıyla yüklenir (kare PNG ya da WebP, en çok 1 MiB); yalnız çağıranın kendi yüklediği logo bağlanır, Privileged için de (başkasınınki, olmayan, silinen ya da süresi geçen Medya 422 media_not_linkable; başka amaçla yüklenen 422 media_purpose_mismatch; kare olmayan 422 media_not_square). Ekibin bugünkü logosu, kim yüklediyse, yeniden gönderilebilir. Bırakılan logo hiçbir yerde kullanılmıyorsa 30 gün sonra silinir. Yalnız ekip (Lider grubu, alan, kök 400). Değişiklik Ekip denetim kaydına team.profile olarak eski ve yeni değerleriyle (logo için Medya kimliğiyle) yazılır; kayıt açılamazsa değişiklik yapılmaz (503 audit_unavailable). Hiçbir şeyi değiştirmeyen istek yazmaz ve kayıt bırakmaz. Yetki: groups:manage (Privileged okuyucu yazamaz); Ekip yetkilendirmesi (TEAM_DELEGATION) açıkken ekibin Lideri ya da üst ekibin Lideri de yazar; korunan grup yalnız Privileged'ın (403 protected_group). Lider yazması: kişi başına dakikada 60 ve aynı anda bir yazma (429 rate_limited, Retry-After); koruma doğrulanamazsa 503 protection_unverified; reddedilen istek de Ekip denetim kaydına denied satırı olarak yazılır.
//	@ID				setTeamProfile
//	@Tags			Gruplar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği (Privileged kişi grubun adını da verebilir; Lider yalnız kimlikle)"
//	@Param			body	body	teamProfileBody	true	"Değişecek alanlar"
//	@Success		200	{object}	identity.TeamProfile
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı ya da alan bilinmiyor (invalid_body), hiçbir alan verilmedi, grup ekip değil ya da metin saklanamaz (team_profile_invalid; field, reason, max)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Profil yazma yetkisi yok ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup yok"
//	@Failure		409	{object}	openapi.Problem	"Ağaç uyuşmuyor (group_tree_mismatch)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Logo bağlanamaz (media_not_linkable, media_purpose_mismatch, media_not_square; mediaId, role)"
//	@Failure		429	{object}	openapi.Problem	"Lider yazma bütçesi aşıldı (rate_limited)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı (audit_unavailable) ya da koruma doğrulanamadı (protection_unverified)"
//	@Router			/groups/{groupId}/profile [patch]
func (h *IdentityHandler) SetTeamProfile(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var body struct {
		DisplayNameTr optional.Field[string]    `json:"displayNameTr"`
		DisplayNameEn optional.Field[string]    `json:"displayNameEn"`
		DescriptionTr optional.Field[string]    `json:"descriptionTr"`
		DescriptionEn optional.Field[string]    `json:"descriptionEn"`
		LogoMediaID   optional.Field[uuid.UUID] `json:"logoMediaId"`
	}
	decoder := json.NewDecoder(bytes.NewReader(c.Body()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "invalid_body")
	}
	profile, err := h.svc.SetTeamProfile(auditContext(c, p), p, c.Params("groupId"), identity.TeamProfileChange{
		DisplayNameTr: sent(body.DisplayNameTr), DisplayNameEn: sent(body.DisplayNameEn),
		DescriptionTr: sent(body.DescriptionTr), DescriptionEn: sent(body.DescriptionEn),
		LogoMediaID: sent(body.LogoMediaID),
	})
	if err != nil {
		return identityError(c, err)
	}
	return c.JSON(profile)
}

// sent is the field's value when the body has it (the zero value for null),
// nil when it does not.
func sent[T any](f optional.Field[T]) *T {
	if !f.Set {
		return nil
	}
	return &f.Value
}

// MemberCandidates answers GET /v1/groups/{id}/member-candidates?q=.
//
//	@Summary		Gruba eklenebilecek kişileri ara
//	@Description	core'un etkin hesaplarından adı, soyadı ya da tam adı q'yu içerenler; en çok 10, ada göre sıralı, e-posta maskeli (a***@example.com). q bütün bir e-posta adresiyse yalnız o adresin sahipleri maskesiz döner; adresin bir parçası kimseyi bulmaz. q en az 3 karakter (daha kısası 400, yetki denetiminden sonra). alreadyMember kişinin grupta doğrudan olduğunu, warnings Privileged gruba YTÜ bağlı olmayan kişiyi (not_ytu_verified) söyler. Yetki: groups:manage ya da Privileged okuyucu (global:read); Ekip yetkilendirmesi (TEAM_DELEGATION) açıkken grubu yöneten Lider de arar, dakikada 30 arama (429 rate_limited, Retry-After). Yanıt önbelleğe alınmaz.
//	@ID				searchGroupMemberCandidates
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği (Privileged kişi grubun adını da verebilir; Lider yalnız kimlikle)"
//	@Param			q	query	string	true	"Aranan ad ya da bütün e-posta adresi; en az 3 karakter"	minLength(3)
//	@Success		200	{array}	identity.MemberCandidate
//	@Failure		400	{object}	openapi.Problem	"q 3 karakterden kısa"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Grubu yönetme yetkisi yok ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup yok"
//	@Failure		409	{object}	openapi.Problem	"Grubun üst zinciri yollarla uyuşmuyor (group_tree_mismatch)"
//	@Failure		429	{object}	openapi.Problem	"Lider arama bütçesi aşıldı (rate_limited)"
//	@Router			/groups/{groupId}/member-candidates [get]
func (h *IdentityHandler) MemberCandidates(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	found, err := h.svc.MemberCandidates(c.Context(), p, c.Params("groupId"), c.Query("q"))
	if err != nil {
		return identityError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(found)
}

// MemberCheck answers GET /v1/groups/{id}/member-check/{userId}: what adding
// the person to the Group would warn of (grup-yonetimi 07).
//
//	@Summary		Üye eklemeyi denetle
//	@Description	Kişiyi gruba eklemenin uyaracağı şeyler, değişiklik yapmadan: privileged grubun Privileged olup olmadığını, ytuLinked kişinin YTÜ bağlı olup olmadığını, warnings Privileged gruba YTÜ bağlı olmayan kişiyi (not_ytu_verified) söyler. Yetki: groups:manage ya da Privileged okuyucu (global:read); Ekip yetkilendirmesi (TEAM_DELEGATION) açıkken grubu yöneten Lider de denetler. Yanıt önbelleğe alınmaz.
//	@ID				checkGroupMember
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği (Privileged kişi grubun adını da verebilir; Lider yalnız kimlikle)"
//	@Param			userId	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Success		200	{object}	identity.MemberCheck
//	@Failure		400	{object}	openapi.Problem	"userId uuid değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Grubu okuma yetkisi yok ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup yok"
//	@Failure		409	{object}	openapi.Problem	"Grubun üst zinciri yollarla uyuşmuyor (group_tree_mismatch)"
//	@Router			/groups/{groupId}/member-check/{userId} [get]
func (h *IdentityHandler) MemberCheck(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	userID, err := uuid.Parse(c.Params("userId"))
	if err != nil {
		return badID(c, "userId")
	}
	check, err := h.svc.MemberCheck(c.Context(), p, c.Params("groupId"), userID)
	if err != nil {
		return identityError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(check)
}

// AddMember answers POST /v1/groups/{groupId}/members {userId,
// unverifiedAck}.
//
//	@Summary		Gruba üye ekle
//	@Description	Kişiyi gruba doğrudan ekler; zaten üyeyse değişiklik yok. unverifiedAck panelin YTÜ bağlı olmayan kişi uyarısının onaylandığını kayda geçirir, eklemeyi belirlemez. Keycloak yönetim rolü taşıyan grup ya da altı 403 keycloak_admin_group. Değişiklik Ekip denetim kaydına yazılır; kayıt açılamazsa değişiklik yapılmaz (503 audit_unavailable). Yetki: groups:manage (Privileged okuyucu ve global:read değiştiremez). Ekip yetkilendirmesi (TEAM_DELEGATION) açıkken Lider de ekler: yönettiği ekibe, kesin yönettiği ekibin Lider grubuna (ekibi yönetip kesin yönetmiyorsa 403 leader_group_needs_parent); korunan grup 403 protected_group; kişi core'da etkin hesap olmalı (404); kişiyi en çok TEAM_DELEGATION_GROUP_LIMIT (25) gruba doğrudan koyar (409 group_limit); yoldaki bir grup adı başka bir grupla çakışıyorsa 409 team_code_not_unique. Lider yazması: kişi başına dakikada 60 ve aynı anda bir yazma (429 rate_limited, Retry-After); koruma doğrulanamazsa 503 protection_unverified; reddedilen istek de Ekip denetim kaydına denied satırı olarak yazılır.
//	@ID				addGroupMember
//	@Tags			Gruplar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği (Privileged kişi grubun adını da verebilir; Lider yalnız kimlikle)"
//	@Param			body	body	addMemberBody	true	"Eklenecek kişi"
//	@Success		204	"Kişi gruba eklendi"
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı ya da userId yok"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Üye ekleme yetkisi yok, korunan grup (protected_group), Lider grubu üst ekibi kesin yönetmeyi ister (leader_group_needs_parent) ya da Keycloak yönetim grubu (keycloak_admin_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup ya da kişi yok"
//	@Failure		409	{object}	openapi.Problem	"Grup sınırı (group_limit), ad çakışması (team_code_not_unique) ya da ağaç uyuşmuyor (group_tree_mismatch)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"Lider yazma bütçesi aşıldı (rate_limited)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı ya da Ekip kodu kilidi açılamadı (audit_unavailable) ya da koruma doğrulanamadı (protection_unverified)"
//	@Router			/groups/{groupId}/members [post]
func (h *IdentityHandler) AddMember(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var body addMemberBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	if body.UserID == uuid.Nil {
		return missingField(c, "userId")
	}
	ctx := identity.WithUnverifiedAck(auditContext(c, p), body.UnverifiedAck)
	if err := h.svc.AddMember(ctx, p, c.Params("groupId"), body.UserID); err != nil {
		return identityError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// RemoveMember answers DELETE /v1/groups/{groupId}/members/{userId}: the
// person leaves the Group they sit in.
//
//	@Summary		Gruptan üyeyi çıkar
//	@Description	Kişiyi grubun listesinde oturduğu gruptan (kaynak grup; grubun kendisi ya da altındaki bir grup) çıkarır; listede değilse gruptan doğrudan çıkarmayı dener. Keycloak yönetim rolü taşıyan grup ya da altı 403 keycloak_admin_group. Değişiklik Ekip denetim kaydına yazılır; kayıt açılamazsa değişiklik yapılmaz (503 audit_unavailable). Yetki: groups:manage (Privileged okuyucu ve global:read değiştiremez). Ekip yetkilendirmesi (TEAM_DELEGATION) açıkken grubu yöneten Lider de çıkarır; kaynak grubu da yönetmeli (Lider grubuysa kesin: 403 leader_group_needs_parent); korunan grup 403 protected_group. Lider yazması: kişi başına dakikada 60 ve aynı anda bir yazma (429 rate_limited, Retry-After); koruma doğrulanamazsa 503 protection_unverified; reddedilen istek de Ekip denetim kaydına denied satırı olarak yazılır.
//	@ID				removeGroupMember
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği (Privileged kişi grubun adını da verebilir; Lider yalnız kimlikle)"
//	@Param			userId	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Success		204	"Kişi gruptan çıkarıldı"
//	@Failure		400	{object}	openapi.Problem	"userId uuid değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Üye çıkarma yetkisi yok, korunan grup (protected_group), Lider grubu üst ekibi kesin yönetmeyi ister (leader_group_needs_parent) ya da Keycloak yönetim grubu (keycloak_admin_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup ya da kişi yok"
//	@Failure		409	{object}	openapi.Problem	"Ağaç uyuşmuyor (group_tree_mismatch)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"Lider yazma bütçesi aşıldı (rate_limited)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı ya da Ekip kodu kilidi açılamadı (audit_unavailable) ya da koruma doğrulanamadı (protection_unverified)"
//	@Router			/groups/{groupId}/members/{userId} [delete]
func (h *IdentityHandler) RemoveMember(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	userID, err := uuid.Parse(c.Params("userId"))
	if err != nil {
		return badID(c, "userId")
	}
	if err := h.svc.RemoveMember(auditContext(c, p), p, c.Params("groupId"), userID); err != nil {
		return identityError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// ListClientRoles answers GET /v1/client-roles.
//
//	@Summary		Client rollerini listele
//	@Description	Keycloak'taki client'ların rolleri (Keycloak'ın kendi client'ları hariç), client ve rol adına göre sıralı. Yetki: users:read, users:manage ya da Privileged okuyucu (global:read); users:read taşıyan servis hesabı da okur.
//	@ID				listClientRoles
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}	identity.ClientRole
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kişileri okuma yetkisi yok"
//	@Router			/client-roles [get]
func (h *IdentityHandler) ListClientRoles(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	roles, err := h.svc.ListClientRoles(c.Context(), p)
	if err != nil {
		return identityError(c, err)
	}
	return c.JSON(roles)
}

// ListUsers answers GET /v1/users?q=&role=.
//
//	@Summary		Kişileri listele
//	@Description	Keycloak'taki kişiler; silinmiş ya da silinmekte olanlar listede yok, ötekiler status active ile döner. q ad, soyad, ad soyad ve e-postada, kaydın tamamını görende okul e-postası, Sky numarası ve kullanıcı adında da arar; büyük küçük harf ve Türkçe harf ayrımı yok (isik, Işık'ı bulur). role=skyforms:… verilirse yalnız o Forms rolünü taşıyanlar. Yetki: users:read, users:manage ya da Privileged okuyucu (global:read); users:read taşıyan servis hesabı da okur. users:manage ve Privileged okuyucu kaydın tamamını, yalnız users:read taşıyan sınırlı kaydı (id, e-posta, ad, soyad, fotoğraf, status, displayName) görür. Okuma yetkisi olmayan kayıtlı kişi ya da Forms koltuğu sahibi yalnız role=skyforms:access ile koltuk sahiplerini arar (açıksa): q en az 3 harf (daha kısası boş liste), en çok 10 kişi, e-posta q'nun kendisi değilse maskeli, kişi başına dakikada 30 arama (aşılınca 429 rate_limited).
//	@ID				listUsers
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			q	query	string	false	"Aranan metin: ad, soyad ya da e-posta"
//	@Param			role	query	string	false	"Yalnız bu Forms rolünü taşıyanlar; skyforms: ile başlar"
//	@Success		200	{array}	identity.Person
//	@Failure		400	{object}	openapi.Problem	"role skyforms: ile başlamıyor"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kişileri okuma yetkisi yok ve koltuk araması da yapamaz"
//	@Failure		429	{object}	openapi.Problem	"Koltuk araması bütçesi aşıldı (rate_limited)"
//	@Router			/users [get]
func (h *IdentityHandler) ListUsers(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var seat []identity.ClientRole
	if role := strings.TrimSpace(c.Query("role")); role != "" {
		if !strings.HasPrefix(role, "skyforms:") {
			return badQuery(c, "role")
		}
		seat = []identity.ClientRole{{ClientID: "forms", Role: role}}
	}
	users, err := h.svc.ListUsers(c.Context(), p, c.Query("q"), seat...)
	if err != nil {
		return identityError(c, err)
	}
	return c.JSON(users)
}

// UserDirectory answers GET /v1/users/directory: a page of the people core
// holds, newest first (docs/user-accounts.md "The user list"). page counts
// from 1, size is 50 by default and at most 100; a page or size it cannot
// read is 400 once the caller may read users.
//
//	@Summary		Kişi dizinini sayfala
//	@Description	core'un kendi kayıtlarındaki etkin kişiler, en yeni önce; Keycloak okunmaz. page 1'den sayar; size varsayılan 50, en çok 100 (daha büyüğü 100 sayılır). filter no_school_email okul e-postası olmayanları, new bu ay (İstanbul saatiyle) kaydı açılanları verir. Yetki: users:read, users:manage ya da Privileged okuyucu (global:read). Yalnız users:read taşıyan sınırlı kaydı görür, createdAt görmez, q yalnız e-posta ve adlarda arar ve filter kullanamaz (403).
//	@ID				listUserDirectory
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			q	query	string	false	"Aranan metin"
//	@Param			filter	query	string	false	"Süzgeç"	Enums(no_school_email,new)
//	@Param			page	query	int	false	"Sayfa, 1'den"	default(1)	minimum(1)	maximum(1000000)
//	@Param			size	query	int	false	"Sayfa boyu; 100'den büyüğü 100 sayılır"	default(50)	minimum(1)
//	@Success		200	{object}	identity.UserDirectoryPage
//	@Failure		400	{object}	openapi.Problem	"page, size ya da filter geçersiz; page 1000000'u aşıyor (page_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kişileri okuma yetkisi yok ya da sınırlı okuyucu filter kullandı"
//	@Router			/users/directory [get]
func (h *IdentityHandler) UserDirectory(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	q := identity.UserDirectoryQuery{Query: c.Query("q"), Filter: c.Query("filter"), Page: 1}
	number := func(key string, into *int) {
		raw := c.Query(key)
		if raw == "" {
			return
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			if q.Malformed == "" {
				q.Malformed = key
			}
			return
		}
		*into = n
	}
	number("page", &q.Page)
	number("size", &q.Size)
	page, err := h.svc.UserDirectory(c.Context(), p, q)
	if errors.Is(err, identity.ErrDirectoryPage) {
		return problemDetailCode(c, fiber.StatusBadRequest, "Bad Request",
			"page is at most "+strconv.Itoa(identity.DirectoryMaxPage), "page_invalid")
	}
	if err != nil {
		return identityError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(page)
}

// GetUser answers GET /v1/users/{id}: the person card.
//
//	@Summary		Kişi kartını getir
//	@Description	Kişinin kartı. users:manage ya da Privileged okuyucu (global:read) kartın tamamını görür: profil alanları, telefon, öğrenci kartı, gruplar, gruplardan gelen ve doğrudan verilen client rolleri. Yalnız users:read taşıyan sınırlı kartı (id, e-posta, ad, soyad, fotoğraf) görür. Silinmiş ya da silinmekte olan kişi 200 ile yalnız id, status ve Silinmiş kullanıcı adıyla döner. Yetki: users:read, users:manage ya da Privileged okuyucu (global:read); users:read taşıyan servis hesabı da okur.
//	@ID				getUser
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Success		200	{object}	identity.UserCard
//	@Failure		400	{object}	openapi.Problem	"id uuid değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kişileri okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Kişi yok"
//	@Router			/users/{id} [get]
func (h *IdentityHandler) GetUser(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	card, err := h.svc.GetUser(c.Context(), p, id)
	if err != nil {
		return identityError(c, err)
	}
	return c.JSON(card)
}

// PatchUser answers PATCH /v1/users/{id}: the person's profile, and the
// names in Keycloak too.
//
//	@Summary		Kişinin profilini değiştir
//	@Description	Verilen alanları yazar; verilmeyen alan kalır. Ad ve soyad önce kişinin Keycloak hesabına yazılır (token, e-posta ve Hesap merkezi oradan okur): değişen ad kişinin kendi hesabında yazılamaz (409 own_account; Hesap merkezi kullanılır), servis hesabında da (409 service_account); Privileged kişinin adını yalnız ADMIN grubundan biri değiştirir (403 privileged_target). YTÜ bağlı kişinin üniversite, fakülte ve bölümü değişmez (409 ytu_managed_field). Ad değişikliği Ekip denetim kaydına yazılır; kayıt açılamazsa değişiklik yapılmaz (503 audit_unavailable). Yanıt GET /users/{id} kartıdır. Yetki: users:manage (Privileged okuyucu yazamaz).
//	@ID				updateUser
//	@Tags			Kişiler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Param			body	body	userPatchBody	true	"Değişecek alanlar"
//	@Success		200	{object}	identity.UserCard
//	@Failure		400	{object}	openapi.Problem	"id ya da gövde geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage yok ya da Privileged kişi (privileged_target)"
//	@Failure		404	{object}	openapi.Problem	"Kişi yok"
//	@Failure		409	{object}	openapi.Problem	"Kendi hesabının adı (own_account), servis hesabı (service_account), YTÜ alanı (ytu_managed_field) ya da hesap durumu çakışıyor"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Keycloak adı reddetti (name_invalid, account_invalid)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/users/{id} [patch]
func (h *IdentityHandler) PatchUser(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	var body struct {
		FirstName  *string `json:"firstName"`
		LastName   *string `json:"lastName"`
		Linkedin   *string `json:"linkedin"`
		University *string `json:"university"`
		Faculty    *string `json:"faculty"`
		Department *string `json:"department"`
		Phone      *string `json:"phone"`
	}
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	if h.accounts != nil {
		// Keycloak first: tokens, mail and the Account center read the
		// names there; core's row follows.
		if err := h.accounts.WriteNames(auditContext(c, p), p, id, identity.NameChange{
			FirstName: body.FirstName, LastName: body.LastName,
		}); err != nil {
			return accountProblem(c, err)
		}
	}
	card, err := h.svc.PatchUser(c.Context(), p, id, user.ProfilePatch{
		FirstName:  body.FirstName,
		LastName:   body.LastName,
		Linkedin:   body.Linkedin,
		University: body.University,
		Faculty:    body.Faculty,
		Department: body.Department,
		Phone:      body.Phone,
	})
	if err != nil {
		return identityError(c, err)
	}
	return c.JSON(card)
}

// GroupClientRoles answers GET /v1/groups/{groupId}/client-roles: the
// client roles mapped to the Group itself.
//
//	@Summary		Grubun client rollerini listele
//	@Description	Gruba doğrudan eşlenmiş client rolleri. Yetki: groups:manage ya da Privileged okuyucu (global:read); Lider okumaz. Yalnız kişiler çağırır; servis hesabı 403.
//	@ID				listGroupClientRoles
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği (Privileged kişi grubun adını da verebilir; Lider yalnız kimlikle)"
//	@Success		200	{array}	identity.ClientRole
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Grupları okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Grup yok"
//	@Router			/groups/{groupId}/client-roles [get]
func (h *IdentityHandler) GroupClientRoles(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	roles, err := h.svc.GroupClientRoles(c.Context(), p, c.Params("groupId"))
	if err != nil {
		return identityError(c, err)
	}
	if roles == nil {
		roles = []identity.ClientRole{}
	}
	return c.JSON(roles)
}

// SetGroupClientRoles answers PUT /v1/groups/{groupId}/client-roles: the
// Group's client roles become the list given.
//
//	@Summary		Grubun client rollerini yaz
//	@Description	Grubun client rolleri verilen liste olur (eklenen eklenir, olmayan kaldırılır). Keycloak yönetim rolü (realm-management) ya da onu taşıyan rol eklenmez (403 keycloak_admin_role). Rol yerleşimi kuralı: rol yalnız Privileged köke, üst ekibin Lider grubuna, üst ekibe (yalnız uygulama rolü) ya da /ROLLER altındaki yaprak rol grubuna eklenir; başka yer 409 role_placement (reason alanında neden: members_root, area, team, top_team_admin_role, sub_team_leader_group, privileged_subgroup, roles_root, roles_group_not_leaf, roles_nested, outside_role_places; APP_ASSIGNMENTS açıkken ekip, alt ekip ya da Lider grubunun uygulama rolü use_app_assignments). Yalnız ekleme reddedilir; önceden eşlenmiş rolü tutan ya da kaldıran yazma geçer. Değişiklik Ekip denetim kaydına yazılır; kayıt açılamazsa değişiklik yapılmaz (503 audit_unavailable). Yetki: groups:manage (Privileged okuyucu ve global:read değiştiremez); Lider yazamaz.
//	@ID				setGroupClientRoles
//	@Tags			Gruplar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği (Privileged kişi grubun adını da verebilir; Lider yalnız kimlikle)"
//	@Param			body	body	[]identity.ClientRole	true	"Grubun bütün client rolleri"
//	@Success		204	"Roller yazıldı"
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı ya da Keycloak yazmayı reddetti"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"groups:manage yok ya da Keycloak yönetim rolü (keycloak_admin_role)"
//	@Failure		404	{object}	openapi.Problem	"Grup, client ya da rol yok"
//	@Failure		409	{object}	openapi.Problem	"Rol bu gruba eşlenemez (role_placement; reason)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı ya da Ekip kodu kilidi açılamadı; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/groups/{groupId}/client-roles [put]
func (h *IdentityHandler) SetGroupClientRoles(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var roles []identity.ClientRole
	if err := c.Bind().Body(&roles); err != nil {
		return badBody(c)
	}
	if err := h.svc.SetGroupClientRoles(auditContext(c, p), p, c.Params("groupId"), roles); err != nil {
		return identityError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// AddUserExtraRole answers POST /v1/users/{id}/client-roles {clientId, role}.
//
//	@Summary		Kişiye client rolü ver
//	@Description	Kişiye bir client rolünü doğrudan verir. DIRECT_USER_ROLES kapalıyken (varsayılan) doğrudan rol yalnız servis hesabına verilir; bir kişiye 403 direct_role_not_allowed (rol, onu taşıyan gruba üye yaparak verilir). Keycloak yönetim rolü ya da onu taşıyan rol verilmez (403 keycloak_admin_role). Yetkili bir kişiye (ADMIN, YK, DK ya da bir yönetim rolü; 403 privileged_target) ve servis hesabına (403 service_account) rolü yalnız ADMIN kökündeki verir. Her değişiklik ve kuralın reddettiği her istek Ekip denetim kaydına yazılır (user.roles); zaten taşınan rol satır bırakmaz (204); kayıt açılamazsa değişiklik yapılmaz (503 audit_unavailable). Yetki: users:manage.
//	@ID				addUserClientRole
//	@Tags			Kişiler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Param			body	body	identity.ClientRole	true	"Verilecek rol"
//	@Success		204	"Rol verildi"
//	@Failure		400	{object}	openapi.Problem	"id ya da gövde geçersiz, clientId ya da role boş"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage yok, kişiye doğrudan rol kapalı (direct_role_not_allowed), Keycloak yönetim rolü (keycloak_admin_role), kişi yetkili (privileged_target) ya da servis hesabı (service_account)"
//	@Failure		404	{object}	openapi.Problem	"Kişi, client ya da rol yok"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/users/{id}/client-roles [post]
func (h *IdentityHandler) AddUserExtraRole(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	var role identity.ClientRole
	if err := c.Bind().Body(&role); err != nil {
		return badBody(c)
	}
	if err := h.svc.AddUserExtraRole(auditContext(c, p), p, id, role); err != nil {
		return accountProblem(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// RemoveUserExtraRole answers DELETE /v1/users/{id}/client-roles?clientId=&role=.
//
//	@Summary		Kişiden client rolünü al
//	@Description	Kişinin doğrudan taşıdığı client rolünü kaldırır; gruplarından gelen rol kalır. Yetkili bir kişinin (ADMIN, YK, DK ya da bir yönetim rolü; 403 privileged_target) ve servis hesabının (403 service_account) rolünü yalnız ADMIN kökündeki alır; kişi kendi rolünü bırakabilir. Her değişiklik ve reddedilen istek Ekip denetim kaydına yazılır (user.roles); taşınmayan rol satır bırakmaz (204); kayıt açılamazsa değişiklik yapılmaz (503 audit_unavailable). Yetki: users:manage.
//	@ID				removeUserClientRole
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Param			clientId	query	string	true	"Rolün client'ı"
//	@Param			role	query	string	true	"Rolün adı"
//	@Success		204	"Rol kaldırıldı"
//	@Failure		400	{object}	openapi.Problem	"id uuid değil, clientId ya da role boş"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage yok, kişi yetkili (privileged_target) ya da servis hesabı (service_account)"
//	@Failure		404	{object}	openapi.Problem	"Kişi, client ya da rol yok"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/users/{id}/client-roles [delete]
func (h *IdentityHandler) RemoveUserExtraRole(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	role := identity.ClientRole{ClientID: c.Query("clientId"), Role: c.Query("role")}
	if err := h.svc.RemoveUserExtraRole(auditContext(c, p), p, id, role); err != nil {
		return accountProblem(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// CreateUser answers POST /v1/users {email, firstName, lastName}.
//
//	@Summary		Kişi oluştur
//	@Description	Keycloak'ta etkin bir hesap açar (kullanıcı adı e-posta), core kaydını ve Sky numarasını verir; hoş geldin e-postasını kullanıcı eşitlemesi gönderir. email zorunlu. Yetki: users:manage (Privileged okuyucu yazamaz).
//	@ID				createUser
//	@Tags			Kişiler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body	createUserBody	true	"Yeni kişi"
//	@Success		201	{object}	identity.Person
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, email yok ya da Keycloak hesabı reddetti (adres kullanımda)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage yok"
//	@Failure		409	{object}	openapi.Problem	"core kaydı başka bir hesapla çakışıyor"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/users [post]
func (h *IdentityHandler) CreateUser(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var body createUserBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	created, err := h.svc.CreateUser(c.Context(), p, identity.Person{
		Email:     body.Email,
		FirstName: body.FirstName,
		LastName:  body.LastName,
	})
	if err != nil {
		return identityError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

// DeleteUser answers DELETE /v1/users/{id}: the account erasure request.
//
//	@Summary		Kişiyi sil
//	@Description	Kişinin hesabı için silme isteği açar: hesabın erişimi kapanır ve hesap silme akışıyla silinir. Tekrar çağrı aynı isteği döner (204). Çağıranın kendi hesabı 409 own_account (kendi hesabını Hesap Merkezi'nden siler). Servis hesabı silinmez (409 service_account). Hesap silme kapalıyken ya da erişim kapısına yazılamazsa 503. Yetki: users:manage (Privileged okuyucu silemez); yetkili bir kişi (ADMIN, YK, DK ya da bir yönetim rolü) için isteği yalnız ADMIN kökündeki açar (403 privileged_target), açılmış istek yinelenince bu kural yeniden sorulmaz. İstek ve reddi Ekip denetim kaydına yazılır (user.delete).
//	@ID				deleteUser
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Success		204	"Silme isteği açıldı"
//	@Failure		400	{object}	openapi.Problem	"id uuid değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage yok ya da kişi yetkili (privileged_target)"
//	@Failure		404	{object}	openapi.Problem	"Kişi yok"
//	@Failure		409	{object}	openapi.Problem	"Kendi hesabı (own_account), servis hesabı (service_account), kişi zaten silinmiş ya da kaydı çakışıyor"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Hesap silme kapalı, erişim kapısı ya da denetim kaydı (audit_unavailable) yazılamadı"
//	@Router			/users/{id} [delete]
func (h *IdentityHandler) DeleteUser(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	if err := h.svc.DeleteUser(auditContext(c, p), p, id); err != nil {
		return accountProblem(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// LogoutAllSessions answers POST /v1/users/{id}/logout.
//
//	@Summary		Kişinin oturumlarını kapat
//	@Description	Kişinin bütün Keycloak oturumlarını sonlandırır. Yetki: users:manage; yetkili bir kişinin (ADMIN, YK, DK ya da bir yönetim rolü) oturumlarını yalnız ADMIN kökündeki kapatır (403 privileged_target). Çağıranın kendi oturumlarında bu kural aranmaz. İşlem ve reddi Ekip denetim kaydına yazılır (user.logout).
//	@ID				logoutUser
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Success		204	"Oturumlar kapandı"
//	@Failure		400	{object}	openapi.Problem	"id uuid değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage yok ya da kişi yetkili (privileged_target)"
//	@Failure		404	{object}	openapi.Problem	"Kişi yok"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı yazılamadı (audit_unavailable)"
//	@Router			/users/{id}/logout [post]
func (h *IdentityHandler) LogoutAllSessions(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	if err := h.svc.LogoutAllSessions(auditContext(c, p), p, id); err != nil {
		return accountProblem(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}
