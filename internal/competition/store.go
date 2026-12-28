package competition

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
)

var (
	ErrNotFound  = errors.New("competition: not found")
	ErrForbidden = errors.New("competition: forbidden")
	ErrInvalid   = errors.New("competition: invalid")
	ErrConflict  = errors.New("competition: conflict")
	// ErrStatus is an action the Competition's status does not allow.
	ErrStatus = errors.New("competition: not allowed in this status")
	// ErrReasonRequired is a correction or revocation without a reason.
	ErrReasonRequired = errors.New("competition: reason required")
	// ErrTicketTaken is a Ticket that already is in an Entrant of the
	// Competition.
	ErrTicketTaken = errors.New("competition: ticket already an entrant")
	// ErrScoreChanged is a score write whose caller did not see the live
	// score: another write got in first. Nothing is written.
	ErrScoreChanged = errors.New("competition: the score changed")
	// ErrOwnEntrant is a score write or revocation for an Entrant the
	// writer is in: nobody scores themselves, a Leader or Privileged
	// neither.
	ErrOwnEntrant = errors.New("competition: the writer is in the entrant")
	// ErrNotTied is a tiebreak for an Entrant that shares its rank with
	// nobody.
	ErrNotTied = errors.New("competition: the entrant is not tied")
	// ErrTieChanged is a tiebreak whose caller saw other Entrants tied than
	// there are now. Nothing is written.
	ErrTieChanged = errors.New("competition: the tie changed")
	// ErrIdempotencyConflict is an Idempotency-Key its author already used
	// for another adjustment, or other scores, of the Competition.
	ErrIdempotencyConflict = errors.New("competition: idempotency key used for something else")
	// ErrSlugTaken is a slug another Competition has.
	ErrSlugTaken = errors.New("competition: slug taken")
	// ErrSlugFixed is a new slug for a Competition with a published result.
	ErrSlugFixed = errors.New("competition: the slug is fixed once a result is published")
	// ErrEntrantStatus is a change the Entrant's status does not allow.
	ErrEntrantStatus = errors.New("competition: not allowed in this entrant status")
	// ErrEntrantMode is an Entrant of a kind the Competition does not take.
	ErrEntrantMode = errors.New("competition: the entrant mode does not take this kind")
	// ErrEntrantsExist is a new entrantMode for a Competition with Entrants.
	ErrEntrantsExist = errors.New("competition: the entrant mode is fixed once there are entrants")
	// ErrTeamNameTaken is a team name another team of the Competition has.
	ErrTeamNameTaken = errors.New("competition: team name taken")
	// ErrEntrantTicket is a reinstatement of an Entrant whose Ticket was
	// cancelled while it was out.
	ErrEntrantTicket = errors.New("competition: the entrant's ticket is not active")
	// ErrUnknownEntrant and ErrUnknownStage are a score for an Entrant or
	// Stage that is not an active one of this Competition.
	ErrUnknownEntrant = fmt.Errorf("%w: not an active entrant of this competition", ErrInvalid)
	ErrUnknownStage   = fmt.Errorf("%w: not a stage of this competition", ErrInvalid)
	// ErrDuplicateEntrant is a bulk score write that names an Entrant twice.
	ErrDuplicateEntrant = fmt.Errorf("%w: the entrant is named twice", ErrInvalid)
)

// InvalidReason identifies a correctable input error without carrying
// submitted data. The API only exposes reasons it has a message for.
type InvalidReason string

func (r InvalidReason) Error() string { return "competition: invalid: " + string(r) }
func (r InvalidReason) Unwrap() error { return ErrInvalid }

