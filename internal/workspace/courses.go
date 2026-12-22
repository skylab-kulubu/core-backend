package workspace

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// ListCourses lists the courses of groupID the caller reads, oldest first,
// each with its modules and the caller's own progress. Archived ones are
// their managers' and the Privileged readers' to see.
func (s *Service) ListCourses(ctx context.Context, p authz.Principal, groupID string, archived bool) ([]CourseView, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return nil, err
	}
	all, err := s.store.ListCourses(ctx, uuid.MustParse(team.ID), archived)
	if err != nil {
		return nil, err
	}
	return s.courseViews(ctx, c, team, all, archived)
}

func (s *Service) courseViews(ctx context.Context, c *caller, team identity.WorkspaceGroup, all []Course, archived bool) ([]CourseView, error) {
	out := []CourseView{}
	index := map[uuid.UUID]int{}
	courses := []uuid.UUID{}
	for _, course := range all {
		a, err := s.recordAccess(ctx, c, team, course.Scope)
		if err != nil {
			return nil, err
		}
		if !a.Read || course.ArchivedAt != nil && !a.Manage && !c.privRead {
			continue
		}
		index[course.ID] = len(out)
		courses = append(courses, course.ID)
		out = append(out, CourseView{Course: course, Modules: []ModuleView{}, Can: map[string]bool{
			"manage": a.Manage, "complete": a.InScope && course.ArchivedAt == nil,
		}})
	}
	modules, err := s.store.Modules(ctx, courses, archived)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(modules))
	for _, m := range modules {
		ids = append(ids, m.ID)
	}
	mine, err := s.store.ModulesDone(ctx, ids, &c.id)
	if err != nil {
		return nil, err
	}
	for _, m := range modules {
		v := &out[index[m.CourseID]]
		if m.ArchivedAt != nil && !v.Can["manage"] && !c.privRead {
			continue
		}
		view := ModuleView{Module: m}
		if done := mine[m.ID]; len(done) > 0 {
			view.Mine = &done[0]
			if m.ArchivedAt == nil {
				v.Completed++
			}
		}
		v.Modules = append(v.Modules, view)
	}
	return out, nil
}

// course is a course of groupID the caller reads, with their access: 404
// for any other, and for an archived one to who does not manage it.
func (s *Service) course(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (*caller, identity.WorkspaceGroup, Course, Access, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, Course{}, Access{}, err
	}
	course, err := s.store.GetCourse(ctx, uuid.MustParse(team.ID), id)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, Course{}, Access{}, err
	}
	a, err := s.recordAccess(ctx, c, team, course.Scope)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, Course{}, Access{}, err
	}
	if !a.Read || course.ArchivedAt != nil && !a.Manage && !c.privRead {
		return nil, identity.WorkspaceGroup{}, Course{}, Access{}, ErrNotFound
	}
	return c, team, course, a, nil
}

// courseView answers the course again after a change, without its archived
// modules.
func (s *Service) courseView(ctx context.Context, c *caller, team identity.WorkspaceGroup, id uuid.UUID) (CourseView, error) {
	course, err := s.store.GetCourse(ctx, uuid.MustParse(team.ID), id)
	if err != nil {
		return CourseView{}, err
	}
	views, err := s.courseViews(ctx, c, team, []Course{course}, false)
	if err != nil {
		return CourseView{}, err
	}
	if len(views) == 0 {
		return CourseView{}, ErrNotFound
	}
	return views[0], nil
}

// managedScope reads a request's scope, which the caller must manage.
func (s *Service) managedScope(ctx context.Context, c *caller, team identity.WorkspaceGroup, requested *[]string) ([]string, error) {
	var wanted []string
	if requested != nil {
		wanted = *requested
	}
	scope, err := s.scopeOf(ctx, team, wanted)
	if err != nil {
		return nil, err
	}
	a, err := c.access(ctx, team, scope)
	if err != nil {
		return nil, err
	}
	if !a.Manage {
		return nil, ErrForbidden
	}
	return ids(scope), nil
}

