package authz

import (
	"slices"
	"strings"
)

// Role classes (ADR 0065 decision 10, addendum of 2026-10-12; Yusuf:
// "sektör nasılsa öyle", Microsoft Entra's model). A Keycloak client role
// is one of two classes, named by its (client, role) pair, never by its
// name alone:
//
//   - an admin role (Entra's directory role): a Group that maps one, or
//     whose ancestor maps one, is a Protected group, managed by Privileged
//     only (Entra's role-assignable group);
//   - an app role (Entra's app role, bound to a Team or to the person): a
//     Leader may hand it out by changing the Group's membership.
//
// A role on neither list is unclassified and counts as an admin role
// (fail-closed): a new role is protected until someone classifies it, and
// core logs and counts it (TeamDelegation). Realm roles are not classified
// here: a realm role protects unless DelegableRealmRole lets it through
// (everyone's roles and the Java era's area and top Team names, holding nothing;
// they leave the groups in the role cleanup's F3, .scratch/rol-temizligi).
// Changing either list is Yusuf's decision (docs/team-delegation.md lists
// both).

// ClassifyRealmRole is the class of a realm role for a caller that names a
// role's class (the membership notice's AdminRole): always an admin role.
// Team delegation decides by DelegableRealmRole, which also knows where the
// role sits and whether it holds others.
func ClassifyRealmRole(string) RoleClass { return RoleClassAdmin }

// EveryonesRealmRoles are the realm roles every account holds through the
// realm's default role (production's default-roles-e-skylab holds USER,
// offline_access and uma_authorization: ekip-yetkileri precheck of
// 2026-10-23): a Group that maps one hands nobody a role they lack, so they
// make nobody privileged (ADR-0076) and protect no Group.
func EveryonesRealmRoles() []string {
	return []string{"offline_access", "uma_authorization", "USER"}
}

