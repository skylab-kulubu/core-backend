package workspace

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/mail"
)

const (
	// NoticeJobInterval is how often the notices due at a time are queued: a
	// meeting, a due or a close written less than this before its notice's
	// time may miss it.
	NoticeJobInterval = time.Minute
	// digestHour is when, on a Monday in Istanbul, the ended week's digest
	// goes; statusFrom and statusUntil are the hours a day's status reminders
	// go between.
	digestHour  = 9
	statusFrom  = 10
	statusUntil = 18
	// StatusReminderDays is how old a Team's last status update is when its
	// Leaders are reminded, and the least time between two reminders.
	StatusReminderDays = 14
	// noticeOverdueAfter is how late a notice may be before it is counted
	// overdue.
	noticeOverdueAfter = 15 * time.Minute
)

// NoticeJob queues the notices of a Team's work that are due at a time. Each
// is one row of team_work_notices, whichever of the running cores writes it,
// so a job run twice, or stopped halfway, tells nobody twice.
type NoticeJob struct {
	svc *Service

	mu sync.Mutex
	// digest is the Monday whose digests are queued, status the day whose
	// reminders are: until then the club's Teams are read.
	digest, status time.Time
	lastSuccess    time.Time
	failed         bool
	overdue        int
}

// NewNoticeJob queues svc's notices.
func NewNoticeJob(svc *Service) *NoticeJob { return &NoticeJob{svc: svc} }

// Maintain runs the job at once and every interval until ctx ends; the
// channel closes when it has stopped.
func (j *NoticeJob) Maintain(ctx context.Context, interval time.Duration) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			if err := j.Run(ctx); err != nil && ctx.Err() == nil {
				j.svc.logf("team work notices: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}

// Run queues what is due within the horizon. One stream that fails leaves the
// others to run, and is tried again at the next run.
func (j *NoticeJob) Run(ctx context.Context) error {
	s, now := j.svc, j.svc.now().UTC()
	on := s.store.notify()
	if !s.config.Enabled() || !on.scheduled() {
		return nil
	}
	var errs []error
	queue := func(name string, on bool, run func(context.Context, time.Time) (int, error)) {
		if !on || ctx.Err() != nil {
			return
		}
		n, err := run(ctx, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		} else if n > 0 {
			s.logf("team work notices: %d %s queued", n, name)
		}
	}
	queue("meeting reminders", on.Meetings, s.store.QueueMeetingReminders)
	queue("due notices", on.Dues, s.store.QueueDueSoon)
	queue("poll closings", on.Polls, s.store.QueuePollsClosing)
	queue("weekly digests", on.Digest, j.queueDigests)
	queue("status reminders", on.Status, j.queueStatus)
	overdue, err := s.store.OverdueWorkNotices(ctx)
	if err != nil {
		errs = append(errs, err)
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err == nil {
		j.overdue = overdue
	}
	if j.failed = len(errs) > 0; !j.failed {
		j.lastSuccess = now
	}
	return errors.Join(errs...)
}

// queueDigests queues, on a Monday from digestHour on, the digest of the week
// that ended, once a week.
func (j *NoticeJob) queueDigests(ctx context.Context, now time.Time) (int, error) {
	today := dayOf(now)
	if isoWeekday(today) != 1 || now.In(Istanbul).Hour() < digestHour || j.digest.Equal(today) {
		return 0, nil
	}
	teams, err := j.teams(ctx)
	if err != nil {
		return 0, err
	}
	n, err := j.svc.store.QueueDigests(ctx, teams, today.AddDate(0, 0, -7), now)
	if err == nil {
		j.digest = today
	}
	return n, err
}

// queueStatus queues a day's status reminders, once a day in its hours.
func (j *NoticeJob) queueStatus(ctx context.Context, now time.Time) (int, error) {
	today, hour := dayOf(now), now.In(Istanbul).Hour()
	if hour < statusFrom || hour >= statusUntil || j.status.Equal(today) {
		return 0, nil
	}
	teams, err := j.teams(ctx)
	if err != nil {
		return 0, err
	}
	n, err := j.svc.store.QueueStatusReminders(ctx, teams, today, now)
	if err == nil {
		j.status = today
	}
	return n, err
}

// teams are the club's top Teams whose workspace is open.
func (j *NoticeJob) teams(ctx context.Context) ([]uuid.UUID, error) {
	club, err := j.svc.dir.WorkspaceClub(ctx)
	if err != nil {
		return nil, unavailable(err)
	}
	var out []uuid.UUID
	for _, team := range club.Teams {
		if j.svc.config.Opens(team.Code) {
			out = append(out, uuid.MustParse(team.ID))
		}
	}
	return out, nil
}

// Prometheus is /v1/metrics' part of the notices: which types are on, and
// the job's last run and what is overdue while it runs. Nothing names a
// person or a Team.
func (j *NoticeJob) Prometheus() string {
	if j == nil {
		return ""
	}
	on := j.svc.store.notify()
	var out strings.Builder
	flag := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	out.WriteString("# TYPE skylab_team_work_notices_on gauge\n")
	for _, t := range []struct {
		typ string
		on  bool
	}{
		{mail.TeamMeetingReminderType, on.Meetings}, {mail.TeamMeetingChangedType, on.Meetings}, {mail.TeamMinutesPublishedType, on.Minutes}, {mail.TeamTaskDueSoonType, on.Dues},
		{mail.TeamTaskChangedType, on.Dues}, {mail.TeamPollOpenedType, on.Polls}, {mail.TeamPollClosingType, on.Polls},
		{mail.TeamNoticePostedType, on.Notices}, {mail.TeamWeeklyDigestType, on.Digest}, {mail.TeamStatusReminderType, on.Status},
	} {
		fmt.Fprintf(&out, "skylab_team_work_notices_on{type=%q} %d\n", t.typ, flag(t.on))
	}
	if !on.scheduled() {
		return out.String()
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	var last int64
	if !j.lastSuccess.IsZero() {
		last = j.lastSuccess.Unix()
	}
	for _, g := range []struct {
		name  string
		value int64
	}{
		{"skylab_team_work_notices_last_success_timestamp_seconds", last},
		{"skylab_team_work_notices_last_run_failed", int64(flag(j.failed))},
		{"skylab_team_work_notices_overdue", int64(j.overdue)},
	} {
		fmt.Fprintf(&out, "# TYPE %s gauge\n%s %d\n", g.name, g.name, g.value)
	}
	return out.String()
}
