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
	// ErrJudgesHere is an organizer who judges the Stage and has something left
	// to score there: its table would show them the others' scores.
	ErrJudgesHere = errors.New("competition: the organizer has submissions to score here")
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

// JudgedScore is what a judge gave what an Entrant handed in, as the standings
// read it.
type JudgedScore struct {
	ID, StageID uuid.UUID
	scoring.JudgeScore
	RecordedAt time.Time
	// RevokedAt is when it stopped counting, nil while it does: the judge
	// changed it, or, before the first result was published, the Entrant handed
	// in another version, or an organizer took the version out for good or left
	// the judge's scores out.
	RevokedAt *time.Time
}

// JudgeQueues is what is left for the judges to score.
type JudgeQueues interface {
	// Unscored are the Stages of the Competition where the person has a
	// submission to score; none once nobody scores there.
	Unscored(ctx context.Context, person, competitionID uuid.UUID) ([]uuid.UUID, error)
}

// seesJudged is whether what judges gave in one of c's Stages, or what the
// predictions sent for it are worth, as they are or were when the caller asks
// about, or anything made of it, is for the caller: ErrCompetesHere for one in
// an active Entrant until the first result is published, whether judging is
// still on or not, and ErrJudgesHere while they have something to score there
// themselves.
func (s *service) seesJudged(ctx context.Context, p authz.Principal, c Competition, stages ...Stage) error {
	person, ok := personID(p)
	if !ok || !slices.ContainsFunc(stages, Stage.closed) {
		return nil
	}
	if c.LatestResult == nil {
		competes, err := s.competes(ctx, p, c.ID)
		if err != nil {
			return err
		}
		if competes {
			if !slices.ContainsFunc(stages, Stage.judged) {
				return ErrPredictsHere
			}
			return ErrCompetesHere
		}
	}
	if s.judges == nil {
		return nil
	}
	left, err := s.judges.Unscored(ctx, person, c.ID)
	if err == nil && slices.ContainsFunc(stages, func(st Stage) bool { return slices.Contains(left, st.ID) }) {
		err = ErrJudgesHere
	}
	return err
}

// keepsJudged is seesJudged for what is answered without the part that says who
// is ahead.
func (s *service) keepsJudged(ctx context.Context, p authz.Principal, c Competition, stages ...Stage) (bool, error) {
	err := s.seesJudged(ctx, p, c, stages...)
	if errors.Is(err, ErrCompetesHere) || errors.Is(err, ErrJudgesHere) {
		return true, nil
	}
	return false, err
}

// JudgingProgress is how far the judges of a Stage are.
type JudgingProgress struct {
	Stage JudgingStage `json:"stage"`
	// Judges are the ones of the Stage, then the ones taken off who scored
	// something that is listed here.
	Judges []Judge `json:"judges"`
	// Submissions are what the Entrants handed in last and may be judged, the
	// first sent first.
	Submissions []JudgedSubmission `json:"submissions"`
}

// JudgedSubmission is a submission and what became of it with each judge.
type JudgedSubmission struct {
	ID          uuid.UUID     `json:"id"`
	EntrantID   uuid.UUID     `json:"entrantId"`
	EntrantName string        `json:"entrantName" example:"Kediler"`
	Version     int           `json:"version" example:"2"`
	SubmittedAt time.Time     `json:"submittedAt"`
	Judges      []JudgedState `json:"judges"`
}

// What became of a submission with a judge.
const (
	// JudgedScored: they gave everything the Stage asks for now.
	// JudgedIncomplete: they scored it, and not all of that.
	JudgedScored     = "scored"
	JudgedIncomplete = "incomplete"
	JudgedPending    = "pending"
	JudgedRecused    = "recused"
	// JudgedOwn: they are in the Entrant.
	JudgedOwn = "own_entrant"
)

