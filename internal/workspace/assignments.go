package workspace

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// AssignmentLine is one person's line in a task's table: their
// assignment with their name and whether the caller reviews it.
type AssignmentLine struct {
	Assignment
	FirstName string `json:"firstName"`
	LastName  string `json:"lastName"`
	// Erased: the person's account is erased. Removed: the line is past
	// the time it names a person. Either way it stays as a count.
	Erased    bool `json:"erased"`
	Removed   bool `json:"removed"`
	CanReview bool `json:"canReview"`
}

// AssignmentDetail is one person's assignment with every version they
// sent, newest first.
type AssignmentDetail struct {
	AssignmentLine
	Submissions []Submission    `json:"submissions"`
	Can         map[string]bool `json:"can"`
}

// names fills the lines' names: core's, else the scope's as Keycloak
// answers them now.
func (s *Service) names(ctx context.Context, lines []AssignmentLine) error {
	var ids []uuid.UUID
	for _, l := range lines {
		if l.UserID != nil {
			ids = append(ids, *l.UserID)
		}
	}
	people, err := s.store.People(ctx, ids)
	if err != nil {
		return err
	}
	for i := range lines {
		l := &lines[i]
		if l.UserID == nil {
			l.Erased, l.Removed = !l.removed, l.removed
			continue
		}
		if person, ok := people[*l.UserID]; ok {
			l.FirstName, l.LastName, l.Erased = person.FirstName, person.LastName, person.Erased
		}
	}
	return nil
}

// ListAssignments answers a task's table: everyone's for its managers and
// Privileged readers, the people of their Sub-teams for a Sub-team's
// Leader; a member reads only their own (Mine), so 403.
func (s *Service) ListAssignments(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) ([]AssignmentLine, error) {
	c, _, t, ta, err := s.task(ctx, p, groupID, id)
	if err != nil {
		return nil, err
	}
	if !ta.reviewsSome() && !c.privRead {
		return nil, ErrForbidden
	}
	all, err := s.store.Assignments(ctx, []uuid.UUID{t.ID})
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	lines := []AssignmentLine{}
	for _, a := range all {
		if !ta.Manage && !c.privRead && (a.UserID == nil || !ta.reviews[*a.UserID]) {
			continue
		}
		a.fill(t, now)
		lines = append(lines, AssignmentLine{Assignment: a, CanReview: a.UserID != nil && ta.reviewer(c, *a.UserID)})
	}
	if err := s.names(ctx, lines); err != nil {
		return nil, err
	}
	slices.SortStableFunc(lines, func(x, y AssignmentLine) int {
		return strings.Compare(strings.ToLower(x.FirstName+" "+x.LastName), strings.ToLower(y.FirstName+" "+y.LastName))
	})
	return lines, nil
}

// assignment is person's assignment of a task the caller reads, when the
// caller is that person, reviews them, or is a Privileged reader: 404
// for anyone else, as for none.
func (s *Service) assignment(ctx context.Context, p authz.Principal, groupID string, id, person uuid.UUID) (*caller, identity.WorkspaceGroup, Task, taskAccess, Assignment, error) {
	c, team, t, ta, err := s.task(ctx, p, groupID, id)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, Task{}, taskAccess{}, Assignment{}, err
	}
	if person != c.id && !ta.reviewer(c, person) && !c.privRead {
		return nil, identity.WorkspaceGroup{}, Task{}, taskAccess{}, Assignment{}, ErrNotFound
	}
	a, err := s.store.Assignment(ctx, t.ID, person)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, Task{}, taskAccess{}, Assignment{}, err
	}
	a.fill(t, s.now().UTC())
	return c, team, t, ta, a, nil
}

// GetAssignment answers one person's assignment with every version.
func (s *Service) GetAssignment(ctx context.Context, p authz.Principal, groupID string, id, person uuid.UUID) (AssignmentDetail, error) {
	c, team, t, ta, a, err := s.assignment(ctx, p, groupID, id, person)
	if err != nil {
		return AssignmentDetail{}, err
	}
	return s.detail(ctx, c, team, t, ta, a)
}

