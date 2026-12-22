package workspace

import (
	"context"
	"errors"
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
// it is settled as nothing to send.
func (n *TaskNotices) deliver(once func() error) error {
	err := once()
	if errors.Is(err, errNotInTeam) {
		n.svc.dir.ForgetAll()
		err = once()
	}
	if errors.Is(err, errNotInTeam) {
		return mailoutbox.ErrNothingToSend
	}
	return err
}

type assignedNotices struct{ *TaskNotices }

// DeliverMail tells a person of the task assigned to them, while they may
// still hand it in and have not: a task archived, a person excused or out of
// its scope, or a workspace closed meanwhile is told to nobody.
func (n assignedNotices) DeliverMail(ctx context.Context, ref uuid.UUID, key string) error {
	return n.deliver(func() error { return n.once(ctx, ref, key) })
}

func (n assignedNotices) once(ctx context.Context, ref uuid.UUID, key string) error {
	t, a, team, err := n.read(ctx, ref)
	if err != nil {
		return err
	}
	if a.Status != AssignmentAssigned {
		return mailoutbox.ErrNothingToSend
	}
	refused, err := n.svc.submitRefusal(ctx, team, t, a, *a.UserID, n.svc.now().UTC())
	if err != nil {
		return err
	}
	if refused != nil {
		if refused.Code == CodeNotInScope {
			return errNotInTeam
		}
		return mailoutbox.ErrNothingToSend
	}
	return n.send(ctx, mail.TeamTaskAssignedType, key, team, t, a)
}

type reviewedNotices struct{ *TaskNotices }

// DeliverMail tells a person that their submission was returned or accepted,
// as it stands now. Nothing goes once they sent a newer version, left the
// Team, or, returned, can no longer answer it: the task is archived.
func (n reviewedNotices) DeliverMail(ctx context.Context, ref uuid.UUID, key string) error {
	return n.deliver(func() error { return n.once(ctx, ref, key) })
}

func (n reviewedNotices) once(ctx context.Context, ref uuid.UUID, key string) error {
	t, a, team, err := n.read(ctx, ref)
	if err != nil {
		return err
	}
	typ := mail.TeamTaskReviewedType
	switch {
	case a.Status == AssignmentReturned && t.open():
		typ = mail.TeamTaskReturnedType
	case a.Status != AssignmentAccepted:
		return mailoutbox.ErrNothingToSend
	}
	groups, err := n.svc.dir.WorkspaceMemberships(ctx, *a.UserID)
	if err != nil {
		return unavailable(err)
	}
	if !slices.ContainsFunc(groups, func(g identity.Group) bool { return team.Contains(g.Path) }) {
		return errNotInTeam
	}
	// Read after the state: a review made since has a notice of its own.
	waits, err := n.svc.store.noticeWaits(ctx, mailoutbox.KindTaskReviewed, ref, key)
	if err != nil {
		return err
	}
	if !waits {
		return mailoutbox.ErrNothingToSend
	}
	return n.send(ctx, typ, key, team, t, a)
}

// read is the notice's task, assignment and Team: ErrNothingToSend when the
// assignment is gone, errNotInTeam when the Team is or its workspace is closed.
func (n *TaskNotices) read(ctx context.Context, ref uuid.UUID) (Task, Assignment, identity.WorkspaceGroup, error) {
	t, a, err := n.svc.store.noticeAssignment(ctx, ref)
	var team identity.WorkspaceGroup
	if errors.Is(err, ErrNotFound) {
		err = mailoutbox.ErrNothingToSend
	}
	if err == nil {
		if team, err = n.svc.team(ctx, t.TeamGroupID.String()); errors.Is(err, ErrNotFound) {
			err = errNotInTeam
		}
	}
	return t, a, team, err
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
	name := strings.TrimSpace(team.DisplayName.TR)
	if name == "" {
		name = team.Code
	}
	return n.mail.TeamTask(ctx, typ, key, mail.TeamTask{
		Person: *a.UserID, Channels: channels, TeamID: team.ID, TeamName: name, TaskID: t.ID, TaskTitle: t.Title,
		DueAt: dueOf(t, a.extendedTo).In(Istanbul).Format("02.01.2006 15:04"),
	})
}
