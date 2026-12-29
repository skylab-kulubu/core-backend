package authz

import (
	"slices"

	"github.com/google/uuid"
)

type Action string

const (
	Read     Action = "READ"
	Create   Action = "CREATE"
	Update   Action = "UPDATE"
	Delete   Action = "DELETE"
	Validate Action = "VALIDATE"
	ReadMe   Action = "READ_ME"
	Upload   Action = "UPLOAD"
	List     Action = "LIST"
	Issue    Action = "ISSUE"
	Revoke   Action = "REVOKE"
	Assign   Action = "ASSIGN"
	// Approve is approving a News version for publishing (TypeNews,
	// news:approve).
	Approve Action = "APPROVE"
	// Publish is publishing a Competition's results (TypeCompetition).
	Publish Action = "PUBLISH"
	// ReadFull is reading a record whole, beyond what a limited reader
	// sees: a User's full card (profile, Groups, roles) and every Team's
	// members on the dashboard. Privileged readers (DK, global:read) and
	// users:manage holders; users:read alone reads the limited card. On an
	// Event it is reading a draft: whoever may update the Event, and
	// Privileged readers.
	ReadFull Action = "READ_FULL"
	// SendMessage covers both sending and cancelling an Event message.
	SendMessage Action = "SEND_MESSAGE"
)

type Type string

const (
	TypeEvent               Type = "EVENT"
	TypeGroup               Type = "GROUP"
	TypeUser                Type = "USER"
	TypeTeam                Type = "TEAM"
	TypeTicket              Type = "TICKET"
	TypeSeason              Type = "SEASON"
	TypeEventDay            Type = "EVENT_DAY"
	TypeSession             Type = "SESSION"
	TypeCompetitor          Type = "COMPETITOR"
	TypeCompetition         Type = "COMPETITION"
	TypeMedia               Type = "MEDIA"
	TypeURL                 Type = "URL"
	TypeFormLink            Type = "FORM_LINK"
	TypeCertificate         Type = "CERTIFICATE"
	TypeCertificateTemplate Type = "CERTIFICATE_TEMPLATE"
	// TypeMediaAttachment is a Media attachment another product makes or
	// removes for its own records through the service attach API.
	TypeMediaAttachment Type = "MEDIA_ATTACHMENT"
	// TypeMediaReadLink is a five-minute read link to a private Media that
	// its owning product asks core for.
	TypeMediaReadLink Type = "MEDIA_READ_LINK"
	// TypeGithubActivity is the club's GitHub organisation activity on the
	// admin dashboard, private repositories' totals included.
	TypeGithubActivity Type = "GITHUB_ACTIVITY"
	// TypeFormResponse is an answer to a Skyforms form that the forms
	// service reports, so that core writes the Ticket it earns.
	TypeFormResponse Type = "FORM_RESPONSE"
	// TypeSubjectRequest is the register of KVKK md. 11 data subject
	// requests (docs/subject-requests.md).
	TypeSubjectRequest Type = "SUBJECT_REQUEST"
	// TypeTeamAudit is the Team audit record (docs/team-audit.md).
	TypeTeamAudit Type = "TEAM_AUDIT"
	// TypeAppAssignment is an app's assignments to Groups and people
	// (docs/app-assignments.md): Read lists them, Update changes them.
	TypeAppAssignment Type = "APP_ASSIGNMENT"
	// TypeWorkspace is a Team workspace's records (docs/team-workspace.md)
	// as Privileged decides them: Read for every Team's (DK, global:read),
	// every other action for managing every Team's (workspace:manage). A
	// Team's own Leaders and members are decided by the workspace package
	// from what core reads from Keycloak, never here.
	TypeWorkspace Type = "WORKSPACE"
	// TypeNews is News (docs/news-workflow.md, ADR 0099) as Privileged
	// decides it: Read and List for every News (news:manage, news:approve,
	// DK and global:read), Approve for news:approve, every other action for
	// writing every Team's and the club's News (news:manage). A Team's own
	// Leaders and members are decided by the news package from what core
	// reads from Keycloak, never here.
	TypeNews Type = "NEWS"
	// TypeMembership is the yearly club memberships (docs/club-membership.md):
	// Read is the years, the records and their amounts, Create recording a
	// payment and finding the person it is for, Update a year's settings and
	// Delete cancelling a record. List is who is a Year member on any Group's
	// roster; a Team's Leaders have it for the Teams they lead without this
	// decision. A person's own membership needs none.
	TypeMembership Type = "MEMBERSHIP"
)

