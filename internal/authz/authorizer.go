package authz

import (
	"slices"
	"strings"

	"github.com/google/uuid"
)

type Authorizer interface {
	Allow(p Principal, r Resource, a Action) bool
	// Permitted reports whether p holds role, one of PermissionRoles, the
	// way the role mode reads it: the role mode's answer to every
	// Privileged check that role stands for.
	Permitted(p Principal, role string) bool
	// PrivilegedReaderOnly reports membership of a configured reader root
	// and no writer root, independent of role mapping. It grants no access.
	PrivilegedReaderOnly(p Principal) bool
	// Capabilities is what p may do, every answer an Allow or Permitted
	// decision (GET /v1/users/me/capabilities).
	Capabilities(p Principal) Capabilities
	// CompetitionBasis is what p's write to a Competition of r.OwnerTeam
	// rests on, the basis a ledger row keeps; "" when p may not write. A
	// non-empty answer is Allow(p, r, Update) (and Create).
	CompetitionBasis(p Principal, r Resource) CompetitionBasis
	// EventVia is what p's right to edit r's Event rests on
	// (docs/co-organizers.md).
	EventVia(p Principal, r Resource) Via
}

// CompetitionBasis is the authority a Competition write rests on
// (docs/competitions.md "Who"): the ledger keeps it with each row, so a
// member's rows still say why they were allowed once the Team setting is
// turned off.
type CompetitionBasis string

const (
	// BasisPrivileged: competition:manage or a Privileged Group.
	BasisPrivileged CompetitionBasis = "privileged"
	// BasisLeader: a Leader of the Owner team or of a Team above it.
	BasisLeader CompetitionBasis = "leader"
	// BasisMemberSetting: a member of the Owner team while its setting
	// TeamAttrCompetitionManage lets all members manage.
	BasisMemberSetting CompetitionBasis = "member_setting"
	// BasisStaff is the staff of that one Competition
	// (Resource.CompetitionStaffIDs).
	BasisStaff CompetitionBasis = "staff"
)

type authorizer struct {
	policy  Policy
	mode    RoleMode
	metrics *RoleMetrics
	// teams is where Owner teams sit (WithTeamTree), nil without it.
	teams TeamTree
	// settings are the Teams' own settings (WithTeamSettings), nil without.
	settings TeamSettings
}

// Option configures an Authorizer.
type Option func(*authorizer)

// WithRoleMetrics counts the both mode's disagreements into m.
func WithRoleMetrics(m *RoleMetrics) Option {
	return func(a *authorizer) { a.metrics = m }
}

// NewAuthorizer decides by policy. A RoleMode it does not know decides as
// the groups mode; ParseRoleMode keeps typos out of it.
func NewAuthorizer(policy Policy, options ...Option) Authorizer {
	a := &authorizer{policy: policy, mode: policy.RoleMode}
	switch a.mode {
	case RoleModeBoth, RoleModeRoles:
	default:
		a.mode = RoleModeGroups
	}
	for _, option := range options {
		option(a)
	}
	a.metrics.setMode(a.mode)
	return a
}

