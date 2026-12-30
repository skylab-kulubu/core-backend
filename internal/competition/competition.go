// Package competition is the club's competition module (ADR-0068): a
// Competition belongs to one Event, has Stages that each score through one
// Scoring strategy, and Entrants whose members are the Event's Tickets.
// Scores come from an append-only ledger; a correction revokes a row with a
// reason and writes a new one. Contract: docs/competitions.md.
package competition

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Status is where a Competition is in its life (spec §7). Archiving is
// separate: an archived Competition keeps its status and is hidden on
// reads until it is restored.
type Status string

const (
	StatusDraft     Status = "draft"
	StatusOpen      Status = "open"
	StatusRunning   Status = "running"
	StatusClosed    Status = "closed"
	StatusCancelled Status = "cancelled"
)

// Entrant modes. Only individual Entrants exist yet; teams come
// later.
const (
	ModeIndividual = "individual"
	ModeTeam       = "team"
	ModeBoth       = "both"
)

// Entrant kinds and statuses.
const (
	KindIndividual = "individual"
	KindTeam       = "team"

	EntrantActive       = "active"
	EntrantWithdrawn    = "withdrawn"
	EntrantDisqualified = "disqualified"
)

type Competition struct {
	ID      uuid.UUID `json:"id"`
	EventID uuid.UUID `json:"eventId"`
	// OwnerTeam is the Event's; the Competition does not store it.
	OwnerTeam string `json:"ownerTeam"`
	// SeriesID is the Series its published results count in, null without
	// one or while that is archived.
	SeriesID *uuid.UUID `json:"seriesId"`
	// ScorePresets are the Series' scores to offer in a score form, empty
	// without any.
	ScorePresets []scoring.Points `json:"scorePresets"`
	// Slug is the address of its public result (Public); it is fixed with
	// the first publication.
	Slug        string `json:"slug" example:"agc-hafta-1-1f9c2e"`
	Name        string `json:"name"`
	Description string `json:"description"`
	EntrantMode string `json:"entrantMode"`
	// TeamMin and TeamMax are how many members a team should have, null
	// without a limit. They only warn (ResultPreview); no write is refused.
	TeamMin      *int    `json:"teamMin" example:"2"`
	TeamMax      *int    `json:"teamMax" example:"4"`
	Status       Status  `json:"status"`
	CancelReason string  `json:"cancelReason,omitempty"`
	Stages       []Stage `json:"stages"`
	// Composite is how the result is made of several Stages; absent in a
	// Competition with one.
	Composite *Composite `json:"composite,omitempty"`
	// PublicResults is whether the public pages may show the last published
	// result.
	PublicResults bool `json:"publicResults"`
	// LatestResult is the last published version, null until one is.
	LatestResult *LatestResult `json:"latestResult"`
	// UnpublishedChanges is whether the places, scores, awards or names are
	// other than the last published version's; false without one.
	UnpublishedChanges bool `json:"unpublishedChanges"`
	// Can is what the caller may do.
	Can        Can        `json:"can"`
	CreatedBy  *uuid.UUID `json:"createdBy,omitempty"`
	ArchivedAt *time.Time `json:"archivedAt,omitempty"`
	ArchivedBy *uuid.UUID `json:"archivedBy,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`

	// seriesTeam is the Series' Owner team, "" without one; seriesArchived
	// is whether that Series is archived.
	seriesTeam     string
	seriesArchived bool
	// seriesAggregation is the Series' Aggregation, "" without one.
	seriesAggregation string
	// closedAt is when it was closed last; nil on one that is not, and on a
	// cancelled one kept from before.
	closedAt *time.Time
	// eventStarts and eventEnds are its Event's dates (markOutside).
	eventStarts, eventEnds *time.Time
}

