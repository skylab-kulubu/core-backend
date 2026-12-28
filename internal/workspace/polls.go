package workspace

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// PollQuery narrows a list (GET …/polls).
type PollQuery struct {
	// Status keeps the open or the closed ones; empty keeps both.
	Status   PollStatus
	SeasonID *uuid.UUID
	// Scope keeps the polls whose scope names this Group (the whole Team:
	// the Team's id).
	Scope    string
	Archived bool
}

// ListPolls lists the polls of groupID the caller reads, the last to close
// first.
func (s *Service) ListPolls(ctx context.Context, p authz.Principal, groupID string, q PollQuery) ([]PollView, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return nil, err
	}
	all, err := s.store.ListPolls(ctx, PollFilter{Team: uuid.MustParse(team.ID), Status: q.Status, SeasonID: q.SeasonID, Archived: q.Archived, Now: s.now().UTC()})
	if err != nil {
		return nil, err
	}
	if q.Scope != "" {
		all = slices.DeleteFunc(all, func(p Poll) bool {
			return q.Scope == team.ID && len(p.Scope) > 0 || q.Scope != team.ID && !slices.Contains(p.Scope, q.Scope)
		})
	}
	return s.pollViews(ctx, c, team, all)
}

// pollViews are the polls the caller reads, as they see them.
func (s *Service) pollViews(ctx context.Context, c *caller, team identity.WorkspaceGroup, all []Poll) ([]PollView, error) {
	out := []PollView{}
	now := s.now().UTC()
	decided := map[string]Access{}
	for _, poll := range all {
		key := strings.Join(poll.Scope, ",")
		a, ok := decided[key]
		if !ok {
			var err error
			if a, err = s.recordAccess(ctx, c, team, poll.Scope); err != nil {
				return nil, err
			}
			decided[key] = a
		}
		if a.Read {
			out = append(out, viewOfPoll(c, poll, a, now))
		}
	}
	if len(out) == 0 {
		return out, nil
	}
	ids := make([]uuid.UUID, 0, len(out))
	for _, v := range out {
		ids = append(ids, v.ID)
	}
	options, err := s.store.PollOptions(ctx, ids, c.id)
	if err != nil {
		return nil, err
	}
	voters, err := s.store.PollVoters(ctx, ids)
	if err != nil {
		return nil, err
	}
	var proposers []uuid.UUID
	for _, o := range options {
		if o.ProposedBy.UserID != nil && !containsID(proposers, *o.ProposedBy.UserID) {
			proposers = append(proposers, *o.ProposedBy.UserID)
		}
	}
	people, err := s.store.People(ctx, proposers)
	if err != nil {
		return nil, err
	}
	for i := range out {
		v := &out[i]
		v.Voters = voters[v.ID]
		if v.voters != nil {
			v.Voters = *v.voters
		}
		for _, o := range options {
			if o.pollID != v.ID {
				continue
			}
			if who := &o.ProposedBy; who.UserID == nil {
				who.Erased = true
			} else {
				person := people[*who.UserID]
				who.FirstName, who.LastName, who.Erased = person.FirstName, person.LastName, person.Erased
			}
			if v.ResultsVisible {
				o.Result.scoreBy(v.Weights)
			} else {
				o.Result = nil
			}
			if !v.Can["manage"] && !c.privRead {
				o.TaskID = nil
			}
			v.Options = append(v.Options, o)
		}
		rank(v.Options, v.ResultsVisible)
	}
	return out, nil
}

func viewOfPoll(c *caller, poll Poll, a Access, now time.Time) PollView {
	closed := poll.closedBy(now)
	poll.Status = PollOpen
	if closed {
		poll.Status = PollClosed
		if poll.ClosedAt == nil {
			// The job writes the same time at its next run.
			at := poll.ClosesAt
			poll.ClosedAt = &at
		}
	}
	vote := a.InScope && c.person && !closed && poll.ArchivedAt == nil
	return PollView{
		Poll: poll, ResultsVisible: closed || poll.ResultVisibility == ResultsLive, Options: []PollOption{},
		Can: map[string]bool{
			"manage": a.Manage, "vote": vote,
			"addOption": !closed && poll.ArchivedAt == nil && (a.Manage || vote && poll.MembersMayAdd),
		},
	}
}

// poll is a poll of groupID the caller reads, with their access.
func (s *Service) poll(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (*caller, identity.WorkspaceGroup, Poll, Access, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, Poll{}, Access{}, err
	}
	poll, err := s.store.GetPoll(ctx, uuid.MustParse(team.ID), id)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, Poll{}, Access{}, err
	}
	a, err := s.recordAccess(ctx, c, team, poll.Scope)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, Poll{}, Access{}, err
	}
	if !a.Read {
		return nil, identity.WorkspaceGroup{}, Poll{}, Access{}, ErrNotFound
	}
	return c, team, poll, a, nil
}

// managePoll is a poll of groupID the caller manages.
func (s *Service) managePoll(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (*caller, identity.WorkspaceGroup, Poll, error) {
	c, team, poll, a, err := s.poll(ctx, p, groupID, id)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, Poll{}, err
	}
	if !a.Manage {
		return nil, identity.WorkspaceGroup{}, Poll{}, ErrForbidden
	}
	return c, team, poll, nil
}

