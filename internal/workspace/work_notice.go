package workspace

import (
	"context"
	"errors"
	"math"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
)

// WorkMail sends the notices of a Team's work (mail.SkyNotify).
type WorkMail interface {
	TaskMail
	TeamWork(ctx context.Context, typ, key string, n mail.TeamWork) error
}

// WorkNotices sends the notices of docs/team-workspace.md "Work
// notifications". Everything one says, and whom it goes to, is read when it
// is sent, in the Team wherever it is by then.
type WorkNotices struct {
	*TaskNotices
	work WorkMail
}

// NewWorkNotices sends svc's notices through sender, on the channels channels
// allows.
func NewWorkNotices(svc *Service, sender WorkMail, channels TaskChannels) (*WorkNotices, error) {
	tasks, err := NewTaskNotices(svc, sender, channels)
	if err != nil {
		return nil, err
	}
	return &WorkNotices{TaskNotices: tasks, work: sender}, nil
}

type deliverWork func(ctx context.Context, ref uuid.UUID, key string) error

// DeliverMail is mailoutbox.Deliverer: a record that is gone tells nobody.
func (d deliverWork) DeliverMail(ctx context.Context, ref uuid.UUID, key string) error {
	err := d(ctx, ref, key)
	if errors.Is(err, ErrNotFound) || errors.Is(err, errNotInTeam) {
		return mailoutbox.ErrNothingToSend
	}
	return err
}

// Deliverers are the senders of on's kinds.
func (n *WorkNotices) Deliverers(on NoticeStreams) map[mailoutbox.Kind]mailoutbox.Deliverer {
	out := map[mailoutbox.Kind]mailoutbox.Deliverer{}
	for kind, d := range map[mailoutbox.Kind]struct {
		on   bool
		send deliverWork
	}{
		mailoutbox.KindTeamMeetingReminder:  {on.Meetings, n.meetingReminder},
		mailoutbox.KindTeamMeetingChanged:   {on.Meetings, n.meetingChanged},
		mailoutbox.KindTeamMinutesPublished: {on.Minutes, n.minutesPublished},
		mailoutbox.KindTeamTaskDueSoon:      {on.Dues, n.taskDueSoon},
		mailoutbox.KindTeamTaskChanged:      {on.Dues, n.taskChanged},
		mailoutbox.KindTeamPollOpened:       {on.Polls, n.pollOpened},
		mailoutbox.KindTeamPollClosing:      {on.Polls, n.pollClosing},
		mailoutbox.KindTeamNoticePosted:     {on.Notices, n.noticePosted},
		mailoutbox.KindTeamWeeklyDigest:     {on.Digest, n.weeklyDigest},
		mailoutbox.KindTeamStatusReminder:   {on.Status, n.statusReminder},
	} {
		if d.on {
			out[kind] = n.unlessClosed(d.send)
		}
	}
	return out
}

// unlessClosed is send, but a Team whose workspace is closed here may be open
// in the core that queued the notice (the pilot list grew): it is settled as
// a stream that is off settles it.
func (n *WorkNotices) unlessClosed(send deliverWork) deliverWork {
	return func(ctx context.Context, ref uuid.UUID, key string) error {
		err := send(ctx, ref, key)
		if errors.Is(err, errWorkspaceClosed) {
			return n.svc.store.untold(ctx, ref, n.svc.now())
		}
		return err
	}
}

// place is the notice's Team read afresh: one notice goes to many, so none is
// decided on an answer kept from before the Team moved.
func (n *WorkNotices) place(ctx context.Context, teamID uuid.UUID) (identity.WorkspaceGroup, error) {
	n.svc.dir.ForgetAll()
	return n.topTeam(ctx, teamID, true)
}

