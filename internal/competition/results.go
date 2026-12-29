package competition

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Name states of a published row: the name as it was published, or why it is
// gone. A name goes once and never comes back; the place and score stay.
const (
	// NameShown is the name of the moment of the publication.
	NameShown = "shown"
	// NameErased went with the person's account, or a guest's identity.
	NameErased = "erased"
	// NameHidden was taken off on the person's objection.
	NameHidden = "hidden"
)

// HiddenDisplayName stands in a published result for a name taken off on the
// person's objection, as user.DeletedDisplayName does for an erased one.
const HiddenDisplayName = "Gizli yarışmacı"

var (
	// ErrResultChanged is a publication whose caller previewed something
	// else than what it would publish now. Nothing is written.
	ErrResultChanged = errors.New("competition: the result changed since its preview")
	// ErrNothingToPublish is a publication that would say what the last one
	// says, or a first one without a scored Entrant.
	ErrNothingToPublish = errors.New("competition: nothing to publish")
	// ErrLastStageEmpty is a publication while nobody advanced to the last of
	// several Stages: there is no result yet, and an empty one would take the
	// published one off.
	ErrLastStageEmpty = errors.New("competition: nobody advanced to the last stage")
)

// publishStatuses are the statuses a result is published in; publishing a
// running Competition's closes it.
var publishStatuses = []Status{StatusRunning, StatusClosed}

// LatestResult is a Competition's last published version.
type LatestResult struct {
	Version     int       `json:"version" example:"1"`
	PublishedAt time.Time `json:"publishedAt"`
	// standingsHash is its places and scores' (draft.standingsHash).
	standingsHash string
	// names are the names it still shows, by Entrant and by a team member's
	// Ticket.
	names map[uuid.UUID]string
}

// Can is what the caller may do with a Competition whatever its status: the
// panel decides its buttons on it.
type Can struct {
	// Publish is publishing its results.
	Publish bool `json:"publish"`
	// AttachSeries is putting it into a Series, or taking it out of the one
	// it is in; each Series' own can.attach says which take it.
	AttachSeries bool `json:"attachSeries"`
	// AssignStaff is assigning its staff and taking them back, Archive
	// archiving and restoring it: the organizers', never its staff's.
	AssignStaff bool `json:"assignStaff"`
	Archive     bool `json:"archive"`
	// AssignJudges is assigning its judges and taking them off, for whoever
	// assigns its staff; absent when the caller may not, and for everybody
	// while judging is off.
	AssignJudges bool `json:"assignJudges,omitempty"`
}

// ResultRow is an Entrant's place in a result: a published one, or the one a
// publication would write now.
type ResultRow struct {
	Position  int       `json:"position" example:"1"`
	Rank      int       `json:"rank" example:"1"`
	EntrantID uuid.UUID `json:"entrantId"`
	// DisplayName is the name of the moment of the publication, "Silinmiş
	// kullanıcı" once it is erased, "Gizli yarışmacı" once it is hidden.
	DisplayName string `json:"displayName" example:"Ayşe Işık"`
	NameState   string `json:"nameState" enums:"shown,erased,hidden" example:"shown"`
	// NameHiddenInSeries is whether the public result shows "Gizli
	// yarışmacı" in place of DisplayName, because the person's name is hidden
	// in the Series.
	NameHiddenInSeries bool `json:"nameHiddenInSeries"`
	// TeamName is a team's name while it is shown, absent for a person.
	TeamName string `json:"teamName,omitempty"`
	// Members are who was in the team, absent for a person.
	Members []ResultMember `json:"members,omitempty"`
	// Score has the penalties and bonuses in it.
	Score scoring.Points `json:"score" swaggertype:"number" example:"50.5"`
	ScoreBreakdown
	// Awards are the ones the row got, with their titles at the publication.
	Awards []RowAward `json:"awards"`

	tieKeys map[scoring.TieRule]int64
}

// ResultMember is a member of a team in a result: the name of the moment of
// the publication, which goes as a ResultRow's does.
type ResultMember struct {
	TicketID    uuid.UUID `json:"ticketId"`
	DisplayName string    `json:"displayName" example:"Ayşe Işık"`
	NameState   string    `json:"nameState" enums:"shown,erased,hidden" example:"shown"`
	// NameHiddenInSeries is whether the public result shows "Gizli
	// yarışmacı" in place of DisplayName, as ResultRow's.
	NameHiddenInSeries bool `json:"nameHiddenInSeries"`
}

