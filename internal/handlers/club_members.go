package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/limiter"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// The club membership question (docs/club-members.md): SkyMail's service
// account asks who of the people it names is a Member, in YK and enabled,
// and lists YK. The colon is literal; Fiber reads an unescaped one as a
// parameter.
const (
	ClubMembersResolvePath = "/internal/v1/members\\:resolve"
	ClubMembersYKPath      = "/internal/v1/members/yk"
)

// ClubMembersPerClientMinute is each service client's budget for both
// routes together: 60 requests a minute, 6 000 subjects.
const ClubMembersPerClientMinute = 60

// defaultClubMembersPage is a YK page's size when none is asked.
const defaultClubMembersPage = 100

// ClubMembersHandler serves the club membership routes. Only a service
// account holding identity.ClubMembersRole may call them; the routes are
// internal (middlewares.InternalRouteGuard).
type ClubMembersHandler struct {
	svc *identity.ClubMembers
}

// NewClubMembersHandler serves svc. A nil or unconfigured service answers
// 503.
func NewClubMembersHandler(svc *identity.ClubMembers) *ClubMembersHandler {
	return &ClubMembersHandler{svc: svc}
}

// clubMembersCaller is the caller when it may ask, else the refusal sent.
func clubMembersCaller(c fiber.Ctx) (authn.Identity, bool, error) {
	ident, ok := c.Locals(authn.LocalsIdentity).(authn.Identity)
	if !ok {
		return ident, false, problem(c, fiber.StatusUnauthorized, "Unauthorized")
	}
	// A person's token is refused whatever it carries; a service account
	// needs the role.
	if !ident.ServiceAccount {
		return ident, false, problemCode(c, fiber.StatusForbidden, "Forbidden", "members_service_only")
	}
	if !slices.Contains(ident.Roles, identity.ClubMembersRole) {
		return ident, false, problemCode(c, fiber.StatusForbidden, "Forbidden", "members_role_missing")
	}
	return ident, true, nil
}

func clubMembersError(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, identity.ErrClubMembersInvalid):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request",
			"Name 1 to maxSubs subjects, each once, as lower-case ids; a page takes 1 to maxPage.", "members_invalid",
			fiber.Map{"maxSubs": identity.MaxClubMemberSubs, "maxPage": identity.MaxClubMembersPage})
	case errors.Is(err, identity.ErrClubMembersUnavailable):
		// The error names what failed (a person read carries no Keycloak
		// text, which can quote the subject), never a person.
		log.Printf("club members: %v", err)
		c.Set(fiber.HeaderRetryAfter, "30")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "members_directory_unavailable")
	}
	log.Printf("club members: %v", err)
	return problem(c, fiber.StatusInternalServerError, "Internal Server Error")
}

// clubMemberSub parses a subject as Keycloak writes it: a lower-case
// hyphenated id. Another spelling is refused, not matched.
func clubMemberSub(raw string) (uuid.UUID, bool) {
	parsed, err := uuid.Parse(raw)
	if err != nil || parsed.String() != raw || parsed == uuid.Nil {
		return uuid.Nil, false
	}
	return parsed, true
}

// clubMemberResult is one answer: {"sub", "found": false} alone for a person
// core does not answer for; "erasing" true with every flag false and no
// names for a person core is erasing; the names only for a Member or YK.
type clubMemberResult identity.ClubMemberStatus

func (r clubMemberResult) MarshalJSON() ([]byte, error) {
	if !r.Found {
		return json.Marshal(struct {
			Sub   string `json:"sub"`
			Found bool   `json:"found"`
		}{r.Sub.String(), false})
	}
	return json.Marshal(struct {
		Sub       string `json:"sub"`
		Found     bool   `json:"found"`
		Erasing   bool   `json:"erasing"`
		Member    bool   `json:"member"`
		YK        bool   `json:"yk"`
		Enabled   bool   `json:"enabled"`
		FirstName string `json:"firstName,omitempty"`
		LastName  string `json:"lastName,omitempty"`
	}{r.Sub.String(), true, r.Erasing, r.Member, r.YK, r.Enabled, r.FirstName, r.LastName})
}