func (a *authorizer) Allow(p Principal, r Resource, action Action) bool {
	switch r.Type {
	case TypeEvent, TypeEventDay, TypeSession:
		return a.allowEvent(p, r, action)
	case TypeSeason:
		if action == Read {
			return true
		}
		return a.privileged(p, RoleSeasonManage)
	case TypeTicket:
		return a.allowTicket(p, r, action)
	case TypeCompetitor:
		return a.allowCompetitor(p, r, action)
	case TypeCompetition:
		return a.allowCompetition(p, r, action)
	case TypeMedia:
		return a.allowMedia(p, r, action)
	case TypeMediaAttachment:
		// Only a product's own service identity manages the Media
		// attachments of its records; a person never does, whatever roles
		// they hold. Which product it is, and that the records are its own,
		// the media service checks.
		return (action == Create || action == Delete) && isServiceProduct(p.Product) && hasRole(p, "media:attach")
	case TypeMediaReadLink:
		switch action {
		case Create:
			// The product that manages a private Media's attachments decides
			// who may open it (Skyforms for an Answer file) and asks for the
			// link with the same service identity and role. Which product
			// owns the Media, the media service checks.
			return isServiceProduct(p.Product) && hasRole(p, "media:attach")
		case Read:
			// A privileged admin opens core's own private Media (a
			// certificate asset in the template editor) for themselves.
			return p.Product == "" && a.privilegedRead(p, RoleMediaPrivateRead)
		default:
			return false
		}
	case TypeURL:
		return a.allowURL(p, r, action)
	case TypeFormLink:
		// A form's link is not owned by a person: the forms service checks the
		// form role before it calls, so only that service and URL moderators
		// may read or change one.
		if action != Read && action != Create && action != Update {
			return false
		}
		if action == Read && a.globalReader(p) {
			return true
		}
		// A Privileged reader (DK) changes no form link, whatever roles
		// its token carries.
		if action != Read && a.readerOnly(p) {
			return false
		}
		return a.privilegedGroupOnly(p, action == Read, RoleURLModerator) || hasRole(p, "url:forms", RoleURLModerator)
	case TypeFormResponse:
		// Only the forms service reports the answers to its forms, and a
		// report writes Tickets: no person may send one, whatever roles they
		// hold.
		return action == Create && p.Product == ProductForms && hasRole(p, "ticket:forms")
	case TypeCertificate:
		return a.allowCertificate(p, r, action)
	case TypeCertificateTemplate:
		return a.allowCertificateTemplate(p, r, action)
	case TypeGithubActivity:
		// Internal club data whose private repositories' totals are not
		// public: privileged people only, never a product's service account.
		return action == Read && p.Product == "" && a.privilegedRead(p, RoleGithubActivityRead)
	case TypeSubjectRequest:
		// Personal data only the board handles (docs/subject-requests.md):
		// every action, a read too, is decided as a write, so a Privileged
		// reader (DK) and global:read are refused; a service account never.
		return p.Product == "" && a.privileged(p, RoleSubjectRequestManage)
	case TypeTeamAudit:
		// The audit:read role alone, in every role mode: no Privileged
		// Group stands for it, global:read neither, and no service account
		// reads it. Keycloak maps it to ADMIN, YK and
		// DK.
		return action == Read && p.Product == "" && !p.ServiceAccount && hasRole(p, RoleAuditRead)
	case TypeAppAssignment:
		return a.allowAppAssignment(p, action)
	case TypeWorkspace:
		// People only: a service account manages and reads no Team's
		// workspace. A Privileged reader (DK, global:read) reads every
		// Team's and changes none (ADR-0077).
		if p.Product != "" || p.ServiceAccount {
			return false
		}
		if action == Read || action == List {
			return a.privilegedRead(p, RoleWorkspaceManage)
		}
		return a.privileged(p, RoleWorkspaceManage)
	case TypeNews:
		// People only: a service account writes and reads no News here (the
		// publisher is core itself). A Privileged reader (DK,
		// global:read) reads every News and changes none (ADR-0077).
		if p.Product != "" || p.ServiceAccount {
			return false
		}
		switch action {
		case Read, List:
			return a.privilegedRead(p, RoleNewsManage) || a.privileged(p, RoleNewsApprove)
		case Approve:
			return a.privileged(p, RoleNewsApprove)
		}
		return a.privileged(p, RoleNewsManage)
	case TypeMembership:
		return a.allowMembership(p, action)
	case TypeTeam:
		return action == Read
	case TypeGroup:
		if action == Read || action == List {
			return a.privilegedRead(p, RoleGroupsManage)
		}
		return a.privileged(p, RoleGroupsManage)
	case TypeUser:
		switch action {
		case Read:
			return hasRole(p, "users:read") || a.privilegedRead(p, RoleUsersManage)
		case ReadFull:
			return a.privilegedRead(p, RoleUsersManage)
		}
		return a.privileged(p, RoleUsersManage)
	default:
		return false
	}
}

// allowMembership decides TypeMembership with the routes on
// (Policy.ClubMembership), for a person, never a service account: ADMIN and
// YK (membership:manage) do everything; a Privileged reader (DK, global:read)
// reads; a holder of membership:record records and reads, whatever the mode,
// but cancels nothing, sets no year, and is not shown on a roster who has not
// paid (List). DK records nothing even with the role. membership:record is
// read apart from the Privileged checks: it stands for no Privileged Group, so
// ADMIN and YK lacking it are no disagreement.
func (a *authorizer) allowMembership(p Principal, action Action) bool {
	if !a.policy.ClubMembership || p.ID == "" || p.ServiceAccount || p.Product != "" {
		return false
	}
	switch action {
	case Read:
		return hasRole(p, RoleMembershipRecord) || a.privilegedRead(p, RoleMembershipManage)
	case List:
		return a.privilegedRead(p, RoleMembershipManage)
	case Create:
		return (hasRole(p, RoleMembershipRecord) && !a.readerOnly(p)) || a.privileged(p, RoleMembershipManage)
	case Update, Delete:
		return a.privileged(p, RoleMembershipManage)
	}
	return false
}

