package competition

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// What a judge does: their queue, one submission of it, what they give it, and
// recusing themselves (docs/competition-judging.md "Judging"). Everybody else,
// and a judge for everything that is not theirs, gets ErrNotFound.

// MaxJudgeCommentRunes bounds what a judge writes beside their points.
const MaxJudgeCommentRunes = 2000

var (
	// ErrResultPublished is judging a Competition once a result is published.
	ErrResultPublished = errors.New("competition: the result is published")
	// ErrPickTaken is a place the judge gave another Entrant of the Stage.
	ErrPickTaken = errors.New("competition: the judge gave the place to another entrant")
)

const (
	// ErrJudgeScores is not points for every criterion, each within its scale.
	ErrJudgeScores InvalidReason = "judge_scores_invalid"
	// ErrJudgePick is not one of the places the judges give, or one where they
	// score the criteria.
	ErrJudgePick           InvalidReason = "judge_pick_invalid"
	ErrJudgeCommentTooLong InvalidReason = "judge_comment_too_long"
)

// JudgingCompetition is a Competition the caller judges now, with the Stages
// they judge.
type JudgingCompetition struct {
	Competition StaffCompetitionInfo `json:"competition"`
	Event       MyCompetitionEvent   `json:"event"`
	Stages      []JudgingQueue       `json:"stages"`
}

// JudgingQueue is what the caller is to score in a Stage.
type JudgingQueue struct {
	JudgingStage
	// Submissions are what the Entrants handed in last, the first sent first,
	// without the caller's own Entrant's and the ones they recused themselves
	// from.
	Submissions []JudgingSubmission `json:"submissions"`
}

// JudgingStage is a Stage and what a judge gives there: points for each
// criterion, or a place where Picks is there.
type JudgingStage struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name" example:"Final"`
	// Picks is how many places a judge gives, 1 the best; absent where they
	// score the criteria.
	Picks    int                `json:"picks,omitempty" example:"3"`
	Criteria []JudgingCriterion `json:"criteria"`
}

// JudgingCriterion is an Item judges score, from Min to Max.
type JudgingCriterion struct {
	ItemID uuid.UUID      `json:"itemId"`
	Key    string         `json:"key" example:"tasarim"`
	Name   string         `json:"name" example:"Tasarım"`
	Weight scoring.Points `json:"weight" swaggertype:"number" example:"3"`
	Min    scoring.Points `json:"min" swaggertype:"number" example:"1"`
	Max    scoring.Points `json:"max" swaggertype:"number" example:"5"`
}

// JudgingSubmission is what an Entrant handed in, as a judge's queue lists it.
type JudgingSubmission struct {
	// ID is the version's: the score belongs to it, and another version is
	// scored again.
	ID          uuid.UUID `json:"id"`
	EntrantID   uuid.UUID `json:"entrantId"`
	EntrantName string    `json:"entrantName" example:"Kediler"`
	Version     int       `json:"version" example:"2"`
	SubmittedAt time.Time `json:"submittedAt"`
	// Scored is whether the caller gave everything the Stage asks for now.
	Scored bool `json:"scored"`
	// Pick is the place they gave it, absent for none.
	Pick int `json:"pick,omitempty" example:"1"`
}

// JudgingView is one submission of the caller's queue.
type JudgingView struct {
	JudgingSubmission
	Competition StaffCompetitionInfo `json:"competition"`
	Event       MyCompetitionEvent   `json:"event"`
	Stage       JudgingStage         `json:"stage"`
	Late        bool                 `json:"late"`
	Links       []string             `json:"links"`
	Files       []SubmissionFile     `json:"files"`
	// Given is what the caller gave it, null before that.
	Given *JudgeCard `json:"given"`
}

// JudgeCard is what a judge gave a submission.
type JudgeCard struct {
	Scores []JudgePoints `json:"scores"`
	// Pick is absent when the judge picked others, and where they score.
	Pick       int       `json:"pick,omitempty" example:"1"`
	Comment    string    `json:"comment"`
	RecordedAt time.Time `json:"recordedAt"`
}

// JudgePoints are a judge's points on a criterion.
type JudgePoints struct {
	ItemID uuid.UUID      `json:"itemId"`
	Points scoring.Points `json:"points" swaggertype:"number" example:"4"`
}

// JudgeCardInput is what a judge gives: points for every criterion, or, where
// they pick, a place, null for one they saw and did not pick.
type JudgeCardInput struct {
	Scores  []JudgePointsInput `json:"scores,omitempty"`
	Pick    *int               `json:"pick,omitempty" example:"1"`
	Comment string             `json:"comment,omitempty" example:"Fikir güzel, sesler eksik."`
}