// ScoreBreakdown is what a result row's score is made of.
type ScoreBreakdown struct {
	// RawScore is the score without the penalties and bonuses.
	RawScore scoring.Points `json:"rawScore" swaggertype:"number" example:"60.5"`
	// Adjustments is what they add up to; absent without any.
	Adjustments *scoring.Points `json:"adjustments,omitempty" swaggertype:"number" example:"-10"`
	// PenaltyTime is the row's on the leaderboard, in minutes; absent in a
	// Stage without one.
	PenaltyTime *int64 `json:"penaltyTime,omitempty" example:"135"`
	// PenaltySeconds is the row's on the leaderboard; absent in a Stage
	// without one.
	PenaltySeconds *int64 `json:"penaltySeconds,omitempty" example:"963"`
	// Items are the results on the Stage's Items, in their order; absent in
	// a Stage without any.
	Items []scoring.ItemResult `json:"items,omitempty"`
	// PartiallyJudged is the row's on the leaderboard, of any Stage in a score
	// made of several.
	PartiallyJudged bool `json:"partiallyJudged,omitempty"`
	// Stages is what each Stage gave to a score made of several, which is all
	// the row says of them then; absent where one Stage decides.
	Stages []StageScore `json:"stages,omitempty"`
}

// showName fills DisplayName from the state of the name the row was stored
// with.
func (r *ResultRow) showName(stored string) {
	r.DisplayName = shownName(r.NameState, stored)
	if r.NameState != NameShown {
		r.TeamName = ""
	}
}

// ResultVersion is one publication of a Competition's result.
type ResultVersion struct {
	ID            uuid.UUID `json:"id"`
	CompetitionID uuid.UUID `json:"competitionId"`
	Version       int       `json:"version" example:"1"`
	// StageID and Strategy are the last Stage's, whose Entrants it ranks.
	StageID  uuid.UUID `json:"stageId"`
	Strategy string    `json:"strategy" example:"manual"`
	// Composite is how it was made of several Stages; absent where one Stage
	// decided.
	Composite   *ResultComposite `json:"composite,omitempty"`
	PublishedAt time.Time        `json:"publishedAt"`
	// PublishedBy is who published it; absent once their account is erased.
	PublishedBy *uuid.UUID `json:"publishedBy,omitempty"`
	// PublishedByName is their name now, "Silinmiş kullanıcı" without an
	// account.
	PublishedByName string `json:"publishedByName" example:"Ayşe Işık"`
	// Basis is what their right rested on, as an Entry's Basis.
	Basis string `json:"basis" example:"leader"`
	// Reason is why the version before was corrected; the first version may
	// have none.
	Reason string `json:"reason,omitempty"`
	// Entrants is how many Entrants the version ranks.
	Entrants int `json:"entrants" example:"24"`
}

// publisher names who published the version, from their account as it is now.
func (v *ResultVersion) publisher(state user.AccountState, first, last string) {
	v.PublishedByName = actorName(state, first, last)
	if state != user.AccountActive {
		v.PublishedBy = nil
	}
}

// Result is a published version with its rows.
type Result struct {
	ResultVersion
	Rows []ResultRow `json:"rows"`
}

// Kinds of ResultWarning: none but WarningLastStageEmpty stops a publication.
const (
	// WarningUnscoredEntrants: active Entrants without a score, who are left
	// out of the result.
	WarningUnscoredEntrants = "unscored_entrants"
	// WarningSharedRanks: Entrants that share their rank with another.
	WarningSharedRanks = "shared_ranks"
	// WarningTeamTooSmall and WarningTeamTooLarge: teams in the result with
	// fewer members than teamMin, or more than teamMax.
	WarningTeamTooSmall = "team_too_small"
	WarningTeamTooLarge = "team_too_large"
	// WarningRanksWithoutAward: Entrants whose place no rank_range Award
	// covers, though one covers a later place.
	WarningRanksWithoutAward = "ranks_without_award"
	// WarningAwardsWithoutEntrant: Awards nobody in the result gets.
	WarningAwardsWithoutEntrant = "awards_without_entrant"
	// WarningRecipientsNotInResult: Entrants given a manual Award who are
	// not in the result, for want of a score or since they are out.
	WarningRecipientsNotInResult = "recipients_not_in_result"
	// WarningOrganizerAwards: Entrants with an Award and a member who ran
	// the Competition.
	WarningOrganizerAwards = "organizer_awards"
	// WarningMissingStageScores: Entrants in a result made of several Stages
	// without a score in one of them, which gives them nothing there.
	WarningMissingStageScores = "missing_stage_scores"
	// WarningPartiallyJudged: Entrants whose score is of fewer judges than
	// the Stage asks for, or of one who did not score every criterion.
	WarningPartiallyJudged = "partially_judged"
	// WarningPredictionsWaiting: Entrants with a file of predictions that is
	// not scored yet. A publication now leaves it out.
	WarningPredictionsWaiting = "predictions_waiting"
	// WarningLastStageEmpty: nobody advanced to the last of several Stages, so
	// a publication is refused (ErrLastStageEmpty). It names no Entrant.
	WarningLastStageEmpty = "last_stage_empty"
)