// Stage is a part of a Competition with one Scoring strategy. A new
// Competition has one, which the admin panel does not show. Of several, each
// starts once the one before it has ended, and its Entrants are who advanced
// from there (Advancement).
type Stage struct {
	ID            uuid.UUID       `json:"id"`
	CompetitionID uuid.UUID       `json:"competitionId"`
	Position      int             `json:"position"`
	Name          string          `json:"name"`
	Strategy      string          `json:"strategy"`
	Config        json.RawMessage `json:"config"`
	ConfigVersion int             `json:"configVersion"`
	StartsAt      *time.Time      `json:"startsAt,omitempty"`
	EndsAt        *time.Time      `json:"endsAt,omitempty"`
	// Visibility is who sees the table before the result is published
	// (VisibilityHidden), FreezeAt when a frozen one freezes.
	Visibility string     `json:"visibility"`
	FreezeAt   *time.Time `json:"freezeAt,omitempty"`
	// Weight is the Stage's percent in the result; absent unless the
	// Competition's Composite is a weighted sum.
	Weight *scoring.Points `json:"weight,omitempty" swaggertype:"number" example:"80"`
	// OutsideEvent is whether the dates of one of several Stages go outside
	// the Event's; absent when they do not.
	OutsideEvent bool      `json:"outsideEvent,omitempty"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`

	// advanced are the Entrants in it, nil for the first Stage (has).
	advanced map[uuid.UUID]bool
	// into are the Advancements to a later Stage by their times alone, those
	// taken back included (Competition.shownStage).
	into []Advancement
	// items are its Items in their order, the archived ones included; read
	// only when the strategy scores them (takesItems).
	items []Item
}

// Entrant is one row of the standings: a person, or a team.
type Entrant struct {
	ID            uuid.UUID `json:"id"`
	CompetitionID uuid.UUID `json:"competitionId"`
	Kind          string    `json:"kind"`
	TeamName      string    `json:"teamName,omitempty"`
	Status        string    `json:"status"`
	// StatusReason, StatusChangedAt and StatusChangedBy are the last
	// change's; absent on an Entrant whose status never changed.
	StatusReason    string     `json:"statusReason,omitempty"`
	StatusChangedAt *time.Time `json:"statusChangedAt,omitempty"`
	StatusChangedBy *uuid.UUID `json:"statusChangedBy,omitempty"`
	// StatusBasis is what the changer's right rested on, as an Entry's
	// Basis.
	StatusBasis string `json:"statusBasis,omitempty"`
	// NameHidden is whether the published results do not show the name, on
	// the person's objection (Service.HideName).
	NameHidden bool `json:"nameHidden"`
	// NameHiddenInSeries is whether the public results do not show the name
	// because the person's is hidden in the Series
	// (Service.HideSeriesName).
	NameHiddenInSeries bool `json:"nameHiddenInSeries"`
	// DisplayName is the person's name, or the team's.
	DisplayName string    `json:"displayName"`
	Members     []Member  `json:"members"`
	CreatedAt   time.Time `json:"createdAt"`
	// OpenedByMember is whether one of its own people opened the team
	// (TeamSignup): it has a captain, and its members leave on their own.
	// Absent on every other Entrant.
	OpenedByMember bool `json:"openedByMember,omitempty"`
	// addedBy is the organizer who added it, for the organizers' Awards
	// (ranOwn); nil on a team one of its own people opened.
	addedBy *uuid.UUID
}

// Member is a Ticket of the Event in an Entrant.
type Member struct {
	TicketID    uuid.UUID `json:"ticketId"`
	TicketType  string    `json:"ticketType"`
	DisplayName string    `json:"displayName"`
	// OwnerID is a registered Ticket's owner: nobody writes a score of an
	// Entrant they are in (ErrOwnEntrant). Never answered.
	OwnerID *uuid.UUID `json:"-"`
	// NameHidden is whether the published results do not show this member of
	// a team by name, on their objection (Service.HideMemberName).
	NameHidden bool `json:"nameHidden,omitempty"`
	// NameHiddenInSeries is whether the public results do not show this
	// member of a team by name, because the person's is hidden in the Series
	// (Service.HideSeriesName).
	NameHiddenInSeries bool `json:"nameHiddenInSeries,omitempty"`
}