type Level string

const (
	LevelLeader Level = "LEADER"
	LevelMember Level = "MEMBER"
)

type Principal struct {
	ID     string
	Groups []string
	Roles  []string
	// Product is the product whose service account the caller is (see
	// ServiceClients). Empty for a person, whatever client their token was
	// issued to.
	Product Product
	// Client is the Keycloak client the token was issued to (azp). No
	// decision reads it; it only labels the role mode's disagreement count.
	Client string
	// Route is the method and pattern of the route the request matched
	// ("DELETE /v1/events/:id"), never the path it asked for; empty outside
	// a request. No decision reads it; it only labels the role mode's
	// disagreement count.
	Route string
	// ServiceAccount is true for a client's service account token, never a
	// person. A service account is never Privileged through a role of the
	// contract (roles.go), whatever roles it holds.
	ServiceAccount bool
}

type Resource struct {
	Type         Type
	OwnerTeam    string
	OwnerID      string
	DoorStaffIDs []string
	// CompetitionStaffIDs are the staff of the one Competition a decision of
	// TypeCompetition is on (docs/competitions.md "Staff"); empty for a
	// decision on the Event, or on another Competition of it.
	CompetitionStaffIDs []string
	// TeamDoorScan is the Owner team's Team door scan.
	TeamDoorScan bool
	// CoOwnerTeams and CoOrganizerIDs are the Event's Co-organizer teams
	// and the Co-organizer people whose rights have not ended
	// (docs/co-organizers.md; event.AuthzResource fills them, leaving out
	// the ended). TeamDoorScanTeams are the organizer teams whose Team
	// door scan is on, the Owner team's read with TeamDoorScan too.
	CoOwnerTeams      []CoTeam
	CoOrganizerIDs    []string
	TeamDoorScanTeams []string
	// MediaUploader is the upload rule of a Media purpose, for Upload on
	// TypeMedia. Empty is MediaUploaderAuthenticated.
	MediaUploader MediaUploader
	// MediaOwner is the product that owns the Media purpose (its
	// OwningProduct), for Upload on TypeMedia: the one product whose service
	// account may upload a MediaUploaderServiceOnly purpose.
	MediaOwner Product
	// CoOrganizerSeat says, for Upload on TypeMedia, that the caller holds
	// a seat on a current Event as one of its Co-organizers
	// (docs/co-organizers.md): an Event's editor's upload rules
	// (MediaUploaderEventEditor, MediaUploaderCertificateTemplateEditor)
	// name no Event and let such a person in. The media service reads it
	// with the request's context.
	CoOrganizerSeat bool
	// NewsAuthor says, for Upload on TypeMedia, that the caller writes
	// News now (MediaUploaderNewsAuthor): NEWS_WORKFLOW is on and they
	// lead a Team, belong to one that lets its members write, or hold
	// news:manage (docs/news-workflow.md). It is read from Keycloak, so the
	// media service asks the News service with the request's context.
	NewsAuthor bool
	// ProblemReporterID is the active person confirmed for this request
	// by PrincipalFor. Leave it zero when the directory cannot confirm them.
	ProblemReporterID uuid.UUID
	// CMSEditor says, for Upload on TypeMedia, that the caller holds
	// cms:access on some configured Site client (MediaUploaderCMSEditor;
	// docs/authz-roles.md "Editable sites"). It is read from Keycloak by the
	// media service, with the request's context.
	CMSEditor bool
}