// ResultWarning is what the organizer should see before publishing.
type ResultWarning struct {
	Code       string      `json:"code" enums:"unscored_entrants,shared_ranks,team_too_small,team_too_large,ranks_without_award,awards_without_entrant,recipients_not_in_result,organizer_awards,missing_stage_scores,partially_judged,predictions_waiting,last_stage_empty" example:"shared_ranks"`
	EntrantIDs []uuid.UUID `json:"entrantIds"`
	// AwardIDs are the Awards of awards_without_entrant; absent in the
	// others.
	AwardIDs []uuid.UUID `json:"awardIds,omitempty"`
}

// ResultPreview is what publishing now would write.
type ResultPreview struct {
	CompetitionID uuid.UUID `json:"competitionId"`
	StageID       uuid.UUID `json:"stageId"`
	Strategy      string    `json:"strategy" example:"manual"`
	// Composite is a ResultVersion's.
	Composite *ResultComposite `json:"composite,omitempty"`
	// BasedOn is the digest of what the result is computed from; a
	// publication names it, so it writes this result or none.
	BasedOn string `json:"basedOn"`
	// Version is the one a publication would get; from 2 on it needs a
	// reason.
	Version int `json:"version" example:"1"`
	// NothingToPublish is true when a publication would be refused as such
	// (nothing_to_publish), or as nobody advanced to the last Stage
	// (last_stage_empty).
	NothingToPublish bool            `json:"nothingToPublish"`
	Rows             []ResultRow     `json:"rows"`
	Warnings         []ResultWarning `json:"warnings"`
}

// PublishInput publishes the result previewed as BasedOn. Reason is needed
// from the second version on.
type PublishInput struct {
	BasedOn string
	Reason  string
}

// Publication is what the store writes for a PublishInput.
type Publication struct {
	CompetitionID uuid.UUID
	BasedOn       string
	Reason        string
	By            audit.Actor
}

// NameHiding is what the store writes for an Entrant whose name the
// published results do not show.
type NameHiding struct {
	CompetitionID uuid.UUID
	EntrantID     uuid.UUID
	Reason        string
	By            audit.Actor
}

// draft is the result a publication would write now.
type draft struct {
	// stage is the last one; composite how the result is made of several, nil
	// where that one decides.
	stage     Stage
	composite *ResultComposite
	// nobodyIn is whether nobody advanced to that last one.
	nobodyIn bool
	// basedOn is the digest of everything the result comes from: the Stage,
	// the others with who advanced and the Composite where there are several,
	// the Entrants, their status and who is in a team, every score and
	// adjustment (a tiebreak included) and whether it is live, the predictions
	// and which of them were chosen, the Awards, and the version it would
	// follow. So it changes with any of them, and with a
	// publication.
	basedOn string
	// standingsHash is the digest of the places, scores and Awards, of who is
	// in a team and of the results on the Items alone; the names are compared
	// on their own (nothingNew). A row without an Award or an Item adds what
	// it did before there were any, so the versions published then still
	// compare.
	standingsHash string
	rows          []ResultRow
	unscored      []uuid.UUID
	shared        []uuid.UUID
	// missing are the rows without a score in one of the Stages of a
	// composite.
	missing []uuid.UUID
	// partial are the rows partially judged.
	partial []uuid.UUID
	// waiting are the Entrants with a file of predictions not scored yet.
	waiting  []uuid.UUID
	awarding awarding
}

