// Package audit keeps a Competition's lifecycle record: who created it,
// edited it, moved its status or archived it, and when
// (docs/competitions.md "History"). Scores are not in it: their ledger is
// their own record. A row is only added, in the transaction of the change
// it records, so a change without its row does not happen. The event package
// writes here too, for the Competitions an Event's cancellation takes along;
// it cannot import the competition package.
package audit

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Kind is what happened to the Competition. The database lists the kinds:
// a new one comes with a migration.
type Kind string

const (
	Created  Kind = "created"
	Updated  Kind = "updated"
	Status   Kind = "status"
	Archived Kind = "archived"
	Restored Kind = "restored"
	// EntrantStatus is an Entrant's withdrawal, disqualification or
	// reinstatement.
	EntrantStatus Kind = "entrant_status"
	// Published is a result's version.
	Published Kind = "published"
	// NameHidden is an Entrant's name taken off the published results, or
	// their person's hidden in the whole Series.
	NameHidden Kind = "name_hidden"
	// NameShown is a Series' hidden name shown again.
	NameShown Kind = "name_shown"
	// SeriesAttached and SeriesDetached are the Competition put into a Series
	// and taken out of it.
	SeriesAttached Kind = "series_attached"
	SeriesDetached Kind = "series_detached"
	// MemberJoined and MemberLeft are a Ticket put into a team, or taken out
	// of it, after an organizer made the team; one its own people made has
	// a row for the first of them too. EntrantRenamed is a team's new name.
	MemberJoined   Kind = "member_joined"
	MemberLeft     Kind = "member_left"
	EntrantRenamed Kind = "entrant_renamed"
	// The kinds of an Award. AwardGiven and AwardTaken are a manual one given
	// to an Entrant and taken back.
	AwardCreated  Kind = "award_created"
	AwardUpdated  Kind = "award_updated"
	AwardDeleted  Kind = "award_deleted"
	AwardArchived Kind = "award_archived"
	AwardRestored Kind = "award_restored"
	AwardGiven    Kind = "award_given"
	AwardTaken    Kind = "award_taken"
	// StaffGranted and StaffRevoked are a person assigned as the
	// Competition's staff and taken back.
	StaffGranted Kind = "staff_granted"
	StaffRevoked Kind = "staff_revoked"
	// CopiedFrom is the first row of a copy, in place of Created.
	CopiedFrom Kind = "copied_from"
	// ResultsImported and ImportReverted are results imported from a file and
	// that import taken back.
	ResultsImported Kind = "results_imported"
	ImportReverted  Kind = "import_reverted"
	// StageAdded and StageArchived are a Stage put after the others and one
	// taken out, StageAdvanced who advanced from a Stage to the next, and
	// AdvancementRevoked that taken back.
	StageAdded         Kind = "stage_added"
	StageArchived      Kind = "stage_archived"
	StageAdvanced      Kind = "stage_advanced"
	AdvancementRevoked Kind = "advancement_revoked"
	// SubmissionSent is what an organizer handed in for an Entrant, and
	// SubmissionStatus their decision on what an Entrant handed in.
	SubmissionSent   Kind = "submission_sent"
	SubmissionStatus Kind = "submission_status"
	// SubmissionRemoved is what an Entrant handed in, emptied by an organizer.
	SubmissionRemoved Kind = "submission_removed"
	// JudgeAssigned and JudgeRevoked are a person made a judge and taken off,
	// JudgeRecused a judge who does not judge an Entrant, and JudgeRescored one
	// who changed what they had given an Entrant, not to what: the judge's own
	// doings, on the basis BasisJudge.
	JudgeAssigned Kind = "judge_assigned"
	JudgeRevoked  Kind = "judge_revoked"
	JudgeRecused  Kind = "judge_recused"
	JudgeRescored Kind = "judge_rescored"
	// JudgeScoresExcluded and JudgeScoresRestored are what a judge gave left
	// out of the scores by an organizer, and that taken back.
	JudgeScoresExcluded Kind = "judge_scores_excluded"
	JudgeScoresRestored Kind = "judge_scores_restored"
	// EmailsExported is a leaderboard downloaded with e-mail addresses.
	EmailsExported Kind = "emails_exported"
)

// BasisJudge is what a judge's own change rests on: their assignment.
const BasisJudge = "judge"

// BasisEntrant is what a competitor's own change of their team rests on: they
// opened it, joined it with its code or left it
// (docs/competition-team-signup.md).
const BasisEntrant = "entrant"

// Actor is who made the change and what their right to it rested on
// (authz.CompetitionBasis). Basis is empty for a change that came with the
// Event's: that right was the Event's, not a Competition's.
type Actor struct {
	ID    *uuid.UUID
	Basis string
}

// Change is a setting's value before and after an edit: null is none.
type Change struct {
	Field string `json:"field" example:"items.config"`
	From  any    `json:"from"`
	To    any    `json:"to"`
}

