package workspace

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// SubmissionFiles is what a task's submission reads of Media: core's Media
// store, its link check, and core's own read links (media.Service).
type SubmissionFiles struct {
	Store  media.Store
	Linker media.Linker
	Links  CoreReadLinks
}

// CoreReadLinks gives a read link to a core Media once core itself decided
// the person may open it (media.Service.IssueCoreReadLink).
type CoreReadLinks interface {
	IssueCoreReadLink(ctx context.Context, id uuid.UUID, purpose string, onBehalfOf uuid.UUID) (media.ReadLink, error)
}

// taskAccess is what the caller may do on a task (ADR 0096):
// its scope's access, and the people a Sub-team's Leader reviews when they
// do not manage the whole scope.
type taskAccess struct {
	Access
	// reviews are the people of the Sub-teams the caller leads inside
	// the task's scope; nil when they manage the scope (they review
	// everyone).
	reviews map[uuid.UUID]bool
	// mine: the caller has an assignment of the task.
	mine bool
}

// reviewer reports whether the caller reviews person's assignment: the
// scope's manager everyone, a Sub-team's Leader the people of their
// Sub-teams; nobody their own.
func (ta taskAccess) reviewer(c *caller, person uuid.UUID) bool {
	return person != c.id && (ta.Manage || ta.reviews[person])
}

// reviewsSome reports whether the caller reviews anybody of the task.
func (ta taskAccess) reviewsSome() bool { return ta.Manage || len(ta.reviews) > 0 }

// TaskView is a task with what the caller may do, its counts and the
// caller's own assignment.
type TaskView struct {
	Task
	Can map[string]bool `json:"can"`
	// Counts are the assignments by state (out-of-scope ones apart, in
	// outOfScope), and total; everyone who reads the task reads them.
	Counts map[string]int `json:"counts"`
	// Mine is the caller's own assignment; nil without one.
	Mine *Assignment `json:"mine"`
}

func newCounts() map[string]int {
	return map[string]int{
		StateAssigned: 0, StateMissing: 0, StateSubmitted: 0, StateLate: 0, StateReturned: 0, StateAccepted: 0, StateExcused: 0,
		"outOfScope": 0, "total": 0,
	}
}

// ledTeams are the Sub-teams of team the caller leads, each read again by
// id (the chain a Leader's decision reads), once per request.
func (s *Service) ledTeams(ctx context.Context, c *caller, team identity.WorkspaceGroup) ([]identity.WorkspaceGroup, error) {
	if got, ok := c.led[team.ID]; ok {
		return got, nil
	}
	teams, err := s.dir.PersonTeams(ctx, c.id)
	if err != nil {
		return nil, unavailable(err)
	}
	var out []identity.WorkspaceGroup
	for _, t := range teams {
		if t.Role != identity.TeamRoleLeader || !strings.HasPrefix(t.Path, team.Path+"/") {
			continue
		}
		g, err := s.dir.WorkspaceGroup(ctx, t.ID)
		if errors.Is(err, identity.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, unavailable(err)
		}
		if g.TopTeamID != team.ID {
			continue
		}
		if ok, err := c.leads(ctx, g); err != nil {
			return nil, err
		} else if ok {
			out = append(out, g)
		}
	}
	c.led[team.ID] = out
	return out, nil
}

// ledPeople are the people of the Sub-teams the caller leads inside the
// task's scope (their Leader groups too); of a task for named people, only
// those named: a Leader whose Sub-teams hold none of them has nobody of it.
func (s *Service) ledPeople(ctx context.Context, c *caller, team identity.WorkspaceGroup, t Task) (map[uuid.UUID]bool, error) {
	subs, err := s.ledTeams(ctx, c, team)
	if err != nil || len(subs) == 0 {
		return nil, err
	}
	var scope []identity.WorkspaceGroup
	for _, id := range t.Scope {
		g, err := s.dir.WorkspaceGroup(ctx, id)
		if errors.Is(err, identity.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, unavailable(err)
		}
		if g.TopTeamID == team.ID {
			scope = append(scope, g)
		}
	}
	out := map[uuid.UUID]bool{}
	for _, sub := range subs {
		if len(t.Scope) > 0 && !slices.ContainsFunc(scope, func(g identity.WorkspaceGroup) bool { return g.Contains(sub.Path) }) {
			continue
		}
		people, err := s.dir.WorkspaceScopeMembers(ctx, sub, true, false)
		if err != nil {
			return nil, unavailable(err)
		}
		for _, p := range people {
			if len(t.People) == 0 || containsID(t.People, p.ID) {
				out[p.ID] = true
			}
		}
	}
	return out, nil
}