// allowEvent decides on an Event, its days and its Sessions. Editing them
// is open to every organizer team and Co-organizer person
// (docs/co-organizers.md); creating, deleting or archiving the Event
// itself, its door staff (Assign) and its Co-organizer list
// (ManageOrganizers) stay the Owner team's.
func (a *authorizer) allowEvent(p Principal, r Resource, action Action) bool {
	switch action {
	case SendMessage:
		return a.policy.EventMessages && r.Type == TypeEvent && p.ID != "" &&
			!p.ServiceAccount && p.Product == "" && !EventMessageReaderOnly(a, p) &&
			a.allowEvent(p, r, Update)
	case Read:
		return true
	case Assign, ManageOrganizers:
		// Door staff and the Co-organizer list (S3):
		// Privileged and the Owner team's Leaders; on an Event without an
		// Owner team, Privileged alone.
		return a.privileged(p, RoleEventManage) || a.ownerLeader(p, r)
	case ReadFull:
		// Reading a draft (ADR 0066): who may edit the Event, and a
		// Privileged reader (DK, global:read), who only reads it.
		return a.privilegedRead(p, RoleEventManage) || a.allowEvent(p, r, Update)
	case Create, Update, Delete:
	default:
		return false
	}
	if a.privileged(p, RoleEventManage) {
		return true
	}
	ownerOnly := r.Type == TypeEvent && action != Update
	return a.organizerAllows(p, r, action, ownerOnly)
}

func (a *authorizer) allowCompetitor(p Principal, r Resource, action Action) bool {
	switch action {
	case Read, ReadMe:
		if a.privilegedRead(p, RoleCompetitorManage) {
			return true
		}
	case Create, Update, Delete:
		if a.privileged(p, RoleCompetitorManage) {
			return true
		}
	}
	authenticated := p.ID != ""
	switch action {
	case Read:
		if !authenticated {
			return false
		}
		if r.OwnerID != "" && r.OwnerID == p.ID {
			return true
		}
		if r.OwnerTeam != "" {
			return a.isOwnerMember(p, r)
		}
		return false
	case ReadMe:
		return authenticated
	case Create:
		if authenticated && r.OwnerID != "" && r.OwnerID == p.ID {
			return true
		}
		return a.competitorWriter(p, r)
	case Update:
		// No owner rule on purpose: one would also have to ask for the new userId and stay off moves (competitor Service.Update).
		return a.competitorWriter(p, r)
	case Delete:
		if authenticated && r.OwnerID != "" && r.OwnerID == p.ID {
			return true
		}
		return a.competitorWriter(p, r)
	default:
		return false
	}
}

// allowCompetition is who manages a Competition (docs/competitions.md
// "Who"). The organizer, competition:manage or
// a Leader of the Event's Owner team (or of a Team above it: ownerLevels),
// does everything. A member of the Owner team, its Sub-teams' members
// included, manages it only while the Team's setting lets all members
// (TeamAttrCompetitionManage): reads, creates, edits, moves its status,
// adds Entrants, writes scores and publishes the results, but does not
// archive or restore, nor hide a published name, in one result or in a whole
// Series, nor empty what an Entrant handed in (Delete), nor assign staff
// (Assign). The Competition's own staff do
// what such a member does, on it alone, except creating a Competition or
// putting it into a Series (Create). An Event without an Owner team is
// Privileged only (ADR-0018), its Competitions' staff aside; no setting is
// read for it.
func (a *authorizer) allowCompetition(p Principal, r Resource, action Action) bool {
	switch action {
	case Read:
		if a.privilegedRead(p, RoleCompetitionManage) {
			return true
		}
		return a.competitionBasis(p, r, false) != ""
	case Create:
		basis := a.competitionBasis(p, r, true)
		return basis != "" && basis != BasisStaff
	case Update, Publish:
		return a.competitionBasis(p, r, true) != ""
	case Delete, Assign:
		basis := a.competitionBasis(p, r, true)
		return basis == BasisPrivileged || basis == BasisLeader
	default:
		return false
	}
}