const (
	ErrNameRequired          InvalidReason = "name_required"
	ErrNameTooLong           InvalidReason = "name_too_long"
	ErrDescriptionTooLong    InvalidReason = "description_too_long"
	ErrReasonTooLong         InvalidReason = "reason_too_long"
	ErrEntrantModeInvalid    InvalidReason = "entrant_mode_invalid"
	ErrTeamSize              InvalidReason = "team_size_invalid"
	ErrTeamNameRequired      InvalidReason = "team_name_required"
	ErrTeamNameTooLong       InvalidReason = "team_name_too_long"
	ErrTeamNameInvalid       InvalidReason = "team_name_invalid"
	ErrTeamEmpty             InvalidReason = "team_empty"
	ErrNotTeam               InvalidReason = "entrant_not_team"
	ErrTicketNotMember       InvalidReason = "ticket_not_member"
	ErrImportColumns         InvalidReason = "import_columns_missing"
	ErrTicketListEmpty       InvalidReason = "ticket_list_empty"
	ErrTooManyTickets        InvalidReason = "too_many_tickets"
	ErrTicketIDRequired      InvalidReason = "ticket_id_required"
	ErrDuplicateTicket       InvalidReason = "duplicate_ticket"
	ErrTicketInvalid         InvalidReason = "ticket_invalid"
	ErrStageNotManual        InvalidReason = "stage_not_manual"
	ErrCandidateQueryTooLong InvalidReason = "candidate_query_too_long"
	ErrAdjustmentKind        InvalidReason = "adjustment_kind_invalid"
	ErrAdjustmentPoints      InvalidReason = "adjustment_points_invalid"
	ErrTiebreakPoints        InvalidReason = "tiebreak_points"
	ErrAheadOfNotTiebreak    InvalidReason = "ahead_of_not_tiebreak"
	ErrScoreListEmpty        InvalidReason = "score_list_empty"
	ErrTooManyScores         InvalidReason = "too_many_scores"
	ErrAttendanceScope       InvalidReason = "attendance_scope_invalid"
	ErrSlugInvalid           InvalidReason = "slug_invalid"
	ErrOwnerTeamRequired     InvalidReason = "owner_team_required"
	ErrPersonUnknown         InvalidReason = "entrant_person_unknown"
	ErrAggregation           InvalidReason = "aggregation_invalid"
	ErrTieRule               InvalidReason = "tie_rule_invalid"
	ErrBestN                 InvalidReason = "best_n_invalid"
	ErrRankPoints            InvalidReason = "rank_points_invalid"
	ErrScorePresets          InvalidReason = "too_many_score_presets"
	ErrTooManyPeriods        InvalidReason = "too_many_periods"
	ErrPeriodDates           InvalidReason = "period_dates_invalid"
	ErrPeriodOverlap         InvalidReason = "period_overlap"
	ErrPeriodSlugTaken       InvalidReason = "period_slug_taken"
	ErrStaffQueryTooShort    InvalidReason = "staff_query_too_short"
	ErrStaffQueryTooLong     InvalidReason = "staff_query_too_long"
	ErrStaffNotMember        InvalidReason = "staff_not_member"
	ErrStaffNoAccount        InvalidReason = "staff_no_account"
)

// ScoreChangedError is ErrScoreChanged with the live score the write did
// not expect (nil when there is none).
type ScoreChangedError struct {
	Current *Entry
}

func (e *ScoreChangedError) Error() string { return ErrScoreChanged.Error() }

func (e *ScoreChangedError) Is(target error) bool { return target == ErrScoreChanged }

// TieChangedError is ErrTieChanged with the Entrants the tiebreak's is tied
// with now.
type TieChangedError struct {
	AheadOf []uuid.UUID
}

func (e *TieChangedError) Error() string { return ErrTieChanged.Error() }

func (e *TieChangedError) Is(target error) bool { return target == ErrTieChanged }

