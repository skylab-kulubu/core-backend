package workspace

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
)

// TaskNoticeDelay is how long a task's notice waits before it is sent: an
// assignment taken back or a decision changed meanwhile tells nobody
// (docs/team-workspace.md "Task notifications").
const TaskNoticeDelay = 2 * time.Minute

// NotifyTasks turns the notices of new assignments and reviews on or off.
// Turned on, what was written before tells nobody.
func (s *PostgresStore) NotifyTasks(on bool) { s.notifyTasks.Store(on) }

// queueAssigned queues, in tx, the notice of each assignment opened.
func (s *PostgresStore) queueAssigned(ctx context.Context, tx pgx.Tx, assignments []uuid.UUID) error {
	if !s.notifyTasks.Load() {
		return nil
	}
	_, err := mailoutbox.EnqueueAfter(ctx, tx, mailoutbox.KindTaskAssigned, assignments, TaskNoticeDelay)
	return err
}

// queueReviewed queues, in tx, the notice of a review. A notice still
// waiting for the same assignment gives way to it, so the last decision goes
// once.
func (s *PostgresStore) queueReviewed(ctx context.Context, tx pgx.Tx, assignmentID uuid.UUID) error {
	if !s.notifyTasks.Load() {
		return nil
	}
	return mailoutbox.ReplaceAfter(ctx, tx, mailoutbox.KindTaskReviewed, assignmentID, TaskNoticeDelay)
}

// noticeAssignment is a notice's assignment and its task as they stand.
// ErrNotFound when there is none, or its person's account is being erased or
// erased.
func (s *PostgresStore) noticeAssignment(ctx context.Context, id uuid.UUID) (Task, Assignment, error) {
	a, err := scanAssignment(s.pool.QueryRow(ctx, `SELECT `+assignmentColumns+` FROM team_task_assignments a
		WHERE a.id = $1 AND a.user_id IS NOT NULL AND `+eraseFreeSQL("a.user_id"), id))
	if err != nil {
		return Task{}, Assignment{}, err
	}
	t, err := scanTask(s.pool.QueryRow(ctx, `SELECT `+taskColumns+` FROM team_tasks t WHERE t.id = $1`, a.TaskID))
	return t, a, err
}

// noticeWaits reports whether the row of key is still the one waiting for
// ref: false once a new review replaced it.
func (s *PostgresStore) noticeWaits(ctx context.Context, kind mailoutbox.Kind, ref uuid.UUID, key string) (bool, error) {
	var row uuid.UUID
	err := s.pool.QueryRow(ctx, `SELECT id FROM mail_outbox WHERE kind = $1 AND ref_id = $2 AND done_at IS NULL`, string(kind), ref).Scan(&row)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return key == mailoutbox.IdempotencyKey(kind, row), err
}

// TaskMail sends a task's notice (mail.SkyNotify).
type TaskMail interface {
	TeamTask(ctx context.Context, typ, key string, n mail.TeamTask) error
}

// TaskChannels answers the channels a Team's work may reach people on
// (commpref.Service).
type TaskChannels interface {
	TeamWorkChannels(ctx context.Context, groupID string, people []uuid.UUID) (map[uuid.UUID][]string, error)
}

// TaskNotices sends the notices of the workspace's tasks: a mailoutbox
// Deliverer for each of its two kinds (Assigned, Reviewed). What it says is
// read when it is sent.
type TaskNotices struct {
	svc      *Service
	mail     TaskMail
	channels TaskChannels
}

// NewTaskNotices sends svc's notices through sender, on the channels
// channels allows.
func NewTaskNotices(svc *Service, sender TaskMail, channels TaskChannels) (*TaskNotices, error) {
	if svc == nil || sender == nil || channels == nil {
		return nil, errors.New("task notices need the team workspace, SkyNotify and the communication preferences")
	}
	return &TaskNotices{svc: svc, mail: sender, channels: channels}, nil
}

