package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/requestid"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/teamcode"
	"github.com/skylab-kulubu/core-backend/internal/user"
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
	// Whether the caller confirmed the warning that the person has no linked
	// YTÜ account. Optional; it does not decide whether the person is added.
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

// teamSettingsBody is PUT /v1/groups/{groupId}/settings's body, for the
// document: a field left out keeps its value.
type teamSettingsBody struct {
	CompetitionManagers  *string `json:"competitionManagers" enums:"leaders,members"`
	NewsMemberAuthoring  *string `json:"newsMemberAuthoring" enums:"leaders,members"`
	MeetingLateMinutes   *int    `json:"meetingLateMinutes" minimum:"0" maximum:"240"`
	AbsenceNoticeExcused *bool   `json:"absenceNoticeExcused"`
} //	@name	TeamSettingsChange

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
	}, nil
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
		ID: id, Basis: teamaudit.BasisPrivileged, Client: p.Client, CorrelationID: requestid.FromContext(c),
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
	var deletion *identity.GroupDeleteError
	var name *teamcode.Error
	var refused *identity.DelegationError
	var rule *identity.RoleRuleError
	var structure *identity.TeamStructureError
	switch {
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
		return problem(c, fiber.StatusServiceUnavailable, "Service Unavailable")
	case errors.Is(err, identity.ErrInvalid), errors.Is(err, user.ErrInvalid):
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	case errors.Is(err, user.ErrConflict):
		return problem(c, fiber.StatusConflict, "Conflict")
	case errors.Is(err, user.ErrAccountBlocked):
		return problem(c, fiber.StatusConflict, "Conflict")
	case errors.Is(err, user.ErrYTUManaged):
		// Admins do not override the YTÜ values either: the person's next
		// YTÜ login would silently put them back.
		return problemCode(c, fiber.StatusConflict, "Conflict", ytuManagedCode)
	case errors.Is(err, user.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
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
//	@Description	Keycloak'taki bütün grupları yollarıyla ve öznitelikleriyle döner.
//	@Description
//	@Description	Yetki: groups:manage ya da global:read rolü; ADMIN, YK ya da DK grubu. Liderler ve servis hesabı çağıramaz.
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
//	@Description	Grubu yoluyla ve öznitelikleriyle döner; ekip ayarları da özniteliklerdedir.
//	@Description
//	@Description	Yetki: groups:manage ya da global:read rolü; ADMIN, YK ya da DK grubu. Liderlere yetki devri açıksa grubu yöneten lider de okur.
//	@ID				getGroup
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği; liderler dışındaki yetkililer grubun adını da verebilir"
//	@Success		200	{object}	identity.Group
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Grubu okuma yetkisi yok (lider için grup yoksa da 403) ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup yok"
//	@Failure		409	{object}	openapi.Problem	"Grup ağacı uyuşmuyor (group_tree_mismatch)"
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
//	@Description	parentId'nin altında, parentId verilmezse en üst düzeyde name adlı bir grup açar. Ad bir ekip kodudur: büyük harfle başlar, 2–24 karakterdir ve yalnız büyük ASCII harf, rakam ya da tire içerir; ayrılmış adlar, kullanımdaki ve daha önce bırakılmış kodlar alınamaz. /ROLLER altındaki rol gruplarının ve liderlere yetki devri açıksa lider gruplarının (LIDERLER, KOORDINATORLER) altına grup açılmaz.
//	@Description
//	@Description	Yetki: groups:manage rolü, ADMIN ya da YK grubu. Liderler bu ucu kullanamaz.
//	@ID				createGroup
//	@Tags			Gruplar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body	groupCreateBody	true	"Yeni grup"
//	@Success		201	{object}	identity.Group
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, name boş, üst grup bir lider grubu ya da Keycloak grubu reddetti"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"groups:manage rolü yok"
//	@Failure		404	{object}	openapi.Problem	"Üst grup yok"
//	@Failure		409	{object}	openapi.Problem	"Ad kullanımda (name_taken), ADMIN, YK ya da DK grubuna dokunuyor (privileged_root) ya da üst grup bir rol grubu (role_placement; reason alanı nedeni verir)"
//	@Failure		422	{object}	openapi.Problem	"Ad ekip kodu biçiminde değil (invalid_name) ya da ayrılmış (reserved_name)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı ya da ekip kodu denetlenemedi; değişiklik yapılmadı (audit_unavailable)"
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
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Grubun adını ve özniteliklerini yazar. attributes verilirse grubun bütün özniteliklerinin yerine geçer, verilmezse öznitelikler kalır. Yeni ad ekip kodu kurallarına uyar ve bırakılan kod bir daha kullanılmaz; yalnız boşluk ya da harf büyüklüğü değişen ad yeniden adlandırma sayılmaz.
//	@Description
//	@Description	Yetki: groups:manage rolü, ADMIN ya da YK grubu. Liderler bu ucu kullanamaz.
//	@ID				updateGroup
//	@Tags			Gruplar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği; liderler dışındaki yetkililer grubun adını da verebilir"
//	@Param			body	body	groupUpdateBody	true	"Yeni ad ve öznitelikler"
//	@Success		200	{object}	identity.Group
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı ya da Keycloak değişikliği reddetti"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"groups:manage rolü yok"
//	@Failure		404	{object}	openapi.Problem	"Grup yok"
//	@Failure		409	{object}	openapi.Problem	"Ad kullanımda (name_taken), ADMIN, YK ya da DK grubuna dokunuyor (privileged_root) ya da grubun istemci rolleri yeni yerde verilemez (role_placement; reason alanı nedeni verir)"
//	@Failure		422	{object}	openapi.Problem	"Ad ekip kodu biçiminde değil (invalid_name) ya da ayrılmış (reserved_name)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı ya da ekip kodu denetlenemedi; değişiklik yapılmadı (audit_unavailable)"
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
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Boş grubu siler; bırakılan kod bir daha kullanılmaz. Liderlere yetki devri açıksa ekip, altındaki alt ekip ve lider gruplarıyla birlikte silinir: hiçbirinde üye ya da rol olmamalı, core'daki kayıtlar (etkinlik, sertifika, sertifika şablonu, ortak düzenleyen ekip) kodlarından birini kullanmamalıdır. ADMIN, YK, DK grupları ve bunların üstü ya da altı, yapı, rol ve lider grupları silinmez; lider yazmaları kişi başına dakikada 60 ve aynı anda bir istekle sınırlıdır.
//	@Description
//	@Description	Yetki: groups:manage rolü, ADMIN ya da YK grubu. Liderlere yetki devri açıksa alt ekibin üstündeki bir ekibin lideri de siler; lider kendi ekibini silemez.
//	@ID				deleteGroup
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği"
//	@Success		204	"Grup silindi"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Silme yetkisi yok, korunan grup (protected_group) ya da yapı, rol ya da lider grubu (group_delete_protected)"
//	@Failure		404	{object}	openapi.Problem	"Grup yok"
//	@Failure		409	{object}	openapi.Problem	"Grup boş değil (not_empty; members ve children alanları sayıları verir), kod core kayıtlarında kullanılıyor (code_in_use; records alanı kayıt türlerini verir), ADMIN, YK ya da DK grubuna dokunuyor (privileged_root) ya da grup ağacı uyuşmuyor (group_tree_mismatch)"
//	@Failure		429	{object}	openapi.Problem	"Lider yazma sınırı aşıldı (rate_limited; Retry-After)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı (audit_unavailable) ya da grubun koruması doğrulanamadı (protection_unverified; Retry-After); değişiklik yapılmadı"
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
//	@Description	Ekibin altında code kodlu bir alt ekip açar ve açılan grubu döner. displayNameTr zorunludur, görünen adlar en çok 80 karakterdir; kod ekip kodu kurallarına uyar ve hiçbir yerde kullanılmamış olmalıdır. Bir ekibin altında en çok 2 alt ekip katmanı, 128 karakterlik yol ve ekip başına en çok 20 alt ekip olabilir. Lider yazmaları kişi başına dakikada 60 ve aynı anda bir istekle sınırlıdır.
//	@Description
//	@Description	Yetki: groups:manage rolü, ADMIN ya da YK grubu. Liderlere yetki devri açıksa ekibi yöneten lider de açar.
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
//	@Failure		409	{object}	openapi.Problem	"Kod kullanımda (name_taken), ADMIN, YK ya da DK grubuna dokunuyor (privileged_root), yapı sınırı aşılıyor (depth_limit, children_limit) ya da grup ağacı uyuşmuyor (group_tree_mismatch)"
//	@Failure		422	{object}	openapi.Problem	"Kod ekip kodu biçiminde değil (invalid_name) ya da ayrılmış (reserved_name)"
//	@Failure		429	{object}	openapi.Problem	"Lider yazma sınırı aşıldı (rate_limited; Retry-After)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı ya da ekip kodu denetlenemedi (audit_unavailable) ya da grubun koruması doğrulanamadı (protection_unverified; Retry-After); değişiklik yapılmadı"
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
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Ekibin kodunu, yani Keycloak'taki adını değiştirir; altındaki gruplar onunla taşınır ve bırakılan kod bir daha kullanılmaz. Aynı kod verilirse değişiklik yapmadan 200 döner. Yeni kod ekip kodu kurallarına uyar; core'daki kayıtlar ekibin şimdiki kodunu kullanıyorsa ya da yeni yollar yapı sınırını aşıyorsa kod değişmez. Lider yazmaları kişi başına dakikada 60 ve aynı anda bir istekle sınırlıdır.
//	@Description
//	@Description	Yetki: groups:manage rolü, ADMIN ya da YK grubu. Liderlerin kod değiştirmesi bu ortamda açıksa alt ekibin üstündeki bir ekibin lideri de değiştirir; lider kendi ekibinin kodunu değiştiremez.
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
//	@Failure		403	{object}	openapi.Problem	"Kod değiştirme yetkisi yok, liderin kod değiştirmesi kapalı (team_code_privileged_only) ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup yok"
//	@Failure		409	{object}	openapi.Problem	"Kod kullanımda (name_taken), ADMIN, YK ya da DK grubuna dokunuyor (privileged_root), ekibin şimdiki kodu core kayıtlarında kullanılıyor (code_in_use; records alanı kayıt türlerini verir), yapı sınırı aşılıyor (depth_limit) ya da grup ağacı uyuşmuyor (group_tree_mismatch)"
//	@Failure		422	{object}	openapi.Problem	"Kod ekip kodu biçiminde değil (invalid_name) ya da ayrılmış (reserved_name)"
//	@Failure		429	{object}	openapi.Problem	"Lider yazma sınırı aşıldı (rate_limited; Retry-After)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı ya da ekip kodu denetlenemedi (audit_unavailable) ya da grubun koruması doğrulanamadı (protection_unverified; Retry-After); değişiklik yapılmadı"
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
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Summary		Ekibin liderlerini listele
//	@Description	Ekibin liderlerini ve koordinatörlerini döner: önce LIDERLER, sonra KOORDINATORLER, her biri kullanıcı adına göre sıralı. kind kişinin lider grubunu, groupId o grubun kimliğini verir.
//	@Description
//	@Description	Yetki: groups:manage ya da global:read rolü; ADMIN, YK ya da DK grubu. Bunlar kişinin bütün kaydını görür. Liderlere yetki devri açıksa ekibi yöneten lider de okur; lider kişinin yalnız kimliğini, adını, e-postasını ve fotoğrafını görür.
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
//	@Failure		409	{object}	openapi.Problem	"Grup ağacı uyuşmuyor (group_tree_mismatch)"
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
//	@Summary		Ekibe lider ata
//	@Description	Kişiyi ekibin lider grubuna ekler: kind LIDERLER (varsayılan) ya da KOORDINATORLER. Ekibin o lider grubu yoksa ekibin hemen altında açılır; kişi core'da etkin bir hesap olmalıdır, zaten liderse değişiklik olmaz. Lider eklediğinde kişi doğrudan en çok 25 grupta olabilir; lider yazmaları kişi başına dakikada 60 ve aynı anda bir istekle sınırlıdır.
//	@Description
//	@Description	Yetki: groups:manage rolü, ADMIN ya da YK grubu. Liderlere yetki devri açıksa alt ekibin üstündeki bir ekibin lideri de atar; lider kendi ekibine, kendini ya da eş liderini atayamaz. En üst ekiplerin liderlerini yalnız groups:manage rolü, ADMIN ya da YK grubu atar.
//	@ID				addTeamLeader
//	@Tags			Gruplar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği"
//	@Param			body	body	teamLeaderAddBody	true	"Atanacak kişi ve lider grubu"
//	@Success		204	"Lider atandı"
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, userId yok, kind geçersiz ya da grup ekip değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Lider atama yetkisi yok ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup yok ya da kişi core'da etkin hesap değil"
//	@Failure		409	{object}	openapi.Problem	"Kişi grup sınırına ulaştı (group_limit), yoldaki bir grup adı başka bir grupla çakışıyor (team_code_not_unique) ya da grup ağacı uyuşmuyor (group_tree_mismatch)"
//	@Failure		429	{object}	openapi.Problem	"Lider yazma sınırı aşıldı (rate_limited; Retry-After)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı ya da ekip kodu denetlenemedi (audit_unavailable) ya da grubun koruması doğrulanamadı (protection_unverified; Retry-After); değişiklik yapılmadı"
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
	if err := c.Bind().Body(&body); err != nil || body.UserID == uuid.Nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	if err := h.svc.AddTeamLeader(auditContext(c, p), p, c.Params("groupId"), body.UserID, body.Kind); err != nil {
		return identityError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// RemoveTeamLeader answers DELETE /v1/groups/{id}/leaders/{userId} with
// whether the Team has no Leader left.
//
//	@Summary		Ekipten lideri çıkar
//	@Description	Kişiyi ekibin doğrudan içinde olduğu bütün lider gruplarından çıkarır. lastLeader true ise ekipte lider ya da koordinatör kalmamıştır; ekibi üstteki ekip yönetmeye devam eder. Lider yazmaları kişi başına dakikada 60 ve aynı anda bir istekle sınırlıdır.
//	@Description
//	@Description	Yetki: groups:manage rolü, ADMIN ya da YK grubu. Liderlere yetki devri açıksa alt ekibin üstündeki bir ekibin lideri de çıkarır; lider kendi ekibinden çıkaramaz.
//	@ID				removeTeamLeader
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği"
//	@Param			userId	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Success		200	{object}	identity.LeaderRemoval
//	@Failure		400	{object}	openapi.Problem	"userId geçersiz ya da grup ekip değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Lider çıkarma yetkisi yok ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup yok ya da kişi ekibin lider gruplarında değil"
//	@Failure		409	{object}	openapi.Problem	"Grup ağacı uyuşmuyor (group_tree_mismatch)"
//	@Failure		429	{object}	openapi.Problem	"Lider yazma sınırı aşıldı (rate_limited; Retry-After)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı ya da ekip kodu denetlenemedi (audit_unavailable) ya da grubun koruması doğrulanamadı (protection_unverified; Retry-After); değişiklik yapılmadı"
//	@Router			/groups/{groupId}/leaders/{userId} [delete]
func (h *IdentityHandler) RemoveTeamLeader(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	userID, err := uuid.Parse(c.Params("userId"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Ekibi altındaki her şeyle parentId'nin altına taşır; grubun kimliği, üyeleri ve rol eşlemeleri değişmez, yanıt taşınan gruptur. parentId bir Keycloak kimliği olmalıdır (ad ya da yol değil); yeni üst grup bir ekip olmalı (groups:manage yetkilisi için alan da olabilir), ekibin kendisi, altı ya da bir lider grubu olamaz, yapı sınırları ve istemci rollerinin yerleşim kuralı geçerlidir. Lider yazmaları kişi başına dakikada 60 ve aynı anda bir istekle sınırlıdır.
//	@Description
//	@Description	Yetki: groups:manage rolü, ADMIN ya da YK grubu. Bunlar her ekibi, en üst ekibi başka bir alana da taşır. Liderlere yetki devri açıksa lider, üstündeki bir ekibin lideri olduğu alt ekibi yönettiği başka bir ekibin altına taşır.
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
//	@Failure		409	{object}	openapi.Problem	"Taşıma kuralına uymuyor: ADMIN, YK ya da DK grubuna dokunuyor (privileged_root), grup taşınabilecek bir ekip değil (invalid_move_source), yeni üst grup ekibin kendisi ya da altında (cycle), bir lider grubu (leader_group_target) ya da ekip değil (invalid_move_target), ekip zaten orada (same_parent), yapı sınırı aşılıyor (depth_limit, children_limit), istemci rolleri yeni yerde verilemez (role_placement; reason alanı nedeni verir); ya da grup ağacı uyuşmuyor (group_tree_mismatch)"
//	@Failure		429	{object}	openapi.Problem	"Lider yazma sınırı aşıldı (rate_limited; Retry-After)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı ya da ekip kodu denetlenemedi (audit_unavailable) ya da grubun koruması doğrulanamadı (protection_unverified; Retry-After); değişiklik yapılmadı"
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
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Taşımanın sonucunu değişiklik yapmadan döner: allowed, bozulan kuralın kodu (refusal; kodlar taşıma ucundakilerle aynı), taşımadan önceki ve sonraki yol, ekipte ve altındaki gruplarda bulunan kişi sayısı (members, her kişi bir kez), taşımadan sonra üst gruplardan kazanılan (rolesGained) ve kaybedilen (rolesLost) istemci rolleri (istemci:rol) ve yeni üst grubun lider sayısı.
//	@Description
//	@Description	Yetki: taşıma ucuyla aynı: groups:manage rolü, ADMIN ya da YK grubu; liderlere yetki devri açıksa lider, yönettiği alt ekibi yönettiği bir ekibin altına önizler. DK grubu ve global:read rolü burada yetki vermez.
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
//	@Failure		409	{object}	openapi.Problem	"Grup ağacı uyuşmuyor (group_tree_mismatch)"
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
//	@Description	Grubun ve altındaki grupların üyelerini döner; her kişi bir kez, bulunduğu grupla (sourceGroupId, sourceGroupPath) gelir.
//	@Description
//	@Description	Yetki: groups:manage ya da global:read rolü; ADMIN, YK ya da DK grubu. Bunlar kişinin bütün kaydını görür. Liderlere yetki devri açıksa grubu yöneten lider de okur; lider kişinin yalnız kimliğini, adını, e-postasını ve fotoğrafını görür.
//	@ID				listGroupMembers
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği; liderler dışındaki yetkililer grubun adını da verebilir"
//	@Success		200	{array}	identity.GroupMember
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Grubu okuma yetkisi yok ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup yok"
//	@Failure		409	{object}	openapi.Problem	"Grup ağacı uyuşmuyor (group_tree_mismatch)"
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
//	@Summary		Kendi yönettiği ekipleri getir
//	@Description	Çağıran kişinin yönettiği ekipleri ağaç olarak döner; her düğümde kişinin o ekipte yapabilecekleri yer alır (can: group.read, members.write, leaders.write). groups:manage rolü, ADMIN ya da YK grubu bütün ekipleri, DK grubu ya da global:read rolü bütün ekipleri yalnız okuma hakkıyla, liderlere yetki devri açıksa lider kendi ekiplerini görür; başkası ve servis hesabı boş liste alır. Yanıt arayüz için ipucudur; her istek ayrıca yetki denetiminden geçer.
//	@Description
//	@Description	Yetki: ek rol gerekmez.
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
//	@Description	Ekibin kendi ayarlarını yazar ve bütün ayarları döner; verilmeyen alan kalır, en az bir alan verilmelidir, bilinmeyen alan ya da değer reddedilir. competitionManagers ekibin yarışmalarını, newsMemberAuthoring ekibin haberlerini kimin yönettiğini söyler (leaders ya da members); haber özelliği kapalıysa newsMemberAuthoring yanıtta yoktur. meetingLateMinutes (0–240) ve absenceNoticeExcused yalnız çalışma alanı açık en üst ekipte yazılır ve döner, başka ekipte yok sayılır ve yalnız bunları içeren istek reddedilir. Lider yazmaları kişi başına dakikada 60 ve aynı anda bir istekle sınırlıdır.
//	@Description
//	@Description	Yetki: groups:manage rolü, ADMIN ya da YK grubu. Liderlere yetki devri açıksa ekibin ya da üstündeki ekibin lideri de yazar. Korunan grubu yalnız groups:manage rolü, ADMIN ya da YK grubu değiştirir.
//	@ID				setTeamSettings
//	@Tags			Gruplar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği; liderler dışındaki yetkililer grubun adını da verebilir"
//	@Param			body	body	teamSettingsBody	true	"Değişecek ayarlar"
//	@Success		200	{object}	identity.TeamSettings
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, alan bilinmiyor, değer geçersiz, hiçbir ayar verilmedi ya da grup ekip değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Ayar yazma yetkisi yok ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup yok"
//	@Failure		409	{object}	openapi.Problem	"Grup ağacı uyuşmuyor (group_tree_mismatch)"
//	@Failure		429	{object}	openapi.Problem	"Lider yazma sınırı aşıldı (rate_limited; Retry-After)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı (audit_unavailable) ya da grubun koruması doğrulanamadı (protection_unverified; Retry-After); değişiklik yapılmadı"
//	@Router			/groups/{groupId}/settings [put]
func (h *IdentityHandler) SetTeamSettings(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var body struct {
		CompetitionManagers  *string `json:"competitionManagers"`
		NewsMemberAuthoring  *string `json:"newsMemberAuthoring"`
		MeetingLateMinutes   *int    `json:"meetingLateMinutes"`
		AbsenceNoticeExcused *bool   `json:"absenceNoticeExcused"`
	}
	decoder := json.NewDecoder(bytes.NewReader(c.Body()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || decoder.More() ||
		body.CompetitionManagers == nil && body.NewsMemberAuthoring == nil && body.MeetingLateMinutes == nil && body.AbsenceNoticeExcused == nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	settings, err := h.svc.SetTeamSettings(auditContext(c, p), p, c.Params("groupId"), identity.TeamSettingsChange{
		CompetitionManagers: body.CompetitionManagers, NewsMemberAuthoring: body.NewsMemberAuthoring,
		MeetingLateMinutes:   body.MeetingLateMinutes,
		AbsenceNoticeExcused: body.AbsenceNoticeExcused,
	})
	if err != nil {
		return identityError(c, err)
	}
	return c.JSON(settings)
}

// MemberCandidates answers GET /v1/groups/{id}/member-candidates?q=.
//
//	@Summary		Gruba eklenebilecek kişileri ara
//	@Description	Adı, soyadı ya da tam adı q'yu içeren etkin core hesaplarını döner: en çok 10, ada göre sıralı, e-posta maskeli (a***@example.com). q bütün bir e-posta adresiyse yalnız o adresin sahibi maskesiz döner; adresin bir parçası kimseyi bulmaz. alreadyMember kişinin grupta doğrudan bulunduğunu, warnings YTÜ hesabı bağlı olmayan kişinin ADMIN, YK ya da DK altındaki bir gruba eklenmek üzere olduğunu (not_ytu_verified) söyler; liderin araması kişi başına dakikada 30 ile sınırlıdır.
//	@Description
//	@Description	Yetki: groups:manage ya da global:read rolü; ADMIN, YK ya da DK grubu. Liderlere yetki devri açıksa grubu yöneten lider de arar.
//	@ID				searchGroupMemberCandidates
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği; liderler dışındaki yetkililer grubun adını da verebilir"
//	@Param			q	query	string	true	"Aranan ad ya da bütün e-posta adresi; en az 3 karakter"	minLength(3)
//	@Success		200	{array}	identity.MemberCandidate
//	@Failure		400	{object}	openapi.Problem	"q 3 karakterden kısa"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Grubu yönetme yetkisi yok ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup yok"
//	@Failure		409	{object}	openapi.Problem	"Grup ağacı uyuşmuyor (group_tree_mismatch)"
//	@Failure		429	{object}	openapi.Problem	"Lider arama sınırı aşıldı (rate_limited; Retry-After)"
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
//	@Description	Kişiyi gruba eklemenin doğuracağı uyarıları değişiklik yapmadan döner: privileged grubun ADMIN, YK ya da DK altında olup olmadığını, ytuLinked kişinin YTÜ hesabının bağlı olup olmadığını, warnings uyarıları (not_ytu_verified) verir.
//	@Description
//	@Description	Yetki: groups:manage ya da global:read rolü; ADMIN, YK ya da DK grubu. Liderlere yetki devri açıksa grubu yöneten lider de denetler.
//	@ID				checkGroupMember
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği; liderler dışındaki yetkililer grubun adını da verebilir"
//	@Param			userId	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Success		200	{object}	identity.MemberCheck
//	@Failure		400	{object}	openapi.Problem	"userId geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Grubu okuma yetkisi yok ya da korunan grup (protected_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup yok"
//	@Failure		409	{object}	openapi.Problem	"Grup ağacı uyuşmuyor (group_tree_mismatch)"
//	@Router			/groups/{groupId}/member-check/{userId} [get]
func (h *IdentityHandler) MemberCheck(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	userID, err := uuid.Parse(c.Params("userId"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Kişiyi gruba doğrudan ekler; zaten üyeyse değişiklik olmaz. unverifiedAck, YTÜ hesabı bağlı olmayan kişi için gösterilen uyarının görüldüğünü kayda geçirir, eklemeyi etkilemez. Keycloak yönetim rolü taşıyan gruba ve altına üye eklenmez; lider eklediğinde kişi core'da etkin bir hesap olmalı ve doğrudan en çok 25 grupta olabilir, lider yazmaları kişi başına dakikada 60 ve aynı anda bir istekle sınırlıdır.
//	@Description
//	@Description	Yetki: groups:manage rolü, ADMIN ya da YK grubu. Liderlere yetki devri açıksa lider de yönettiği ekibe ve üstündeki bir ekibin lideri olduğu ekibin lider grubuna ekler. Korunan grubu yalnız groups:manage rolü, ADMIN ya da YK grubu değiştirir.
//	@ID				addGroupMember
//	@Tags			Gruplar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği; liderler dışındaki yetkililer grubun adını da verebilir"
//	@Param			body	body	addMemberBody	true	"Eklenecek kişi"
//	@Success		204	"Kişi gruba eklendi"
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı ya da userId yok"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Üye ekleme yetkisi yok, korunan grup (protected_group), lider grubuna yalnız üstteki ekibin lideri ekler (leader_group_needs_parent) ya da grup Keycloak yönetim rolü taşıyor (keycloak_admin_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup ya da kişi yok"
//	@Failure		409	{object}	openapi.Problem	"Kişi grup sınırına ulaştı (group_limit), yoldaki bir grup adı başka bir grupla çakışıyor (team_code_not_unique) ya da grup ağacı uyuşmuyor (group_tree_mismatch)"
//	@Failure		429	{object}	openapi.Problem	"Lider yazma sınırı aşıldı (rate_limited; Retry-After)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı ya da ekip kodu denetlenemedi (audit_unavailable) ya da grubun koruması doğrulanamadı (protection_unverified; Retry-After); değişiklik yapılmadı"
//	@Router			/groups/{groupId}/members [post]
func (h *IdentityHandler) AddMember(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var body addMemberBody
	if err := c.Bind().Body(&body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	if body.UserID == uuid.Nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Kişiyi grubun üye listesinde bulunduğu gruptan (grubun kendisi ya da altındaki bir grup) çıkarır; listede değilse gruptan doğrudan çıkarmayı dener. Keycloak yönetim rolü taşıyan gruptan ve altından üye çıkarılmaz. Lider yazmaları kişi başına dakikada 60 ve aynı anda bir istekle sınırlıdır.
//	@Description
//	@Description	Yetki: groups:manage rolü, ADMIN ya da YK grubu. Liderlere yetki devri açıksa hem grubu hem kişinin bulunduğu grubu yöneten lider de çıkarır; kişi bir lider grubundaysa yalnız üstteki ekibin lideri çıkarabilir. Korunan grubu yalnız groups:manage rolü, ADMIN ya da YK grubu değiştirir.
//	@ID				removeGroupMember
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği; liderler dışındaki yetkililer grubun adını da verebilir"
//	@Param			userId	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Success		204	"Kişi gruptan çıkarıldı"
//	@Failure		400	{object}	openapi.Problem	"userId geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Üye çıkarma yetkisi yok, korunan grup (protected_group), lider grubundan yalnız üstteki ekibin lideri çıkarır (leader_group_needs_parent) ya da grup Keycloak yönetim rolü taşıyor (keycloak_admin_group)"
//	@Failure		404	{object}	openapi.Problem	"Grup ya da kişi yok"
//	@Failure		409	{object}	openapi.Problem	"Grup ağacı uyuşmuyor (group_tree_mismatch)"
//	@Failure		429	{object}	openapi.Problem	"Lider yazma sınırı aşıldı (rate_limited; Retry-After)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı ya da ekip kodu denetlenemedi (audit_unavailable) ya da grubun koruması doğrulanamadı (protection_unverified; Retry-After); değişiklik yapılmadı"
//	@Router			/groups/{groupId}/members/{userId} [delete]
func (h *IdentityHandler) RemoveMember(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	userID, err := uuid.Parse(c.Params("userId"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	if err := h.svc.RemoveMember(auditContext(c, p), p, c.Params("groupId"), userID); err != nil {
		return identityError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// ListClientRoles answers GET /v1/client-roles.
//
//	@Summary		İstemci rollerini listele
//	@Description	Keycloak istemcilerinin rollerini istemci ve rol adına göre sıralı döner; Keycloak'ın kendi istemcileri listede yoktur.
//	@Description
//	@Description	Yetki: users:read, users:manage ya da global:read rolü; ADMIN, YK ya da DK grubu. users:read taşıyan servis hesabı da okur.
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
//	@Description	Keycloak'taki kişileri döner; silinmiş ya da silinmekte olanlar listede yoktur, ötekiler status active ile gelir. q ad, soyad ve e-postada arar; role verilirse yalnız o Forms rolünü taşıyanlar döner. users:manage ya da global:read rolü, ADMIN, YK ya da DK grubu kaydın tamamını, yalnız users:read taşıyan sınırlı kaydı (id, e-posta, ad, soyad, fotoğraf, status, displayName) görür. Okuma yetkisi olmayan kişinin araması (bu ortamda açıksa) yalnız role=skyforms:access ile çalışır: q en az 3 harf olmalıdır (daha kısası boş liste döner), en çok 10 kişi döner, e-posta q'nun kendisi değilse maskelenir; kişi başına dakikada 30 arama yapılabilir.
//	@Description
//	@Description	Yetki: users:read, users:manage ya da global:read rolü; ADMIN, YK ya da DK grubu; users:read rolü taşıyan servis hesabı. Okuma yetkisi olmayan kişi, bu arama bu ortamda açıksa yalnız Forms koltuğu olanları (role=skyforms:access) arayabilir.
//	@ID				listUsers
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			q	query	string	false	"Aranan metin: ad, soyad ya da e-posta"
//	@Param			role	query	string	false	"Yalnız bu Forms rolünü taşıyanlar; skyforms: ile başlar, ör. skyforms:access"
//	@Success		200	{array}	identity.Person
//	@Failure		400	{object}	openapi.Problem	"role skyforms: ile başlamıyor"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kişileri okuma yetkisi yok ve Forms koltuğu araması da yapamaz"
//	@Failure		429	{object}	openapi.Problem	"Forms koltuğu arama sınırı aşıldı (rate_limited)"
//	@Router			/users [get]
func (h *IdentityHandler) ListUsers(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var seat []identity.ClientRole
	if role := strings.TrimSpace(c.Query("role")); role != "" {
		if !strings.HasPrefix(role, "skyforms:") {
			return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	core'daki etkin kişileri en yeniden eskiye sayfa sayfa döner; Keycloak'a bakılmaz. page 1'den başlar; size varsayılan 50, en çok 100'dür (daha büyüğü 100 sayılır). filter no_school_email okul e-postası olmayanları, new bu ay (İstanbul saatiyle) kaydı açılanları verir.
//	@Description
//	@Description	Yetki: users:read, users:manage ya da global:read rolü; ADMIN, YK ya da DK grubu. Yalnız users:read taşıyan sınırlı kaydı görür, createdAt görmez, q ile yalnız e-posta ve adlarda arar ve filter kullanamaz.
//	@ID				listUserDirectory
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			q	query	string	false	"Aranan metin"
//	@Param			filter	query	string	false	"Süzgeç: no_school_email ya da new"	Enums(no_school_email,new)
//	@Param			page	query	int	false	"Sayfa numarası, 1'den başlar"	default(1)	minimum(1)	maximum(1000000)
//	@Param			size	query	int	false	"Sayfa boyutu; 100'den büyüğü 100 sayılır"	default(50)	minimum(1)
//	@Success		200	{object}	identity.UserDirectoryPage
//	@Failure		400	{object}	openapi.Problem	"page, size ya da filter geçersiz, ya da page 1000000'u aşıyor (page_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kişileri okuma yetkisi yok ya da yalnız users:read taşıyan filter kullandı"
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
			q.Malformed = true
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
//	@Description	Kişinin kartını döner. users:manage ya da global:read rolü, ADMIN, YK ya da DK grubu kartın tamamını görür: profil alanları, telefon, öğrenci kartı, gruplar, gruplardan gelen ve doğrudan verilen istemci rolleri; yalnız users:read taşıyan sınırlı kartı (id, e-posta, ad, soyad, fotoğraf) görür. Silinmiş ya da silinmekte olan kişi 200 ile yalnız id, status ve “Silinmiş kullanıcı” adıyla döner.
//	@Description
//	@Description	Yetki: users:read, users:manage ya da global:read rolü; ADMIN, YK ya da DK grubu. users:read taşıyan servis hesabı da okur.
//	@ID				getUser
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Success		200	{object}	identity.UserCard
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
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
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Verilen alanları yazar, verilmeyen alan kalır; yanıt kişi kartıdır. Ad ve soyad önce kişinin Keycloak hesabına yazılır; çağıranın kendi hesabında ve servis hesabında ad değiştirilemez. YTÜ hesabı bağlı kişinin üniversite, fakülte ve bölümü değiştirilemez.
//	@Description
//	@Description	Yetki: users:manage rolü, ADMIN ya da YK grubu. ADMIN, YK ya da DK grubundaki ya da yönetim rolü taşıyan kişinin adını yalnız ADMIN grubu değiştirir.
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
//	@Failure		403	{object}	openapi.Problem	"users:manage rolü yok ya da kişi yönetim yetkisi taşıyor ve çağıran ADMIN grubunda değil (privileged_target)"
//	@Failure		404	{object}	openapi.Problem	"Kişi yok"
//	@Failure		409	{object}	openapi.Problem	"Çağıranın kendi hesabı (own_account), servis hesabı (service_account), YTÜ'den gelen alan (ytu_managed_field) ya da hesap durumu çakışıyor"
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
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Summary		Grubun istemci rollerini listele
//	@Description	Gruba doğrudan eşlenmiş istemci rollerini döner.
//	@Description
//	@Description	Yetki: groups:manage ya da global:read rolü; ADMIN, YK ya da DK grubu. Liderler ve servis hesabı çağıramaz.
//	@ID				listGroupClientRoles
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği; liderler dışındaki yetkililer grubun adını da verebilir"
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
//	@Summary		Grubun istemci rollerini yaz
//	@Description	Grubun istemci rollerini verilen liste yapar: listede olan eklenir, olmayan kaldırılır. Keycloak yönetim rolü (realm-management) ya da onu taşıyan rol eklenmez. Rol yalnız ADMIN, YK, DK gruplarına, en üst ekibe (yalnız uygulama rolü) ve onun lider grubuna ya da /ROLLER altındaki yaprak rol grubuna eklenir; uygulama atamaları açıksa ekiplere uygulama rolü uygulama atama uçlarıyla verilir. Yalnız ekleme denetlenir: önceden eşlenmiş rolü tutan ya da kaldıran yazma geçer.
//	@Description
//	@Description	Yetki: groups:manage rolü, ADMIN ya da YK grubu. Liderler yazamaz.
//	@ID				setGroupClientRoles
//	@Tags			Gruplar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Grubun Keycloak kimliği; liderler dışındaki yetkililer grubun adını da verebilir"
//	@Param			body	body	[]identity.ClientRole	true	"Grubun bütün istemci rolleri"
//	@Success		204	"Roller yazıldı"
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı ya da Keycloak yazmayı reddetti"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"groups:manage rolü yok ya da Keycloak yönetim rolü (keycloak_admin_role)"
//	@Failure		404	{object}	openapi.Problem	"Grup, istemci ya da rol yok"
//	@Failure		409	{object}	openapi.Problem	"Rol bu gruba eşlenemez (role_placement; reason: members_root, area, team, top_team_admin_role, sub_team_leader_group, privileged_subgroup, roles_root, roles_group_not_leaf, roles_nested, outside_role_places, use_app_assignments)"
//	@Failure		503	{object}	openapi.Problem	"Denetim kaydı açılamadı ya da ekip kodu denetlenemedi; değişiklik yapılmadı (audit_unavailable)"
//	@Router			/groups/{groupId}/client-roles [put]
func (h *IdentityHandler) SetGroupClientRoles(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var roles []identity.ClientRole
	if err := c.Bind().Body(&roles); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	if err := h.svc.SetGroupClientRoles(auditContext(c, p), p, c.Params("groupId"), roles); err != nil {
		return identityError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// AddUserExtraRole answers POST /v1/users/{id}/client-roles {clientId, role}.
//
//	@Summary		Kişiye istemci rolü ver
//	@Description	Kişiye bir istemci rolünü doğrudan verir. Kişiye doğrudan rol bu ortamda kapalıysa (varsayılan) doğrudan rol yalnız servis hesabına verilir; kişi rolü, onu taşıyan bir gruba üye olarak alır. Keycloak yönetim rolü ya da onu taşıyan rol verilmez.
//	@Description
//	@Description	Yetki: users:manage rolü, ADMIN ya da YK grubu.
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
//	@Failure		403	{object}	openapi.Problem	"users:manage rolü yok, kişiye doğrudan rol bu ortamda kapalı (direct_role_not_allowed) ya da Keycloak yönetim rolü (keycloak_admin_role)"
//	@Failure		404	{object}	openapi.Problem	"Kişi, istemci ya da rol yok"
//	@Router			/users/{id}/client-roles [post]
func (h *IdentityHandler) AddUserExtraRole(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	var role identity.ClientRole
	if err := c.Bind().Body(&role); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	if err := h.svc.AddUserExtraRole(c.Context(), p, id, role); err != nil {
		return identityError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// RemoveUserExtraRole answers DELETE /v1/users/{id}/client-roles?clientId=&role=.
//
//	@Summary		Kişiden istemci rolünü al
//	@Description	Kişinin doğrudan taşıdığı istemci rolünü kaldırır; gruplarından gelen rol kalır.
//	@Description
//	@Description	Yetki: users:manage rolü, ADMIN ya da YK grubu.
//	@ID				removeUserClientRole
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Param			clientId	query	string	true	"Rolün istemcisi"
//	@Param			role	query	string	true	"Rolün adı"
//	@Success		204	"Rol kaldırıldı"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz, clientId ya da role boş"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage rolü yok"
//	@Failure		404	{object}	openapi.Problem	"Kişi, istemci ya da rol yok"
//	@Router			/users/{id}/client-roles [delete]
func (h *IdentityHandler) RemoveUserExtraRole(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	role := identity.ClientRole{ClientID: c.Query("clientId"), Role: c.Query("role")}
	if err := h.svc.RemoveUserExtraRole(c.Context(), p, id, role); err != nil {
		return identityError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// CreateUser answers POST /v1/users {email, firstName, lastName}.
//
//	@Summary		Kişi oluştur
//	@Description	Keycloak'ta kullanıcı adı e-posta adresi olan etkin bir hesap açar, core kaydını ve Sky numarasını verir; hoş geldin e-postası ardından ayrıca gönderilir. email zorunludur.
//	@Description
//	@Description	Yetki: users:manage rolü, ADMIN ya da YK grubu.
//	@ID				createUser
//	@Tags			Kişiler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body	createUserBody	true	"Yeni kişi"
//	@Success		201	{object}	identity.Person
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı, email yok ya da Keycloak hesabı reddetti (adres kullanımda)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage rolü yok"
//	@Failure		409	{object}	openapi.Problem	"core kaydı başka bir hesapla çakışıyor"
//	@Router			/users [post]
func (h *IdentityHandler) CreateUser(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var body createUserBody
	if err := c.Bind().Body(&body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Kişinin hesabı için silme isteği açar: hesabın erişimi hemen kapanır ve hesap ardından silinir. Tekrar çağrı aynı isteği döner (204). Çağıran kendi hesabını bu uçla silemez.
//	@Description
//	@Description	Yetki: users:manage rolü, ADMIN ya da YK grubu.
//	@ID				deleteUser
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Success		204	"Silme isteği açıldı"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage rolü yok"
//	@Failure		404	{object}	openapi.Problem	"Kişi yok"
//	@Failure		409	{object}	openapi.Problem	"Çağıranın kendi hesabı (own_account), kişi zaten silinmiş ya da kaydı çakışıyor"
//	@Failure		503	{object}	openapi.Problem	"Hesap silme bu ortamda kapalı ya da hesabın erişimi kapatılamadı (Retry-After)"
//	@Router			/users/{id} [delete]
func (h *IdentityHandler) DeleteUser(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	if err := h.svc.DeleteUser(c.Context(), p, id); err != nil {
		return accountProblem(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// LogoutAllSessions answers POST /v1/users/{id}/logout.
//
//	@Summary		Kişinin oturumlarını kapat
//	@Description	Kişinin bütün Keycloak oturumlarını sonlandırır.
//	@Description
//	@Description	Yetki: users:manage rolü, ADMIN ya da YK grubu.
//	@ID				logoutUser
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Success		204	"Oturumlar kapandı"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage rolü yok"
//	@Failure		404	{object}	openapi.Problem	"Kişi yok"
//	@Router			/users/{id}/logout [post]
func (h *IdentityHandler) LogoutAllSessions(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	if err := h.svc.LogoutAllSessions(c.Context(), p, id); err != nil {
		return identityError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}