func (a *authorizer) CompetitionBasis(p Principal, r Resource) CompetitionBasis {
	if r.Type != TypeCompetition {
		return ""
	}
	return a.competitionBasis(p, r, true)
}

// competitionBasis is the strongest basis p has on r's Competitions; with
// privileged false the Privileged check is left to the caller (a read
// checks it as a read).
func (a *authorizer) competitionBasis(p Principal, r Resource, privileged bool) CompetitionBasis {
	if privileged && a.privileged(p, RoleCompetitionManage) {
		return BasisPrivileged
	}
	// A Leader of an organizer team or a Co-organizer person; a member
	// whose membership counts while that team's setting lets all members.
	seats := a.seats(p, r)
	if slices.ContainsFunc(seats, func(s seat) bool { return s.leader }) {
		return BasisLeader
	}
	for _, s := range seats {
		if s.member && a.settings != nil && a.settings.TeamCompetitionManage(s.team) {
			return BasisMemberSetting
		}
	}
	if competitionStaff(p, r) {
		return BasisStaff
	}
	return ""
}

// competitionStaff reports whether p is staff of the Competition r is: a
// person, and still a Member of the club, whoever assigned them.
func competitionStaff(p Principal, r Resource) bool {
	return r.Type == TypeCompetition && p.ID != "" && !p.ServiceAccount &&
		slices.Contains(r.CompetitionStaffIDs, p.ID) &&
		(slices.Contains(p.Groups, MembersRoot) || isAnyTeamMember(p))
}

// competitorWriter is who, besides Privileged (competitor:manage, read as
// competition:manage too: renamedRoles; allowCompetitor), adds, edits and
// removes someone else's competitor on an Event: who manages the Event's
// Competitions, by the same rule as the Competition module
// (competitionBasis). The Owner team's Leaders and
// coordinators, a Leader of a Team above, and its members while the Team's
// "Yarışmaları kim yönetir" says all members (TeamAttrCompetitionManage).
// Editing the Event (the Event policy, GECEKODU's members) is not enough,
// and the retired Team attribute members_manage_competitors is not read. A
// plain member enters and withdraws only themselves (allowCompetitor's
// owner rule), and so does the staff of one Competition.
func (a *authorizer) competitorWriter(p Principal, r Resource) bool {
	competition := r
	competition.Type, competition.CompetitionStaffIDs = TypeCompetition, nil
	return a.competitionBasis(p, competition, false) != ""
}

// isOwnerMember reports whether p has a seat on r's Event: in an organizer
// team, or as a Co-organizer person.
func (a *authorizer) isOwnerMember(p Principal, r Resource) bool {
	return len(a.seats(p, r)) > 0
}

// coOrganizerSeat reports whether r says p holds a Co-organizer seat on a
// current Event (Resource.CoOrganizerSeat): a person, never a service
// account.
func coOrganizerSeat(p Principal, r Resource) bool {
	return r.CoOrganizerSeat && p.ID != "" && !p.ServiceAccount
}

func (a *authorizer) allowMedia(p Principal, r Resource, action Action) bool {
	switch action {
	case Read:
		return true
	case List:
		return a.privilegedRead(p, RoleMediaManage)
	case Upload:
		if p.ID == "" {
			return false
		}
		rule := r.MediaUploader
		if rule == "" {
			rule = MediaUploaderAuthenticated
		}
		decide, ok := mediaUploaders[rule]
		return ok && decide(a, p, r)
	case Delete:
		return a.privileged(p, RoleMediaManage)
	default:
		return false
	}
}