// AdminRealmRole reports whether a realm role's name is one of the Java
// era's Privileged roles: ADMIN, YK and DK (the Privileged roots' names),
// a YK_ or DK_ role (YK_SECRETARY …), or any name holding "admin" in any
// case (Skymail-Admin, Skynotify-Admin, admin), Turkish İ and ı folded to I
// first as leaderLookAlike folds them (Go's ToUpper keeps İ, so ADMİN would
// slip past). Such a role protects even where its name mirrors a Group's.
func AdminRealmRole(role string) bool {
	upper := strings.ToUpper(strings.NewReplacer("İ", "I", "ı", "I", "i̇", "I").Replace(role))
	switch {
	case upper == "YK", upper == "DK", strings.Contains(upper, "ADMIN"):
		return true
	}
	for _, prefix := range []string{"YK_", "YK-", "DK_", "DK-"} {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	return false
}

// DelegableRealmRole reports whether the realm role role, held in effect by
// the Group at groupPath, leaves the Group delegated (docs/team-delegation.md
// "Realm roles"). composite is Keycloak's own flag on the role: core holds no
// view-realm and never opens a realm role, so one that holds other roles
// always protects (Keycloak's answer without the flag counts as composite).
// A realm role that holds nothing passes when it is
//   - one of EveryonesRealmRoles (USER on /UYELER), or
//   - a membership mirror of the Java era: the name of the area or the top
//     Team on groupPath (/UYELER/<area>/<top Team>: WEBLAB on
//     /UYELER/ARGE/WEBLAB and every Group below it), not a leader
//     subgroup's name and no AdminRealmRole. It names a Group the holder is
//     in already. A Sub-team's name is no mirror: a Sub-team is opened by
//     Leaders, so its name may be anything, a role's included.
//
// Every other realm role protects: ADMIN, YK, DK, YK_…, Skymail-Admin,
// <TEAM>_LEADER, another Team's name, a Sub-team's name, a name no Group
// on the path has.
func DelegableRealmRole(role string, composite bool, groupPath string) bool {
	if composite || role == "" {
		return false
	}
	if slices.Contains(EveryonesRealmRoles(), role) {
		return true
	}
	if AdminRealmRole(role) || slices.Contains(DefaultLeaderSubgroups(), role) {
		return false
	}
	rest, ok := strings.CutPrefix(groupPath, MembersRoot+"/")
	if !ok {
		return false
	}
	// Only /UYELER/<area>/<top Team>: the Groups Privileged named.
	segments := strings.Split(rest, "/")
	if len(segments) > 2 {
		segments = segments[:2]
	}
	return slices.Contains(segments, role)
}

// RoleClass is the class of a client role.
type RoleClass string

const (
	// RoleClassApp is an app role: delegable.
	RoleClassApp RoleClass = "app"
	// RoleClassAdmin is a known admin role: protected.
	RoleClassAdmin RoleClass = "admin"
	// RoleClassUnclassified is a role on neither list: protected as an
	// admin role, and logged.
	RoleClassUnclassified RoleClass = "unclassified"
)

// RoleRef names client roles: Role of Client. An empty Client is every
// client; AnyRole is every role of Client.
type RoleRef struct {
	Client  string
	Role    string
	AnyRole bool
}

func (r RoleRef) matches(client, role string) bool {
	return (r.Client == "" || r.Client == client) && (r.AnyRole || r.Role == role)
}

// SiteClients are the Site clients: each is one site's tenant in the CMS
// (inscribed, ADR 0056). A new Site client's roles stay unclassified, so
// protected, until it is added here.
func SiteClients() []string {
	return []string{"frontend-main", "frontend-arge", "frontend-artlab", "frontend-yildizjam", "frontend-skydays"}
}

// AppRoles are the app roles: what each grants is bound to the holder
// themselves or to the Teams they are in, so a Leader may hand them out.
//   - core's team-bound certificate roles: only the Events of the holder's
//     Teams;
//   - core's own short link roles: only the holder's own links;
//   - Forms' seat (skyforms:access): only the forms shared with the holder;
//     form:manage, response:manage and feedback:manage only open Forms'
//     screens (forms-backend decides every form by its collaborators or
//     skyforms:*, which is an admin role);
//   - SkyNotify's access and template reading: opening SkyNotify and offering a
//     mail for approval, which an approver still sends;
//   - every Site client's content:read: reading.
//
// news:read, planned for /UYELER (duyuru-haber), joins when it exists. The
// broker's read-token left the list (ekip-yetkileri ticket 15, YETKI-MATRISI
// §6.4): no app reads it, and it lets its holder read the identity provider
// token Keycloak stored for them. skycloud:access stays unclassified until
// it is known whether it opens other people's files (ticket 15). The panel
// assigns exactly these roles (config/app-assignments.json, LoadApps).
func AppRoles() []RoleRef {
	out := []RoleRef{
		{Client: "core", Role: "certificate:issue"},
		{Client: "core", Role: "certificate:revoke"},
		{Client: "core", Role: "certificate:template:manage"},
		{Client: "core", Role: "certificate:binding:manage"},
		{Client: "core", Role: "url:create"},
		{Client: "core", Role: "url:get"},
		{Client: "core", Role: "url:update"},
		{Client: "core", Role: "url:delete"},
		{Client: "core", Role: RoleURLAccess},
		{Client: "forms", Role: "skyforms:access"},
		{Client: "forms", Role: "skyforms:form:manage"},
		{Client: "forms", Role: "skyforms:response:manage"},
		{Client: "forms", Role: "skyforms:feedback:manage"},
		{Client: "skynotify", Role: "skynotify:access"},
		{Client: "skynotify", Role: "skynotify:templates:read"},
	}
	for _, site := range SiteClients() {
		out = append(out, RoleRef{Client: site, Role: "content:read"})
	}
	return out
}

// RoleCMSAccess is a Site client's editor role: content:read and
// content:write together, site-wide write (ADR 0056).
const RoleCMSAccess = "cms:access"

// AdminRoles are the known admin roles. Anything that is no app role is
// protected anyway; this list says what is known to be one, so the log
// tells a known admin role from one nobody has classified. A pair on both
// lists is an admin role. cms:access and content:write are named on every
// client: a Site editor's role is protected by its own name, whatever
// Keycloak answers about its composites.
func AdminRoles() []RoleRef {
	var out []RoleRef
	for _, role := range PermissionRoles() {
		if role != RoleURLAccess {
			out = append(out, RoleRef{Client: "core", Role: role})
		}
	}
	for _, role := range []string{RoleAuditRead, "users:read",
		// Service accounts' roles: never mapped to a Group.
		"media:attach", "ticket:forms", "url:forms", "consent:record", "consent:audience:read", "audience:read",
		"communication-preferences:read", "members:read"} {
		out = append(out, RoleRef{Client: "core", Role: role})
	}
	for _, role := range []string{"client:admin", RoleContentWrite, RoleCMSAccess, "schema:sync"} {
		out = append(out, RoleRef{Role: role})
	}
	out = append(out, RoleRef{Client: "realm-management", AnyRole: true})
	// skyforms:read-all: DK's read-only Forms role (grup-yonetimi 08), every
	// form and answer, so club-wide personal data.
	for _, role := range []string{"skyforms:*", "skyforms:feedback:*", "skyforms:read-all", "skyforms:account:erase"} {
		out = append(out, RoleRef{Client: "forms", Role: role})
	}
	for _, role := range []string{"skynotify:templates:write", "skynotify:lists:read", "skynotify:lists:write",
		"skynotify:mails:read", "skynotify:mails:write", "skynotify:mails:send", "skynotify:mails:approve",
		"skynotify:system-mails:read", "skynotify:announcements:send", "skynotify:account:erase"} {
		out = append(out, RoleRef{Client: "skynotify", Role: role})
	}
	out = append(out,
		RoleRef{Client: "place", Role: "place:admin"},
		RoleRef{Client: "place", Role: "place:moderator"},
		RoleRef{Client: "skycms", Role: "cms:account:erase"},
	)
	return out
}

var (
	appRoles   = AppRoles()
	adminRoles = AdminRoles()
)

// ClassifyRole is the class of role on clientID (a Keycloak client id).
func ClassifyRole(clientID, role string) RoleClass {
	for _, r := range adminRoles {
		if r.matches(clientID, role) {
			return RoleClassAdmin
		}
	}
	for _, r := range appRoles {
		if r.matches(clientID, role) {
			return RoleClassApp
		}
	}
	return RoleClassUnclassified
}

// DelegableRole reports whether a Group may map role of clientID and stay
// delegated: only an app role. Every other client role, a role nobody has
// classified included, makes the Group and every Group under it Protected.
// A composite app role is delegable only when every role it holds is too
// (the protection read walks it).
func DelegableRole(clientID, role string) bool {
	return ClassifyRole(clientID, role) == RoleClassApp
}

// ProtectedRole reports whether role of clientID is a known admin role
// (AdminRoles); an app role or a role nobody has classified is not. It is
// the old name, kept so a caller written against it still builds.
//
// Deprecated: use ClassifyRole (== RoleClassAdmin for "surely an admin
// role", DelegableRole for the delegation's decision).
func ProtectedRole(clientID, role string) bool {
	return ClassifyRole(clientID, role) == RoleClassAdmin
}