// draft computes c's result by the leaderboard's ranking (stageLedger.ranking):
// the active Entrants of the last Stage with a score. A hidden name
// (Entrant.NameHidden) is not shown.
func (l stageLedger) draft(c Competition) (draft, error) {
	if len(c.Stages) == 0 {
		return draft{}, fmt.Errorf("competition %s has no stage", c.ID)
	}
	stage := c.Stages[len(c.Stages)-1]
	standings, parts, err := l.ranking(c)
	if err != nil {
		return draft{}, err
	}
	d := draft{stage: stage, composite: c.compositeOf(), nobodyIn: stage.Position > 1 && len(stage.advanced) == 0, basedOn: l.digest(c), rows: make([]ResultRow, 0, len(standings))}
	perRank := map[int]int{}
	for _, r := range standings {
		perRank[r.Rank]++
	}
	byID := map[uuid.UUID]Entrant{}
	for _, e := range l.entrants {
		byID[e.ID] = e
	}
	places := sha256.New()
	fmt.Fprintf(places, "%s %s\n", stage.ID, stage.Strategy)
	if d.composite != nil {
		fmt.Fprintf(places, "composite %s\n", d.composite.Kind)
	}
	for i, place := range l.table(stage, standings) {
		if place.Rank == nil {
			d.unscored = append(d.unscored, place.EntrantID)
			continue
		}
		e := byID[place.EntrantID]
		row := ResultRow{
			Position: i + 1, Rank: *place.Rank, EntrantID: e.ID, TeamName: e.TeamName, NameState: NameShown, NameHiddenInSeries: e.NameHiddenInSeries, Members: resultMembers(e),
			Score: *place.Score, ScoreBreakdown: ScoreBreakdown{RawScore: *place.RawScore, Adjustments: place.Adjustments, PenaltyTime: place.PenaltyTime, PenaltySeconds: place.PenaltySeconds, Items: place.Items, PartiallyJudged: place.PartiallyJudged},
			tieKeys: standings[i].TieKeys,
		}
		if parts != nil {
			// The last Stage's penalties are in what that Stage gave.
			row.ScoreBreakdown = ScoreBreakdown{RawScore: row.Score, Stages: parts[e.ID], PartiallyJudged: place.PartiallyJudged}
			if slices.ContainsFunc(row.Stages, func(s StageScore) bool { return s.Score == nil }) {
				d.missing = append(d.missing, e.ID)
			}
		}
		if row.PartiallyJudged {
			d.partial = append(d.partial, e.ID)
		}
		switch {
		case e.NameHidden:
			row.NameState = NameHidden
		case e.Kind == KindIndividual && e.DisplayName == user.DeletedDisplayName:
			row.NameState = NameErased
		}
		row.showName(e.DisplayName)
		d.rows = append(d.rows, row)
		if perRank[row.Rank] > 1 {
			d.shared = append(d.shared, e.ID)
		}
	}
	for _, sent := range l.predictions {
		if sent.State == PredictionQueued && !slices.Contains(d.waiting, sent.EntrantID) &&
			slices.ContainsFunc(c.Stages, func(st Stage) bool { return st.ID == sent.stageID }) {
			d.waiting = append(d.waiting, sent.EntrantID)
		}
	}
	d.awarding = give(l.awards, d.rows)
	for _, row := range d.rows {
		fmt.Fprintf(places, "%d %s %d\n", row.Rank, row.EntrantID, int64(row.Score))
		for _, a := range row.Awards {
			fmt.Fprintf(places, "award %s %q\n", a.ID, a.Title)
		}
		digestMembers(places, byID[row.EntrantID])
		if row.PenaltyTime != nil {
			fmt.Fprintf(places, "penalty time %d\n", *row.PenaltyTime)
		}
		if row.PenaltySeconds != nil {
			fmt.Fprintf(places, "penalty seconds %d\n", *row.PenaltySeconds)
		}
		for _, item := range row.Items {
			hashItem(places, item)
		}
		for _, part := range row.Stages {
			fmt.Fprintf(places, "stage %s %d\n", part.StageID, int64(part.Points))
		}
		if row.PartiallyJudged {
			fmt.Fprintf(places, "partially judged\n")
		}
	}
	d.standingsHash = digestOf(places)
	return d, nil
}