// mediaUploaders decides every MediaUploader rule for a signed-in caller, and
// is the list of rules the Media purpose catalogue may name (Known).
var mediaUploaders = map[MediaUploader]func(a *authorizer, p Principal, r Resource) bool{
	MediaUploaderAuthenticated: func(*authorizer, Principal, Resource) bool { return true },
	// Who may create an Event for some Owner team, or holds a Co-organizer
	// seat on a current Event (Resource.CoOrganizerSeat,
	// docs/co-organizers.md). Which Event the Media ends up on is checked
	// when it is linked.
	MediaUploaderEventEditor: func(a *authorizer, p Principal, r Resource) bool {
		return a.forSomeOwnerTeam(p, func(team string) bool {
			return a.allowEvent(p, Resource{Type: TypeEvent, OwnerTeam: team}, Create)
		}) || coOrganizerSeat(p, r)
	},
	// Who may create a certificate template, or edit an Event: an Event's
	// editor makes its Event template (docs/certificate-event-templates.md).
	// Which template the asset ends up on is checked when it is linked.
	MediaUploaderCertificateTemplateEditor: func(a *authorizer, p Principal, r Resource) bool {
		return a.forSomeOwnerTeam(p, func(team string) bool {
			return a.allowCertificateTemplate(p, Resource{Type: TypeCertificateTemplate, OwnerTeam: team}, Create) ||
				a.allowEvent(p, Resource{Type: TypeEvent, OwnerTeam: team}, Update)
		}) || coOrganizerSeat(p, r)
	},
	// Who may create a certificate template for some Owner team (a Leader,
	// certificate:template:manage) or a club-wide one (Privileged): the
	// template rule alone, without the Event editors above.
	MediaUploaderCertificateFontEditor: func(a *authorizer, p Principal, _ Resource) bool {
		return a.forSomeOwnerTeam(p, func(team string) bool {
			return a.allowCertificateTemplate(p, Resource{Type: TypeCertificateTemplate, OwnerTeam: team}, Create)
		})
	},
	// No person, whatever roles they hold: the service account of the
	// product that owns the purpose, with the role that manages its Media
	// attachments. Core owns no service account here (ServiceProducts).
	MediaUploaderServiceOnly: func(_ *authorizer, p Principal, r Resource) bool {
		return isServiceProduct(p.Product) && p.Product == r.MediaOwner && hasRole(p, "media:attach")
	},
	MediaUploaderProblemReporter: func(a *authorizer, p Principal, r Resource) bool {
		return a.policy.ProblemReportImages && !p.ServiceAccount && p.Product == "" && r.MediaOwner == ProductCore &&
			r.ProblemReporterID != uuid.Nil && r.ProblemReporterID.String() == p.ID
	},
	// A person (no service account) while a team workspace is open.
	MediaUploaderTeamWorkspace: func(a *authorizer, p Principal, _ Resource) bool {
		return a.policy.TeamWorkspace && !p.ServiceAccount && p.Product == ""
	},
	// A person (no service account) while Entrants hand in files.
	MediaUploaderCompetitionSubmitter: func(a *authorizer, p Principal, _ Resource) bool {
		return a.policy.CompetitionSubmissions && !p.ServiceAccount && p.Product == ""
	},
	// A person (no service account) while files of predictions are scored.
	MediaUploaderCompetitionMetric: func(a *authorizer, p Principal, _ Resource) bool {
		return a.policy.CompetitionMetric && !p.ServiceAccount && p.Product == ""
	},
	// A person (no service account) the News service says writes News now.
	MediaUploaderNewsAuthor: func(_ *authorizer, p Principal, r Resource) bool {
		return r.NewsAuthor && !p.ServiceAccount && p.Product == ""
	},
	// A person (no service account) who holds cms:access on some site.
	MediaUploaderCMSEditor: func(_ *authorizer, p Principal, r Resource) bool {
		return r.CMSEditor && !p.ServiceAccount && p.Product == ""
	},
}

// forSomeOwnerTeam reports whether allow holds for any Owner team p may act
// for, or for a record without one. An upload names no Owner team yet, so
// the candidates are the names in p's group paths, leader subgroups aside;
// the decision itself stays the one allow makes for a real record of that
// team. A record without an Owner team is the Privileged answer, which a
// role holder in no Group at all also gets.
func (a *authorizer) forSomeOwnerTeam(p Principal, allow func(team string) bool) bool {
	if allow("") {
		return true
	}
	for _, team := range a.ownerTeamCandidates(p) {
		if allow(team) {
			return true
		}
	}
	return false
}

// ownerTeamCandidates are the Owner teams p is a member or Leader of: the
// names in p's group paths, leader subgroups aside, in path order. A path
// under a Privileged root names no Owner team (ownerLevels).
func (a *authorizer) ownerTeamCandidates(p Principal) []string {
	seen := map[string]bool{}
	var out []string
	for _, group := range p.Groups {
		if PrivilegedRoot(a.policy.PrivilegedRoots, group) != "" {
			continue
		}
		for _, team := range strings.Split(strings.Trim(group, "/"), "/") {
			if team == "" || seen[team] || slices.Contains(a.policy.LeaderSubgroups, team) {
				continue
			}
			seen[team] = true
			out = append(out, team)
		}
	}
	return out
}

