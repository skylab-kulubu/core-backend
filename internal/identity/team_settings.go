package identity

import (
	"context"
	"maps"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/teamcode"
)

// TeamSettings are a Team's own settings, kept as its Group's attributes
// (docs/team-delegation.md "Team settings").
type TeamSettings struct {
	// CompetitionManagers is who manages the Team's Events' Competitions
	// ("Yarışmaları kim yönetir", authz.TeamAttrCompetitionManage):
	// CompetitionManagersLeaders, the default,
	// or CompetitionManagersMembers.
	CompetitionManagers string `json:"competitionManagers"`
	// ProblemReportAccess is leaders by default. Only an app's owner Team
	// has this setting, and only while PROBLEM_REPORTS is on. Omitted
	// unless this request sets it.
	ProblemReportAccess *string `json:"problemReportAccess,omitempty" enums:"leaders,members"`
	// NewsMemberAuthoring is who writes the Team's News ("Haber
	// yazabilenler", TeamAttrNewsMemberAuthoring; docs/news-workflow.md,
	// ADR 0099 karar 6): NewsAuthoringLeaders, the default, or
	// NewsAuthoringMembers. nil (left out) while NEWS_WORKFLOW is off
	// (Options.NewsWorkflow), as the workspace's settings are.
	NewsMemberAuthoring *string `json:"newsMemberAuthoring,omitempty"`
	// MeetingLateMinutes is how many minutes after a team meeting's start
	// a check-in counts as Late (TeamAttrMeetingLateMinutes,
	// docs/team-workspace.md): 0 to 240, 10 by default. It,
	// AbsenceNoticeExcused and MemberResources are a workspace's: nil (left out) for a Team
	// whose team workspace is not open (Options.TeamWorkspace) and for a
	// Sub-team, which has none of its own.
	MeetingLateMinutes *int `json:"meetingLateMinutes,omitempty"`
	// AbsenceNoticeExcused is whether an absence notice counts as Excused
	// at a team meeting's close (TeamAttrAbsenceNoticeExcused): on by
	// default; off, the Leader decides each one.
	AbsenceNoticeExcused *bool `json:"absenceNoticeExcused,omitempty"`
	// MemberResources is whether the Team's members add to its resource
	// library too (TeamAttrMemberResources): on by default; off, its
	// managers alone.
	MemberResources *bool `json:"memberResources,omitempty"`
}

const (
	TeamAttrProblemReportAccess = "team_problem_report_access"
	ProblemReportLeaders        = "leaders"
	ProblemReportMembers        = "members"
)

// ProblemReportAccessOf widens access only for the exact stored choice.
func ProblemReportAccessOf(attrs map[string]string) string {
	if attrs[TeamAttrProblemReportAccess] == ProblemReportMembers {
		return ProblemReportMembers
	}
	return ProblemReportLeaders
}

// Only the settings route writes this attribute. A generic Group update
// replaces the others, keeping this one from the read inside the lock.
func preserveReportAccess(current, next map[string]string) map[string]string {
	attrs := maps.Clone(next)
	if access, ok := current[TeamAttrProblemReportAccess]; ok {
		attrs[TeamAttrProblemReportAccess] = access
	} else {
		delete(attrs, TeamAttrProblemReportAccess)
	}
	return attrs
}

// The team workspace's Team settings (docs/team-workspace.md "Team
// settings"; ADR 0096 karar 4 and 11), as the Team Group's attributes.
const (
	TeamAttrMeetingLateMinutes   = "team_meeting_late_minutes"
	TeamAttrAbsenceNoticeExcused = "team_absence_notice_excused"
	TeamAttrMemberResources      = "team_member_resources"
	// DefaultMeetingLateMinutes and MaxMeetingLateMinutes bound the late
	// setting.
	DefaultMeetingLateMinutes = 10
	MaxMeetingLateMinutes     = 240
)

