package competition

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

var (
	// ErrJudgeAssigned is a person who already judges the Competition.
	ErrJudgeAssigned = errors.New("competition: already a judge")
	// ErrJudgeStillAssigned is leaving out what a judge gave who may still
	// score.
	ErrJudgeStillAssigned = errors.New("competition: the judge is still assigned")
	// ErrJudgeNotFound is a judge who is not the Competition's now.
	ErrJudgeNotFound = errors.New("competition: not a judge")
	// ErrJudgingEnded is judging a Competition whose Event ended 30 days ago,
	// when its staff's rights end too (staffExpiry).
	ErrJudgingEnded = errors.New("competition: judging has ended")
)

const (
	// ErrJudgeNoAccount is a person without an active account in core.
	ErrJudgeNoAccount InvalidReason = "judge_no_account"
	// ErrJudgeStages is a Stage to judge that is not the Competition's, or
	// the same one twice.
	ErrJudgeStages InvalidReason = "judge_stages_invalid"
)

// Judge is a person who scores what the Entrants handed in for a Stage judges
// score (docs/competition-judging.md).
type Judge struct {
	// ID is the assignment, which a score and the history name.
	ID uuid.UUID `json:"id"`
	// UserID is the person; absent once nothing says who it was: their account
	// is erased, or 90 days passed after the Event.
	UserID *uuid.UUID `json:"userId,omitempty"`
	// Name is their name now, "Silinmiş kullanıcı" without a UserID.
	Name string `json:"name" example:"Ada Lovelace"`
	// StageIDs are the Stages they judge; empty for every Stage judges score.
	StageIDs   []uuid.UUID `json:"stageIds"`
	AssignedAt time.Time   `json:"assignedAt"`
	// AssignedBy assigned them; absent once that account is erased.
	AssignedBy     *uuid.UUID `json:"assignedBy,omitempty"`
	AssignedByName string     `json:"assignedByName" example:"Ayşe Işık"`
	// RevokedAt is when they were taken off. Their scores stay and count.
	RevokedAt *time.Time `json:"revokedAt,omitempty"`
	// ScoresExcludedAt is since when an organizer leaves what they gave out of
	// the scores, whether they judge again or not; absent when it counts, and
	// for whoever competes.
	ScoresExcludedAt *time.Time `json:"scoresExcludedAt,omitempty"`
}

// name fills the names j is shown with; a zero assigner is one without an
// account.
func (j *Judge) name(person, assigner user.User) {
	j.Name = actorName(person.AccountState, person.FirstName, person.LastName)
	j.AssignedByName = actorName(assigner.AccountState, assigner.FirstName, assigner.LastName)
	if assigner.AccountState != user.AccountActive {
		j.AssignedBy = nil
	}
}

// JudgeInput is whom to assign, and to which Stages: none for every one.
type JudgeInput struct {
	UserID   uuid.UUID   `json:"userId"`
	StageIDs []uuid.UUID `json:"stageIds,omitempty"`
} //	@name	CompetitionJudgeRequest

// JudgeCandidate is a person an organizer may assign as a judge.
type JudgeCandidate struct {
	UserID uuid.UUID `json:"userId"`
	Name   string    `json:"name" example:"Ada Lovelace"`
	// Email is masked: a Member's school e-mail, absent without one, or the
	// address that was searched for.
	Email string `json:"email,omitempty" example:"a***@std.yildiz.edu.tr"`
	// Judge is whether they already judge the Competition.
	Judge bool `json:"judge"`
}

