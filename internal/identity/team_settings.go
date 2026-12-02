package identity

import (
	"context"
	"maps"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// TeamSettings are a Team's own settings, kept as its Group's attributes
// (docs/team-delegation.md "Team settings").
type TeamSettings struct {
	// CompetitionManagers is who manages the Team's Events' Competitions
	// ("Yarışmaları kim yönetir", authz.TeamAttrCompetitionManage; Yusuf,
	// 2026-10-12 and 2026-10-31): CompetitionManagersLeaders, the default,
	// or CompetitionManagersMembers.
	CompetitionManagers string `json:"competitionManagers"`
	// MeetingLateMinutes is how many minutes after a team meeting's start
	// a check-in counts as Late (TeamAttrMeetingLateMinutes,
	// docs/team-workspace.md): 0 to 240, 10 by default. It and
	// AbsenceNoticeExcused are a workspace's: nil (left out) for a Team
	// whose team workspace is not open (Options.TeamWorkspace) and for a
	// Sub-team, which has none of its own.
	MeetingLateMinutes *int `json:"meetingLateMinutes,omitempty"`
	// AbsenceNoticeExcused is whether an absence notice counts as Excused
	// at a team meeting's close (TeamAttrAbsenceNoticeExcused): on by
	// default; off, the Leader decides each one.
	AbsenceNoticeExcused *bool `json:"absenceNoticeExcused,omitempty"`
}

// The team workspace's Team settings (docs/team-workspace.md "Team
// settings"; ADR 0096 karar 4 and 11), as the Team Group's attributes.
const (
	TeamAttrMeetingLateMinutes   = "team_meeting_late_minutes"
	TeamAttrAbsenceNoticeExcused = "team_absence_notice_excused"
	// DefaultMeetingLateMinutes and MaxMeetingLateMinutes bound the late
	// setting.
	DefaultMeetingLateMinutes = 10
	MaxMeetingLateMinutes     = 240
)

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

// The values of TeamSettings.CompetitionManagers.
const (
	CompetitionManagersLeaders = "leaders"
	CompetitionManagersMembers = "members"
)

// TeamSettingsChange is what a settings write changes: a nil field keeps
// the stored value. The retired members_manage_competitors (Yusuf,
// 2026-11-23: only who may edit the Event or manage its Competitions writes
// someone else's competitor) is neither read nor written.
type TeamSettingsChange struct {
	CompetitionManagers  *string
	MeetingLateMinutes   *int
	AbsenceNoticeExcused *bool
}

// TeamSettingsOf are the settings g's attributes hold; workspace adds the
// team workspace's (a top Team whose workspace is open).
func TeamSettingsOf(g Group, workspace bool) TeamSettings {
	managers := CompetitionManagersLeaders
	if authz.CompetitionManageValue(g.Attributes[authz.TeamAttrCompetitionManage]) {
		managers = CompetitionManagersMembers
	}
	out := TeamSettings{CompetitionManagers: managers}
	if workspace {
		late, excused := MeetingLateMinutesOf(g.Attributes), AbsenceNoticeExcusedOf(g.Attributes)
		out.MeetingLateMinutes, out.AbsenceNoticeExcused = &late, &excused
	}
	return out
}

// sets reports whether the change sets anything.
func (c TeamSettingsChange) sets() bool {
	return c.CompetitionManagers != nil || c.MeetingLateMinutes != nil || c.AbsenceNoticeExcused != nil
}

// valid reports whether the change sets something, and only known values.
func (c TeamSettingsChange) valid() bool {
	if !c.sets() {
		return false
	}
	if c.MeetingLateMinutes != nil && (*c.MeetingLateMinutes < 0 || *c.MeetingLateMinutes > MaxMeetingLateMinutes) {
		return false
	}
	return c.CompetitionManagers == nil ||
		*c.CompetitionManagers == CompetitionManagersLeaders || *c.CompetitionManagers == CompetitionManagersMembers
}

// writeTo sets the changed settings in attrs; the other attributes stay.
func (c TeamSettingsChange) writeTo(attrs map[string]string) {
	if c.CompetitionManagers != nil {
		attrs[authz.TeamAttrCompetitionManage] = strconv.FormatBool(*c.CompetitionManagers == CompetitionManagersMembers)
	}
	if c.MeetingLateMinutes != nil {
		attrs[TeamAttrMeetingLateMinutes] = strconv.Itoa(*c.MeetingLateMinutes)
	}
	if c.AbsenceNoticeExcused != nil {
		attrs[TeamAttrAbsenceNoticeExcused] = strconv.FormatBool(*c.AbsenceNoticeExcused)
	}
}

// SetTeamSettings writes a Team's settings: Privileged on any Team, a
// Leader (team delegation on) on a Team they manage (authz.Policy.Manages:
// their own and those below it), never on a protected Group; the change is
// a group.attributes row of the Team audit record, a refusal a denied row.
// The competition setting widens what the members may do, and still is the
// manager's (ADR-0065's exception for it, Yusuf 2026-10-31). Only a Team
// takes settings (not a Leader group, an area or a root), and a change
// sets something known: 400 (ErrInvalid) otherwise. The team workspace's
// two settings are a top Team's whose workspace is open (TeamWorkspace):
// elsewhere (the switch off, a Team outside the pilot, a Sub-team) they
// are ignored and left out of the answer, and a change of nothing else is
// 400 too.
// The kept Owner team tree is forgotten, so the decisions follow at once in
// this process and, told through Postgres, at the next decision in the
// others (within a minute if they did not hear it).
func (s *service) SetTeamSettings(ctx context.Context, p authz.Principal, groupRef string, change TeamSettingsChange) (TeamSettings, error) {
	if !change.valid() {
		return TeamSettings{}, ErrInvalid
	}
	apply := func(ctx context.Context, g Group) (TeamSettings, error) {
		if !s.isTeam(g.Path) {
			return TeamSettings{}, ErrInvalid
		}
		workspace := s.workspaceTeam(g)
		change := change
		if !workspace {
			change.MeetingLateMinutes, change.AbsenceNoticeExcused = nil, nil
			if !change.sets() {
				return TeamSettings{}, ErrInvalid
			}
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
		updated, err := s.dir.UpdateGroup(ctx, g)
		if err != nil {
			return TeamSettings{}, err
		}
		return TeamSettingsOf(updated, workspace), nil
	}
	if err := s.allow(p, authz.TypeGroup, authz.Update); err == nil {
		// As a Privileged attribute write (UpdateGroup): no lock.
		g, err := s.dir.GetGroup(ctx, groupRef)
		if err != nil {
			return TeamSettings{}, err
		}
		return apply(ctx, g)
	}
	var out TeamSettings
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