// digest is draft.basedOn. A Competition with one Stage adds nothing about
// several.
func (l stageLedger) digest(c Competition) string {
	h := sha256.New()
	version, stage := 0, c.Stages[len(c.Stages)-1]
	if c.LatestResult != nil {
		version = c.LatestResult.Version
	}
	fmt.Fprintf(h, "version %d\nstage %s %s %d %q\n", version, stage.ID, stage.Strategy, stage.ConfigVersion, stage.Config)
	if len(c.Stages) > 1 {
		rule := c.composite()
		fmt.Fprintf(h, "composite %s %s %v\n", rule.Kind, rule.Normalization, rule.RankPoints)
		for _, st := range c.Stages {
			weight := scoring.Points(0)
			if st.Weight != nil {
				weight = *st.Weight
			}
			fmt.Fprintf(h, "of %s %s %d %q %d\n", st.ID, st.Strategy, st.ConfigVersion, st.Config, int64(weight))
			for _, id := range sortedByID(slices.Collect(maps.Keys(st.advanced)), func(id uuid.UUID) uuid.UUID { return id }) {
				fmt.Fprintf(h, "advanced %s\n", id)
			}
		}
	}
	for _, e := range sortedByID(l.entrants, func(e Entrant) uuid.UUID { return e.ID }) {
		fmt.Fprintf(h, "entrant %s %s\n", e.ID, e.Status)
		digestMembers(h, e)
	}
	for _, row := range sortedByID(l.entries, func(e Entry) uuid.UUID { return e.ID }) {
		fmt.Fprintf(h, "entry %s %t\n", row.ID, row.RevokedAt == nil)
	}
	for _, a := range sortedByID(l.adjustments, func(a Adjustment) uuid.UUID { return a.ID }) {
		fmt.Fprintf(h, "adjustment %s %t\n", a.ID, a.RevokedAt == nil)
	}
	for _, given := range sortedByID(l.judged, func(j JudgedScore) uuid.UUID { return j.ID }) {
		fmt.Fprintf(h, "judged %s %t\n", given.ID, given.RevokedAt == nil)
	}
	for _, sent := range sortedByID(l.predictions, func(p Prediction) uuid.UUID { return p.ID }) {
		fmt.Fprintf(h, "prediction %s %s %t\n", sent.ID, sent.State, sent.Final)
	}
	for _, a := range l.awards {
		from, to := 0, 0
		if a.Kind == AwardRankRange {
			from, to = *a.RankFrom, *a.RankTo
		}
		fmt.Fprintf(h, "award %s %q %s %d %d %t %v\n", a.ID, a.Title, a.Kind, from, to, a.ArchivedAt == nil, a.Recipients)
	}
	return digestOf(h)
}

// digestMembers adds who is in a team; a person's Entrant adds nothing.
func digestMembers(h hash.Hash, e Entrant) {
	if e.Kind != KindTeam {
		return
	}
	for _, m := range sortedByID(e.Members, func(m Member) uuid.UUID { return m.TicketID }) {
		fmt.Fprintf(h, "member %s\n", m.TicketID)
	}
}

func digestOf(h hash.Hash) string { return hex.EncodeToString(h.Sum(nil)) }

func sortedByID[T any](list []T, id func(T) uuid.UUID) []T {
	return slices.SortedFunc(slices.Values(list), func(a, b T) int {
		return cmp.Compare(id(a).String(), id(b).String())
	})
}

// shownNames are the names the rows show, by Entrant and by a team member's
// Ticket.
func shownNames(rows []ResultRow) map[uuid.UUID]string {
	out := map[uuid.UUID]string{}
	for _, r := range rows {
		if r.NameState == NameShown {
			out[r.EntrantID] = r.DisplayName
		}
		for _, m := range r.Members {
			if m.NameState == NameShown {
				out[m.TicketID] = m.DisplayName
			}
		}
	}
	return out
}

// nothingNew reports whether publishing d after latest would say nothing: the
// places, scores, Awards and names are latest's, or there is no version yet and
// nobody has a score. A name counts only where both show one: an erased or
// hidden name is no change. A later version may be empty: it takes a wrong
// result back.
func (d draft) nothingNew(latest *LatestResult) bool {
	if latest == nil {
		return len(d.rows) == 0
	}
	if latest.standingsHash != d.standingsHash {
		return false
	}
	for id, name := range shownNames(d.rows) {
		if published, ok := latest.names[id]; ok && published != name {
			return false
		}
	}
	return true
}