// JudgeStore keeps the judges. One is assigned and taken off, each with its
// row in the Competition's lifecycle record; the row is not deleted.
type JudgeStore interface {
	// Judges are the Competition's judges, the longest assigned first, then
	// the ones taken off who gave a score, left out or not.
	Judges(ctx context.Context, competitionID uuid.UUID) ([]Judge, error)
	// AssignJudge makes the person a judge, again when they were taken off,
	// and answers with the assignment: ErrNotFound for an archived
	// Competition, ErrStatus for a cancelled one, ErrJudgeNoAccount,
	// ErrJudgeAssigned.
	AssignJudge(ctx context.Context, competitionID uuid.UUID, in JudgeInput, by audit.Actor) (uuid.UUID, error)
	// RevokeJudge takes the judge off (ErrJudgeNotFound).
	RevokeJudge(ctx context.Context, competitionID, judgeID uuid.UUID, by audit.Actor) error
	// ExcludeScores leaves what a judge who was taken off gave out of the
	// scores, or takes it back in, with the reason in the lifecycle record; done
	// again, it changes nothing. ErrJudgeStillAssigned, ErrJudgeNotFound,
	// ErrStatus, ErrCompetesHere for an active Entrant, ErrResultPublished once
	// there is a result.
	ExcludeScores(ctx context.Context, competitionID, judgeID uuid.UUID, excluded bool, reason string, by audit.Actor) error

	JudgeQueues
	// Progress is the Stage's, for a reader who is no Entrant of the
	// Competition (ErrCompetesHere); ErrStageNotFound for one judges do not
	// score.
	Progress(ctx context.Context, competitionID, stageID, reader uuid.UUID) (JudgingProgress, error)

	// Queue is what the person has to judge now, JudgesNow whether there is a
	// Competition they judge.
	Queue(ctx context.Context, person uuid.UUID) ([]JudgingCompetition, error)
	JudgesNow(ctx context.Context, person uuid.UUID) (bool, error)
	// Submission is a version in the person's queue. ErrNotFound when they do
	// not judge that Entrant there, ErrSubmissionChanged when they do but this
	// version is not to be scored any more; ErrStatus, ErrResultPublished and
	// ErrJudgingEnded once nobody judges the Competition.
	Submission(ctx context.Context, person, submissionID uuid.UUID) (JudgingView, error)
	// Score keeps what the person gives a version, and what they gave before
	// as revoked. It refuses as Submission does, and what the Stage does not
	// take (an InvalidReason, ErrPickTaken).
	Score(ctx context.Context, person, submissionID uuid.UUID, in JudgeCardInput) (JudgeCard, error)
	// Recuse keeps that the person does not judge the version's Entrant, and
	// revokes what they gave it. Done again, it changes nothing.
	Recuse(ctx context.Context, person, submissionID uuid.UUID) error
}

// JudgeAccounts finds the active accounts with an e-mail address
// (user.Store).
type JudgeAccounts interface {
	FindByEmail(ctx context.Context, email string) ([]user.User, error)
}

// Judging is who judges the Competitions, and what they do. Assigning a judge,
// taking one off and looking for whom to assign are the organizers'
// (authz.Assign), as with the staff.
type Judging struct {
	competitions *service
	submissions  *Submissions
	store        JudgeStore
	accounts     JudgeAccounts
}

// NewJudging has judges score submissions. It finds Members to assign in
// people, and anybody by their address in accounts.
func NewJudging(submissions *Submissions, store JudgeStore, people StaffPeople, accounts JudgeAccounts) *Judging {
	of := submissions.competitions
	return &Judging{competitions: &service{store: of.store, events: of.events, authz: of.authz, people: people}, submissions: submissions, store: store, accounts: accounts}
}

func (s *Judging) Judges(ctx context.Context, p authz.Principal, id uuid.UUID) ([]Judge, error) {
	c, err := s.competitions.load(ctx, p, id, authz.Read, false)
	if err != nil {
		return nil, err
	}
	return s.judgesFor(ctx, p, c.ID)
}

// judgesFor are the judges as p may read them. One who competes is not told
// whose scores are left out, as the history does not tell them (historyFor).
func (s *Judging) judgesFor(ctx context.Context, p authz.Principal, id uuid.UUID) ([]Judge, error) {
	judges, err := s.store.Judges(ctx, id)
	if err != nil || !slices.ContainsFunc(judges, func(j Judge) bool { return j.ScoresExcludedAt != nil }) {
		return judges, err
	}
	competes, err := s.competitions.competes(ctx, p, id)
	if err != nil {
		return nil, err
	}
	if competes {
		for i := range judges {
			judges[i].ScoresExcludedAt = nil
		}
	}
	return judges, nil
}