// tell sends one request to people, less without. A person whose account is
// being erased is told nothing. ErrUnavailable, and so another try, when the
// Team moved while they were read.
func (n *WorkNotices) tell(ctx context.Context, typ, key string, team identity.WorkspaceGroup, people []uuid.UUID, without func(uuid.UUID) bool,
	source mail.NotificationSource, variables map[string]any, expires *time.Time) error {
	erasing, err := n.svc.store.Erasing(ctx, people)
	if err != nil {
		return err
	}
	seen := map[uuid.UUID]bool{}
	var to []uuid.UUID
	for _, id := range people {
		if !seen[id] && !erasing[id] && !without(id) {
			to = append(to, id)
		}
		seen[id] = true
	}
	if err := n.unmoved(ctx, team); err != nil {
		return err
	}
	if len(to) == 0 {
		return mailoutbox.ErrNothingToSend
	}
	allowed, err := n.channels.TeamWorkChannels(ctx, team.ID, to)
	if err != nil {
		return err
	}
	work := mail.TeamWork{TeamID: team.ID, TeamName: noticeTeamName(team), Variables: variables, Source: source, ExpiresAt: expires}
	for _, id := range to {
		channels, ok := allowed[id]
		if !ok {
			return errors.New("workspace: a person's preference is unknown")
		}
		work.People = append(work.People, mail.TeamWorkRecipient{Person: id, Channels: channels})
	}
	return n.work.TeamWork(ctx, typ, key, work)
}

func nobody(uuid.UUID) bool { return false }

// except is by, who made what the notice is about; nobody when nil.
func except(by *uuid.UUID) func(uuid.UUID) bool {
	return func(id uuid.UUID) bool { return by != nil && *by == id }
}

// scopeIDs are the people of scope: those a meeting expects, or, leaders,
// everybody in it.
func (n *WorkNotices) scopeIDs(ctx context.Context, team identity.WorkspaceGroup, scope []string, leaders bool) ([]uuid.UUID, error) {
	people, err := n.svc.expected(ctx, team, Meeting{Scope: scope, LeadersIncluded: leaders}, true)
	out := make([]uuid.UUID, 0, len(people))
	for _, p := range people {
		out = append(out, p.ID)
	}
	return out, err
}

func meetingSource(id uuid.UUID) mail.NotificationSource {
	return mail.NotificationSource{Kind: "team_meeting", Ref: id.String()}
}

// meetingReminder tells who is expected at a meeting that it starts in an
// hour, except who said they will not come. Nothing goes once it moved, was
// called off or began.
func (n *WorkNotices) meetingReminder(ctx context.Context, ref uuid.UUID, key string) error {
	id, start, err := n.svc.store.workNotice(ctx, ref)
	if err != nil {
		return err
	}
	m, err := n.svc.store.noticeMeeting(ctx, id)
	if err != nil {
		return err
	}
	if m.ArchivedAt != nil || m.Status == StatusCancelled || m.Status == StatusClosed || !m.StartsAt.Equal(start) || !m.StartsAt.After(n.svc.now()) {
		return mailoutbox.ErrNothingToSend
	}
	team, err := n.place(ctx, m.TeamGroupID)
	if err != nil {
		return err
	}
	people, err := n.scopeIDs(ctx, team, m.Scope, m.LeadersIncluded)
	if err != nil {
		return err
	}
	absent, err := n.svc.store.Notices(ctx, m.ID)
	if err != nil {
		return err
	}
	return n.tell(ctx, mail.TeamMeetingReminderType, key, team, people, func(id uuid.UUID) bool { _, said := absent[id]; return said },
		meetingSource(m.ID), map[string]any{
			"MeetingTitle": m.Title, "MeetingId": m.ID.String(), "StartsAt": noticeTime(m.StartsAt), "Venue": m.Location, "Online": m.OnlineURL != "",
		}, &m.EndsAt)
}

// What became of a meeting its people had heard of (mail.TeamMeetingChangedType).
const (
	MeetingCancelled = "cancelled"
	MeetingMoved     = "moved"
	// MeetingRestored: it is on again, after they were told it was off.
	MeetingRestored = "restored"
)