type Policy struct {
	// PrivilegedRoots are the Group paths whose members, and their
	// subgroups' members, are Privileged (AUTHZ_PRIVILEGED_ROOTS). The match
	// is anchored at these paths: a Group named ADMIN, YK or DK elsewhere in
	// the tree is not Privileged. RoleMode says whether a decision still
	// reads them.
	PrivilegedRoots []string
	// PrivilegedReaderRoots are the Privileged roots whose members only
	// read (AUTHZ_PRIVILEGED_READER_ROOTS): each one of
	// PrivilegedRoots. Their members stay Privileged for everything that
	// names a Privileged Group (Protected group, role mail, reserved
	// names), but the Privileged shortcut allows them only reads (Read,
	// List, ReadFull). DK by default.
	PrivilegedReaderRoots []string
	// RoleMode is where Privileged decisions come from: the Groups, the
	// roles that stand for them (roles.go), or either. Empty is groups.
	RoleMode        RoleMode
	LeaderSubgroups []string
	// TeamDelegation is whether Leaders manage their Teams through core
	// (TEAM_DELEGATION, team_delegation.go). Off, only Privileged manages
	// Groups, as before.
	TeamDelegation bool
	// LeaderTeamCodes is whether a Leader who manages a Sub-team strictly
	// may change its code (TEAM_DELEGATION_LEADER_CODES,
	// team_delegation.go). Off (the default), only Privileged does.
	LeaderTeamCodes bool
	// AppAssignments is whether the app assignment routes are on
	// (APP_ASSIGNMENTS, app_assignments.go). Off, TypeAppAssignment allows
	// nothing.
	AppAssignments bool
	// ClubMembership is whether the club membership routes are on
	// (CLUB_MEMBERSHIP, docs/club-membership.md). Off, TypeMembership allows
	// nothing.
	ClubMembership bool
	// EventMessages is true only while the message routes and worker are on.
	EventMessages bool
	// ProblemReportImages is whether problem reports take private screenshots
	// (PROBLEM_REPORT_IMAGES, on only with PROBLEM_REPORTS;
	// docs/problem-reports.md). Off, nobody uploads one
	// (MediaUploaderProblemReporter) and the purpose reads as unknown.
	ProblemReportImages bool
	// TeamWorkspace is whether a team workspace is open (TEAM_WORKSPACE
	// pilot or on, docs/team-workspace.md). Off, nobody uploads for it
	// (MediaUploaderTeamWorkspace).
	TeamWorkspace bool
	// CompetitionSubmissions is whether Entrants hand in links and files for
	// a Stage (COMPETITION_SUBMISSIONS, docs/competition-submissions.md).
	// Off, nobody uploads for it (MediaUploaderCompetitionSubmitter).
	CompetitionSubmissions bool
	// CompetitionMetric is whether files of predictions are scored
	// (COMPETITION_METRIC, docs/competition-predictions.md). Off, nobody
	// uploads for it (MediaUploaderCompetitionMetric).
	CompetitionMetric bool
	EventPermissions  map[string]map[Action][]Level
}

// DefaultLeaderSubgroups are the names of a Team's Leader groups (S3):
// LIDERLER and KOORDINATORLER.
func DefaultLeaderSubgroups() []string { return []string{"LIDERLER", "KOORDINATORLER"} }

func DefaultPolicy() Policy {
	return Policy{
		PrivilegedRoots:       DefaultPrivilegedRoots(),
		PrivilegedReaderRoots: DefaultPrivilegedReaderRoots(),
		LeaderSubgroups:       DefaultLeaderSubgroups(),
		EventPermissions: map[string]map[Action][]Level{
			"_default": {
				Create: {LevelLeader},
				Update: {LevelLeader},
				Delete: {LevelLeader},
			},
			"GECEKODU": {
				Create: {LevelLeader, LevelMember},
				Update: {LevelLeader, LevelMember},
				Delete: {LevelLeader},
			},
		},
	}
}

// RequiredLevels are the levels in the Owner team that action on its Event
// takes: the Owner team's row of EventPermissions, or the _default row when
// it has none or the row does not name the action.
func (p Policy) RequiredLevels(ownerTeam string, action Action) []Level {
	table, ok := p.EventPermissions[ownerTeam]
	if !ok {
		table = p.EventPermissions["_default"]
	}
	levels, ok := table[action]
	if !ok {
		return p.EventPermissions["_default"][action]
	}
	return levels
}

