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
	UserID uuid.UUID `json:"userId"`
	// UnverifiedAck: the caller confirmed the warning that the person is not
	// YTÜ-linked (grup-yonetimi 07). Optional; it never decides the add.
	UnverifiedAck bool `json:"unverifiedAck"`
}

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
//	@Description	Keycloak'taki kişiler; silinmiş ya da silinmekte olanlar listede yok, ötekiler status active ile döner. q ad, soyad ve e-postada arar. role=skyforms:… verilirse yalnız o Forms rolünü taşıyanlar. Yetki: users:read, users:manage ya da Privileged okuyucu (global:read); users:read taşıyan servis hesabı da okur. users:manage ve Privileged okuyucu kaydın tamamını, yalnız users:read taşıyan sınırlı kaydı (id, e-posta, ad, soyad, fotoğraf, status, displayName) görür. Okuma yetkisi olmayan üye ya da Forms koltuğu sahibi yalnız role=skyforms:access ile koltuk sahiplerini arar (açıksa): q en az 3 harf (daha kısası boş liste), en çok 10 kişi, e-posta q'nun kendisi değilse maskeli, kişi başına dakikada 30 arama (aşılınca 429 rate_limited).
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
//	@Summary		Kişiye client rolü ver
//	@Description	Kişiye bir client rolünü doğrudan verir. DIRECT_USER_ROLES kapalıyken (varsayılan) doğrudan rol yalnız servis hesabına verilir; bir kişiye 403 direct_role_not_allowed (rol, onu taşıyan gruba üye yaparak verilir). Keycloak yönetim rolü ya da onu taşıyan rol verilmez (403 keycloak_admin_role). Yetki: users:manage.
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
//	@Failure		403	{object}	openapi.Problem	"users:manage yok, kişiye doğrudan rol kapalı (direct_role_not_allowed) ya da Keycloak yönetim rolü (keycloak_admin_role)"
//	@Failure		404	{object}	openapi.Problem	"Kişi, client ya da rol yok"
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
//	@Summary		Kişiden client rolünü al
//	@Description	Kişinin doğrudan taşıdığı client rolünü kaldırır; gruplarından gelen rol kalır. Yetki: users:manage.
//	@ID				removeUserClientRole
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Param			clientId	query	string	true	"Rolün client'ı"
//	@Param			role	query	string	true	"Rolün adı"
//	@Success		204	"Rol kaldırıldı"
//	@Failure		400	{object}	openapi.Problem	"id uuid değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage yok"
//	@Failure		404	{object}	openapi.Problem	"Kişi, client ya da rol yok"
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
//	@Description	Kişinin hesabı için silme isteği açar: hesabın erişimi kapanır ve hesap silme akışıyla silinir. Tekrar çağrı aynı isteği döner (204). Hesap silme kapalıyken ya da erişim kapısına yazılamazsa 503. Yetki: users:manage (Privileged okuyucu silemez).
//	@ID				deleteUser
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Success		204	"Silme isteği açıldı"
//	@Failure		400	{object}	openapi.Problem	"id uuid değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage yok"
//	@Failure		404	{object}	openapi.Problem	"Kişi yok"
//	@Failure		409	{object}	openapi.Problem	"Kişi zaten silinmiş ya da kaydı çakışıyor"
//	@Failure		503	{object}	openapi.Problem	"Hesap silme kapalı ya da erişim kapısı yazılamadı"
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
		return identityError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// LogoutAllSessions answers POST /v1/users/{id}/logout.
//
//	@Summary		Kişinin oturumlarını kapat
//	@Description	Kişinin bütün Keycloak oturumlarını sonlandırır. Yetki: users:manage.
//	@ID				logoutUser
//	@Tags			Kişiler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Success		204	"Oturumlar kapandı"
//	@Failure		400	{object}	openapi.Problem	"id uuid değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"users:manage yok"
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