// Entry is one ledger row: a score typed in, or a verdict on an Item; later
// an imported result.
type Entry struct {
	ID            uuid.UUID `json:"id"`
	CompetitionID uuid.UUID `json:"competitionId"`
	StageID       uuid.UUID `json:"stageId"`
	EntrantID     uuid.UUID `json:"entrantId"`
	// Source is scoring.SourceManual, scoring.SourceImport or, of a task solved
	// by its flag, scoring.SourceNative.
	Source string `json:"source"`
	// ImportID is the import that wrote the row, ExternalRank the place its
	// source gave the score; absent on a row typed in. A score that brings
	// an imported one back keeps its ExternalRank.
	ImportID     *uuid.UUID `json:"importId,omitempty"`
	ExternalRank *int       `json:"externalRank,omitempty"`
	// Points is null on a verdict: what it gives is the strategy's.
	Points *scoring.Points `json:"points"`
	// ItemID and Verdict are a verdict's; absent on a score.
	ItemID  *uuid.UUID      `json:"itemId,omitempty"`
	Verdict scoring.Verdict `json:"verdict,omitempty"`
	// Subtasks is what a rejected submission got from each subtask of the
	// Item; absent when nobody said.
	Subtasks   []scoring.Points `json:"subtasks,omitempty"`
	OccurredAt time.Time        `json:"occurredAt"`
	RecordedAt time.Time        `json:"recordedAt"`
	RecordedBy *uuid.UUID       `json:"recordedBy,omitempty"`
	// Basis is what its writer's authority was (authz.CompetitionBasis:
	// privileged, leader, member_setting, staff); empty on rows written
	// before it was kept.
	Basis string `json:"basis,omitempty"`
	// ReplacesID is the row this one corrected, revoked in the same write.
	ReplacesID   *uuid.UUID `json:"replacesId,omitempty"`
	RevokedAt    *time.Time `json:"revokedAt,omitempty"`
	RevokedBy    *uuid.UUID `json:"revokedBy,omitempty"`
	RevokeReason string     `json:"revokeReason,omitempty"`
	// RevokedBasis is the revoker's, as Basis.
	RevokedBasis string `json:"revokedBasis,omitempty"`
	// RestoresID is the revoked row whose score this one brings back,
	// RestoreReason why.
	RestoresID    *uuid.UUID `json:"restoresId,omitempty"`
	RestoreReason string     `json:"restoreReason,omitempty"`
	// RequestHash is the digest of the Idempotency-Key of the write that
	// wrote the row, "" without one. Never answered.
	RequestHash string `json:"-"`
}

// isLiveScore reports whether the row is the live score of its Entrant in the
// Stage, typed in or imported: there is at most one.
func (e Entry) isLiveScore(stageID uuid.UUID) bool {
	return e.StageID == stageID && e.Source != scoring.SourceNative && e.Points != nil && e.Verdict == "" && e.RevokedAt == nil
}

// Leaderboard is a Stage's live standings for its organizers: everyone who is
// in the Stage, whoever did not advance from it included.
type Leaderboard struct {
	CompetitionID uuid.UUID `json:"competitionId"`
	StageID       uuid.UUID `json:"stageId"`
	Strategy      string    `json:"strategy"`
	// AsOf is the earlier moment that was asked for; absent on the live
	// table.
	AsOf *time.Time `json:"asOf,omitempty"`
	// Public is the table outside the organizers' screens.
	Public TableView `json:"public"`
	// AheadOfPublic is whether the rows may hold what Public does not show
	// everyone, a later record, a row or a name: a screen that others see must
	// not show them.
	AheadOfPublic bool             `json:"aheadOfPublic"`
	Rows          []LeaderboardRow `json:"rows"`
}

// LeaderboardRow is an active Entrant's place. An Entrant without a score
// yet has neither rank nor score and comes after the ranked ones.
type LeaderboardRow struct {
	Rank        *int      `json:"rank"`
	EntrantID   uuid.UUID `json:"entrantId"`
	Kind        string    `json:"kind" enums:"individual,team" example:"individual"`
	DisplayName string    `json:"displayName"`
	Members     []Member  `json:"members"`
	// Score has the penalties and bonuses in it.
	Score *scoring.Points `json:"score"`
	// RawScore is the score without them: what a score form shows and
	// corrects. Null without a score, as Score.
	RawScore *scoring.Points `json:"rawScore"`
	// Adjustments is what the Entrant's live penalties and bonuses add up
	// to, negative when the penalties outweigh; absent without any. An
	// Entrant without a score has them too, and they count once it has one.
	Adjustments *scoring.Points `json:"adjustments,omitempty"`
	// TieReopened is whether the row shares its rank in a tie that was
	// decided before and has to be decided again: somebody else reached it,
	// so the tiebreak no longer counts (Adjustment.Lapsed).
	TieReopened bool `json:"tieReopened"`
	// EntryID is the Entrant's live manual score in the Stage: what a
	// correction names as replacesId, and what a revocation revokes. Null in
	// a Stage that is scored by verdicts.
	EntryID *uuid.UUID `json:"entryId"`
	// PenaltyTime is the minutes the solved Items took and their rejected
	// submissions cost, by the ICPC rules; absent under any other, and
	// without a score. It is no part of the score.
	PenaltyTime *int64 `json:"penaltyTime,omitempty" example:"135"`
	// PenaltySeconds is the penalty time by the AtCoder rules, in seconds;
	// absent as PenaltyTime is.
	PenaltySeconds *int64 `json:"penaltySeconds,omitempty" example:"963"`
	// Items are the Entrant's results on the Stage's Items, in their order;
	// absent in a Stage without any, and without a score.
	Items []scoring.ItemResult `json:"items,omitempty"`
	// PartiallyJudged is whether fewer judges scored the Entrant than the
	// Stage asks for, or one of them not on every criterion; absent when not,
	// and in a Stage judges do not score.
	PartiallyJudged bool `json:"partiallyJudged,omitempty"`
	// PublicScore is the Entrant's best score on the public rows of the answer
	// key, by which the table outside the organizers' screens ranks it, before
	// the penalties and bonuses; Score is on the private rows. Absent in a Stage
	// that files of predictions do not score.
	PublicScore *scoring.Points `json:"publicScore,omitempty"`
}