// TeamAttrNewsMemberAuthoring is the Team attribute by which the Team's
// manager lets all its members write the Team's News drafts ("Haber
// yazabilenler: Tüm üyeler"; ADR 0099 karar 6, ADR-0065's exception for
// it): NewsAuthoringMembers opens them; anything else, or none, keeps them
// to the Leaders and coordinators. A member's version then goes to a Leader
// first (ticket 09). Each Team has its own: a Team above does not open its
// Sub-teams.
const TeamAttrNewsMemberAuthoring = "team_news_member_authoring"

// The values of TeamSettings.NewsMemberAuthoring, as the attribute keeps
// them.
const (
	NewsAuthoringLeaders = "leaders"
	NewsAuthoringMembers = "members"
)

// NewsMemberAuthoringOf reads the News setting from attrs: members only
// for "members" (case and blanks aside); an unknown or missing value is
// leaders, so a widening setting fails closed.
func NewsMemberAuthoringOf(attrs map[string]string) string {
	if strings.EqualFold(strings.TrimSpace(attrs[TeamAttrNewsMemberAuthoring]), NewsAuthoringMembers) {
		return NewsAuthoringMembers
	}
	return NewsAuthoringLeaders
}

// MeetingLateMinutesOf reads the late setting from attrs: the default when
// unset or not a number in range.
func MeetingLateMinutesOf(attrs map[string]string) int {
	if n, err := strconv.Atoi(strings.TrimSpace(attrs[TeamAttrMeetingLateMinutes])); err == nil && n >= 0 && n <= MaxMeetingLateMinutes {
		return n
	}
	return DefaultMeetingLateMinutes
}

// AbsenceNoticeExcusedOf reads the notice setting from attrs: only "false"
// (case and blanks aside) turns it off.
func AbsenceNoticeExcusedOf(attrs map[string]string) bool {
	return !strings.EqualFold(strings.TrimSpace(attrs[TeamAttrAbsenceNoticeExcused]), "false")
}

// MemberResourcesOf reads the resource setting from attrs: only "false"
// (case and blanks aside) turns it off.
func MemberResourcesOf(attrs map[string]string) bool {
	return !strings.EqualFold(strings.TrimSpace(attrs[TeamAttrMemberResources]), "false")
}

// The values of TeamSettings.CompetitionManagers.
const (
	CompetitionManagersLeaders = "leaders"
	CompetitionManagersMembers = "members"
)

// TeamSettingsChange is what a settings write changes: a nil field keeps
// the stored value. The retired members_manage_competitors (only
// who may edit the Event or manage its Competitions writes
// someone else's competitor) is neither read nor written.
type TeamSettingsChange struct {
	CompetitionManagers  *string
	ProblemReportAccess  *string
	NewsMemberAuthoring  *string
	MeetingLateMinutes   *int
	AbsenceNoticeExcused *bool
	MemberResources      *bool
}

// TeamSettingsOf are the settings g's attributes hold; workspace adds the
// team workspace's (a top Team whose workspace is open), news the News
// setting (NEWS_WORKFLOW on), reports the owner Team's report setting.
func TeamSettingsOf(g Group, workspace, news, reports bool) TeamSettings {
	managers := CompetitionManagersLeaders
	if authz.CompetitionManageValue(g.Attributes[authz.TeamAttrCompetitionManage]) {
		managers = CompetitionManagersMembers
	}
	out := TeamSettings{CompetitionManagers: managers}
	if reports {
		access := ProblemReportAccessOf(g.Attributes)
		out.ProblemReportAccess = &access
	}
	if news {
		authoring := NewsMemberAuthoringOf(g.Attributes)
		out.NewsMemberAuthoring = &authoring
	}
	if workspace {
		late, excused, resources := MeetingLateMinutesOf(g.Attributes), AbsenceNoticeExcusedOf(g.Attributes), MemberResourcesOf(g.Attributes)
		out.MeetingLateMinutes, out.AbsenceNoticeExcused, out.MemberResources = &late, &excused, &resources
	}
	return out
}

