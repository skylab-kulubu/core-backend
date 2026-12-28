package identity

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

var (
	ErrNotFound                 = errors.New("identity: not found")
	ErrForbidden                = errors.New("identity: forbidden")
	ErrInvalid                  = errors.New("identity: invalid")
	ErrAccountErasureDisabled   = errors.New("identity: account erasure disabled")
	ErrAccountAccessUnavailable = errors.New("identity: account access projection unavailable")
	// ErrClientNotFound is an ErrNotFound for a client the realm does not
	// have, told apart from a person it does not know.
	ErrClientNotFound = fmt.Errorf("identity: client not found: %w", ErrNotFound)
)

type Group struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Path       string            `json:"path"`
	Attributes map[string]string `json:"attributes,omitempty"`
}

// GroupPaths lists the full paths of groups, in their order.
func GroupPaths(groups []Group) []string {
	paths := make([]string, 0, len(groups))
	for _, group := range groups {
		paths = append(paths, group.Path)
	}
	return paths
}

type Person struct {
	ID          uuid.UUID `json:"id"`
	Email       string    `json:"email"`
	FirstName   string    `json:"firstName"`
	LastName    string    `json:"lastName"`
	Username    string    `json:"username,omitempty"`
	SchoolEmail string    `json:"schoolEmail,omitempty"`
	SkyNumber   string    `json:"skyNumber,omitempty"`
	// Status and DisplayName are what the user reads (GET /v1/users/{id},
	// GET /v1/users, PATCH /v1/users/{id}) answer for every person: an erased
	// or deletion-pending person is answered as erasedPerson. Other answers
	// leave them empty and omit them.
	Status      user.ReadStatus `json:"status,omitempty"`
	DisplayName string          `json:"displayName,omitempty"`
	// Enabled is Keycloak's enabled flag. The zero value is disabled: only
	// the directory's reads set it (Keycloak's user and user list; the
	// memory directory reports a person enabled until its DisableUser).
	// Read-link issuance uses it to decide whether to ensure a core row for
	// a person core has none for, and the group count report to leave out
	// users who get no token, and a Team's Leaders to tell who still serves. Nothing else branches on it, and it is never
	// part of an answer.
	Enabled bool `json:"-"`
	// ServiceAccount is whether the account is a client's service account
	// (Keycloak's serviceAccountClientId), not a person. Only the direct
	// role rule reads it (DirectUserRolesEnv); it is never part of an
	// answer.
	ServiceAccount bool `json:"-"`
	// CreatedAt is when the Keycloak account was created (Keycloak's
	// createdTimestamp), nil when the read did not carry it. Only the
	// dashboard summary's Members section uses it; it is never part of an
	// answer as such.
	CreatedAt *time.Time `json:"-"`
	// ProfilePictureURL and ProfilePictureSizes are the person's profile
	// picture as the public team list and /v1/users/me answer it: its
	// address and its card and page addresses. Only the user reads (GET
	// /v1/users, GET /v1/users/{id}) set them, from the profile core
	// stores; they are empty and omitted for a person without a picture and
	// for one who is erased or being erased.
	ProfilePictureURL   string                        `json:"profilePictureUrl,omitempty"`
	ProfilePictureSizes map[string]media.ImageAddress `json:"profilePictureSizes,omitempty"`
}

type GroupMember struct {
	Person
	SourceGroupID   string `json:"sourceGroupId,omitempty"`
	SourceGroupPath string `json:"sourceGroupPath,omitempty"`
	// YearMember is whether the person is a member of the club's year today is
	// in (docs/club-membership.md). It is left out, not null, for a caller who
	// may not see it, and for everyone when today is in no year.
	YearMember *bool `json:"yearMember,omitempty"`
}

type ClientRole struct {
	ClientID string `json:"clientId"`
	Role     string `json:"role"`
}

type UserCard struct {
	Person
	Linkedin   string `json:"linkedin,omitempty"`
	University string `json:"university,omitempty"`
	Faculty    string `json:"faculty,omitempty"`
	Department string `json:"department,omitempty"`
	// YTULinked marks university, faculty and department as following the
	// YTÜ login; an admin edit that changes them is refused.
	YTULinked      bool         `json:"ytuLinked,omitempty"`
	Phone          string       `json:"phone,omitempty"`
	StudentCardUid string       `json:"studentCardUid,omitempty"`
	Groups         []Group      `json:"groups,omitempty"`
	InheritedRoles []ClientRole `json:"inheritedRoles,omitempty"`
	ExtraRoles     []ClientRole `json:"extraRoles,omitempty"`
}