// taskAccessOf decides on t for the caller; mine says whether they have
// an assignment of it.
func (s *Service) taskAccessOf(ctx context.Context, c *caller, team identity.WorkspaceGroup, t Task, mine bool) (taskAccess, error) {
	a, err := s.recordAccess(ctx, c, team, t.Scope)
	if err != nil {
		return taskAccess{}, err
	}
	ta := taskAccess{Access: a, mine: mine}
	if !a.Manage && c.person {
		if ta.reviews, err = s.ledPeople(ctx, c, team, t); err != nil {
			return taskAccess{}, err
		}
	}
	switch {
	case a.Manage || c.privRead:
		ta.Read = true
	case t.Status == TaskDraft:
		// A draft is its managers' (and Privileged readers').
		ta.Read = false
	case mine || len(ta.reviews) > 0:
		ta.Read = true
	case len(t.People) > 0:
		// A task for named people is theirs (and their reviewers').
		ta.Read = a.InScope && containsID(t.People, c.id)
	}
	return ta, nil
}

// taskExpected are the people a task is for now: its named people still
// in its scope, or everyone of its scope (its Leader groups only with
// leadersIncluded), each once. fresh reads Keycloak again.
func (s *Service) taskExpected(ctx context.Context, team identity.WorkspaceGroup, t Task, fresh bool) ([]uuid.UUID, error) {
	named := len(t.People) > 0
	people, err := s.expected(ctx, team, Meeting{Scope: t.Scope, LeadersIncluded: named || t.LeadersIncluded}, fresh)
	if err != nil {
		return nil, err
	}
	out := make([]uuid.UUID, 0, len(people))
	for _, p := range people {
		if !named || containsID(t.People, p.ID) {
			out = append(out, p.ID)
		}
	}
	return out, nil
}

// TaskQuery narrows a list (GET …/tasks).
type TaskQuery struct {
	Statuses []TaskStatus
	SeasonID *uuid.UUID
	// Scope keeps the tasks whose scope names this Group (the whole Team:
	// the Team's id).
	Scope    string
	Archived bool
}

// ListTasks lists the tasks of groupID the caller reads, by due, with
// their counts and the caller's own assignment.
func (s *Service) ListTasks(ctx context.Context, p authz.Principal, groupID string, q TaskQuery) ([]TaskView, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return nil, err
	}
	all, err := s.store.ListTasks(ctx, TaskFilter{
		Teams: []uuid.UUID{uuid.MustParse(team.ID)}, Statuses: q.Statuses, SeasonID: q.SeasonID, Archived: q.Archived,
	})
	if err != nil {
		return nil, err
	}
	var tasks []Task
	for _, t := range all {
		if q.Scope != "" && (q.Scope == team.ID && len(t.Scope) > 0 || q.Scope != team.ID && !slices.Contains(t.Scope, q.Scope)) {
			continue
		}
		tasks = append(tasks, t)
	}
	return s.taskViews(ctx, c, team, tasks)
}

// taskViews are the tasks the caller reads, as views: the caller's
// assignment opened first where a read opens it (ensureMine).
func (s *Service) taskViews(ctx context.Context, c *caller, team identity.WorkspaceGroup, tasks []Task) ([]TaskView, error) {
	out := []TaskView{}
	if len(tasks) == 0 {
		return out, nil
	}
	ids := make([]uuid.UUID, 0, len(tasks))
	for _, t := range tasks {
		ids = append(ids, t.ID)
	}
	if err := s.ensureMine(ctx, c, team, tasks); err != nil {
		return nil, err
	}
	mine, err := s.store.MyAssignments(ctx, c.id, ids)
	if err != nil {
		return nil, err
	}
	assignments, err := s.store.Assignments(ctx, ids)
	if err != nil {
		return nil, err
	}
	byTask := map[uuid.UUID][]Assignment{}
	for _, a := range assignments {
		byTask[a.TaskID] = append(byTask[a.TaskID], a)
	}
	now := s.now().UTC()
	for _, t := range tasks {
		my, has := mine[t.ID]
		ta, err := s.taskAccessOf(ctx, c, team, t, has)
		if err != nil {
			return nil, err
		}
		if !ta.Read {
			continue
		}
		v := viewOfTask(c, t, ta, byTask[t.ID], now)
		if has {
			my.fill(t, now)
			if err := s.markSubmit(ctx, team, t, &my, c.id); err != nil {
				return nil, err
			}
			v.Mine = &my
		}
		out = append(out, v)
	}
	return out, nil
}