func (a *authorizer) allowTicket(p Principal, r Resource, action Action) bool {
	authenticated := p.ID != ""
	switch action {
	case Create, ReadMe:
		return authenticated
	case Read:
		if a.privilegedRead(p, RoleTicketManage) {
			return true
		}
		// In each organizer team: a member who issues certificates, a
		// Leader, or who may edit the Event; a Co-organizer person.
		for _, s := range a.seats(p, r) {
			if s.leader || (s.member && hasRole(p, "certificate:issue")) || s.holds(a.seatLevels(s, r, Update)) {
				return true
			}
		}
		return false
	case Assign:
		if a.privileged(p, RoleTicketManage) {
			return true
		}
		return a.anyLeaderSeat(p, r)
	case Validate:
		return a.allowDoorCheckIn(p, r)
	default:
		return false
	}
}

func (a *authorizer) allowCertificate(p Principal, r Resource, action Action) bool {
	if action != Issue && action != Revoke && action != Read {
		return false
	}
	if action == Read {
		if a.privilegedRead(p, RoleCertificateManage) {
			return true
		}
		if r.OwnerID != "" && r.OwnerID == p.ID {
			return true
		}
		for _, s := range a.seats(p, r) {
			if s.leader || (s.member && hasRole(p, "certificate:issue", "certificate:revoke")) {
				return true
			}
		}
		return false
	}
	if a.privileged(p, RoleCertificateManage) {
		return true
	}
	// A Leader of an organizer team, a Co-organizer person, or a member
	// whose membership counts (Certificate manager: the Owner team, a
	// "members" Co-organizer team) with the action's role. An Event of no
	// Owner team and no Co-organizer is Privileged's alone.
	role := "certificate:revoke"
	if action == Issue {
		role = "certificate:issue"
	}
	for _, s := range a.seats(p, r) {
		if s.leader || (s.member && hasRole(p, role)) {
			return true
		}
	}
	return false
}

func (a *authorizer) allowCertificateTemplate(p Principal, r Resource, action Action) bool {
	if action == Read && a.privilegedRead(p, RoleCertificateManage) {
		return true
	}
	if action != Read && a.privileged(p, RoleCertificateManage) {
		return true
	}
	if r.OwnerTeam == "" && action == Read && (a.isAnyLeader(p) || (isAnyTeamMember(p) && hasRole(p, "certificate:template:manage", "certificate:binding:manage"))) {
		return true
	}
	// An Event's Co-organizers (event.AuthzResource) read its templates and
	// bind one to it, as the Owner team does; a team's own templates are
	// its Owner team's to write.
	if action == Read || action == Assign {
		for _, s := range a.seats(p, r) {
			if s.owner {
				continue
			}
			if s.leader || (s.member && (action == Assign && hasRole(p, "certificate:binding:manage") ||
				action == Read && hasRole(p, "certificate:template:manage", "certificate:binding:manage"))) {
				return true
			}
		}
	}
	if r.OwnerTeam == "" {
		return false
	}
	levels := a.ownerLevels(p, r.OwnerTeam)
	if len(levels) == 0 {
		return false
	}
	if slices.Contains(levels, LevelLeader) {
		return action == Read || action == Create || action == Update || action == Assign
	}
	switch action {
	case Read:
		return hasRole(p, "certificate:template:manage", "certificate:binding:manage")
	case Create, Update:
		return hasRole(p, "certificate:template:manage")
	case Assign:
		return hasRole(p, "certificate:binding:manage")
	default:
		return false
	}
}

func (a *authorizer) isAnyLeader(p Principal) bool {
	return IsAnyLeader(p, a.policy.LeaderSubgroups)
}

// IsAnyLeader reports whether p is in some Leader group: a Group whose last
// segment is one of leaders, under a parent. The whole segment counts:
// /UYELER/ARGE/WEBLAB/LIDERLER-ESKI is no Leader group.
func IsAnyLeader(p Principal, leaders []string) bool {
	for _, group := range p.Groups {
		segments := pathSegments(group)
		if len(segments) >= 2 && slices.Contains(leaders, segments[len(segments)-1]) {
			return true
		}
	}
	return false
}

// isAnyTeamMember reports whether p is in some Group of the members' tree
// (MembersRoot), below the root itself.
func isAnyTeamMember(p Principal) bool {
	for _, group := range p.Groups {
		if strings.HasPrefix(group, MembersRoot+"/") {
			return true
		}
	}
	return false
}