// Data is what a row says beyond its kind; a kind fills only its own fields.
type Data struct {
	// Fields are the names of the fields an edit changed (updated,
	// award_updated).
	Fields []string `json:"fields,omitempty" example:"name"`
	// Changes are the values of those of Fields that decide how a Stage is
	// scored or who sees its table, so that who changed a result or showed
	// one by them can be seen and undone.
	// Of any other field there is only the name: what a person typed is not
	// kept here.
	Changes []Change `json:"changes,omitempty"`
	// StageID is the Stage whose setting or Items an edit changed, that was
	// added or archived, or that was advanced from (stage_*,
	// advancement_revoked); Stage is its name then. It is also a
	// submission's (submission_sent, submission_status, submission_removed).
	// ItemID is the Item of an edit, and ConfigVersion the Stage's after it,
	// absent when it is still scored the same (updated).
	StageID       *uuid.UUID `json:"stageId,omitempty"`
	Stage         string     `json:"stage,omitempty" example:"Final"`
	ItemID        *uuid.UUID `json:"itemId,omitempty"`
	ConfigVersion int        `json:"configVersion,omitempty" example:"2"`
	// EntrantID is whose status changed (entrant_status), whose name was
	// taken off (name_hidden) or shown again (name_shown), who the Award was
	// given to or taken from (award_given, award_taken), whose submission was
	// sent, decided on or emptied (submission_sent, submission_status,
	// submission_removed: neither what is in it nor the reason), or the team
	// (member_joined, member_left, entrant_renamed).
	EntrantID *uuid.UUID `json:"entrantId,omitempty"`
	// TicketID is the member's (member_joined, member_left, and name_hidden
	// and name_shown for one member of a team).
	TicketID *uuid.UUID `json:"ticketId,omitempty"`
	// From and To are the status before and after (status, entrant_status,
	// submission_status), Reason the cancellation's, the Entrant change's, the
	// published version's, the hidden name's, the Stage change's, the reverted
	// import's or the judge's whose scores are left out.
	From   string `json:"from,omitempty" example:"open"`
	To     string `json:"to,omitempty" example:"cancelled"`
	Reason string `json:"reason,omitempty"`
	// Version is the published result's (published), or the submission's
	// (submission_sent, submission_status, submission_removed).
	Version int `json:"version,omitempty" example:"2"`
	// WithEvent is a status that changed because the Event was cancelled,
	// or its cancellation undone (status).
	WithEvent bool `json:"withEvent,omitempty"`
	// CompetitionID and EventID are the source of a copy (copied_from).
	CompetitionID *uuid.UUID `json:"competitionId,omitempty"`
	EventID       *uuid.UUID `json:"eventId,omitempty"`
	// SeriesID is the Series (series_attached, series_detached).
	SeriesID *uuid.UUID `json:"seriesId,omitempty"`
	// AwardID and Award are the Award and its title after the change, a
	// deleted one's last (award_*).
	AwardID *uuid.UUID `json:"awardId,omitempty"`
	Award   string     `json:"award,omitempty" example:"Birincilik"`
	// AdvancementID is the Advancement and Entrants how many it took
	// (stage_advanced, advancement_revoked).
	AdvancementID *uuid.UUID `json:"advancementId,omitempty"`
	Entrants      int        `json:"entrants,omitempty" example:"10"`
	// StaffID is the assignment, never the person (staff_granted,
	// staff_revoked).
	StaffID *uuid.UUID `json:"staffId,omitempty"`
	// JudgeID is the assignment, never the person (judge_*).
	JudgeID *uuid.UUID `json:"judgeId,omitempty"`
	// ImportID is the import, StageID its Stage (results_imported,
	// import_reverted), and Rows how many ledger rows it wrote or the revert
	// took back.
	ImportID *uuid.UUID `json:"importId,omitempty"`
	Rows     int        `json:"rows,omitempty" example:"40"`
}

// Changed names a changed setting, with its values.
func (d *Data) Changed(field string, from, to any) {
	d.Fields = append(d.Fields, field)
	d.Changes = append(d.Changes, Change{Field: field, From: from, To: to})
}

// Record adds a row for the Competition within tx, the change's own
// transaction. An actor without an account row stays unnamed; one whose
// account is being deleted is refused by the database, as in every other
// record (subjectlock.IsInactiveAccountReference).
func Record(ctx context.Context, tx pgx.Tx, competitionID uuid.UUID, kind Kind, by Actor, data Data) error {
	return record(ctx, tx, &competitionID, nil, kind, by, data)
}

// RecordSeries is Record for a Series' own settings: created, updated,
// archived, restored.
func RecordSeries(ctx context.Context, tx pgx.Tx, seriesID uuid.UUID, kind Kind, by Actor, data Data) error {
	return record(ctx, tx, nil, &seriesID, kind, by, data)
}

func record(ctx context.Context, tx pgx.Tx, competitionID, seriesID *uuid.UUID, kind Kind, by Actor, data Data) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO competition_audit_events (id, competition_id, series_id, kind, actor_id, actor_basis, data)
		VALUES ($1, $2, $3, $4, (SELECT id FROM users WHERE id = $5), NULLIF($6, ''), $7)`,
		uuid.New(), competitionID, seriesID, string(kind), by.ID, by.Basis, raw)
	return err
}