// meetingChanged tells who is expected at a meeting, except who changed it,
// that it is off, on again, or at another time or place, by what they knew
// before. Who said they will not come is told too: their reason may have been
// the time. Nothing goes once it is as they knew it, or over.
func (n *WorkNotices) meetingChanged(ctx context.Context, ref uuid.UUID, key string) error {
	id, was, by, err := n.svc.store.meetingChange(ctx, ref)
	if err != nil {
		return err
	}
	m, err := n.svc.store.noticeMeeting(ctx, id)
	if err != nil {
		return err
	}
	is := knownMeeting{starts: m.StartsAt, ends: m.EndsAt, place: m.Location, off: m.ArchivedAt != nil || m.Status == StatusCancelled}
	change := MeetingMoved
	switch {
	case is.equal(was):
		return mailoutbox.ErrNothingToSend
	case is.off:
		// The time and place called off are the ones they knew.
		change, is = MeetingCancelled, knownMeeting{starts: was.starts, ends: was.starts.Add(m.EndsAt.Sub(m.StartsAt)), place: was.place}
	case was.off:
		change = MeetingRestored
	}
	if m.Status == StatusClosed || !is.ends.After(n.svc.now()) {
		return mailoutbox.ErrNothingToSend
	}
	team, err := n.place(ctx, m.TeamGroupID)
	if err != nil {
		return err
	}
	people, err := n.scopeIDs(ctx, team, m.Scope, m.LeadersIncluded)
	if err != nil {
		return err
	}
	// What did not change has no old value.
	oldStart, oldPlace := noticeTime(was.starts), was.place
	if is.starts.Equal(was.starts) {
		oldStart = ""
	}
	if is.place == was.place {
		oldPlace = ""
	}
	return n.tell(ctx, mail.TeamMeetingChangedType, key, team, people, except(by), meetingSource(m.ID), map[string]any{
		"Change": change, "MeetingTitle": m.Title, "MeetingId": m.ID.String(), "OldStartsAt": oldStart, "StartsAt": noticeTime(is.starts),
		"OldVenue": oldPlace, "Venue": is.place, "Online": m.OnlineURL != "",
	}, &is.ends)
}

// minutesPublished tells who the meeting was for that its minutes are out,
// except who published them.
func (n *WorkNotices) minutesPublished(ctx context.Context, ref uuid.UUID, key string) error {
	m, err := n.svc.store.noticeMeeting(ctx, ref)
	if err != nil {
		return err
	}
	by, err := n.svc.store.minutesPublisher(ctx, ref)
	if err != nil {
		return err
	}
	if m.ArchivedAt != nil || m.Status == StatusCancelled {
		return mailoutbox.ErrNothingToSend
	}
	team, err := n.place(ctx, m.TeamGroupID)
	if err != nil {
		return err
	}
	people, err := n.scopeIDs(ctx, team, m.Scope, m.LeadersIncluded)
	if err != nil {
		return err
	}
	return n.tell(ctx, mail.TeamMinutesPublishedType, key, team, people, except(by), meetingSource(m.ID),
		map[string]any{"MeetingTitle": m.Title, "MeetingId": m.ID.String(), "StartsAt": noticeTime(m.StartsAt)}, nil)
}

func (n *WorkNotices) taskDueSoon(ctx context.Context, ref uuid.UUID, key string) error {
	return n.taskDue(ctx, ref, key, mail.TeamTaskDueSoonType, func(occasion, due time.Time) bool {
		return due.Equal(occasion) && due.After(n.svc.now())
	})
}

// taskChanged tells the person the due they have now, unless it is the one
// they had before.
func (n *WorkNotices) taskChanged(ctx context.Context, ref uuid.UUID, key string) error {
	return n.taskDue(ctx, ref, key, mail.TeamTaskChangedType, func(occasion, due time.Time) bool { return !due.Equal(occasion) })
}

// taskDue tells one person of their due, while they may still hand the task
// in and owe it, and holds agrees on the notice's time and their due now.
func (n *WorkNotices) taskDue(ctx context.Context, ref uuid.UUID, key, typ string, holds func(occasion, due time.Time) bool) error {
	id, occasion, err := n.svc.store.workNotice(ctx, ref)
	if err != nil {
		return err
	}
	return n.deliver(ctx, func(fresh bool) (identity.WorkspaceGroup, error) {
		t, a, team, err := n.read(ctx, id, fresh)
		if err != nil {
			return team, err
		}
		if a.Status != AssignmentAssigned && a.Status != AssignmentReturned || !holds(occasion, dueOf(t, a.extendedTo)) {
			return team, mailoutbox.ErrNothingToSend
		}
		refused, err := n.svc.submitRefusal(ctx, team, t, a, *a.UserID, n.svc.now().UTC(), fresh)
		if err != nil {
			return team, err
		}
		if refused != nil {
			if refused.Code == CodeNotInScope {
				return team, errNotInTeam
			}
			return team, mailoutbox.ErrNothingToSend
		}
		return team, n.send(ctx, typ, key, team, t, a)
	})
}