// CreateCourse writes a course for the scope's manager.
func (s *Service) CreateCourse(ctx context.Context, p authz.Principal, groupID string, in CourseInput) (CourseView, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return CourseView{}, err
	}
	scope, err := s.managedScope(ctx, c, team, in.Scope)
	if err != nil {
		return CourseView{}, err
	}
	if in.Archived != nil {
		return CourseView{}, fieldInvalid("archived", "a new course is not archived")
	}
	course, err := in.applyTo(Course{ID: uuid.New(), TeamGroupID: uuid.MustParse(team.ID), Scope: scope, CreatedBy: &c.id, CreatedAt: s.now().UTC()})
	if err != nil {
		return CourseView{}, err
	}
	if err := s.store.CreateCourse(ctx, course); err != nil {
		return CourseView{}, err
	}
	return s.courseView(ctx, c, team, course.ID)
}

// settled runs change again while the record it was decided on changed
// before it was written (errConflict): each time is somebody else's write,
// so it ends.
func settled[T any](change func() (T, error)) (T, error) {
	for {
		if v, err := change(); !errors.Is(err, errConflict) {
			return v, err
		}
	}
}

// UpdateCourse changes a course for its manager, who must manage a new scope
// too. An archived one takes only the archive back. What the input leaves
// out stays as it is when written.
func (s *Service) UpdateCourse(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in CourseInput) (CourseView, error) {
	return settled(func() (CourseView, error) { return s.updateCourse(ctx, p, groupID, id, in) })
}

func (s *Service) updateCourse(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in CourseInput) (CourseView, error) {
	c, team, course, a, err := s.course(ctx, p, groupID, id)
	if err != nil {
		return CourseView{}, err
	}
	if !a.Manage {
		return CourseView{}, ErrForbidden
	}
	if course.ArchivedAt != nil && (in.Archived == nil || *in.Archived) {
		return CourseView{}, problem(http.StatusConflict, CodeCourseArchived, "the course is archived; take the archive back first")
	}
	if in.Scope != nil {
		scope, err := s.managedScope(ctx, c, team, in.Scope)
		if err != nil {
			return CourseView{}, err
		}
		in.Scope = &scope
	}
	if err := s.store.UpdateCourse(ctx, course, in, c.id, s.now().UTC()); err != nil {
		return CourseView{}, err
	}
	return s.courseView(ctx, c, team, id)
}

// CreateModule adds a module to a course, last unless a position is given.
func (s *Service) CreateModule(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in ModuleInput) (CourseView, error) {
	c, team, course, a, err := s.course(ctx, p, groupID, id)
	if err != nil {
		return CourseView{}, err
	}
	if !a.Manage {
		return CourseView{}, ErrForbidden
	}
	if course.ArchivedAt != nil {
		return CourseView{}, problem(http.StatusConflict, CodeCourseArchived, "the course is archived")
	}
	if in.Archived != nil {
		return CourseView{}, fieldInvalid("archived", "a new module is not archived")
	}
	m, err := in.applyTo(Module{ID: uuid.New(), CourseID: course.ID, Position: MaxCourseModules + 1, Completion: CompletionManual, CreatedAt: s.now().UTC()})
	if err != nil {
		return CourseView{}, err
	}
	if err := s.store.CreateModule(ctx, m, c.id); err != nil {
		return CourseView{}, err
	}
	return s.courseView(ctx, c, team, id)
}