// MembersRoot is the club's members' tree: every Team sits under it
// (CONTEXT.md "Member").
const MembersRoot = "/UYELER"

// pathSegments are the names of a Group path, top first.
func pathSegments(path string) []string {
	return strings.Split(strings.TrimPrefix(path, "/"), "/")
}

func (a *authorizer) allowDoorCheckIn(p Principal, r Resource) bool {
	if a.privileged(p, RoleTicketValidate) {
		return true
	}
	if p.ID != "" && slices.Contains(r.DoorStaffIDs, p.ID) {
		return true
	}
	// A Leader of an organizer team or a Co-organizer person; a member
	// whose membership counts (the Owner team, a "members" Co-organizer
	// team) only while that team's Team door scan is on.
	for _, s := range a.seats(p, r) {
		if s.leader {
			return true
		}
		scan := slices.ContainsFunc(r.TeamDoorScanTeams, func(team string) bool { return strings.EqualFold(team, s.team) })
		if s.member && (scan || s.owner && r.TeamDoorScan) {
			return true
		}
	}
	return false
}

func (a *authorizer) allowURL(p Principal, r Resource, action Action) bool {
	// url:moderator and url:access, read below as before, together grant
	// every short-link action a Privileged member has; a Privileged reader
	// only reads (Read, ReadMe).
	if a.privilegedGroupOnly(p, action == Read || action == ReadMe, RoleURLModerator, RoleURLAccess) {
		return true
	}
	if (action == Read || action == ReadMe) && a.globalReader(p) {
		return true
	}
	// url:moderator changes everyone's links; a Privileged reader (DK)
	// keeps only what is their own (url:create, url:access on their own
	// links), whatever roles its token carries.
	moderator := hasRole(p, "url:moderator") && !a.readerOnly(p)
	switch action {
	case Create:
		return p.ID != "" && hasRole(p, "url:create", "url:access")
	case ReadMe:
		return p.ID != "" && (hasRole(p, "url:get", "url:access") || hasRole(p, "url:moderator"))
	case Read:
		return hasRole(p, "url:moderator")
	case Update:
		if moderator {
			return true
		}
		if r.OwnerID == "" || r.OwnerID != p.ID {
			return false
		}
		return hasRole(p, "url:update", "url:access")
	case Delete:
		if moderator {
			return true
		}
		if r.OwnerID == "" || r.OwnerID != p.ID {
			return false
		}
		return hasRole(p, "url:delete", "url:access")
	default:
		return false
	}
}

func hasRole(p Principal, names ...string) bool {
	for _, want := range names {
		for _, r := range p.Roles {
			if r == want {
				return true
			}
		}
	}
	return false
}

func (a *authorizer) Permitted(p Principal, role string) bool {
	if role == RoleGlobalRead {
		// A reader: in a reader root and no writer root (where the mode
		// reads Groups), or holding the role (where it reads roles).
		// ADMIN and YK read everything too, but are no readers.
		return (a.mode != RoleModeRoles && a.readerOnly(p)) || a.globalReader(p)
	}
	return a.privileged(p, role)
}

func (a *authorizer) PrivilegedReaderOnly(p Principal) bool {
	return a.readerOnly(p)
}

// readerOnly reports whether p is in a Privileged reader root (DK) and in
// no other Privileged root: such a person changes nothing a Privileged
// check stands for, in any mode, whatever roles the token carries
// (defence in depth: Keycloak may still map write roles to DK).
// Read from the token's Groups, which every mode carries.
func (a *authorizer) readerOnly(p Principal) bool {
	return a.privilegedGroup(p, true) != "" && a.privilegedGroup(p, false) == ""
}

// globalReader reports whether p holds global:read where the mode reads
// roles: a person, never a service account.
func (a *authorizer) globalReader(p Principal) bool {
	return a.mode != RoleModeGroups && !p.ServiceAccount && hasRole(p, RoleGlobalRead)
}