// refuse is why the publication may not write d after latest, the same in
// every store; nil when it may. What the caller did not see comes first: the
// other answers are about the result it previewed.
func (d draft) refuse(p Publication, latest *LatestResult) error {
	switch {
	case p.BasedOn != d.basedOn:
		return ErrResultChanged
	case d.nobodyIn:
		return ErrLastStageEmpty
	case d.nothingNew(latest):
		return ErrNothingToPublish
	case latest != nil && p.Reason == "":
		return ErrReasonRequired
	}
	return nil
}

func nextVersion(latest *LatestResult) int {
	if latest == nil {
		return 1
	}
	return latest.Version + 1
}

// ledger reads what the Competition's standings are computed from, for its
// organizers.
func (s *service) ledger(ctx context.Context, competitionID uuid.UUID) (l stageLedger, err error) {
	if l.entrants, err = s.store.Entrants(ctx, competitionID); err != nil {
		return stageLedger{}, err
	}
	if l.entries, err = s.store.Entries(ctx, competitionID); err != nil {
		return stageLedger{}, err
	}
	if l.adjustments, err = s.store.Adjustments(ctx, competitionID); err != nil {
		return stageLedger{}, err
	}
	if l.awards, err = s.store.Awards(ctx, competitionID); err != nil {
		return stageLedger{}, err
	}
	if l.judged, err = s.store.JudgedScores(ctx, competitionID); err != nil {
		return stageLedger{}, err
	}
	if l.predictions, err = s.store.Predictions(ctx, competitionID); err != nil {
		return stageLedger{}, err
	}
	return l.organizers(), nil
}

// unpublishedChanges reports whether c's places, scores, Awards or names are other
// than its last published version's. Without one it is false, and so it is once the
// Competition is cancelled: nothing more is published.
func (s *service) unpublishedChanges(ctx context.Context, c Competition) (bool, error) {
	if c.LatestResult == nil || c.Status == StatusCancelled {
		return false, nil
	}
	l, err := s.ledger(ctx, c.ID)
	if err != nil {
		return false, err
	}
	d, err := l.draft(c)
	if err != nil {
		return false, err
	}
	return !d.nothingNew(c.LatestResult), nil
}

func (s *service) PreviewResult(ctx context.Context, p authz.Principal, id uuid.UUID) (ResultPreview, error) {
	c, ev, err := s.fetch(ctx, p, id, false)
	if err != nil {
		return ResultPreview{}, err
	}
	if err := s.allow(p, ev, authz.Read); err != nil {
		return ResultPreview{}, err
	}
	of := c.Stages
	if c.composite().Kind == scoring.LastStage {
		of = of[max(0, len(of)-1):]
	}
	if err := s.seesJudged(ctx, p, c, of...); err != nil {
		return ResultPreview{}, err
	}
	l, err := s.ledger(ctx, c.ID)
	if err != nil {
		return ResultPreview{}, err
	}
	d, err := l.draft(c)
	if err != nil {
		return ResultPreview{}, err
	}
	out := ResultPreview{
		CompetitionID: c.ID, StageID: d.stage.ID, Strategy: d.stage.Strategy, Composite: d.composite, BasedOn: d.basedOn,
		Version: nextVersion(c.LatestResult), NothingToPublish: d.nobodyIn || d.nothingNew(c.LatestResult),
		Rows: d.rows, Warnings: []ResultWarning{},
	}
	if d.nobodyIn {
		out.Warnings = append(out.Warnings, ResultWarning{Code: WarningLastStageEmpty, EntrantIDs: []uuid.UUID{}})
	}
	if len(d.unscored) > 0 {
		out.Warnings = append(out.Warnings, ResultWarning{Code: WarningUnscoredEntrants, EntrantIDs: d.unscored})
	}
	if len(d.shared) > 0 {
		out.Warnings = append(out.Warnings, ResultWarning{Code: WarningSharedRanks, EntrantIDs: d.shared})
	}
	if len(d.missing) > 0 {
		out.Warnings = append(out.Warnings, ResultWarning{Code: WarningMissingStageScores, EntrantIDs: d.missing})
	}
	if len(d.partial) > 0 {
		out.Warnings = append(out.Warnings, ResultWarning{Code: WarningPartiallyJudged, EntrantIDs: d.partial})
	}
	if len(d.waiting) > 0 {
		out.Warnings = append(out.Warnings, ResultWarning{Code: WarningPredictionsWaiting, EntrantIDs: d.waiting})
	}
	small, large := teamsOutOfSize(c, d.rows)
	if len(small) > 0 {
		out.Warnings = append(out.Warnings, ResultWarning{Code: WarningTeamTooSmall, EntrantIDs: small})
	}
	if len(large) > 0 {
		out.Warnings = append(out.Warnings, ResultWarning{Code: WarningTeamTooLarge, EntrantIDs: large})
	}
	warnings, err := s.awardWarnings(ctx, ev, l, d)
	if err != nil {
		return ResultPreview{}, err
	}
	out.Warnings = append(out.Warnings, warnings...)
	return out, nil
}