// module is a module of groupID with its course, as course reads it.
func (s *Service) module(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (*caller, identity.WorkspaceGroup, Course, Module, Access, error) {
	none := func(err error) (*caller, identity.WorkspaceGroup, Course, Module, Access, error) {
		return nil, identity.WorkspaceGroup{}, Course{}, Module{}, Access{}, err
	}
	// The workspace is decided before the module is looked for.
	if _, _, err := s.open(ctx, p, groupID); err != nil {
		return none(err)
	}
	m, err := s.store.GetModule(ctx, id)
	if err != nil {
		return none(err)
	}
	c, team, course, a, err := s.course(ctx, p, groupID, m.CourseID)
	if err != nil {
		return none(err)
	}
	if m.ArchivedAt != nil && !a.Manage && !c.privRead {
		return none(ErrNotFound)
	}
	return c, team, course, m, a, nil
}

// UpdateModule changes a module for its course's manager. What people
// completed stays, however the module completes from then on.
func (s *Service) UpdateModule(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in ModuleInput) (CourseView, error) {
	return settled(func() (CourseView, error) { return s.updateModule(ctx, p, groupID, id, in) })
}

func (s *Service) updateModule(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in ModuleInput) (CourseView, error) {
	c, team, course, m, a, err := s.module(ctx, p, groupID, id)
	if err != nil {
		return CourseView{}, err
	}
	if !a.Manage {
		return CourseView{}, ErrForbidden
	}
	switch {
	case course.ArchivedAt != nil:
		return CourseView{}, problem(http.StatusConflict, CodeCourseArchived, "the course is archived")
	case m.ArchivedAt != nil && (in.Archived == nil || *in.Archived):
		return CourseView{}, problem(http.StatusConflict, CodeModuleArchived, "the module is archived; take the archive back first")
	}
	if err := s.store.UpdateModule(ctx, course, m, in, c.id, s.now().UTC()); err != nil {
		return CourseView{}, err
	}
	return s.courseView(ctx, c, team, course.ID)
}

// CompleteModule writes the caller's own "Tamamladım", or takes it back
// (done false): a person of the course's scope only, for themself only, on a
// module that completes by hand.
func (s *Service) CompleteModule(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, done bool) (ModuleView, error) {
	c, _, course, m, a, err := s.module(ctx, p, groupID, id)
	if err != nil {
		return ModuleView{}, err
	}
	switch {
	case !a.InScope:
		return ModuleView{}, problem(http.StatusForbidden, CodeNotInScope, "only the people of the course's scope complete its modules")
	case course.ArchivedAt != nil:
		return ModuleView{}, problem(http.StatusConflict, CodeCourseArchived, "the course is archived")
	case m.ArchivedAt != nil:
		return ModuleView{}, problem(http.StatusConflict, CodeModuleArchived, "the module is archived")
	}
	if err := s.store.CompleteModule(ctx, m.ID, c.id, done, s.now().UTC()); err != nil {
		return ModuleView{}, err
	}
	mine, err := s.store.ModulesDone(ctx, []uuid.UUID{m.ID}, &c.id)
	if err != nil {
		return ModuleView{}, err
	}
	out := ModuleView{Module: m}
	if len(mine[m.ID]) > 0 {
		out.Mine = &mine[m.ID][0]
	}
	return out, nil
}

// learners are the people a course of scope is for now: its members, without
// the Leader groups, as a task's are unless it says otherwise.
func (s *Service) learners(ctx context.Context, team identity.WorkspaceGroup, scope []string) (map[uuid.UUID]bool, error) {
	people, err := s.expected(ctx, team, Meeting{Scope: scope}, false)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]bool, len(people))
	for _, p := range people {
		out[p.ID] = true
	}
	return out, nil
}