// GetPoll answers a poll the caller reads.
func (s *Service) GetPoll(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (PollView, error) {
	c, team, poll, _, err := s.poll(ctx, p, groupID, id)
	if err != nil {
		return PollView{}, err
	}
	views, err := s.pollViews(ctx, c, team, []Poll{poll})
	if err != nil {
		return PollView{}, err
	}
	if len(views) == 0 {
		return PollView{}, ErrNotFound
	}
	return views[0], nil
}

// CreatePoll opens a poll for the scope's manager, with its first options.
func (s *Service) CreatePoll(ctx context.Context, p authz.Principal, groupID string, in PollInput) (PollView, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return PollView{}, err
	}
	var requested []string
	if in.Scope != nil {
		requested = *in.Scope
	}
	scope, err := s.scopeOf(ctx, team, requested)
	if err != nil {
		return PollView{}, err
	}
	a, err := c.access(ctx, team, scope)
	if err != nil {
		return PollView{}, err
	}
	if !a.Manage {
		return PollView{}, ErrForbidden
	}
	switch {
	case in.Kind == nil:
		return PollView{}, fieldRequired("kind")
	case *in.Kind != PollIdeas && *in.Kind != PollSingle && *in.Kind != PollMulti:
		return PollView{}, fieldInvalid("kind", "kind is ideas, single or multi")
	case in.ClosesAt == nil:
		return PollView{}, fieldRequired("closesAt")
	case in.Outcome != nil:
		return PollView{}, fieldInvalid("outcome", "the outcome is written once the poll closed")
	}
	now := s.now().UTC()
	base := Poll{
		ID: uuid.New(), TeamGroupID: uuid.MustParse(team.ID), Kind: *in.Kind, MembersMayAdd: *in.Kind == PollIdeas,
		ResultVisibility: ResultsLive, CreatedBy: &c.id, CreatedAt: now, Scope: ids(scope),
	}
	if base.Kind == PollIdeas {
		w := DefaultWeights
		base.Weights = &w
	}
	poll, err := in.applyTo(base, now)
	if err != nil {
		return PollView{}, err
	}
	options, err := checkOptions(poll, in.Options)
	if err != nil {
		return PollView{}, err
	}
	seasons, err := s.seasons.List(ctx, false)
	if err != nil {
		return PollView{}, err
	}
	poll.SeasonID = seasonFor(seasons, now)
	if err := s.store.CreatePoll(ctx, poll, options, c.id); err != nil {
		return PollView{}, err
	}
	return s.GetPoll(ctx, p, groupID, poll.ID)
}

// UpdatePoll changes an open poll's settings, or a closed poll's outcome.
func (s *Service) UpdatePoll(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in PollInput) (PollView, error) {
	c, _, poll, err := s.managePoll(ctx, p, groupID, id)
	if err != nil {
		return PollView{}, err
	}
	switch {
	case in.Kind != nil:
		return PollView{}, fieldInvalid("kind", "a poll keeps its kind")
	case in.Scope != nil:
		return PollView{}, fieldInvalid("scope", "a poll keeps its scope")
	case in.Options != nil:
		return PollView{}, fieldInvalid("options", "options are added on their own")
	case in.Outcome != nil && in.settings():
		return PollView{}, fieldInvalid("outcome", "the outcome is written on its own, once the poll closed")
	}
	now := s.now().UTC()
	if in.Outcome != nil {
		outcome, err := cleanOutcome(*in.Outcome)
		if err != nil {
			return PollView{}, err
		}
		if err := s.store.WriteOutcome(ctx, poll.ID, outcome, c.id, now); err != nil {
			return PollView{}, err
		}
		return s.GetPoll(ctx, p, groupID, id)
	}
	if err := s.store.UpdatePoll(ctx, poll.ID, c.id, now, func(stored Poll) (Poll, error) { return in.applyTo(stored, now) }); err != nil {
		return PollView{}, err
	}
	return s.GetPoll(ctx, p, groupID, id)
}

// AddOption adds an option to an open poll: its managers, and the people of
// its scope while it lets them.
func (s *Service) AddOption(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in PollOptionInput) (PollView, error) {
	c, _, poll, a, err := s.poll(ctx, p, groupID, id)
	if err != nil {
		return PollView{}, err
	}
	if !a.Manage && !a.InScope {
		return PollView{}, ErrForbidden
	}
	o, err := in.check("")
	if err != nil {
		return PollView{}, err
	}
	if err := s.store.AddOption(ctx, poll.ID, o, c.id, a.Manage, s.now().UTC()); err != nil {
		return PollView{}, err
	}
	return s.GetPoll(ctx, p, groupID, id)
}

// RemoveOption takes an option out of an open poll for its managers; the
// votes on it no longer count.
func (s *Service) RemoveOption(ctx context.Context, p authz.Principal, groupID string, id, option uuid.UUID) error {
	c, _, poll, err := s.managePoll(ctx, p, groupID, id)
	if err != nil {
		return err
	}
	return s.store.RemoveOption(ctx, poll.ID, option, c.id, s.now().UTC())
}