// privileged is the Privileged answer of a check that role stands for
// (roles.go) when the check changes something: p's Privileged Group in the
// groups mode, role in the roles mode, either in the both mode, which
// counts every check by outcome, and apart the ones where the two disagree
// (role_metrics.go). A Privileged reader root (DK,
// AUTHZ_PRIVILEGED_READER_ROOTS) and global:read never allow here. A role
// that existed before the contract (url:moderator, url:access) counts in
// every mode, as it always has, and holding it outside the Privileged
// Groups is no disagreement. A role being renamed is held under either name
// (renamedRoles). A service account never holds a role here: no role makes
// it Privileged.
func (a *authorizer) privileged(p Principal, role string) bool {
	return a.decide(p, role, false)
}

// privilegedRead is privileged for a check that only reads (Read, List):
// a Privileged reader root's member and a holder of global:read are
// allowed too, as Entra's Global Reader reads what a Global Admin reads.
func (a *authorizer) privilegedRead(p Principal, role string) bool {
	return a.decide(p, role, true)
}

func (a *authorizer) decide(p Principal, role string, read bool) bool {
	if !read && a.readerOnly(p) {
		return false
	}
	names := roleNames(role)
	if read {
		names = append(names, RoleGlobalRead)
	}
	byRole := hasRole(p, names...) && !p.ServiceAccount
	switch a.mode {
	case RoleModeRoles:
		return byRole
	case RoleModeBoth:
		group := a.privilegedGroup(p, read)
		a.metrics.observe(role, group, byRole, preexistingRole(role), p)
		return group != "" || byRole
	default:
		return a.privilegedGroup(p, read) != "" || (hasRole(p, roleNames(role)...) && !p.ServiceAccount && preexistingRole(role))
	}
}

// privilegedGroupOnly is the Privileged Group shortcut of a check whose
// roles are read on their own after it (short links, form links): p's
// Privileged Group in the groups and both modes, nothing in the roles mode.
// A reader root counts only when read. The both mode counts a Privileged
// member who lacks one of roles, as privileged does, except on a read by a
// holder of global:read, which allows every such read in the roles mode
// (DK's reads would otherwise cloud the both → roles gate). Counting only: the decision is the same.
func (a *authorizer) privilegedGroupOnly(p Principal, read bool, roles ...string) bool {
	if a.mode == RoleModeRoles {
		return false
	}
	group := a.privilegedGroup(p, read)
	if group != "" && a.mode == RoleModeBoth && !(read && a.globalReader(p)) {
		for _, role := range roles {
			a.metrics.observe(role, group, hasRole(p, role) && !p.ServiceAccount, false, p)
		}
	}
	return group != ""
}

// privilegedGroup names the Privileged root p is in, itself or through a
// subgroup: the root's last segment (ADMIN, YK or DK), or "". Only the
// policy's roots count, anchored at their paths (PrivilegedRoot). A Group
// under a reader root (PrivilegedReaderRoots) counts only for a read.
func (a *authorizer) privilegedGroup(p Principal, read bool) string {
	for _, g := range p.Groups {
		root := PrivilegedRoot(a.policy.PrivilegedRoots, g)
		if root == "" {
			continue
		}
		if !read && PrivilegedRoot(a.policy.PrivilegedReaderRoots, g) != "" {
			continue
		}
		return RootLabel(root)
	}
	return ""
}

// ownerLevels are p's levels in the Owner team owner, by whole path
// segments: a member is in a Group one of whose segments is owner, a Leader
// in a leader subgroup that is the last segment, right under owner. With
// the Team tree and delegation on, a Leader of a Team above owner is its
// Leader too (ADR-0065), not its member. Paths under a Privileged
// root name no Owner team: such a member is Privileged, which the decisions
// read first, or in the roles mode holds roles.
func (a *authorizer) ownerLevels(p Principal, owner string) []Level {
	if owner == "" {
		return nil
	}

	var leader, member bool
	for _, g := range p.Groups {
		if PrivilegedRoot(a.policy.PrivilegedRoots, g) != "" {
			continue
		}
		segments := pathSegments(g)
		for i, segment := range segments {
			if segment != owner {
				continue
			}
			member = true
			if i == len(segments)-2 && slices.Contains(a.policy.LeaderSubgroups, segments[i+1]) {
				leader = true
			}
		}
	}

	if !leader && a.inheritsFromAbove(p, owner) {
		leader = true
	}

	out := make([]Level, 0, 2)
	if leader {
		out = append(out, LevelLeader)
	}
	if member {
		out = append(out, LevelMember)
	}
	return out
}

func (a *authorizer) requiredLevels(ownerTeam string, action Action) []Level {
	return a.policy.RequiredLevels(ownerTeam, action)
}