// pollOpened tells who may vote that a poll is open, except who opened it.
func (n *WorkNotices) pollOpened(ctx context.Context, ref uuid.UUID, key string) error {
	poll, err := n.svc.store.noticePoll(ctx, ref)
	if err != nil {
		return err
	}
	return n.poll(ctx, mail.TeamPollOpenedType, key, poll, except(poll.CreatedBy))
}

// pollClosing tells everybody who may vote that a poll closes in a day.
// Whoever voted is told too: SkyNotify keeps the list of who a mail went to,
// and a list of who has not voted is kept nowhere.
func (n *WorkNotices) pollClosing(ctx context.Context, ref uuid.UUID, key string) error {
	id, closes, err := n.svc.store.workNotice(ctx, ref)
	if err != nil {
		return err
	}
	poll, err := n.svc.store.noticePoll(ctx, id)
	if err != nil {
		return err
	}
	if !poll.ClosesAt.Equal(closes) {
		return mailoutbox.ErrNothingToSend
	}
	return n.poll(ctx, mail.TeamPollClosingType, key, poll, nobody)
}

func (n *WorkNotices) poll(ctx context.Context, typ, key string, poll Poll, without func(uuid.UUID) bool) error {
	if poll.ArchivedAt != nil || poll.closedBy(n.svc.now()) {
		return mailoutbox.ErrNothingToSend
	}
	team, err := n.place(ctx, poll.TeamGroupID)
	if err != nil {
		return err
	}
	people, err := n.scopeIDs(ctx, team, poll.Scope, true)
	if err != nil {
		return err
	}
	return n.tell(ctx, typ, key, team, people, without, mail.NotificationSource{Kind: "team_poll", Ref: poll.ID.String()},
		map[string]any{"PollTitle": poll.Title, "PollId": poll.ID.String(), "ClosesAt": noticeTime(poll.ClosesAt)}, &poll.ClosesAt)
}

// noticePosted tells who a notice is for that it was written, except who
// wrote it, and nothing of what it says.
func (n *WorkNotices) noticePosted(ctx context.Context, ref uuid.UUID, key string) error {
	notice, err := n.svc.store.noticeRecord(ctx, ref)
	if err != nil {
		return err
	}
	if notice.ArchivedAt != nil || !n.svc.NoticesOn() {
		return mailoutbox.ErrNothingToSend
	}
	team, err := n.place(ctx, notice.TeamGroupID)
	if err != nil {
		return err
	}
	people, err := n.scopeIDs(ctx, team, notice.Scope, true)
	if err != nil {
		return err
	}
	return n.tell(ctx, mail.TeamNoticePostedType, key, team, people, except(notice.createdBy),
		mail.NotificationSource{Kind: "team_notice", Ref: notice.ID.String()}, nil, nil)
}

// leaders are the people in the Team's own Leader groups.
func (n *WorkNotices) leaders(ctx context.Context, team identity.WorkspaceGroup) ([]uuid.UUID, error) {
	scopes, err := n.svc.dir.WorkspaceTeamsPeople(ctx, []identity.WorkspaceGroup{team})
	if err != nil {
		return nil, unavailable(err)
	}
	var out []uuid.UUID
	for _, l := range scopes[team.ID].Leaders {
		out = append(out, l.UserID)
	}
	return out, nil
}

func teamSource(team identity.WorkspaceGroup) mail.NotificationSource {
	return mail.NotificationSource{Kind: "team", Ref: team.ID}
}