func (s *Service) detail(ctx context.Context, c *caller, team identity.WorkspaceGroup, t Task, ta taskAccess, a Assignment) (AssignmentDetail, error) {
	self := a.UserID != nil && *a.UserID == c.id
	if self {
		if err := s.markSubmit(ctx, team, t, &a, c.id); err != nil {
			return AssignmentDetail{}, err
		}
	}
	lines := []AssignmentLine{{Assignment: a, CanReview: a.UserID != nil && ta.reviewer(c, *a.UserID)}}
	if err := s.names(ctx, lines); err != nil {
		return AssignmentDetail{}, err
	}
	subs, err := s.store.Submissions(ctx, a.ID)
	if err != nil {
		return AssignmentDetail{}, err
	}
	return AssignmentDetail{AssignmentLine: lines[0], Submissions: subs, Can: map[string]bool{
		"submit":  self && a.CanSubmit != nil && *a.CanSubmit,
		"review":  lines[0].CanReview && t.open(),
		"comment": (self || lines[0].CanReview) && t.open(),
	}}, nil
}

// submittable refuses a submission of a: excused, accepted, or past its
// close.
func submittable(t Task, a Assignment, now time.Time) error {
	switch a.Status {
	case AssignmentExcused:
		return problem(http.StatusConflict, CodeAssignmentExcused, "the person is excused from this task")
	case AssignmentAccepted:
		return problem(http.StatusConflict, CodeAssignmentAccepted, "the submission is accepted already")
	}
	if end := closeOf(t, a.extendedTo); end != nil && now.After(*end) {
		return problem(http.StatusConflict, CodeSubmissionClosed, "the task's submissions are closed")
	}
	return nil
}

// submitRefusal is why person may not send a version of a now, nil when
// they may: the task not published or archived, excused, accepted, past
// their close, or no longer in the task's scope (ADR 0096: one's
// own work only inside the scope). fresh reads that scope as taskExpected
// does. err is Keycloak that cannot be read.
func (s *Service) submitRefusal(ctx context.Context, team identity.WorkspaceGroup, t Task, a Assignment, person uuid.UUID, now time.Time, fresh bool) (*ProblemError, error) {
	if !t.open() {
		return &ProblemError{Status: http.StatusConflict, Code: CodeTaskNotOpen, Detail: "the task is not published or is archived"}, nil
	}
	if err := submittable(t, a, now); err != nil {
		var refused *ProblemError
		errors.As(err, &refused)
		return refused, nil
	}
	expected, err := s.taskExpected(ctx, team, t, fresh)
	if err != nil {
		return nil, err
	}
	if !containsID(expected, person) {
		return &ProblemError{Status: http.StatusForbidden, Code: CodeNotInScope, Detail: "you are no longer in the task's scope"}, nil
	}
	return nil, nil
}

// markSubmit fills the caller's own assignment's canSubmit and
// submitRefusal.
func (s *Service) markSubmit(ctx context.Context, team identity.WorkspaceGroup, t Task, a *Assignment, person uuid.UUID) error {
	refused, err := s.submitRefusal(ctx, team, t, *a, person, s.now().UTC(), false)
	if err != nil {
		return err
	}
	can := refused == nil
	a.CanSubmit = &can
	if refused != nil {
		a.SubmitRefusal = refused.Code
	}
	return nil
}