// Assign makes a person with an account a judge, a Member of the club or not.
func (s *Judging) Assign(ctx context.Context, p authz.Principal, id uuid.UUID, in JudgeInput) (Judge, error) {
	c, ev, err := s.competitions.fetch(ctx, p, id, false)
	if err != nil {
		return Judge{}, err
	}
	if err := s.competitions.allow(p, ev, authz.Assign); err != nil {
		return Judge{}, err
	}
	if _, ended := staffExpiry(ev); ended {
		return Judge{}, ErrJudgingEnded
	}
	if in.StageIDs == nil {
		in.StageIDs = []uuid.UUID{}
	}
	for i, stageID := range in.StageIDs {
		if _, err := c.stageAt(stageID); err != nil || slices.Contains(in.StageIDs[:i], stageID) {
			return Judge{}, ErrJudgeStages
		}
	}
	assigned, err := s.store.AssignJudge(ctx, c.ID, in, s.competitions.actor(p, ev))
	if err != nil {
		return Judge{}, err
	}
	judges, err := s.judgesFor(ctx, p, c.ID)
	if err != nil {
		return Judge{}, err
	}
	i := slices.IndexFunc(judges, func(j Judge) bool { return j.ID == assigned && j.RevokedAt == nil })
	if i < 0 {
		// Taken off by another organizer in between.
		return Judge{}, ErrConflict
	}
	return judges[i], nil
}

// Revoke takes a judge off, in any status. What they gave stays and counts,
// unless it is left out (ExcludeScores).
func (s *Judging) Revoke(ctx context.Context, p authz.Principal, id, judgeID uuid.UUID) error {
	c, by, err := s.competitions.loadToChange(ctx, p, id, authz.Assign, false)
	if err != nil {
		return err
	}
	return s.store.RevokeJudge(ctx, c.ID, judgeID, by)
}

// ExcludeScores leaves what a judge who was taken off gave out of the scores,
// or takes it back in, until the first result is published. Leaving it out needs
// a reason, which the Competition's history has and no judge is told.
func (s *Judging) ExcludeScores(ctx context.Context, p authz.Principal, id, judgeID uuid.UUID, excluded bool, reason string) error {
	c, by, err := s.competitions.loadToChange(ctx, p, id, authz.Assign, false)
	if err != nil {
		return err
	}
	if reason, err = cleanReason(reason); err != nil && (excluded || !errors.Is(err, ErrReasonRequired)) {
		return err
	}
	return s.store.ExcludeScores(ctx, c.ID, judgeID, excluded, reason, by)
}

// Candidates are the Members whose name holds every word of query or, for a
// query that is an e-mail address, whoever has an account with it: a judge
// need not be a Member, and nobody else is found by a name.
func (s *Judging) Candidates(ctx context.Context, p authz.Principal, id uuid.UUID, query string) ([]JudgeCandidate, error) {
	c, err := s.competitions.load(ctx, p, id, authz.Assign, false)
	if err != nil {
		return nil, err
	}
	out := []JudgeCandidate{}
	if strings.Contains(query, "@") {
		people, err := s.accounts.FindByEmail(ctx, strings.TrimSpace(query))
		if err != nil {
			return nil, err
		}
		for _, person := range people {
			out = append(out, JudgeCandidate{UserID: person.ID, Name: strings.TrimSpace(person.FirstName + " " + person.LastName), Email: identity.MaskEmail(person.Email)})
		}
	} else {
		people, err := s.competitions.searchMembers(ctx, query)
		if err != nil {
			return nil, err
		}
		for _, person := range people {
			out = append(out, JudgeCandidate{UserID: person.Sub, Name: strings.TrimSpace(person.FirstName + " " + person.LastName), Email: person.SchoolEmail})
		}
	}
	judges, err := s.store.Judges(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Judge = slices.ContainsFunc(judges, func(j Judge) bool {
			return j.RevokedAt == nil && j.UserID != nil && *j.UserID == out[i].UserID
		})
	}
	return out, nil
}