// MembersUpdate reports whether a member of ownerTeam who is no Leader may
// edit its Events (Update takes LevelMember: GECEKODU). A Co-organizer
// team's management defaults to it (docs/co-organizers.md).
func (p Policy) MembersUpdate(ownerTeam string) bool {
	return slices.Contains(p.RequiredLevels(ownerTeam, Update), LevelMember)
}

// MediaUploader is who may upload Media of a Media purpose. The Media purpose
// catalogue names one for every purpose; every rule needs a signed-in caller.
type MediaUploader string

const (
	// MediaUploaderAuthenticated is any signed-in person.
	MediaUploaderAuthenticated MediaUploader = "authenticated"
	// MediaUploaderEventEditor is a person who may create an Event for at
	// least one Owner team: the Event create decision, _default fallback
	// included. Which Event the Media ends up on is checked when it is linked.
	MediaUploaderEventEditor MediaUploader = "event_editor"
	// MediaUploaderCertificateTemplateEditor is a person who may create a
	// certificate template, or edit an Event (its Event template), for at
	// least one Owner team.
	MediaUploaderCertificateTemplateEditor MediaUploader = "certificate_template_editor"
	// MediaUploaderCertificateFontEditor is a person who may create a
	// certificate template for at least one Owner team, or a club-wide one
	// (Privileged): who may upload a team's or the club's certificate font
	// (docs/certificate-fonts.md). An Event's editor who may not create a
	// template is not one: they use their team's fonts, they do not upload
	// them.
	MediaUploaderCertificateFontEditor MediaUploader = "certificate_font_editor"
	// MediaUploaderServiceOnly is no person: only the owning product's service
	// account, with the media:attach role, may start such an upload (Skyforms
	// for a guest Answer file). Core's own purposes (a video's frame) are
	// uploaded by no caller: core stores them itself.
	MediaUploaderServiceOnly MediaUploader = "service_only"
	// MediaUploaderTeamWorkspace is any signed-in person, no service
	// account, while a team workspace is open (Policy.TeamWorkspace): a
	// team task's submission file (docs/team-workspace.md "Tasks"). Which
	// assignment it belongs to, and that the uploader is its person, is
	// checked when the submission links it.
	MediaUploaderTeamWorkspace MediaUploader = "team_workspace"
	// MediaUploaderCompetitionSubmitter is any signed-in person, no service
	// account, while Entrants hand in files (Policy.CompetitionSubmissions):
	// a file of a Competition submission. Whose submission it belongs to, and
	// that the uploader may hand it in there, is checked when the submission
	// links it.
	MediaUploaderCompetitionSubmitter MediaUploader = "competition_submitter"
	// MediaUploaderCompetitionMetric is any signed-in person, no service
	// account, while files of predictions are scored (Policy.CompetitionMetric):
	// such a file, or the answer key. Whether the uploader may send the one or
	// set the other is checked when core links it.
	MediaUploaderCompetitionMetric MediaUploader = "competition_metric"
	// MediaUploaderProblemReporter is the person submitting a problem report.
	MediaUploaderProblemReporter MediaUploader = "problem_reporter"
	// MediaUploaderNewsAuthor is a person (no service account) who writes
	// News now (Resource.NewsAuthor): a News image or file
	// (docs/news-workflow.md "Media"). Off while NEWS_WORKFLOW is off.
	// Which News the Media ends up on, and that the uploader may put it
	// there, is checked when a version names it.
	MediaUploaderNewsAuthor MediaUploader = "news_author"
	// MediaUploaderCMSEditor is a person (no service account) who edits
	// some site in the CMS (Resource.CMSEditor): a CMS image. Which page
	// the Media ends up on is the CMS's to decide.
	MediaUploaderCMSEditor MediaUploader = "cms_editor"
)

// Known reports whether u is a rule the authorizer decides.
func (u MediaUploader) Known() bool {
	_, ok := mediaUploaders[u]
	return ok
}