// Assigned sends mailoutbox.KindTaskAssigned.
func (n *TaskNotices) Assigned() mailoutbox.Deliverer { return assignedNotices{n} }

// Reviewed sends mailoutbox.KindTaskReviewed.
func (n *TaskNotices) Reviewed() mailoutbox.Deliverer { return reviewedNotices{n} }

// errNotInTeam is a notice whose Team, or whose person's place in it, is gone
// by what the directory answered.
var errNotInTeam = errors.New("workspace: the notice's person is not in the Team or the task's scope")

// deliver runs one notice. The directory keeps its answers a minute, and a
// Team moved or renamed meanwhile can look like a person who left; the row
// would be closed for good. So a "not there" is read once more, afresh, before
// it is settled as nothing to send, and a tree changing under that read is
// ErrUnavailable: the row is tried again.
func (n *TaskNotices) deliver(ctx context.Context, once func(fresh bool) (identity.WorkspaceGroup, error)) error {
	_, err := once(false)
	if !errors.Is(err, errNotInTeam) {
		return err
	}
	n.svc.dir.ForgetAll()
	team, err := once(true)
	if !errors.Is(err, errNotInTeam) {
		return err
	}
	if team.ID != "" {
		if err := n.unmoved(ctx, team); err != nil {
			return err
		}
	}
	return mailoutbox.ErrNothingToSend
}

// unmoved is ErrUnavailable when team is not where it was read: what was
// compared with its path since is no answer.
func (n *TaskNotices) unmoved(ctx context.Context, team identity.WorkspaceGroup) error {
	n.svc.dir.ForgetAll()
	now, err := n.svc.dir.WorkspaceGroup(ctx, team.ID)
	switch {
	case errors.Is(err, identity.ErrNotFound):
		return n.svc.gone(ctx, team.ID)
	case err != nil:
		return unavailable(err)
	case now.Path != team.Path:
		return unavailable(errors.New("the Team moved while its people were read"))
	}
	return nil
}

type assignedNotices struct{ *TaskNotices }

