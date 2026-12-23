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
	// NameHidden is an Entrant's name taken off the published results.
	NameHidden Kind = "name_hidden"
	// CopiedFrom is the first row of a copy, in place of Created.
	CopiedFrom Kind = "copied_from"
)

// Actor is who made the change and what their right to it rested on
// (authz.CompetitionBasis). Basis is empty for a change that came with the
// Event's: that right was the Event's, not a Competition's.
type Actor struct {
	ID    *uuid.UUID
	Basis string
}

// Data is what a row says beyond its kind; a kind fills only its own fields.
type Data struct {
	// Fields are the names of the fields an edit changed, never their
	// values (updated).
	Fields []string `json:"fields,omitempty" example:"name"`
	// EntrantID is whose status changed (entrant_status), or whose name was
	// taken off (name_hidden).
	EntrantID *uuid.UUID `json:"entrantId,omitempty"`
	// From and To are the status before and after (status,
	// entrant_status), Reason the cancellation's, the Entrant change's, the
	// published version's or the hidden name's.
	From   string `json:"from,omitempty" example:"open"`
	To     string `json:"to,omitempty" example:"cancelled"`
	Reason string `json:"reason,omitempty"`
	// Version is the published result's (published).
	Version int `json:"version,omitempty" example:"2"`
	// WithEvent is a status that changed because the Event was cancelled,
	// or its cancellation undone (status).
	WithEvent bool `json:"withEvent,omitempty"`
	// CompetitionID and EventID are the source of a copy (copied_from).
	CompetitionID *uuid.UUID `json:"competitionId,omitempty"`
	EventID       *uuid.UUID `json:"eventId,omitempty"`
}

// Record adds a row for the Competition within tx, the change's own
// transaction. An actor without an account row stays unnamed; one whose
// account is being deleted is refused by the database, as in every other
// record (subjectlock.IsInactiveAccountReference).
func Record(ctx context.Context, tx pgx.Tx, competitionID uuid.UUID, kind Kind, by Actor, data Data) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO competition_audit_events (id, competition_id, kind, actor_id, actor_basis, data)
		VALUES ($1, $2, $3, (SELECT id FROM users WHERE id = $4), NULLIF($5, ''), $6)`,
		uuid.New(), competitionID, string(kind), by.ID, by.Basis, raw)
	return err
}