// Submit writes the caller's next version (ADR 0096): the task's
// kind, before its close (the person's extension moves it), not when
// excused or accepted. Late is frozen now: past the person's due. Each
// file must be a team_submission Media the caller uploaded, linked to
// nothing but this assignment's own versions.
func (s *Service) Submit(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in SubmissionInput) (AssignmentDetail, error) {
	c, team, t, ta, err := s.task(ctx, p, groupID, id)
	if err != nil {
		return AssignmentDetail{}, err
	}
	if !t.open() {
		return AssignmentDetail{}, problem(http.StatusConflict, CodeTaskNotOpen, "the task is not published or is archived")
	}
	a, err := s.store.Assignment(ctx, t.ID, c.id)
	if errors.Is(err, ErrNotFound) {
		return AssignmentDetail{}, problem(http.StatusForbidden, CodeNotAssigned, "the task has no assignment of yours")
	}
	if err != nil {
		return AssignmentDetail{}, err
	}
	now := s.now().UTC()
	if refused, err := s.submitRefusal(ctx, team, t, a, c.id, now, false); err != nil {
		return AssignmentDetail{}, err
	} else if refused != nil {
		return AssignmentDetail{}, refused
	}
	checked, err := in.check(t.SubmissionType)
	if err != nil {
		return AssignmentDetail{}, err
	}
	for _, file := range checked.Files {
		if err := s.checkFile(ctx, c, file, media.PurposeTeamSubmission, media.RoleTeamSubmission); err != nil {
			return AssignmentDetail{}, err
		}
	}
	late := now.After(dueOf(t, a.extendedTo))
	_, err = s.store.Submit(ctx, a.ID, t.SubmissionType, checked, late, now)
	var state errAssignmentState
	switch {
	case errors.As(err, &state):
		return AssignmentDetail{}, submittable(t, Assignment{Status: state.status}, now)
	case errors.Is(err, errFileTaken):
		return AssignmentDetail{}, fileInvalid()
	case err != nil:
		return AssignmentDetail{}, err
	}
	if a, err = s.store.Assignment(ctx, t.ID, c.id); err != nil {
		return AssignmentDetail{}, err
	}
	a.fill(t, now)
	return s.detail(ctx, c, team, t, ta, a)
}

// fileInvalid is the one answer for every file the caller may not use.
func fileInvalid() error {
	return problem(http.StatusUnprocessableEntity, CodeFileInvalid, "a file is not one you uploaded for this")
}

// checkFile refuses a file the caller may not send: no such Media, not of
// purpose, not theirs, or one that cannot be linked in role. Each is the
// same 422 file_invalid, so the answer tells nothing of another's Media.
func (s *Service) checkFile(ctx context.Context, c *caller, id uuid.UUID, purpose string, role media.Role) error {
	refused := fileInvalid()
	if s.files == nil {
		return refused
	}
	m, err := s.files.Store.Get(ctx, id)
	if errors.Is(err, media.ErrNotFound) {
		return refused
	}
	if err != nil {
		return err
	}
	if m.Purpose != purpose || m.UploadedBy != c.id {
		return refused
	}
	if err := s.files.Linker.CheckLink(ctx, id, role); err != nil {
		var link *media.LinkRefusal
		if errors.As(err, &link) {
			return refused
		}
		return err
	}
	return nil
}

// extensionDue reads a person's own due: a time ahead and not before the
// task's due (400 otherwise; an extension only moves forward).
func extensionDue(t Task, due time.Time, now time.Time) (time.Time, error) {
	due = due.UTC().Truncate(time.Minute)
	if !due.After(now) || due.Before(t.DueAt) {
		return time.Time{}, invalid("dueAt")
	}
	return due, nil
}

