package mail

import (
	"context"
	"maps"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// The Notification types (and e-mail template keys) of a team workspace
// beside its assignments and reviews (docs/team-workspace.md "Work
// notifications"). The two of a task go through TeamTask, one request a
// person; the others through TeamWork, one request for everybody.
const (
	TeamTaskDueSoonType      = "team.task.due_soon"
	TeamTaskChangedType      = "team.task.changed"
	TeamMeetingReminderType  = "team.meeting.reminder"
	TeamMeetingChangedType   = "team.meeting.changed"
	TeamMinutesPublishedType = "team.meeting.minutes_published"
	TeamPollOpenedType       = "team.poll.opened"
	TeamPollClosingType      = "team.poll.closing"
	TeamNoticePostedType     = "team.notice.posted"
	TeamWeeklyDigestType     = "team.leader.weekly_digest"
	TeamStatusReminderType   = "team.status.reminder"
)

const kindTeamWork = "team_work"

// MaxNotificationRecipients is SkyNotify's bound on one request.
const MaxNotificationRecipients = 1000

// TeamWork is one notice of a Team's work to several people. No person's
// name and none of the text a Leader wrote goes in it.
type TeamWork struct {
	People []TeamWorkRecipient
	TeamID string
	// TeamName goes with TeamID in every type's variables.
	TeamName string
	// Variables are the type's other variables, every one of them: SkyNotify
	// drops the inbox item of a request that leaves one out.
	Variables map[string]any
	Source    NotificationSource
	// ExpiresAt is when what it is about is over; nil, never.
	ExpiresAt *time.Time
}

// TeamWorkRecipient is one person, by Keycloak subject, with what their
// preference allows; no channel, the inbox item alone is written.
type TeamWorkRecipient struct {
	Person   uuid.UUID
	Channels []string
}

// TeamWork tells n's people under key, the same on every try. The types are
// optional, so the allowed channels always go.
func (s *SkyNotify) TeamWork(ctx context.Context, typ, key string, n TeamWork) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.noBaseURL() || s.URLMissing || s.HTTP == nil || s.Tokens == nil {
		return ErrTemplateUnconfigured
	}
	if len(n.People) == 0 || len(n.People) > MaxNotificationRecipients || n.TeamID == "" || n.TeamName == "" ||
		n.Source.Kind == "" || n.Source.Ref == "" || typ == "" || key == "" {
		return &SendError{Status: http.StatusBadRequest}
	}
	recipients := make([]NotificationRecipient, len(n.People))
	for i, p := range n.People {
		channels := append([]string{}, p.Channels...)
		recipients[i] = NotificationRecipient{Sub: p.Person, AllowedChannels: &channels}
	}
	variables := map[string]any{"TeamName": n.TeamName, "TeamId": n.TeamID}
	maps.Copy(variables, n.Variables)
	return s.notify(ctx, kindTeamWork, key, Notification{
		Type: typ, Recipients: recipients, Variables: variables, Source: &n.Source, ExpiresAt: n.ExpiresAt,
	})
}