// weeklyDigest tells a Team's Leaders how the week that ended went; a Team
// nothing is to be said of, nothing.
func (n *WorkNotices) weeklyDigest(ctx context.Context, ref uuid.UUID, key string) error {
	teamID, monday, err := n.svc.store.workNotice(ctx, ref)
	if err != nil {
		return err
	}
	team, err := n.place(ctx, teamID)
	if err != nil {
		return err
	}
	leaders, err := n.leaders(ctx, team)
	if err != nil {
		return err
	}
	if len(leaders) == 0 {
		return n.tell(ctx, mail.TeamWeeklyDigestType, key, team, nil, nobody, teamSource(team), nil, nil)
	}
	d, err := n.svc.weekDigest(ctx, team, monday)
	if err != nil {
		return err
	}
	if d.meetings == 0 && d.missing == 0 && d.attention == 0 && len(d.alerts) == 0 {
		return mailoutbox.ErrNothingToSend
	}
	alerts := make([]map[string]string, 0, len(d.alerts))
	for _, a := range d.alerts {
		alerts = append(alerts, map[string]string{"Code": a.Code})
	}
	return n.tell(ctx, mail.TeamWeeklyDigestType, key, team, leaders, nobody, teamSource(team), map[string]any{
		"WeekStart": noticeDay(monday), "WeekEnd": noticeDay(monday.AddDate(0, 0, 6)),
		"MeetingCount": d.meetings, "AttendanceRate": d.rate, "MissingCount": d.missing, "AttentionCount": d.attention, "Alerts": alerts,
	}, nil)
}

// digest is a week of a Team as its report counts it.
type digest struct {
	// meetings started in the week and closed; rate is their attendance in
	// whole percent, as text, "" when nobody was expected.
	meetings int
	rate     string
	// missing are the assignments due in the week and not handed in.
	missing int
	// attention are the members the report says need their Leader, and
	// alerts the Team's, both as of now.
	attention int
	alerts    []Alert
}

func (s *Service) weekDigest(ctx context.Context, team identity.WorkspaceGroup, monday time.Time) (digest, error) {
	var out digest
	now, ids := s.now().UTC(), []uuid.UUID{uuid.MustParse(team.ID)}
	inWeek := func(at time.Time) bool { return !at.Before(monday) && at.Before(monday.AddDate(0, 0, 7)) }
	meetings, err := s.store.MeetingCounts(ctx, ids, monday, nil)
	if err != nil {
		return out, err
	}
	var attendance AttendanceTally
	for _, m := range meetings {
		if !inWeek(m.startsAt) {
			continue
		}
		out.meetings++
		for st, n := range m.rows {
			attendance.addN(st, n)
		}
	}
	if attendance.Rate != nil {
		out.rate = strconv.Itoa(int(math.Round(*attendance.Rate * 100)))
	}
	assignments, err := s.store.AssignmentCounts(ctx, ids, monday, nil)
	if err != nil {
		return out, err
	}
	for _, c := range assignments {
		c.assignment.fill(c.task, now)
		if inWeek(c.assignment.DueAt) && c.assignment.State == StateMissing && !c.assignment.OutOfScope {
			out.missing += c.n
		}
	}
	data, err := s.reportData(ctx, team, nil, ReportQuery{})
	if err != nil {
		return out, err
	}
	for _, p := range data.report().People {
		if len(p.Attention) > 0 {
			out.attention++
		}
	}
	facts, err := s.teamFacts(ctx, []identity.WorkspaceGroup{team}, nil)
	if err != nil {
		return out, err
	}
	out.alerts = facts[team.ID].alerts(now)
	return out, nil
}

// statusReminder tells a Team's Leaders that its last status update is
// StatusReminderDays old, unless one came meanwhile.
func (n *WorkNotices) statusReminder(ctx context.Context, ref uuid.UUID, key string) error {
	teamID, _, err := n.svc.store.workNotice(ctx, ref)
	if err != nil {
		return err
	}
	last, err := n.svc.store.LastStatusUpdates(ctx, []uuid.UUID{teamID})
	if err != nil {
		return err
	}
	written := ""
	if len(last) > 0 {
		if last[0].WrittenAt.After(n.svc.now().AddDate(0, 0, -StatusReminderDays)) {
			return mailoutbox.ErrNothingToSend
		}
		written = noticeDay(last[0].WrittenAt)
	}
	team, err := n.place(ctx, teamID)
	if err != nil {
		return err
	}
	leaders, err := n.leaders(ctx, team)
	if err != nil {
		return err
	}
	return n.tell(ctx, mail.TeamStatusReminderType, key, team, leaders, nobody, teamSource(team), map[string]any{"LastStatusAt": written}, nil)
}