// Review accepts or returns a person's last version (their reviewer only:
// the scope's manager, or the Leader of their Sub-team; DK writes
// nothing), with a comment and, when the task has a maximum, a score. The
// review names the version the reviewer opened: a newer one came meanwhile
// is 409 submission_changed. A return may give the person their own new
// due in the same step (dueAt, as PATCH …/assignments/{userId}).
func (s *Service) Review(ctx context.Context, p authz.Principal, groupID string, id, person uuid.UUID, in ReviewInput) (AssignmentDetail, error) {
	c, _, t, ta, a, err := s.assignment(ctx, p, groupID, id, person)
	if err != nil {
		return AssignmentDetail{}, err
	}
	if !ta.reviewer(c, person) {
		return AssignmentDetail{}, ErrForbidden
	}
	if !t.open() {
		return AssignmentDetail{}, problem(http.StatusConflict, CodeTaskNotOpen, "the task is not published or is archived")
	}
	comment := cleanText(in.Comment, true)
	now := s.now().UTC()
	switch {
	case in.Version < 1:
		return AssignmentDetail{}, invalid("version")
	case in.Decision != DecisionAccept && in.Decision != DecisionReturn:
		return AssignmentDetail{}, invalid("decision")
	case utf8.RuneCountInString(comment) > MaxComment:
		return AssignmentDetail{}, invalid("comment")
	case in.Score != nil && (t.MaxScore == nil || *in.Score < 0 || *in.Score > *t.MaxScore):
		return AssignmentDetail{}, invalid("score")
	case in.DueAt != nil && in.Decision != DecisionReturn:
		return AssignmentDetail{}, invalid("dueAt")
	}
	var extension *time.Time
	if in.DueAt != nil {
		due, err := extensionDue(t, *in.DueAt, now)
		if err != nil {
			return AssignmentDetail{}, err
		}
		extension = &due
	}
	err = s.store.Review(ctx, a.ID, in.Version, in.Decision, in.Score, comment, extension, c.id, now)
	var state errAssignmentState
	switch {
	case errors.As(err, &state):
		return AssignmentDetail{}, problem(http.StatusConflict, CodeNotSubmitted, "there is no submission to review")
	case errors.Is(err, errSubmissionChanged):
		return AssignmentDetail{}, problem(http.StatusConflict, CodeSubmissionChanged, "a newer version came after the one reviewed; open it again")
	}
	if err != nil {
		return AssignmentDetail{}, err
	}
	return s.GetAssignment(ctx, p, groupID, id, person)
}

// UpdateAssignment gives a person their own due (an extension: ahead and
// not before the task's due; null takes it back) or excuses them, or takes
// the excuse back: their reviewer only.
func (s *Service) UpdateAssignment(ctx context.Context, p authz.Principal, groupID string, id, person uuid.UUID, in AssignmentInput) (AssignmentDetail, error) {
	c, _, t, ta, a, err := s.assignment(ctx, p, groupID, id, person)
	if err != nil {
		return AssignmentDetail{}, err
	}
	if !ta.reviewer(c, person) {
		return AssignmentDetail{}, ErrForbidden
	}
	if !t.open() {
		return AssignmentDetail{}, problem(http.StatusConflict, CodeTaskNotOpen, "the task is not published or is archived")
	}
	if !in.DueAt.Set && in.Excused == nil {
		return AssignmentDetail{}, invalid("")
	}
	now := s.now().UTC()
	if in.DueAt.Value != nil {
		due, err := extensionDue(t, *in.DueAt.Value, now)
		if err != nil {
			return AssignmentDetail{}, err
		}
		in.DueAt.Value = &due
	}
	if err := s.store.UpdateAssignment(ctx, a.ID, in.DueAt, in.Excused, c.id, now); err != nil {
		return AssignmentDetail{}, err
	}
	return s.GetAssignment(ctx, p, groupID, id, person)
}

// Extensions is POST …/tasks/{id}/extensions's answer.
type Extensions struct {
	Updated int       `json:"updated"`
	DueAt   time.Time `json:"dueAt"`
}

