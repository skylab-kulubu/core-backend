package handlers

import (
	"context"
	"log"
	"slices"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
)

// PersonTeamsPath is where another service asks which Teams a person is in
// and which they lead (docs/team-delegation.md "A person's Teams").
const PersonTeamsPath = "/v1/users/:sub/teams"

// personTeamsCaller reports whether a service account may ask, each with a
// core client role it already holds: SkyNotify with audience:read (Team mail,
// ADR-0067 addendum of 2026-11-08), a role only SkyNotify's service account
// holds; Forms with users:read (a form's owner team, ADR-0075 addendum of
// 2026-11-08), and only Forms: users:read is shared (profile reads), so
// another product's service account holding it is refused.
func personTeamsCaller(ident authn.Identity) bool {
	switch {
	case slices.Contains(ident.Roles, commpref.AudienceRole):
		return true
	case slices.Contains(ident.Roles, "users:read"):
		return ident.Product == authz.ProductForms
	}
	return false
}

// PersonTeamsSource answers a person's Teams (identity.TeamDelegation).
type PersonTeamsSource interface {
	PersonTeams(ctx context.Context, userID uuid.UUID) ([]identity.PersonTeam, error)
}

// PersonTeamsHandler serves GET /v1/users/{sub}/teams. Only a service
// account personTeamsCaller allows may call it, an application permission: a
// person's token is refused whatever it carries.
type PersonTeamsHandler struct {
	teams PersonTeamsSource
}

// personTeamsAnswer is GET /v1/users/{sub}/teams' answer, for the document.
type personTeamsAnswer struct {
	Teams []identity.PersonTeam `json:"teams"`
} //	@name	PersonTeamsAnswer

// NewPersonTeamsHandler serves teams. A nil source answers 503.
func NewPersonTeamsHandler(teams PersonTeamsSource) *PersonTeamsHandler {
	return &PersonTeamsHandler{teams: teams}
}

// Get is GET /v1/users/{sub}/teams → {"teams": [{"id", "path",
// "code", "displayName": {"tr", "en"?}, "role": "leader"|"member"}]}, in
// path order, whether or not TEAM_DELEGATION is on. No other person, no
// address, no count.
//
//	@Summary		Kişinin ekiplerini getir
//	@Description	Kişinin içinde olduğu ve lideri olduğu ekipler, yol sırasıyla (docs/team-delegation.md): role leader (ekibin ya da üstündeki bir ekibin lider grubunda) ya da member. TEAM_DELEGATION açık da kapalı da aynı yanıt. Başka kişi, adres ya da sayı yok; core'un tanımadığı kişiye boş liste. İki izin yolu var: SkyNotify'ın servis hesabı audience:read ile (ekip e-postası, ADR-0067 eki) ya da Forms'un servis hesabı users:read ile (formun sahip ekibi, ADR-0075 eki); users:read'i başka bir ürünün servis hesabı taşısa da 403 alır. İstemci (azp) başına dakikada 600 istek; aşılınca 429 person_teams_rate_limited. Kişinin token'ı rolü taşısa da 403 alır.
//	@ID				listPersonTeams
//	@Tags			Ekipler
//	@Security		keycloakApp[audience:read]
//	@Security		keycloakApp[users:read]
//	@x-badges		[{"name":"Uygulama izni (yalnız servis hesabı)"}]
//	@Produce		json
//	@Param			sub	path		string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Success		200	{object}	personTeamsAnswer
//	@Failure		400	{object}	openapi.Problem	"sub UUID değil (person_teams_sub_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Servis hesabı değil (person_teams_service_only) ya da audience:read yok ve Forms'un users:read'i de değil (person_teams_role_missing)"
//	@Failure		429	{object}	openapi.Problem	"İstemci başına bütçe aşıldı (person_teams_rate_limited; maxRequests, windowSeconds, retryAfterSeconds)"
//	@Failure		503	{object}	openapi.Problem	"Ekip okumaları kurulu değil (person_teams_unavailable) ya da dizin cevap vermiyor (person_teams_directory_unavailable)"
//	@Router			/users/{sub}/teams [get]
func (h *PersonTeamsHandler) Get(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	ident, ok := c.Locals(authn.LocalsIdentity).(authn.Identity)
	if !ok {
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	}
	// A person's token is refused whatever it carries; a service account
	// needs one of the roles.
	if !ident.ServiceAccount {
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "person_teams_service_only")
	}
	if !personTeamsCaller(ident) {
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "person_teams_role_missing")
	}
	sub, err := uuid.Parse(c.Params("sub"))
	if err != nil {
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "person_teams_sub_invalid")
	}
	if h.teams == nil {
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "person_teams_unavailable")
	}
	teams, err := h.teams.PersonTeams(c.Context(), sub)
	if err != nil {
		// The error names a status or what failed, never a person.
		obslog.Printf(c.Context(), log.Default(), "person teams: %v", err)
		c.Set(fiber.HeaderRetryAfter, "30")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "person_teams_directory_unavailable")
	}
	return c.JSON(fiber.Map{"teams": teams})
}