type Directory interface {
	GroupNodes
	GroupProtections
	// RoleProtection is the protection one client role gives where it is
	// mapped (GroupProtection's answer for that one mapping): an app role
	// that holds, as a composite, a realm role or a role that is no app
	// role is protected. The app assignments refuse it.
	RoleProtection(ctx context.Context, role ClientRole) (Protection, error)
	ListGroups(ctx context.Context) ([]Group, error)
	GetGroup(ctx context.Context, idOrPath string) (Group, error)
	CreateGroup(ctx context.Context, parentRef, name string) (Group, error)
	// CreateSubgroup creates name, with attributes, right under the Group
	// parentID (a Keycloak id, never a name or path) in one write: a
	// Sub-team and its display names (docs/team-delegation.md).
	CreateSubgroup(ctx context.Context, parentID, name string, attributes map[string]string) (Group, error)
	UpdateGroup(ctx context.Context, g Group) (Group, error)
	DeleteGroup(ctx context.Context, groupID string) error
	// MoveGroup puts the Group id, with everything under it, right under
	// the Group parentID ("" for the realm's top), both Keycloak ids:
	// Keycloak's POST /groups/{parentID}/children (POST /groups) with the
	// existing Group's id. Its id, members and role mappings stay.
	MoveGroup(ctx context.Context, id, parentID string) (Group, error)
	Subgroups(ctx context.Context, groupID string) ([]Group, error)
	Members(ctx context.Context, groupID string) ([]Person, error)
	AddMember(ctx context.Context, groupID string, userID uuid.UUID) error
	RemoveMember(ctx context.Context, groupID string, userID uuid.UUID) error
	ListUsers(ctx context.Context) ([]Person, error)
	SearchUsers(ctx context.Context, query string, limit int) ([]Person, error)
	ListClientRoles(ctx context.Context) ([]ClientRole, error)
	UsersWithClientRole(ctx context.Context, clientID, role string) ([]Person, error)
	// ClientRoleHolders answers the direct mappings of clientID's role (and
	// of skyforms:* for a skyforms: role): the Groups it is mapped to and
	// the people it is mapped to. Like Keycloak's role/groups and
	// role/users, it sees no Group above or below them, no composite and
	// no default role. A realm without clientID, or a client without the
	// role, holds nobody: empty, no error.
	ClientRoleHolders(ctx context.Context, clientID, role string) ([]Group, []Person, error)
	// ClientRoleMappings answers the direct mappings of exactly clientID's
	// role: the Groups and the people it is mapped to, as ClientRoleHolders
	// does but without skyforms:* (the app assignments, Entra's "Users and
	// groups"). A realm without clientID, or a client without the role,
	// maps it to nobody: empty, no error.
	ClientRoleMappings(ctx context.Context, clientID, role string) ([]Group, []Person, error)
	// EffectiveClientRoles answers the names of clientID's roles the person
	// holds in effect: directly, through Groups and the Groups above them,
	// the default roles and composites. ErrNotFound: no such person;
	// ErrClientNotFound (an ErrNotFound too): no such client.
	EffectiveClientRoles(ctx context.Context, userID uuid.UUID, clientID string) ([]string, error)
	CreateUser(ctx context.Context, p Person) (Person, error)
	GetUser(ctx context.Context, id uuid.UUID) (Person, error)
	DisableUser(ctx context.Context, id uuid.UUID) error
	DeleteUser(ctx context.Context, id uuid.UUID) error
	GroupsForUser(ctx context.Context, userID uuid.UUID) ([]Group, error)
	GroupClientRoles(ctx context.Context, groupID string) ([]ClientRole, error)
	SetGroupClientRoles(ctx context.Context, groupID string, roles []ClientRole) error
	// AddGroupClientRole maps role to the Group and RemoveGroupClientRole
	// takes it off, leaving its other mappings as they are (an app
	// assignment).
	AddGroupClientRole(ctx context.Context, groupID string, role ClientRole) error
	RemoveGroupClientRole(ctx context.Context, groupID string, role ClientRole) error
	UserExtraRoles(ctx context.Context, userID uuid.UUID) ([]ClientRole, error)
	AddUserExtraRole(ctx context.Context, userID uuid.UUID, role ClientRole) error
	RemoveUserExtraRole(ctx context.Context, userID uuid.UUID, role ClientRole) error
	LogoutAllSessions(ctx context.Context, userID uuid.UUID) error
	ReadSkyNumber(ctx context.Context, userID uuid.UUID) (string, error)
	WriteSkyNumber(ctx context.Context, userID uuid.UUID, skyNumber string) error
}