// Extend gives everyone of the task who has not submitted (assigned, in
// the scope) a new due at once (the task's managers): AIR LAB's
// "reassign" without a copy of the task. The due is ahead and after the
// task's own (400 otherwise); it moves nobody's due earlier, so a person
// whose own due is later keeps it.
func (s *Service) Extend(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in ExtensionInput) (Extensions, error) {
	c, _, t, ta, err := s.task(ctx, p, groupID, id)
	if err != nil {
		return Extensions{}, err
	}
	if !ta.Manage {
		return Extensions{}, ErrForbidden
	}
	if !t.open() {
		return Extensions{}, problem(http.StatusConflict, CodeTaskNotOpen, "the task is not published or is archived")
	}
	now := s.now().UTC()
	if in.DueAt == nil || !in.DueAt.After(now) || !in.DueAt.After(t.DueAt) {
		return Extensions{}, invalid("dueAt")
	}
	due := in.DueAt.UTC().Truncate(time.Minute)
	n, err := s.store.ExtendMissing(ctx, t.ID, due, c.id, now)
	if err != nil {
		return Extensions{}, err
	}
	return Extensions{Updated: n, DueAt: due}, nil
}

// Comments answers the conversation under a person's assignment: the
// person, their reviewers and Privileged readers read it.
func (s *Service) Comments(ctx context.Context, p authz.Principal, groupID string, id, person uuid.UUID) ([]Comment, error) {
	_, _, _, _, a, err := s.assignment(ctx, p, groupID, id, person)
	if err != nil {
		return nil, err
	}
	comments, err := s.store.Comments(ctx, a.ID)
	if err != nil {
		return nil, err
	}
	return s.commentNames(ctx, comments)
}

func (s *Service) commentNames(ctx context.Context, comments []Comment) ([]Comment, error) {
	var ids []uuid.UUID
	for _, c := range comments {
		if c.AuthorID != nil {
			ids = append(ids, *c.AuthorID)
		}
	}
	people, err := s.store.People(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range comments {
		c := &comments[i]
		if c.AuthorID == nil {
			c.Erased = true
			continue
		}
		if person, ok := people[*c.AuthorID]; ok {
			c.FirstName, c.LastName, c.Erased = person.FirstName, person.LastName, person.Erased
		}
	}
	return comments, nil
}

// AddComment writes to the conversation: the person or their reviewer
// (DK reads only).
func (s *Service) AddComment(ctx context.Context, p authz.Principal, groupID string, id, person uuid.UUID, body string) (Comment, error) {
	c, _, t, ta, a, err := s.assignment(ctx, p, groupID, id, person)
	if err != nil {
		return Comment{}, err
	}
	if person != c.id && !ta.reviewer(c, person) {
		return Comment{}, ErrForbidden
	}
	if !t.open() {
		return Comment{}, problem(http.StatusConflict, CodeTaskNotOpen, "the task is not published or is archived")
	}
	body = cleanText(body, true)
	if body == "" || utf8.RuneCountInString(body) > MaxComment {
		return Comment{}, invalid("body")
	}
	comment, err := s.store.AddComment(ctx, a.ID, c.id, body, s.now().UTC())
	if err != nil {
		return Comment{}, err
	}
	named, err := s.commentNames(ctx, []Comment{comment})
	if err != nil {
		return Comment{}, err
	}
	return named[0], nil
}

// FileLink gives the caller a read link to a file of person's submissions
// (the person, their reviewers, Privileged readers): only once its malware
// scan found it clean, and every link and open is in the access log.
func (s *Service) FileLink(ctx context.Context, p authz.Principal, groupID string, id, person, mediaID uuid.UUID) (media.ReadLink, error) {
	c, _, _, _, a, err := s.assignment(ctx, p, groupID, id, person)
	if err != nil {
		return media.ReadLink{}, err
	}
	found, err := s.store.FileOfAssignment(ctx, a.ID, mediaID)
	if err != nil {
		return media.ReadLink{}, err
	}
	if !found || s.files == nil || s.files.Links == nil {
		return media.ReadLink{}, ErrNotFound
	}
	link, err := s.files.Links.IssueCoreReadLink(ctx, mediaID, media.PurposeTeamSubmission, c.id)
	if errors.Is(err, media.ErrNotFound) {
		return media.ReadLink{}, ErrNotFound
	}
	return link, err
}