// sets reports whether the change sets anything.
func (c TeamSettingsChange) sets() bool {
	return c.ProblemReportAccess != nil || c.CompetitionManagers != nil || c.NewsMemberAuthoring != nil || c.MeetingLateMinutes != nil || c.AbsenceNoticeExcused != nil ||
		c.MemberResources != nil
}

// check refuses a change that sets nothing, or a value that is not known.
func (c TeamSettingsChange) check() error {
	if !c.sets() {
		return settingsEmpty()
	}
	if c.MeetingLateMinutes != nil && (*c.MeetingLateMinutes < 0 || *c.MeetingLateMinutes > MaxMeetingLateMinutes) {
		return settingInvalid("meetingLateMinutes")
	}
	if c.ProblemReportAccess != nil && *c.ProblemReportAccess != ProblemReportLeaders && *c.ProblemReportAccess != ProblemReportMembers {
		return settingInvalid("problemReportAccess")
	}
	if c.NewsMemberAuthoring != nil && *c.NewsMemberAuthoring != NewsAuthoringLeaders && *c.NewsMemberAuthoring != NewsAuthoringMembers {
		return settingInvalid("newsMemberAuthoring")
	}
	if c.CompetitionManagers != nil && *c.CompetitionManagers != CompetitionManagersLeaders && *c.CompetitionManagers != CompetitionManagersMembers {
		return settingInvalid("competitionManagers")
	}
	return nil
}

func settingsEmpty() error { return invalid("team_settings_empty") }

func settingInvalid(field string) error {
	return &InvalidError{Code: "team_setting_invalid", Fields: map[string]any{"field": field}}
}

// writeTo sets the changed settings in attrs; the other attributes stay.
func (c TeamSettingsChange) writeTo(attrs map[string]string) {
	if c.CompetitionManagers != nil {
		attrs[authz.TeamAttrCompetitionManage] = strconv.FormatBool(*c.CompetitionManagers == CompetitionManagersMembers)
	}
	if c.ProblemReportAccess != nil {
		attrs[TeamAttrProblemReportAccess] = *c.ProblemReportAccess
	}
	if c.NewsMemberAuthoring != nil {
		attrs[TeamAttrNewsMemberAuthoring] = *c.NewsMemberAuthoring
	}
	if c.MeetingLateMinutes != nil {
		attrs[TeamAttrMeetingLateMinutes] = strconv.Itoa(*c.MeetingLateMinutes)
	}
	if c.AbsenceNoticeExcused != nil {
		attrs[TeamAttrAbsenceNoticeExcused] = strconv.FormatBool(*c.AbsenceNoticeExcused)
	}
	if c.MemberResources != nil {
		attrs[TeamAttrMemberResources] = strconv.FormatBool(*c.MemberResources)
	}
}