// HistoryEvent is a row of a Competition's lifecycle record
// (docs/competitions.md "History"). A client shows a kind it does not know
// without its detail: later releases write more of them.
type HistoryEvent struct {
	ID   uuid.UUID  `json:"id"`
	Kind audit.Kind `json:"kind" swaggertype:"string" example:"status"`
	At   time.Time  `json:"at"`
	// ActorID is who made the change; absent once their account is erased.
	ActorID *uuid.UUID `json:"actorId,omitempty"`
	// ActorName is their name now, "Silinmiş kullanıcı" without an account.
	ActorName string `json:"actorName" example:"Ayşe Işık"`
	// Basis is what their right rested on (privileged, leader,
	// member_setting, staff, judge, entrant); absent for a change made with
	// the Event's.
	Basis string `json:"basis,omitempty" example:"leader"`
	// PersonName is who was assigned as staff or as a judge, or taken back, by
	// their name now (staff_granted, staff_revoked, judge_*); absent once the
	// assignment names nobody, with their account or after the Event.
	PersonName string     `json:"personName,omitempty" example:"Ada Lovelace"`
	Data       audit.Data `json:"data"`
}

// actorName is how a record names the person who acted: by name while the
// account is active, else as a deleted one.
func actorName(state user.AccountState, first, last string) string {
	if name := strings.TrimSpace(first + " " + last); state == user.AccountActive && name != "" {
		return name
	}
	return user.DeletedDisplayName
}

// CopyInput is a Competition to copy into an Event: the copy's id, which the
// client makes, so a retried request finds the copy it made, the source and
// the copy's name (nil: the source's).
type CopyInput struct {
	ID       uuid.UUID
	SourceID uuid.UUID
	Name     *string
}

// CopyWrite is the copy the store writes into the Event.
type CopyWrite struct {
	ID       uuid.UUID
	SourceID uuid.UUID
	EventID  uuid.UUID
	Name     *string
	By       audit.Actor
	// Off are the strategies that are off (service.off): a Stage one of them
	// scores is scored by hand in the copy.
	Off []string
}

// CreateInput is a new Competition of an Event.
type CreateInput struct {
	Name        string
	Description string
	EntrantMode string
	// TeamMin and TeamMax are the team limits, 0 for none.
	TeamMin, TeamMax int
}

// UpdateInput changes what is given.
type UpdateInput struct {
	Name          *string
	Description   *string
	PublicResults *bool
	// EntrantMode, TeamMin and TeamMax (0 takes the limit off) change while
	// the Competition is a draft or open, EntrantMode only without Entrants
	// (ErrEntrantsExist).
	EntrantMode *string
	TeamMin     *int
	TeamMax     *int
	// Slug changes only until the first publication (ErrSlugFixed). Until
	// then a new Name alone also changes a slug core made of the old one.
	Slug *string
}