// JudgePointsInput are the points on a criterion; none are not 0.
type JudgePointsInput struct {
	ItemID uuid.UUID       `json:"itemId"`
	Points *scoring.Points `json:"points" swaggertype:"number" example:"4"`
}

// judgeSeat is a person's place as a judge of a Competition they may see.
type judgeSeat struct {
	id, person  uuid.UUID
	stageIDs    []uuid.UUID
	competition StaffCompetitionInfo
	event       MyCompetitionEvent
	published   bool
}

// refusal is why the seat's Competition is not judged now, nil when it is:
// while an organizer may still take a submission for somebody, until the first
// result is published, and for as long as its staff may work on it.
func (s judgeSeat) refusal() error {
	switch _, ended := staffExpiry(event.Event{StartDate: s.event.StartDate, EndDate: s.event.EndDate}); {
	case !allowed(s.competition.Status, lateSubmitStatuses):
		return ErrStatus
	case s.published:
		return ErrResultPublished
	case ended:
		return ErrJudgingEnded
	}
	return nil
}

func (s judgeSeat) judges(st Stage) bool {
	return st.judged() && (len(s.stageIDs) == 0 || slices.Contains(s.stageIDs, st.ID))
}

// judgeCard is a live row of the judges' scores.
type judgeCard struct {
	id     uuid.UUID
	points map[uuid.UUID]scoring.Points
	// pick is 0 for none.
	pick    int
	comment string
	at      time.Time
}

func (c judgeCard) same(o judgeCard) bool { return c.pick == o.pick && maps.Equal(c.points, o.points) }

// lastVersion is what an Entrant handed in last for a Stage.
type lastVersion struct {
	id, stageID, entrantID uuid.UUID
	version                int
	submittedAt            time.Time
	// stands is whether it may be judged: its content is there, and no
	// organizer rejected, hid or disqualified it.
	stands bool
}

// docket is what lies before a Competition's judges, read at one moment. What a
// judge's queue is follows from it alone, for the judge, for what they may
// score and for how far the judges are.
type docket struct {
	// stages are the ones judges score.
	stages   []Stage
	entrants map[uuid.UUID]Entrant
	last     []lastVersion
	// recused and cards are a judge's, by Entrant and by version.
	recused map[[2]uuid.UUID]bool
	cards   map[[2]uuid.UUID]judgeCard
}

// open reports whether the seat's judge judges the Entrant in the Stage: not
// their own, and not one they recused themselves from.
func (d docket) open(s judgeSeat, st Stage, entrantID uuid.UUID) bool {
	e, ok := d.entrants[entrantID]
	return ok && s.judges(st) && !d.recused[[2]uuid.UUID{s.id, entrantID}] && !owns(s.person, e)
}

// queue are the submissions the judge is to score in the Stage: the last
// version of every active Entrant in it, when there is something to score it
// by.
func (d docket) queue(s judgeSeat, st Stage) (JudgingQueue, error) {
	sheet, err := st.sheet()
	out := JudgingQueue{JudgingStage: sheet, Submissions: []JudgingSubmission{}}
	if err != nil || sheet.Picks == 0 && len(sheet.Criteria) == 0 {
		return out, err
	}
	for _, v := range d.last {
		if v.stageID != st.ID || !v.stands || !d.open(s, st, v.entrantID) || !st.has(v.entrantID) || d.entrants[v.entrantID].Status != EntrantActive {
			continue
		}
		card, given := d.cards[[2]uuid.UUID{s.id, v.id}]
		out.Submissions = append(out.Submissions, JudgingSubmission{
			ID: v.id, EntrantID: v.entrantID, EntrantName: d.entrants[v.entrantID].DisplayName, Version: v.version, SubmittedAt: v.submittedAt,
			Scored: given && sheet.complete(card), Pick: card.pick,
		})
	}
	return out, nil
}

// queues are the judge's in every Stage they judge.
func (d docket) queues(s judgeSeat) ([]JudgingQueue, error) {
	out := []JudgingQueue{}
	for _, st := range d.stages {
		if !s.judges(st) {
			continue
		}
		queue, err := d.queue(s, st)
		if err != nil {
			return nil, err
		}
		out = append(out, queue)
	}
	return out, nil
}