// SetTeamSettings writes a Team's settings: Privileged on any Team, a
// Leader (team delegation on) on a Team they manage (authz.Policy.Manages:
// their own and those below it), never on a protected Group; the change is
// a group.attributes row of the Team audit record, a refusal a denied row.
// The competition setting and the News setting widen what the members may
// do, and still are the manager's (ADR-0065's exceptions for them
// and ADR 0099): the Leader, the Leaders of the Teams above and
// Privileged; on a protected Group Privileged alone. Only a Team
// takes settings (not a Leader group, an area or a root), and a change
// sets something known: 400 (ErrInvalid) otherwise. The team workspace's
// settings are a top Team's whose workspace is open (TeamWorkspace):
// elsewhere (the switch off, a Team outside the pilot, a Sub-team) they
// are ignored and left out of the answer, and a change of nothing else is
// 400 too. The News setting is taken and answered only while
// NEWS_WORKFLOW is on, the same way. A report access choice outside its
// owner Team or when disabled rejects the whole change.
// The kept Owner team tree is forgotten, so the decisions follow at once in
// this process and, told through Postgres, at the next decision in the
// others (within a minute if they did not hear it).
func (s *service) SetTeamSettings(ctx context.Context, p authz.Principal, groupRef string, change TeamSettingsChange) (TeamSettings, error) {
	if err := change.check(); err != nil {
		return TeamSettings{}, err
	}
	apply := func(ctx context.Context, g Group) (TeamSettings, error) {
		if !s.isTeam(g.Path) {
			return TeamSettings{}, notATeam()
		}
		// Only a report access change requires a fresh, unique owner.
		// Unrelated settings never depend on a realm-wide directory read.
		reports := change.ProblemReportAccess != nil
		if reports {
			owner, err := s.problemReportApps.owns(ctx, g)
			if err != nil {
				return TeamSettings{}, err
			}
			if !owner {
				return TeamSettings{}, invalid("problem_report_access_not_owned")
			}
		}
		workspace := s.workspaceTeam(g)
		change := change
		if !workspace {
			change.MeetingLateMinutes, change.AbsenceNoticeExcused, change.MemberResources = nil, nil, nil
		}
		if !s.newsWorkflow {
			change.NewsMemberAuthoring = nil
		}
		if !change.sets() {
			return TeamSettings{}, settingsEmpty()
		}
		defer s.forgetTeamTree()
		// The team workspace reads the settings from the Groups it keeps.
		defer s.delegation.ForgetAll()
		attrs := maps.Clone(g.Attributes)
		if attrs == nil {
			attrs = map[string]string{}
		}
		change.writeTo(attrs)
		g.Attributes = attrs
		// Attributes only: no name is sent, so the one Keycloak has stays.
		// g was read inside the Team code lock, so no other core write of
		// the Group landed since.
		g.Name = ""
		updated, err := s.dir.UpdateGroup(ctx, g)
		if err != nil {
			return TeamSettings{}, err
		}
		return TeamSettingsOf(updated, workspace, s.newsWorkflow, reports), nil
	}
	var out TeamSettings
	if err := s.allow(p, authz.TypeGroup, authz.Update); err == nil {
		// Under the Team code lock, the Group read inside it, as a
		// Leader's write and a Privileged attribute write (UpdateGroup):
		// Keycloak's write sends every attribute, so a write read before
		// another landed would put the old ones back.
		err := s.codes.Locked(ctx, func(ctx context.Context, _ teamcode.Records) error {
			g, err := s.dir.GetGroup(ctx, groupRef)
			if err != nil {
				return err
			}
			out, err = apply(ctx, g)
			return err
		})
		return out, err
	}
	err := s.delegatedWrite(ctx, p, teamaudit.ActionGroupAttributes, groupRef, uuid.Nil, authz.Policy.Manages,
		func(ctx context.Context, m authz.TeamManager, target authz.ManagedGroup, g Group) error {
			d := s.delegation.policy.Manages(m, target)
			if !d.Allowed {
				s.deny(ctx, teamaudit.ActionGroupAttributes, target.Group, uuid.Nil, d, d.Refusal)
				return decisionError(d)
			}
			var err error
			out, err = apply(asLeader(ctx, d), g)
			return err
		})
	return out, err
}

// workspaceTeam reports whether g, a Team, is a top Team
// (/UYELER/<area>/<team>) whose team workspace is open: the one whose
// settings the workspace reads.
func (s *service) workspaceTeam(g Group) bool {
	return s.teamWorkspace != nil && strings.Count(g.Path, "/") == minTopTeamSegments && s.teamWorkspace(g.Name)
}

// isTeam reports whether path is a Team's own Group (authz.TeamOf).
func (s *service) isTeam(path string) bool {
	team, role, ok := authz.TeamOf(path, s.privilegedRoots, authz.DefaultPolicy().LeaderSubgroups)
	return ok && role == "" && team == path
}

// forgetTeamTree forgets the kept tree here and tells the other core
// processes to forget theirs.
func (s *service) forgetTeamTree() {
	if s.teamTree != nil {
		s.teamTree.ForgetAll()
	}
	s.forgetAllElsewhere()
}
