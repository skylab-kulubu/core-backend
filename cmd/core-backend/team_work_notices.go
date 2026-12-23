package main

import (
	"strings"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// teamWorkSwitches are the settings of the team workspace's notices beside
// its assignments and reviews (docs/team-workspace.md "Work notifications"),
// one a stream: each needs its types in SkyNotify and the page they link to.
var teamWorkSwitches = []struct {
	name   string
	stream func(*workspace.NoticeStreams) *bool
}{
	{"TEAM_MEETING_NOTIFICATION", func(n *workspace.NoticeStreams) *bool { return &n.Meetings }},
	{"TEAM_MINUTES_NOTIFICATION", func(n *workspace.NoticeStreams) *bool { return &n.Minutes }},
	{"TEAM_TASK_DUE_NOTIFICATION", func(n *workspace.NoticeStreams) *bool { return &n.Dues }},
	{"TEAM_POLL_NOTIFICATION", func(n *workspace.NoticeStreams) *bool { return &n.Polls }},
	{"TEAM_NOTICE_NOTIFICATION", func(n *workspace.NoticeStreams) *bool { return &n.Notices }},
	{"TEAM_DIGEST_NOTIFICATION", func(n *workspace.NoticeStreams) *bool { return &n.Digest }},
	{"TEAM_STATUS_NOTIFICATION", func(n *workspace.NoticeStreams) *bool { return &n.Status }},
}

// teamWorkNotificationsOn reads teamWorkSwitches: each on or off, off when
// unset; any other value stops startup.
func teamWorkNotificationsOn(getenv func(string) string) (workspace.NoticeStreams, error) {
	var on workspace.NoticeStreams
	for _, s := range teamWorkSwitches {
		value, err := onOff(getenv, s.name)
		if err != nil {
			return workspace.NoticeStreams{}, err
		}
		*s.stream(&on) = value
	}
	return on, nil
}

// prepareTeamWorkNotices registers the senders of the streams that are on,
// lets the workspace queue them and answers the job that queues those due at
// a time; nil when there is none to run. A stream that is off, or every one
// with the team workspace off, queues nothing and what still waits is settled
// unsent (PostgresStore.Untold).
func prepareTeamWorkNotices(on workspace.NoticeStreams, config workspace.Config, store *workspace.PostgresStore, svc *workspace.Service, channels workspace.TaskChannels,
	sky workspace.WorkMail, deliverers map[mailoutbox.Kind]mailoutbox.Deliverer, logf func(string, ...any)) *workspace.NoticeJob {
	store.NotifyWork(workspace.NoticeStreams{})
	for _, kind := range mailoutbox.TeamWorkKinds {
		deliverers[kind] = store.Untold(time.Now)
	}
	var names []string
	for _, s := range teamWorkSwitches {
		if *s.stream(&on) {
			names = append(names, s.name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	if !config.Enabled() {
		logf("team work notices: OFF, %s is off", workspace.ModeEnv)
		return nil
	}
	if on.Notices && !config.Notices {
		logf("team work notices: TEAM_NOTICE_NOTIFICATION tells nobody while %s is off", workspace.NoticesEnv)
	}
	notices, err := workspace.NewWorkNotices(svc, sky, channels)
	if err != nil {
		logf("team work notices: OFF, %v", err)
		return nil
	}
	for kind, d := range notices.Deliverers(on) {
		deliverers[kind] = d
	}
	store.NotifyWork(on)
	logf("team work notices: on (%s)", strings.Join(names, ", "))
	return workspace.NewNoticeJob(svc)
}