// DeliverMail tells a person of the task assigned to them, while they may
// still hand it in and have not: a task archived, a person excused or out of
// its scope, or a workspace closed meanwhile is told to nobody.
func (n assignedNotices) DeliverMail(ctx context.Context, ref uuid.UUID, key string) error {
	return n.deliver(ctx, func(fresh bool) (identity.WorkspaceGroup, error) {
		t, a, team, err := n.read(ctx, ref, fresh)
		if err != nil {
			return team, err
		}
		if a.Status != AssignmentAssigned {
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
		return team, n.send(ctx, mail.TeamTaskAssignedType, key, team, t, a)
	})
}

type reviewedNotices struct{ *TaskNotices }

// DeliverMail tells a person that their submission was returned or accepted,
// as it stands now. Nothing goes once they sent a newer version, left the
// Team, or, returned, can no longer answer it: the task is archived.
func (n reviewedNotices) DeliverMail(ctx context.Context, ref uuid.UUID, key string) error {
	return n.deliver(ctx, func(fresh bool) (identity.WorkspaceGroup, error) {
		t, a, team, err := n.read(ctx, ref, fresh)
		if err != nil {
			return team, err
		}
		typ := mail.TeamTaskReviewedType
		switch {
		case a.Status == AssignmentReturned && t.open():
			typ = mail.TeamTaskReturnedType
		case a.Status != AssignmentAccepted:
			return team, mailoutbox.ErrNothingToSend
		}
		groups, err := n.svc.dir.WorkspaceMemberships(ctx, *a.UserID)
		if err != nil {
			return team, unavailable(err)
		}
		if !slices.ContainsFunc(groups, func(g identity.Group) bool { return team.Contains(g.Path) }) {
			return team, errNotInTeam
		}
		// Read after the state: a review made since has a notice of its own.
		waits, err := n.svc.store.noticeWaits(ctx, mailoutbox.KindTaskReviewed, ref, key)
		if err != nil {
			return team, err
		}
		if !waits {
			return team, mailoutbox.ErrNothingToSend
		}
		return team, n.send(ctx, typ, key, team, t, a)
	})
}

// read is the notice's task, assignment and Team: ErrNothingToSend when the
// assignment is gone or the Team's workspace is closed, errNotInTeam when the
// directory finds no such top Team. fresh tells a Team that is gone from a
// tree changing under the read, which is ErrUnavailable.
func (n *TaskNotices) read(ctx context.Context, ref uuid.UUID, fresh bool) (t Task, a Assignment, team identity.WorkspaceGroup, err error) {
	if t, a, err = n.svc.store.noticeAssignment(ctx, ref); err != nil {
		if errors.Is(err, ErrNotFound) {
			err = mailoutbox.ErrNothingToSend
		}
		return t, a, team, err
	}
	team, err = n.topTeam(ctx, t.TeamGroupID, fresh)
	return t, a, team, err
}

// errWorkspaceClosed is a notice of a Team whose workspace this core has not
// open: nothing to send.
var errWorkspaceClosed = fmt.Errorf("%w: the workspace is closed", mailoutbox.ErrNothingToSend)

// topTeam is the notice's Team where it is now: errWorkspaceClosed while its
// workspace is closed, errNotInTeam when the directory finds no such top
// Team. fresh as read's.
func (n *TaskNotices) topTeam(ctx context.Context, teamID uuid.UUID, fresh bool) (identity.WorkspaceGroup, error) {
	if !n.svc.config.Enabled() {
		return identity.WorkspaceGroup{}, errWorkspaceClosed
	}
	id := teamID.String()
	g, err := n.svc.dir.WorkspaceGroup(ctx, id)
	switch {
	case errors.Is(err, identity.ErrNotFound):
		if fresh {
			if err := n.svc.gone(ctx, id); err != nil {
				return identity.WorkspaceGroup{}, err
			}
		}
		return identity.WorkspaceGroup{}, errNotInTeam
	case err != nil:
		return identity.WorkspaceGroup{}, unavailable(err)
	case !g.TopTeam():
		return identity.WorkspaceGroup{}, errNotInTeam
	case !n.svc.config.Opens(g.Code):
		return identity.WorkspaceGroup{}, errWorkspaceClosed
	}
	return g, nil
}

// send posts the notice: ids, names and the person's due, never the score,
// the comment or who reviewed.
func (n *TaskNotices) send(ctx context.Context, typ, key string, team identity.WorkspaceGroup, t Task, a Assignment) error {
	allowed, err := n.channels.TeamWorkChannels(ctx, team.ID, []uuid.UUID{*a.UserID})
	if err != nil {
		return err
	}
	channels, ok := allowed[*a.UserID]
	if !ok {
		return errors.New("workspace: the person's preference is unknown")
	}
	due := dueOf(t, a.extendedTo)
	var expires *time.Time
	if typ == mail.TeamTaskDueSoonType {
		expires = &due
	}
	return n.mail.TeamTask(ctx, typ, key, mail.TeamTask{
		Person: *a.UserID, Channels: channels, TeamID: team.ID, TeamName: noticeTeamName(team), TaskID: t.ID, TaskTitle: t.Title,
		DueAt: noticeTime(due), ExpiresAt: expires,
	})
}

// noticeTeamName names a Team in a notice: its Turkish name, else its code.
func noticeTeamName(team identity.WorkspaceGroup) string {
	if name := strings.TrimSpace(team.DisplayName.TR); name != "" {
		return name
	}
	return team.Code
}

// noticeTime and noticeDay are a time in a notice's text.
func noticeTime(at time.Time) string { return at.In(Istanbul).Format("02.01.2006 15:04") }
func noticeDay(at time.Time) string  { return at.In(Istanbul).Format("02.01.2006") }