// awardWarnings are the preview's about the Awards: none without a live one,
// or before anybody has a place.
func (s *service) awardWarnings(ctx context.Context, ev event.Event, l stageLedger, d draft) ([]ResultWarning, error) {
	if len(d.awarding.awards) == 0 || len(d.rows) == 0 {
		return nil, nil
	}
	var out []ResultWarning
	if len(d.awarding.bare) > 0 {
		out = append(out, ResultWarning{Code: WarningRanksWithoutAward, EntrantIDs: d.awarding.bare})
	}
	if len(d.awarding.unwon) > 0 {
		out = append(out, ResultWarning{Code: WarningAwardsWithoutEntrant, EntrantIDs: []uuid.UUID{}, AwardIDs: d.awarding.unwon})
	}
	if len(d.awarding.outside) > 0 {
		out = append(out, ResultWarning{Code: WarningRecipientsNotInResult, EntrantIDs: d.awarding.outside})
	}
	history, err := s.store.History(ctx, d.stage.CompetitionID)
	if err != nil {
		return nil, err
	}
	staff, err := s.store.Staff(ctx, d.stage.CompetitionID)
	if err != nil {
		return nil, err
	}
	people := slices.Clone(ev.CoOrganizerIDs)
	for _, m := range staff {
		people = append(people, m.UserID)
	}
	if own := l.ranOwn(d.rows, history, people); len(own) > 0 {
		out = append(out, ResultWarning{Code: WarningOrganizerAwards, EntrantIDs: own})
	}
	return out, nil
}

func (s *service) PublishResult(ctx context.Context, p authz.Principal, id uuid.UUID, in PublishInput) (Result, error) {
	c, by, err := s.loadToChange(ctx, p, id, authz.Publish, true)
	if err != nil {
		return Result{}, err
	}
	reason := strings.TrimSpace(in.Reason)
	if utf8.RuneCountInString(reason) > MaxReasonRunes {
		return Result{}, ErrReasonTooLong
	}
	return s.store.Publish(ctx, Publication{CompetitionID: c.ID, BasedOn: in.BasedOn, Reason: reason, By: by})
}

func (s *service) Results(ctx context.Context, p authz.Principal, id uuid.UUID) ([]ResultVersion, error) {
	c, err := s.load(ctx, p, id, authz.Read, false)
	if err != nil {
		return nil, err
	}
	return s.store.Results(ctx, c.ID)
}

func (s *service) Result(ctx context.Context, p authz.Principal, id uuid.UUID, version int) (Result, error) {
	c, err := s.load(ctx, p, id, authz.Read, false)
	if err != nil {
		return Result{}, err
	}
	return s.store.Result(ctx, c.ID, version)
}

// HideName is the organizers' own, as archiving is: Delete, never a member's
// through the Team's setting. An objection does not wait for the
// Competition: it is heard before a result is published, and on an archived
// or cancelled one or one of an archived Event too.
func (s *service) HideName(ctx context.Context, p authz.Principal, id, entrantID uuid.UUID, reason string) error {
	in, err := s.nameHiding(ctx, p, id, entrantID, reason)
	if err != nil {
		return err
	}
	return s.store.HideName(ctx, in)
}

func (s *service) HideMemberName(ctx context.Context, p authz.Principal, id, entrantID, ticketID uuid.UUID, reason string) error {
	in, err := s.nameHiding(ctx, p, id, entrantID, reason)
	if err != nil {
		return err
	}
	return s.store.HideMemberName(ctx, in, ticketID)
}

func (s *service) nameHiding(ctx context.Context, p authz.Principal, id, entrantID uuid.UUID, reason string) (NameHiding, error) {
	c, by, err := s.loadArchived(ctx, p, id, authz.Delete)
	if err != nil {
		return NameHiding{}, err
	}
	why, err := cleanReason(reason)
	if err != nil {
		return NameHiding{}, err
	}
	return NameHiding{CompetitionID: c.ID, EntrantID: entrantID, Reason: why, By: by}, nil
}
