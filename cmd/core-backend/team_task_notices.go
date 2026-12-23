package main

import (
	"context"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// teamTaskNotificationOn reads TEAM_TASK_NOTIFICATION
// (docs/team-workspace.md, "Task notifications"): on, a task assigned and a
// submission reviewed tell their person; unset or off, neither does. It
// needs SkyNotify's types (team.task.assigned, team.task.returned,
// team.task.reviewed) seeded first.
func teamTaskNotificationOn(getenv func(string) string) (bool, error) {
	return onOff(getenv, "TEAM_TASK_NOTIFICATION")
}

// noTaskNotices settles the rows left from when the notices were on, so none
// waits for good.
type noTaskNotices struct{}

func (noTaskNotices) DeliverMail(context.Context, uuid.UUID, string) error {
	return mailoutbox.ErrNothingToSend
}

// prepareTeamTaskNotices registers the senders of the task notices and lets
// new assignments and reviews queue them. Off, or with the team workspace
// off, nothing is queued and what still waits is settled unsent.
func prepareTeamTaskNotices(on bool, config workspace.Config, store *workspace.PostgresStore, svc *workspace.Service, channels workspace.TaskChannels, sky *mail.SkyNotify,
	deliverers map[mailoutbox.Kind]mailoutbox.Deliverer, logf func(string, ...any)) {
	store.NotifyTasks(false)
	deliverers[mailoutbox.KindTaskAssigned], deliverers[mailoutbox.KindTaskReviewed] = noTaskNotices{}, noTaskNotices{}
	if !on {
		return
	}
	if !config.Enabled() {
		logf("team task notices: OFF, %s is off", workspace.ModeEnv)
		return
	}
	notices, err := workspace.NewTaskNotices(svc, sky, channels)
	if err != nil {
		logf("team task notices: OFF, %v", err)
		return
	}
	deliverers[mailoutbox.KindTaskAssigned], deliverers[mailoutbox.KindTaskReviewed] = notices.Assigned(), notices.Reviewed()
	store.NotifyTasks(true)
	logf("team task notices: on (%s, %s, %s)", mail.TeamTaskAssignedType, mail.TeamTaskReturnedType, mail.TeamTaskReviewedType)
}