// sheet is what a judge gives in the Stage, which judges score.
func (st Stage) sheet() (JudgingStage, error) {
	out := JudgingStage{ID: st.ID, Name: st.Name, Criteria: []JudgingCriterion{}}
	items := st.liveItems()
	picks, on, err := scoring.Rubric{}.Sheet(st.Config, items)
	if err != nil {
		return JudgingStage{}, err
	}
	out.Picks = picks
	for i, c := range on {
		out.Criteria = append(out.Criteria, JudgingCriterion{ItemID: items[i].ID, Key: items[i].Key,
			Name: st.items[itemIndex(st.items, items[i].ID)].Name, Weight: c.Weight, Min: c.Low, Max: c.High})
	}
	return out, nil
}

// complete reports whether the card has what the sheet asks for: neither a
// criterion added since nor one whose scale changed is without points, and a
// card of points is no pick.
func (s JudgingStage) complete(card judgeCard) bool {
	if s.Picks > 0 {
		return len(card.points) == 0 && card.pick <= s.Picks
	}
	return !slices.ContainsFunc(s.Criteria, func(c JudgingCriterion) bool {
		p, ok := card.points[c.ItemID]
		return !ok || p < c.Min || p > c.Max
	})
}

// card is in as it is kept, when the sheet takes it.
func (s JudgingStage) card(in JudgeCardInput) (judgeCard, error) {
	out := judgeCard{points: map[uuid.UUID]scoring.Points{}, comment: strings.TrimSpace(in.Comment)}
	for _, given := range in.Scores {
		if given.Points != nil {
			out.points[given.ItemID] = *given.Points
		}
	}
	switch {
	case utf8.RuneCountInString(out.comment) > MaxJudgeCommentRunes:
		return judgeCard{}, ErrJudgeCommentTooLong
	case len(in.Scores) != len(s.Criteria), len(out.points) != len(s.Criteria):
		return judgeCard{}, ErrJudgeScores
	case in.Pick != nil && (*in.Pick < 1 || *in.Pick > s.Picks):
		return judgeCard{}, ErrJudgePick
	case !s.complete(out):
		return judgeCard{}, ErrJudgeScores
	}
	if in.Pick != nil {
		out.pick = *in.Pick
	}
	return out, nil
}

// shown is the card for its judge, by the criteria of the sheet.
func (s JudgingStage) shown(card judgeCard) JudgeCard {
	out := JudgeCard{Scores: []JudgePoints{}, Pick: card.pick, Comment: card.comment, RecordedAt: card.at}
	for _, c := range s.Criteria {
		if p, ok := card.points[c.ItemID]; ok {
			out.Scores = append(out.Scores, JudgePoints{ItemID: c.ItemID, Points: p})
		}
	}
	return out
}

// Queue is what the caller has to judge now, the Competition whose Event
// starts last first; empty for whoever judges none.
func (s *Judging) Queue(ctx context.Context, p authz.Principal) ([]JudgingCompetition, error) {
	person, err := ownID(p)
	if err != nil {
		return nil, err
	}
	return s.store.Queue(ctx, person)
}

// JudgesNow is whether the caller judges a Competition now: a hint for the
// panel's menu.
func (s *Judging) JudgesNow(ctx context.Context, p authz.Principal) (bool, error) {
	person, ok := personID(p)
	if !ok {
		return false, nil
	}
	return s.store.JudgesNow(ctx, person)
}

// Submission is one of the caller's queue: the version submissionID names.
func (s *Judging) Submission(ctx context.Context, p authz.Principal, submissionID uuid.UUID) (JudgingView, error) {
	person, err := ownID(p)
	if err != nil {
		return JudgingView{}, err
	}
	return s.store.Submission(ctx, person, submissionID)
}

// Score is what the caller gives a submission of their queue, in place of what
// they gave it before.
func (s *Judging) Score(ctx context.Context, p authz.Principal, submissionID uuid.UUID, in JudgeCardInput) (JudgeCard, error) {
	person, err := ownID(p)
	if err != nil {
		return JudgeCard{}, err
	}
	return s.store.Score(ctx, person, submissionID, in)
}

// Recuse takes the submission's Entrant out of the caller's queue for good, in
// every Stage, and what they gave it out of the scores.
func (s *Judging) Recuse(ctx context.Context, p authz.Principal, submissionID uuid.UUID) error {
	person, err := ownID(p)
	if err != nil {
		return err
	}
	return s.store.Recuse(ctx, person, submissionID)
}

// FileLink is a read link to a file of a submission of the caller's queue.
func (s *Judging) FileLink(ctx context.Context, p authz.Principal, submissionID, mediaID uuid.UUID) (media.ReadLink, error) {
	view, err := s.Submission(ctx, p, submissionID)
	if err != nil {
		return media.ReadLink{}, err
	}
	return s.submissions.link(ctx, p, []StageSubmission{{ID: view.ID, Files: view.Files}}, submissionID, mediaID)
}