// Store keeps Competitions and their ledger. A ledger row is never updated
// but for its revocation, and never deleted. A change to the Competition
// itself (Create, Update, Transition, Archive, Restore) writes its row in the
// lifecycle record with it, or does not happen; one that changes nothing
// writes none.
//
// The writes of Entrants and scores (AddIndividuals, AddFromAttendance, AddTeams, ChangeTeam,
// SetEntrantStatus, SetManualScore, SetManualScores, Revoke) read the Competition again in their own
// transaction: ErrStatus when its status no longer allows them, ErrNotFound
// when it is archived. No row lands after a cancellation did.
type Store interface {
	SeriesStore
	StaffStore

	// Create writes the Competition with its first Stage; by.ID is its
	// creator. ErrNotFound when its Event is archived, event.ErrCancelled
	// when it is cancelled. With c.SeriesID it is in that Series
	// from the start (ErrSeriesNotFound when it is archived or gone).
	Create(ctx context.Context, c Competition, first Stage, by audit.Actor) (Competition, error)
	// Copy writes w.SourceID's copy as CopyOne says, its stage dates moved
	// by the distance between the two Events' starts, and left out when
	// either has none: ErrNotFound when the source or one of the Events is
	// archived or not there, event.ErrCancelled when the target Event is
	// cancelled and ErrConflict when the id is taken.
	Copy(ctx context.Context, w CopyWrite) (Competition, error)
	// Get is a Competition that is not archived, with its Stages in order.
	Get(ctx context.Context, id uuid.UUID) (Competition, error)
	GetIncludingArchived(ctx context.Context, id uuid.UUID) (Competition, error)
	ListByEvent(ctx context.Context, eventID uuid.UUID, visibility lifecycle.Visibility) ([]Competition, error)
	// Update changes what in gives and nothing else: two edits at once keep
	// each other's fields. ErrSlugFixed and ErrSlugTaken refuse a new slug,
	// ErrStatus and ErrEntrantsExist new entrant settings.
	Update(ctx context.Context, id uuid.UUID, in UpdateInput, by audit.Actor) (Competition, error)
	// Transition moves the Competition to status `to` when its status is
	// one of from (ErrStatus otherwise), with reason for a cancellation.
	Transition(ctx context.Context, id uuid.UUID, from []Status, to Status, reason string, by audit.Actor) (Competition, error)
	Archive(ctx context.Context, id uuid.UUID, by audit.Actor) error
	// Restore changes nothing when the Competition is not archived;
	// event.ErrCancelled when it is and its Event is cancelled, unless the
	// Competition is cancelled too.
	Restore(ctx context.Context, id uuid.UUID, by audit.Actor) error
	// History is the Competition's lifecycle record, latest first.
	History(ctx context.Context, id uuid.UUID) ([]HistoryEvent, error)

	// Tickets are the Tickets of ids that exist.
	Tickets(ctx context.Context, ids []uuid.UUID) ([]TicketRef, error)
	// AddIndividuals writes one individual Entrant per Ticket, all or none:
	// ErrTicketTaken when one already is in an Entrant, ErrTicketInvalid
	// when one is not active or nobody is left behind it (holderGone). It
	// returns the new
	// Entrants' ids in the Tickets' order.
	AddIndividuals(ctx context.Context, competitionID uuid.UUID, ticketIDs []uuid.UUID, actor *uuid.UUID) ([]uuid.UUID, error)
	// AddTeams writes the teams with their members, all or none, on
	// AddIndividuals' terms for each Ticket; ErrTeamNameTaken when another team of the
	// Competition has the name, as teamNameKey compares. Both, and AddFromAttendance, are
	// ErrEntrantMode when the Competition does not take the kind.
	AddTeams(ctx context.Context, competitionID uuid.UUID, teams []TeamWrite, actor *uuid.UUID) ([]uuid.UUID, error)
	// TicketsByEmail are the Event's active Tickets by the e-mails, in lower
	// case, that a guest or an active account of theirs holds, the school
	// address too; one without a
	// Ticket is absent.
	TicketsByEmail(ctx context.Context, eventID uuid.UUID, emails []string) (map[string][]uuid.UUID, error)
	// ChangeTeam renames a team and takes members out and in, all or none,
	// each change with its row in the lifecycle record: ErrNotTeam for a
	// person, ErrTicketNotMember for one to take out that is not in it,
	// ErrTeamEmpty when nobody would be left in one that is not withdrawn.
	ChangeTeam(ctx context.Context, in TeamChange) error
	// AddFromAttendance writes one individual Entrant per active Ticket of
	// the Event in scope that is in none, oldest Ticket first, and returns
	// their ids and how many Tickets of the scope it left out: already in an
	// Entrant, or of a deleted account.
	AddFromAttendance(ctx context.Context, competitionID, eventID uuid.UUID, scope AttendanceScope, actor *uuid.UUID) ([]uuid.UUID, int, error)
	// Entrants are the Competition's Entrants, oldest first, with their
	// members' names as they are now.
	Entrants(ctx context.Context, competitionID uuid.UUID) ([]Entrant, error)

	// SetEntrantStatus changes an Entrant's status and writes it in the
	// lifecycle record: ErrNotFound when it is not the Competition's,
	// ErrEntrantStatus when its status is not one of in.From, and
	// ErrEntrantTicket when it would become active without an active
	// Ticket.
	SetEntrantStatus(ctx context.Context, in EntrantStatusChange) error

	// SetManualScore writes the Entrant's manual score in the Stage, in one
	// transaction; ErrUnknownEntrant when the Entrant is not active,
	// ErrStageNotManual when the Stage takes no scores. With in.ReplacesID it revokes that live score with
	// in.Reason (ErrReasonRequired when empty); when the live score is
	// another one, or none, nothing is written (ScoreChangedError). Without
	// it, a live score is revoked only when in.Reason is given; otherwise
	// nothing is written (ScoreChangedError).
	SetManualScore(ctx context.Context, in ManualScore) (Entry, error)
	// SetManualScores writes the scores in one transaction, all or none, in
	// the items' order, by SetManualScore's rule for each; *ScoresError
	// names the ones it refuses. An item that names no live score never
	// replaces one. A RequestHash its Actor already used in the Competition
	// writes nothing and returns those rows (ErrIdempotencyConflict when the
	// scores are others).
	SetManualScores(ctx context.Context, w ManualScores) ([]Entry, error)
	// Revoke revokes a live ledger row of the Competition (ErrConflict when
	// it already is), keeping the revoker's basis.
	Revoke(ctx context.Context, competitionID, entryID uuid.UUID, actor *uuid.UUID, basis, reason string) (Entry, error)
	// Entries are the Competition's ledger rows, revoked ones included,
	// oldest first.
	Entries(ctx context.Context, competitionID uuid.UUID) ([]Entry, error)

	// Items are the Stage's, the archived ones included, in order;
	// ErrStageNotFound when it is not the Competition's.
	Items(ctx context.Context, competitionID, stageID uuid.UUID) ([]Item, error)
	// ChangeStage writes what change makes of the Stage and its Items in one
	// transaction that holds the Competition alone, with its rows in the
	// lifecycle record: no score, verdict or publication comes in between.
	// The Stage it changes how to score is kept for Past.
	ChangeStage(ctx context.Context, competitionID, stageID uuid.UUID, by audit.Actor, change StageChange) error
	// ChangeStages writes what change decides, in one transaction that holds
	// the Competition alone, with its row in the lifecycle record: of two
	// advancements at once the second sees the first, and no score or
	// publication comes in between.
	ChangeStages(ctx context.Context, competitionID uuid.UUID, by audit.Actor, change StagesChange) error
	// Advancements are the Competition's, revoked ones included, the latest
	// first.
	Advancements(ctx context.Context, competitionID uuid.UUID) ([]Advancement, error)
	// Past is what the Competition's Stages and Entrants were before.
	Past(ctx context.Context, competitionID uuid.UUID) (Past, error)
	// AddVerdict writes a live verdict, on SetManualScore's terms for the
	// Competition and the Entrant and VerdictWrite.check's for the Stage. A
	// RequestHash its Actor already used in the Competition writes nothing
	// and returns that row (ErrIdempotencyConflict when it says something
	// else). A revoked row comes back once: ErrConflict while it is back.
	AddVerdict(ctx context.Context, w VerdictWrite) (Entry, error)

	// AddImport writes the rows w.Plan makes, with their import and its row
	// in the lifecycle record, in one transaction that holds the Competition
	// alone: Plan sees the state the rows go into. ErrStatus when the
	// Competition takes no scores. A request hash its author already used in
	// the Competition writes nothing and returns that import
	// (ErrIdempotencyConflict when it was another one).
	AddImport(ctx context.Context, w ImportWrite) (Import, error)
	// ExportEmails are the addresses behind the entrants' Tickets, by
	// Entrant, none for a deleted account, with a row in the lifecycle
	// record of how many were taken.
	ExportEmails(ctx context.Context, competitionID uuid.UUID, entrants []uuid.UUID, by audit.Actor) (map[uuid.UUID][]string, error)
	// Imports are the Competition's, the latest first.
	Imports(ctx context.Context, competitionID uuid.UUID) ([]Import, error)
	// RevertImport revokes the import's live rows and marks it, with a row in
	// the lifecycle record: ErrImportNotFound when the Competition has no
	// such import, ErrImportReverted when it is taken back already.
	RevertImport(ctx context.Context, competitionID, importID uuid.UUID, by audit.Actor, reason string) (Import, error)

	// AddAdjustment writes a, live, in the Stage. It checks the
	// Competition's status again (ErrStatus) and the Entrant's
	// (ErrEntrantStatus): a write that races a cancellation or a withdrawal
	// waits for it or is seen by it. A tiebreak's AheadOf is filled in
	// here, from the ranking as it is at that moment: ErrNotTied when the
	// Entrant shares its rank with nobody, *TieChangedError when
	// SeenAheadOf says otherwise. A RequestHash its author already used in
	// the Competition writes nothing and returns that row.
	AddAdjustment(ctx context.Context, stage Stage, a AdjustmentWrite) (Adjustment, error)
	// AdjustmentByRequest is the adjustment actor wrote in the Competition
	// with the key of that digest, false when there is none.
	AdjustmentByRequest(ctx context.Context, competitionID, actor uuid.UUID, requestHash string) (Adjustment, bool, error)
	// RevokeAdjustment revokes a live adjustment (ErrConflict when it
	// already is), with the same status check.
	RevokeAdjustment(ctx context.Context, competitionID, adjustmentID uuid.UUID, actor *uuid.UUID, basis, reason string) (Adjustment, error)
	// Adjustments are the Competition's, revoked ones included, oldest
	// first.
	Adjustments(ctx context.Context, competitionID uuid.UUID) ([]Adjustment, error)
	// JudgedScores are what the Competition's judges gave, what no longer
	// counts included, but for what one gave an Entrant they are in
	// themselves.
	JudgedScores(ctx context.Context, competitionID uuid.UUID) ([]JudgedScore, error)
	// Predictions are all that were sent for the Competition's Stages, both
	// scores of each included, the earliest first.
	Predictions(ctx context.Context, competitionID uuid.UUID) ([]Prediction, error)
	// Awards are the Competition's Awards in the list's order, archived ones
	// included.
	Awards(ctx context.Context, competitionID uuid.UUID) ([]Award, error)
	// ChangeAwards writes what change makes of the Awards, numbered in the
	// order it gives them, and its row in the lifecycle record, in one
	// transaction that holds the Competition's row, as Publish does:
	// ErrStatus when its status takes no score.
	ChangeAwards(ctx context.Context, competitionID uuid.UUID, by audit.Actor, change AwardChange) error
	// Publish writes the Competition's result as its next version, with the
	// names as they are, in one transaction that holds the Competition's
	// row: ErrStatus unless it is running or closed (an archived one is
	// neither), else what draft.refuse says of the standings as they are at
	// that moment. A running Competition is closed with it.
	Publish(ctx context.Context, p Publication) (Result, error)
	// Results are the published versions, latest first, Result one of them
	// with its rows in order (ErrNotFound).
	Results(ctx context.Context, competitionID uuid.UUID) ([]ResultVersion, error)
	Result(ctx context.Context, competitionID uuid.UUID, version int) (Result, error)
	// HideName marks the Entrant (NameHidden), takes its name off every
	// published version and writes it in the lifecycle record, in the
	// Competition's row's order with Publish: ErrNotFound when it is not of
	// the Competition. A second time writes nothing.
	HideName(ctx context.Context, in NameHiding) error
	// HideMemberName is HideName for the name of one member, by Ticket, of
	// the team in.EntrantID, whatever team of the Competition they are in;
	// ErrNotFound when they neither are in it nor in a published version of
	// it.
	HideMemberName(ctx context.Context, in NameHiding, ticketID uuid.UUID) error
	// Candidates are the Tickets of the Event, oldest first, as Candidate
	// says, the Competition's Entrants marked. A Ticket whose account is
	// deleted, or being deleted, or whose guest's name was erased is not one
	// (holderGone).
	Candidates(ctx context.Context, competitionID, eventID uuid.UUID) ([]Candidate, error)

	// ListByTicketOwner are the Competitions an active Ticket of owner is an
	// active Entrant of, as the person may see them: no draft or archived
	// Competition or Event, nor a Competition that was still a draft when
	// its Event was cancelled. The Event that starts last comes first, one
	// without a date last.
	ListByTicketOwner(ctx context.Context, owner uuid.UUID) ([]MyCompetition, error)
}

// checkLive is SetManualScore's rule, the same in every store: whether the
// write may replace the live score it found (hasLive; current reads it).
func checkLive(in ManualScore, hasLive bool, current func() *Entry) error {
	changed := func() error {
		if hasLive {
			return &ScoreChangedError{Current: current()}
		}
		return &ScoreChangedError{}
	}
	switch {
	case in.ReplacesID != nil:
		if !hasLive || current().ID != *in.ReplacesID {
			return changed()
		}
		if in.Reason == "" {
			return ErrReasonRequired
		}
	case hasLive && (in.Reason == "" || in.RestoresID != nil):
		return changed()
	}
	return nil
}