// CourseProgress answers a course's member × module matrix: to its managers
// and Privileged readers, and of a Sub-team it reaches (scopeID) to who
// manages that Sub-team.
func (s *Service) CourseProgress(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, scopeID string) (CourseProgress, error) {
	c, team, course, a, err := s.course(ctx, p, groupID, id)
	if err != nil {
		return CourseProgress{}, err
	}
	out := CourseProgress{CourseID: course.ID, Title: course.Title, Modules: []ProgressModule{}, People: []LearnerLine{}}
	inside := true
	group := team
	if scopeID != "" {
		_, _, sub, err := s.reportScope(ctx, p, groupID, scopeID)
		if err != nil {
			return CourseProgress{}, err
		}
		if sub != nil {
			reaches, in, err := s.reach(ctx, team, *sub)(course.Scope)
			if err != nil {
				return CourseProgress{}, err
			}
			if !reaches {
				return CourseProgress{}, problem(http.StatusBadRequest, CodeScopeInvalid, "the course is not for this Sub-team")
			}
			ref := refOf(*sub)
			out.Scope, inside, group = &ref, in, *sub
		}
	} else if !a.Manage && !c.privRead {
		return CourseProgress{}, ErrForbidden
	}

	modules, err := s.store.Modules(ctx, []uuid.UUID{course.ID}, false)
	if err != nil {
		return CourseProgress{}, err
	}
	moduleIDs := make([]uuid.UUID, 0, len(modules))
	for _, m := range modules {
		moduleIDs = append(moduleIDs, m.ID)
	}
	done, err := s.store.ModulesDone(ctx, moduleIDs, nil)
	if err != nil {
		return CourseProgress{}, err
	}
	expected, err := s.learners(ctx, team, course.Scope)
	if err != nil {
		return CourseProgress{}, err
	}
	people, err := s.dir.WorkspaceScopeMembers(ctx, group, true, false)
	if err != nil {
		return CourseProgress{}, unavailable(err)
	}
	named := []uuid.UUID{}
	for _, one := range people {
		named = append(named, one.ID)
	}
	for _, rows := range done {
		for _, d := range rows {
			if d.userID != nil {
				named = append(named, *d.userID)
			}
		}
	}
	erasing, err := s.store.Erasing(ctx, named)
	if err != nil {
		return CourseProgress{}, err
	}
	names, err := s.store.People(ctx, named)
	if err != nil {
		return CourseProgress{}, err
	}
	members := map[uuid.UUID]identity.Person{}
	lines := map[uuid.UUID]*LearnerLine{}
	for _, one := range people {
		if erasing[one.ID] {
			continue
		}
		members[one.ID] = one
		if expected[one.ID] {
			lines[one.ID] = &LearnerLine{UserID: one.ID, Expected: true, Modules: map[uuid.UUID]ModuleDone{}}
		}
	}
	for _, m := range modules {
		column := ProgressModule{ID: m.ID, Position: m.Position, Title: m.Title, StartsOn: m.StartsOn, Completion: m.Completion}
		by := map[uuid.UUID]bool{}
		for _, d := range done[m.ID] {
			if d.userID == nil || erasing[*d.userID] {
				if inside {
					column.Others++
				}
				continue
			}
			_, member := members[*d.userID]
			if !member && !inside {
				continue
			}
			line := lines[*d.userID]
			if line == nil {
				line = &LearnerLine{UserID: *d.userID, Former: !member, Modules: map[uuid.UUID]ModuleDone{}}
				lines[*d.userID] = line
			}
			line.Modules[m.ID] = d
			by[*d.userID] = true
			if !line.Expected {
				column.Others++
			}
		}
		for id, line := range lines {
			if line.Expected {
				column.add(by[id])
				line.add(by[id])
			}
		}
		out.Modules = append(out.Modules, column)
	}
	for id, line := range lines {
		line.FirstName, line.LastName = members[id].FirstName, members[id].LastName
		if name, ok := names[id]; ok && name.FirstName+name.LastName != "" {
			line.FirstName, line.LastName = name.FirstName, name.LastName
		}
		out.People = append(out.People, *line)
	}
	order := peopleOrder()
	slices.SortFunc(out.People, func(a, b LearnerLine) int {
		return order(a.UserID, b.UserID, a.FirstName+" "+a.LastName, b.FirstName+" "+b.LastName, a.Former, b.Former)
	})
	return out, nil
}

// checkModule reads the module a task or a resource names: one of the Team,
// not archived, in a course the caller reads; 400 module_invalid otherwise.
func (s *Service) checkModule(ctx context.Context, c *caller, team identity.WorkspaceGroup, id uuid.UUID) error {
	refused := &ProblemError{Status: http.StatusBadRequest, Code: CodeModuleInvalid, Detail: "moduleId is no module of this Team's courses",
		Fields: map[string]any{"field": "moduleId"}}
	m, err := s.store.GetModule(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return refused
	}
	if err != nil {
		return err
	}
	course, err := s.store.GetCourse(ctx, uuid.MustParse(team.ID), m.CourseID)
	if errors.Is(err, ErrNotFound) {
		return refused
	}
	if err != nil {
		return err
	}
	a, err := s.recordAccess(ctx, c, team, course.Scope)
	if err != nil {
		return err
	}
	if !a.Read || m.ArchivedAt != nil || course.ArchivedAt != nil {
		return refused
	}
	return nil
}