func viewOfTask(c *caller, t Task, ta taskAccess, assignments []Assignment, now time.Time) TaskView {
	if !ta.Manage && !c.privRead {
		// The named people are the task's managers' to see.
		t.People = []uuid.UUID{}
	}
	v := TaskView{Task: t, Counts: newCounts(), Can: map[string]bool{
		"manage": ta.Manage, "review": ta.reviewsSome(), "self": ta.mine, "readAssignments": ta.reviewsSome() || c.privRead,
	}}
	for _, a := range assignments {
		a.fill(t, now)
		if a.OutOfScope {
			v.Counts["outOfScope"]++
			continue
		}
		v.Counts[a.State]++
		v.Counts["total"]++
	}
	return v
}

// ensureMine opens the caller's assignment of each published task whose
// due is still ahead and that is for them now (the first read, before the
// job does).
func (s *Service) ensureMine(ctx context.Context, c *caller, team identity.WorkspaceGroup, tasks []Task) error {
	now := s.now().UTC()
	for _, t := range tasks {
		if !t.open() || !t.DueAt.After(now) {
			continue
		}
		if len(t.People) > 0 && !containsID(t.People, c.id) {
			continue
		}
		a, err := s.recordAccess(ctx, c, team, t.Scope)
		if err != nil {
			return err
		}
		if !a.InScope {
			continue
		}
		expected, err := s.taskExpected(ctx, team, t, false)
		if err != nil {
			return err
		}
		if !containsID(expected, c.id) {
			continue
		}
		if err := s.store.EnsureAssignment(ctx, t.ID, c.id, now); err != nil {
			return err
		}
	}
	return nil
}

// CreateTask writes a draft for the scope's manager. Named people must be
// in the scope now.
func (s *Service) CreateTask(ctx context.Context, p authz.Principal, groupID string, in TaskInput) (TaskView, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return TaskView{}, err
	}
	var requested []string
	if in.Scope != nil {
		requested = *in.Scope
	}
	scope, err := s.scopeOf(ctx, team, requested)
	if err != nil {
		return TaskView{}, err
	}
	a, err := c.access(ctx, team, scope)
	if err != nil {
		return TaskView{}, err
	}
	if !a.Manage {
		return TaskView{}, ErrForbidden
	}
	switch {
	case in.Title == nil:
		return TaskView{}, invalid("title")
	case in.DueAt == nil:
		return TaskView{}, invalid("dueAt")
	case in.SubmissionType == nil:
		return TaskView{}, invalid("submissionType")
	}
	now := s.now().UTC()
	t, err := in.applyTo(Task{ID: uuid.New(), TeamGroupID: uuid.MustParse(team.ID), Status: TaskDraft, CreatedBy: &c.id, CreatedAt: now})
	if err != nil {
		return TaskView{}, err
	}
	t.Scope = ids(scope)
	if in.People != nil {
		if t.People, err = s.checkPeople(ctx, team, t, *in.People); err != nil {
			return TaskView{}, err
		}
	}
	if in.ModuleID.Value != nil {
		if err := s.checkModule(ctx, c, team, *in.ModuleID.Value); err != nil {
			return TaskView{}, err
		}
		t.ModuleID = in.ModuleID.Value
	}
	seasons, err := s.seasons.List(ctx, false)
	if err != nil {
		return TaskView{}, err
	}
	t.SeasonID = seasonFor(seasons, t.DueAt)
	created, err := s.store.CreateTask(ctx, t)
	if err != nil {
		return TaskView{}, err
	}
	return viewOfTask(c, created, taskAccess{Access: a}, nil, now), nil
}

