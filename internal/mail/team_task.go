package mail

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// The Notification types (and e-mail template keys) of a team workspace's
// tasks (docs/team-workspace.md "Task notifications"): a task assigned, a
// submission returned, a submission accepted.
const (
	TeamTaskAssignedType = "team.task.assigned"
	TeamTaskReturnedType = "team.task.returned"
	TeamTaskReviewedType = "team.task.reviewed"
)

const kindTeamTask = "team_task"

// TeamTask holds just the fields a task's types need: no score, no comment
// and no reviewer.
type TeamTask struct {
	Person uuid.UUID
	// Channels are what the person's preference allows; empty, the inbox
	// item alone is written.
	Channels  []string
	TeamID    string
	TeamName  string
	TaskID    uuid.UUID
	TaskTitle string
	// DueAt is the person's own due as text, empty without one.
	DueAt string
	// ExpiresAt is when the notice is over; nil, never.
	ExpiresAt *time.Time
}

// TeamTask tells one person of a task under key, the same on every try. The
// types are optional, so the allowed channels always go; the template builds
// the panel link from the two ids.
func (s *SkyNotify) TeamTask(ctx context.Context, typ, key string, t TeamTask) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.noBaseURL() || s.URLMissing || s.HTTP == nil || s.Tokens == nil {
		return ErrTemplateUnconfigured
	}
	if t.Person == uuid.Nil || t.TaskID == uuid.Nil || t.TeamID == "" || t.TeamName == "" || t.TaskTitle == "" || typ == "" || key == "" {
		return &SendError{Status: http.StatusBadRequest}
	}
	channels := append([]string{}, t.Channels...)
	return s.notify(ctx, kindTeamTask, key, Notification{
		Type:       typ,
		Recipients: []NotificationRecipient{{Sub: t.Person, AllowedChannels: &channels}},
		Variables: map[string]any{
			"TeamName": t.TeamName, "TeamId": t.TeamID, "TaskTitle": t.TaskTitle, "TeamTaskId": t.TaskID.String(), "DueAt": t.DueAt,
		},
		Source:    &NotificationSource{Kind: "team_task", Ref: t.TaskID.String()},
		ExpiresAt: t.ExpiresAt,
	})
}