// JudgedState is what became of a submission with one judge.
type JudgedState struct {
	JudgeID uuid.UUID `json:"judgeId"`
	State   string    `json:"state" enums:"scored,incomplete,pending,recused,own_entrant" example:"scored"`
	// Given is what they gave, once a result is published; absent before, and
	// without a score.
	Given *JudgeCard `json:"given,omitempty"`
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
	// stands is whether what judges give it counts: no organizer rejected, hid
	// or disqualified it before the first result was published. emptied is
	// whether its content was removed: it keeps its scores, and gets no more.
	stands, emptied bool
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

// takes reports whether what the seat's judge gives v in the Stage counts: the
// last version of an active Entrant in it, whom they judge.
func (d docket) takes(s judgeSeat, st Stage, v lastVersion) bool {
	return v.stageID == st.ID && v.stands && d.open(s, st, v.entrantID) && st.has(v.entrantID) && d.entrants[v.entrantID].Status == EntrantActive
}

// asPublished is the docket and the Stage of whoever counted there when any of
// the results was published, or counts now: active and in the Stage at one
// moment, not each at another. What a judge scored is in it without its content
// too.
func (d docket) asPublished(st Stage, past Past, results []time.Time) (docket, Stage) {
	now := stageLedger{entrants: slices.Collect(maps.Values(d.entrants))}
	counted := map[uuid.UUID]bool{}
	count := func(st Stage, l stageLedger) {
		for _, e := range l.entrants {
			if e.Status == EntrantActive && st.has(e.ID) {
				counted[e.ID], d.entrants[e.ID] = true, e
			}
		}
	}
	count(st, now)
	for _, t := range results {
		count(past.at(st, now, t))
	}
	st.advanced = counted
	for of := range d.cards {
		if at := slices.IndexFunc(d.last, func(v lastVersion) bool { return v.id == of[1] }); at >= 0 {
			d.last[at].emptied = false
		}
	}
	return d, st
}

// queue are the submissions the judge is to score in the Stage, when there is
// something to score them by.
func (d docket) queue(s judgeSeat, st Stage) (JudgingQueue, error) {
	sheet, err := st.sheet()
	out := JudgingQueue{JudgingStage: sheet, Submissions: []JudgingSubmission{}}
	if err != nil || sheet.Picks == 0 && len(sheet.Criteria) == 0 {
		return out, err
	}
	for _, v := range d.last {
		if v.emptied || !d.takes(s, st, v) {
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

// progress is how far the judges are with the Stage; what they gave is in it
// when published says so.
func (d docket) progress(judges []Judge, st Stage, published bool) (JudgingProgress, error) {
	// What there is to score, for a judge who is nobody.
	all, err := d.queue(judgeSeat{}, st)
	if err != nil {
		return JudgingProgress{}, err
	}
	out := JudgingProgress{Stage: all.JudgingStage, Judges: []Judge{}, Submissions: []JudgedSubmission{}}
	for _, sub := range all.Submissions {
		out.Submissions = append(out.Submissions, JudgedSubmission{ID: sub.ID, EntrantID: sub.EntrantID, EntrantName: sub.EntrantName,
			Version: sub.Version, SubmittedAt: sub.SubmittedAt, Judges: []JudgedState{}})
	}
	for _, j := range judges {
		seat := judgeSeat{id: j.ID, stageIDs: j.StageIDs}
		if j.UserID != nil {
			seat.person = *j.UserID
		}
		judges := j.RevokedAt == nil && seat.judges(st)
		for i := range out.Submissions {
			sub := &out.Submissions[i]
			card, given := d.cards[[2]uuid.UUID{j.ID, sub.ID}]
			state := JudgedState{JudgeID: j.ID, State: JudgedPending}
			switch {
			case owns(seat.person, d.entrants[sub.EntrantID]):
				state.State, given = JudgedOwn, false
			case d.recused[[2]uuid.UUID{j.ID, sub.EntrantID}]:
				state.State = JudgedRecused
			case given && out.Stage.complete(card):
				state.State = JudgedScored
			case given:
				state.State = JudgedIncomplete
			}
			if given && published {
				state.Given = new(out.Stage.shown(card))
			}
			if judges || given {
				sub.Judges = append(sub.Judges, state)
			}
		}
		if judges || slices.ContainsFunc(out.Submissions, func(sub JudgedSubmission) bool {
			return slices.ContainsFunc(sub.Judges, func(s JudgedState) bool { return s.JudgeID == j.ID })
		}) {
			out.Judges = append(out.Judges, j)
		}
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

// Progress is how far the judges of the Stage are, for the organizers who see
// its submissions (Submissions.List): not for one who competes.
func (s *Judging) Progress(ctx context.Context, p authz.Principal, id, stageID uuid.UUID) (JudgingProgress, error) {
	person, c, _, err := s.submissions.organizer(ctx, p, id)
	if err != nil {
		return JudgingProgress{}, err
	}
	return s.store.Progress(ctx, c.ID, stageID, person)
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