// checkPeople reads the named people of t: each once, at most 200, each in
// its scope now (its Leader groups too); anyone else is 400
// people_invalid.
func (s *Service) checkPeople(ctx context.Context, team identity.WorkspaceGroup, t Task, people []uuid.UUID) ([]uuid.UUID, error) {
	out := []uuid.UUID{}
	for _, id := range people {
		if !containsID(out, id) {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return out, nil
	}
	if len(out) > MaxTaskPeople {
		return nil, problem(http.StatusBadRequest, CodePeopleInvalid, "a task names at most 200 people")
	}
	members, err := s.expected(ctx, team, Meeting{Scope: t.Scope, LeadersIncluded: true}, false)
	if err != nil {
		return nil, err
	}
	for _, id := range out {
		if !slices.ContainsFunc(members, func(p identity.Person) bool { return p.ID == id }) {
			return nil, problem(http.StatusBadRequest, CodePeopleInvalid, "a named person is not in the task's scope")
		}
	}
	slices.SortFunc(out, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	return out, nil
}

// task is a task of groupID the caller reads, with their access.
func (s *Service) task(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (*caller, identity.WorkspaceGroup, Task, taskAccess, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, Task{}, taskAccess{}, err
	}
	t, err := s.store.GetTask(ctx, uuid.MustParse(team.ID), id)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, Task{}, taskAccess{}, err
	}
	if err := s.ensureMine(ctx, c, team, []Task{t}); err != nil {
		return nil, identity.WorkspaceGroup{}, Task{}, taskAccess{}, err
	}
	_, err = s.store.Assignment(ctx, t.ID, c.id)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, identity.WorkspaceGroup{}, Task{}, taskAccess{}, err
	}
	ta, err := s.taskAccessOf(ctx, c, team, t, err == nil)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, Task{}, taskAccess{}, err
	}
	if !ta.Read {
		return nil, identity.WorkspaceGroup{}, Task{}, taskAccess{}, ErrNotFound
	}
	return c, team, t, ta, nil
}