// apply is c with what is given changed, and the names, as the API spells
// them, of the fields that did change.
func (in UpdateInput) apply(c Competition) (Competition, []string) {
	fields := []string{}
	if in.Name != nil && *in.Name != c.Name {
		c.Name, fields = *in.Name, append(fields, "name")
	}
	if in.Description != nil && *in.Description != c.Description {
		c.Description, fields = *in.Description, append(fields, "description")
	}
	if in.PublicResults != nil && *in.PublicResults != c.PublicResults {
		c.PublicResults, fields = *in.PublicResults, append(fields, "publicResults")
	}
	if in.EntrantMode != nil && *in.EntrantMode != c.EntrantMode {
		c.EntrantMode, fields = *in.EntrantMode, append(fields, "entrantMode")
	}
	if in.TeamMin != nil && !sameInt(teamLimit(*in.TeamMin), c.TeamMin) {
		c.TeamMin, fields = teamLimit(*in.TeamMin), append(fields, "teamMin")
	}
	if in.TeamMax != nil && !sameInt(teamLimit(*in.TeamMax), c.TeamMax) {
		c.TeamMax, fields = teamLimit(*in.TeamMax), append(fields, "teamMax")
	}
	if in.Slug != nil && *in.Slug != c.Slug {
		c.Slug, fields = *in.Slug, append(fields, "slug")
	}
	return c, fields
}

// ScoreInput sets an Entrant's manual score in a Stage (the first one when
// StageID is nil). ReplacesID is the live score the caller saw and means to
// correct, with Reason; nil means the caller saw none. When the live score
// is not the one the caller saw, nothing is written (ErrScoreChanged).
type ScoreInput struct {
	EntrantID  uuid.UUID
	StageID    *uuid.UUID
	ReplacesID *uuid.UUID
	Points     scoring.Points
	Reason     string
}

// ManualScore is what the store writes for a ScoreInput.
type ManualScore struct {
	CompetitionID uuid.UUID
	StageID       uuid.UUID
	EntrantID     uuid.UUID
	ReplacesID    *uuid.UUID
	Points        scoring.Points
	Reason        string
	Actor         *uuid.UUID
	// Basis is the Actor's (authz.CompetitionBasis), kept on the new row and
	// on the revocation of the row it replaces.
	Basis string
	// RestoresID is the revoked row the score comes from, nil for a score
	// typed in. Then Reason is the restoration's, and never stands in for
	// ReplacesID.
	RestoresID *uuid.UUID
	// ExternalRank is that row's; nil for a score typed in.
	ExternalRank *int
}

// EntrantStatusChange is what the store writes for an Entrant's withdrawal,
// disqualification or reinstatement.
type EntrantStatusChange struct {
	CompetitionID uuid.UUID
	EntrantID     uuid.UUID
	// From are the statuses the change starts from.
	From   []string
	To     string
	Reason string
	By     audit.Actor
}

// Candidate is a Ticket of the Event an organizer may add as an Entrant
// (GET /v1/competitions/{id}/entrant-candidates): only what the choice
// needs. No e-mail, phone number or form answer: a member the Team's setting
// lets manage has no ticket.read.
type Candidate struct {
	TicketID    uuid.UUID `json:"ticketId"`
	DisplayName string    `json:"displayName"`
	TicketType  string    `json:"ticketType"`
	// CheckedIn is whether the Ticket came (AttendanceCheckedIn).
	CheckedIn bool `json:"checkedIn"`
	// Entrant is whether the Ticket already is in an Entrant of the
	// Competition.
	Entrant bool `json:"entrant"`
}

// CandidateFilter narrows the candidates: Query a part of the name (case
// aside), CheckedIn whether the Ticket came.
type CandidateFilter struct {
	Query     string
	CheckedIn *bool
}

// TicketRef is what entrant creation checks of a Ticket.
type TicketRef struct {
	ID      uuid.UUID
	EventID uuid.UUID
	// OwnerID is a registered Ticket's owner.
	OwnerID *uuid.UUID
}

// memberName is how an Entrant member is shown: a registered Ticket's owner
// by name, "Silinmiş kullanıcı" once the account is being deleted or gone,
// a guest Ticket by the guest's name until it is erased.
func memberName(ticketType string, ownerState user.AccountState, ownerFirst, ownerLast, guestFirst, guestLast string) string {
	var name string
	if ticketType == ticket.Registered {
		if ownerState == user.AccountActive {
			name = ownerFirst + " " + ownerLast
		}
	} else {
		name = guestFirst + " " + guestLast
	}
	if name = strings.TrimSpace(name); name == "" {
		return user.DeletedDisplayName
	}
	return name
}

// holderGone reports whether nobody is left behind the Ticket: its account
// is deleted (or being deleted), or a guest's name was erased.
func holderGone(ticketType string, ownerState user.AccountState, guestFirst, guestLast string) bool {
	if ticketType == ticket.Registered {
		return ownerState != user.AccountActive
	}
	return strings.TrimSpace(guestFirst+guestLast) == ""
}