// Resolve is POST /internal/v1/members:resolve {"subs": [1–100 ids, each
// once]} → {"results": [{"sub", "found": false} | {"sub", "found": true,
// "erasing", "member", "yk", "enabled", "firstName"?, "lastName"?}]}, in the
// order asked.
func (h *ClubMembersHandler) Resolve(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	ident, ok, refused := clubMembersCaller(c)
	if !ok {
		return refused
	}
	var body struct {
		Subs *[]string `json:"subs"`
	}
	decoder := json.NewDecoder(bytes.NewReader(c.Body()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || body.Subs == nil {
		return clubMembersError(c, identity.ErrClubMembersInvalid)
	}
	if len(*body.Subs) > identity.MaxClubMemberSubs {
		return clubMembersError(c, identity.ErrClubMembersInvalid)
	}
	subs := make([]uuid.UUID, 0, len(*body.Subs))
	for _, raw := range *body.Subs {
		sub, ok := clubMemberSub(raw)
		if !ok {
			return clubMembersError(c, identity.ErrClubMembersInvalid)
		}
		subs = append(subs, sub)
	}
	if !h.svc.Enabled() {
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "members_unavailable")
	}
	statuses, err := h.svc.Resolve(c.Context(), subs)
	if err != nil {
		return clubMembersError(c, err)
	}
	results := make([]clubMemberResult, 0, len(statuses))
	found, erasingCount, members, yk, disabled := 0, 0, 0, 0, 0
	for _, s := range statuses {
		results = append(results, clubMemberResult(s))
		if !s.Found {
			continue
		}
		found++
		if s.Erasing {
			erasingCount++
			continue
		}
		if s.Member {
			members++
		}
		if s.YK {
			yk++
		}
		if !s.Enabled {
			disabled++
		}
	}
	// Counts only: never a subject or a name.
	log.Printf(`{"event":"members_resolve","client":%q,"asked":%d,"found":%d,"erasing":%d,"member":%d,"yk":%d,"disabled":%d}`,
		ident.Client, len(statuses), found, erasingCount, members, yk, disabled)
	return c.JSON(fiber.Map{"results": results})
}

type ykMemberRow struct {
	Sub       string `json:"sub"`
	FirstName string `json:"firstName"`
	LastName  string `json:"lastName"`
	Enabled   bool   `json:"enabled"`
}

// YK is GET /internal/v1/members/yk?after=<sub>&limit=<1–200, 100> →
// {"members": [{"sub", "firstName", "lastName", "enabled"}], "next":
// <sub>|null}, by subject; ask again with after=next until next is null.
func (h *ClubMembersHandler) YK(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	ident, ok, refused := clubMembersCaller(c)
	if !ok {
		return refused
	}
	after := uuid.Nil
	if raw := c.Query("after"); raw != "" {
		sub, ok := clubMemberSub(raw)
		if !ok {
			return clubMembersError(c, identity.ErrClubMembersInvalid)
		}
		after = sub
	}
	limit := defaultClubMembersPage
	if raw := c.Query("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || strconv.Itoa(n) != raw {
			return clubMembersError(c, identity.ErrClubMembersInvalid)
		}
		limit = n
	}
	if !h.svc.Enabled() {
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "members_unavailable")
	}
	page, next, err := h.svc.YK(c.Context(), after, limit)
	if err != nil {
		return clubMembersError(c, err)
	}
	rows := make([]ykMemberRow, 0, len(page))
	for _, s := range page {
		rows = append(rows, ykMemberRow{Sub: s.Sub.String(), FirstName: s.FirstName, LastName: s.LastName, Enabled: s.Enabled})
	}
	var nextSub *string
	if next != uuid.Nil {
		s := next.String()
		nextSub = &s
	}
	// Counts only: never a subject or a name.
	log.Printf(`{"event":"members_yk","client":%q,"listed":%d,"more":%t}`, ident.Client, len(rows), nextSub != nil)
	return c.JSON(fiber.Map{"members": rows, "next": nextSub})
}

// LimitClubMembers keeps each service client's budget for the club
// membership routes: perMinute a minute (ClubMembersPerClientMinute when not
// positive), counted for the client (`azp`) of a service account's token. A
// caller that is no service account passes untouched, so the route refuses
// it for who it is. The budget is this process's.
func LimitClubMembers(perMinute int) fiber.Handler {
	if perMinute <= 0 {
		perMinute = ClubMembersPerClientMinute
	}
	return limiter.New(limiter.Config{
		Max:          perMinute,
		Expiration:   time.Minute,
		Next:         func(c fiber.Ctx) bool { return clubMembersClient(c) == "" },
		KeyGenerator: clubMembersClient,
		LimitReached: func(c fiber.Ctx) error {
			// The limiter has set Retry-After already.
			seconds, _ := strconv.Atoi(string(c.Response().Header.Peek(fiber.HeaderRetryAfter)))
			c.Set(fiber.HeaderCacheControl, "no-store")
			return problemWithFields(c, fiber.StatusTooManyRequests, "Too Many Requests",
				"The client's limit is reached; retry after the given seconds.", "members_rate_limited",
				fiber.Map{"maxRequests": perMinute, "windowSeconds": 60, "retryAfterSeconds": seconds})
		},
	})
}

// clubMembersClient is the client of a service account's token, or "".
func clubMembersClient(c fiber.Ctx) string {
	ident, ok := c.Locals(authn.LocalsIdentity).(authn.Identity)
	if !ok || !ident.ServiceAccount {
		return ""
	}
	return ident.Client
}