// GetTask reads one task, with its counts and the caller's assignment.
func (s *Service) GetTask(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (TaskView, error) {
	c, team, t, _, err := s.task(ctx, p, groupID, id)
	if err != nil {
		return TaskView{}, err
	}
	views, err := s.taskViews(ctx, c, team, []Task{t})
	if err != nil {
		return TaskView{}, err
	}
	if len(views) == 0 {
		return TaskView{}, ErrNotFound
	}
	return views[0], nil
}

// UpdateTask changes a task not archived: a draft any field; a published
// one its title, description, due, close and module (its type, score, Leaders,
// scope and people are a draft's: 409 task_not_editable).
func (s *Service) UpdateTask(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in TaskInput) (TaskView, error) {
	c, team, t, ta, err := s.task(ctx, p, groupID, id)
	if err != nil {
		return TaskView{}, err
	}
	if !ta.Manage {
		return TaskView{}, ErrForbidden
	}
	if t.ArchivedAt != nil || t.Status != TaskDraft && in.draftOnly() {
		return TaskView{}, problem(http.StatusConflict, CodeTaskNotEditable, "an archived task does not change; a published one changes its title, description, due, close and module only")
	}
	next, err := in.applyTo(t)
	if err != nil {
		return TaskView{}, err
	}
	if in.Scope != nil {
		scope, err := s.scopeOf(ctx, team, *in.Scope)
		if err != nil {
			return TaskView{}, err
		}
		na, err := c.access(ctx, team, scope)
		if err != nil {
			return TaskView{}, err
		}
		if !na.Manage {
			return TaskView{}, ErrForbidden
		}
		next.Scope = ids(scope)
	}
	if in.People != nil || in.Scope != nil {
		people := next.People
		if in.People != nil {
			people = *in.People
		}
		if next.People, err = s.checkPeople(ctx, team, next, people); err != nil {
			return TaskView{}, err
		}
	}
	if in.ModuleID.Set {
		if in.ModuleID.Value != nil && (t.ModuleID == nil || *t.ModuleID != *in.ModuleID.Value) {
			if err := s.checkModule(ctx, c, team, *in.ModuleID.Value); err != nil {
				return TaskView{}, err
			}
		}
		next.ModuleID = in.ModuleID.Value
	}
	if in.DueAt != nil {
		seasons, err := s.seasons.List(ctx, false)
		if err != nil {
			return TaskView{}, err
		}
		next.SeasonID = seasonFor(seasons, next.DueAt)
	}
	if _, err := s.store.UpdateTask(ctx, next, t.Status, c.id, s.now().UTC()); errors.Is(err, errConflict) {
		return TaskView{}, problem(http.StatusConflict, CodeTaskNotEditable, "the task changed meanwhile")
	} else if err != nil {
		return TaskView{}, err
	}
	return s.GetTask(ctx, p, groupID, id)
}

// PublishTask publishes a draft whose due is ahead: every person it is
// for now (read from Keycloak again) gets an assignment.
func (s *Service) PublishTask(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (TaskView, error) {
	c, team, t, ta, err := s.task(ctx, p, groupID, id)
	if err != nil {
		return TaskView{}, err
	}
	if !ta.Manage {
		return TaskView{}, ErrForbidden
	}
	now := s.now().UTC()
	switch {
	case t.ArchivedAt != nil:
		return TaskView{}, problem(http.StatusConflict, CodeTaskArchived, "the task is archived")
	case t.Status != TaskDraft:
		return TaskView{}, problem(http.StatusConflict, CodeTaskNotDraft, "the task is published already")
	case !t.DueAt.After(now):
		return TaskView{}, problem(http.StatusConflict, CodeTaskDuePassed, "the task's due has passed; move it before publishing")
	}
	expected, err := s.taskExpected(ctx, team, t, true)
	if err != nil {
		return TaskView{}, err
	}
	if err := s.store.PublishTask(ctx, t.TeamGroupID, t.ID, expected, c.id, now); errors.Is(err, errConflict) {
		return TaskView{}, problem(http.StatusConflict, CodeTaskNotDraft, "the task changed meanwhile")
	} else if err != nil {
		return TaskView{}, err
	}
	return s.GetTask(ctx, p, groupID, id)
}

// ArchiveTask archives a task (Deletion lifecycle: it stays, in the
// reports too); RestoreTask takes the archive back.
func (s *Service) ArchiveTask(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (TaskView, error) {
	return s.setTaskArchived(ctx, p, groupID, id, true)
}

func (s *Service) RestoreTask(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (TaskView, error) {
	return s.setTaskArchived(ctx, p, groupID, id, false)
}

func (s *Service) setTaskArchived(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, archive bool) (TaskView, error) {
	c, _, t, ta, err := s.task(ctx, p, groupID, id)
	if err != nil {
		return TaskView{}, err
	}
	if !ta.Manage {
		return TaskView{}, ErrForbidden
	}
	err = s.store.SetTaskArchived(ctx, t.TeamGroupID, t.ID, archive, c.id, s.now().UTC())
	switch {
	case errors.Is(err, errConflict) && archive:
		return TaskView{}, problem(http.StatusConflict, CodeTaskArchived, "the task is archived already")
	case errors.Is(err, errConflict):
		return TaskView{}, problem(http.StatusConflict, CodeTaskNotArchived, "the task is not archived")
	case err != nil:
		return TaskView{}, err
	}
	return s.GetTask(ctx, p, groupID, id)
}

// syncTasks keeps the assignments of every published task whose due is
// ahead in step with its scope (the job): who joined gets one, who left
// keeps theirs, out of the scope. A task whose Team or scope cannot be read
// for certain is left for the next run.
func (s *Service) syncTasks(ctx context.Context) int {
	tasks, err := s.store.TasksToSync(ctx, s.now().UTC())
	if err != nil {
		s.logf("team workspace: task job: %v", err)
		return 0
	}
	opened := 0
	for _, t := range tasks {
		if ctx.Err() != nil {
			return opened
		}
		team, err := s.team(ctx, t.TeamGroupID.String())
		if err != nil {
			continue
		}
		expected, err := s.taskExpected(ctx, team, t, true)
		if err != nil {
			s.logf("team workspace: task %s: %v", t.ID, err)
			continue
		}
		n, err := s.store.SyncAssignments(ctx, t.ID, expected, s.now().UTC())
		if err != nil {
			s.logf("team workspace: task %s: %v", t.ID, err)
			continue
		}
		opened += n
	}
	return opened
}