// Vote writes the caller's own vote on an option of an open poll, or takes
// it back: a person of its scope only, for themself only. On a single choice
// it takes the place of the one before.
func (s *Service) Vote(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in VoteInput) (PollView, error) {
	c, _, poll, a, err := s.poll(ctx, p, groupID, id)
	if err != nil {
		return PollView{}, err
	}
	if !a.InScope {
		return PollView{}, problem(http.StatusForbidden, CodeNotInScope, "only the people of the poll's scope vote")
	}
	if err := in.check(poll.Kind); err != nil {
		return PollView{}, err
	}
	if err := s.store.Vote(ctx, poll.ID, *in.OptionID, c.id, in.Value.Value, s.now().UTC()); err != nil {
		return PollView{}, err
	}
	return s.GetPoll(ctx, p, groupID, id)
}

// ClosePoll closes an open poll before its date, with what was decided.
func (s *Service) ClosePoll(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in CloseInput) (PollView, error) {
	c, _, poll, err := s.managePoll(ctx, p, groupID, id)
	if err != nil {
		return PollView{}, err
	}
	outcome, err := cleanOutcome(in.Outcome)
	if err != nil {
		return PollView{}, err
	}
	if err := s.store.ClosePoll(ctx, poll.ID, outcome, c.id, s.now().UTC()); err != nil {
		return PollView{}, err
	}
	return s.GetPoll(ctx, p, groupID, id)
}

// ArchivePoll archives a poll or takes the archive back.
func (s *Service) ArchivePoll(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, archived bool) (PollView, error) {
	c, _, poll, err := s.managePoll(ctx, p, groupID, id)
	if err != nil {
		return PollView{}, err
	}
	if err := s.store.SetPollArchived(ctx, poll.ID, archived, c.id, s.now().UTC()); err != nil {
		return PollView{}, err
	}
	return s.GetPoll(ctx, p, groupID, id)
}

// OptionToTask makes an option of a closed poll a draft task of the poll's
// scope, once: its manager adds who it is for and publishes it as any task.
func (s *Service) OptionToTask(ctx context.Context, p authz.Principal, groupID string, id, option uuid.UUID, in OptionTaskInput) (TaskView, error) {
	c, _, poll, err := s.managePoll(ctx, p, groupID, id)
	if err != nil {
		return TaskView{}, err
	}
	if in.DueAt == nil || in.DueAt.IsZero() {
		return TaskView{}, fieldRequired("dueAt")
	}
	now := s.now().UTC()
	t := Task{
		ID: uuid.New(), TeamGroupID: poll.TeamGroupID, DueAt: in.DueAt.UTC().Truncate(time.Minute), SubmissionType: SubmitNone,
		Status: TaskDraft, Scope: poll.Scope, CreatedBy: &c.id, CreatedAt: now,
	}
	if !t.DueAt.After(now) {
		return TaskView{}, problem(http.StatusConflict, CodeTaskDuePassed, "the task's due has passed")
	}
	seasons, err := s.seasons.List(ctx, false)
	if err != nil {
		return TaskView{}, err
	}
	t.SeasonID = seasonFor(seasons, t.DueAt)
	if err := s.store.OptionToTask(ctx, poll.ID, option, t, now); err != nil {
		return TaskView{}, err
	}
	return s.GetTask(ctx, p, groupID, t.ID)
}

// taskFromOption fills t with o's text: its link under the description.
func taskFromOption(t Task, o PollOption) Task {
	t.Title, t.Description = o.Title, o.Description
	if o.Link != "" {
		t.Description = strings.TrimSpace(t.Description + "\n\n" + o.Link)
	}
	return t
}

// WorkPoll is an open poll in "İşlerim", with its Team.
type WorkPoll struct {
	ID       uuid.UUID `json:"id"`
	Title    string    `json:"title"`
	Kind     PollKind  `json:"kind"`
	ClosesAt time.Time `json:"closesAt"`
	// Voted: the caller voted in it.
	Voted bool    `json:"voted"`
	Team  TeamRef `json:"team"`
}

// workPolls are team's open polls whose scope the caller is in.
func (s *Service) workPolls(ctx context.Context, c *caller, team identity.WorkspaceGroup, now time.Time) ([]WorkPoll, error) {
	all, err := s.store.ListPolls(ctx, PollFilter{Team: uuid.MustParse(team.ID), Status: PollOpen, Now: now})
	if err != nil || len(all) == 0 {
		return nil, err
	}
	views, err := s.pollViews(ctx, c, team, all)
	if err != nil {
		return nil, err
	}
	var out []WorkPoll
	for _, v := range views {
		if v.Can["vote"] {
			voted := slices.ContainsFunc(v.Options, func(o PollOption) bool { return o.Mine != nil })
			out = append(out, WorkPoll{ID: v.ID, Title: v.Title, Kind: v.Kind, ClosesAt: v.ClosesAt, Voted: voted, Team: refOf(team)})
		}
	}
	return out, nil
}
