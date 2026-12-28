package competition

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/ownerteam"
)

// Service is the organizers' side of competitions, and Mine a person's own.
// Every other call is decided by the authorizer on the Event's Owner team
// (authz.TypeCompetition): a Leader of that team, or competition:manage.
type Service interface {
	Create(ctx context.Context, p authz.Principal, eventID uuid.UUID, in CreateInput) (Competition, error)
	// Copy copies one Competition into the Event, for who may manage both
	// Events' Competitions. The same id from the same source into the same
	// Event answers the copy made already (fresh false); an id any other
	// Competition has is ErrConflict.
	Copy(ctx context.Context, p authz.Principal, eventID uuid.UUID, in CopyInput) (c Competition, fresh bool, err error)
	ListByEvent(ctx context.Context, p authz.Principal, eventID uuid.UUID, visibility lifecycle.Visibility) ([]Competition, error)
	Get(ctx context.Context, p authz.Principal, id uuid.UUID) (Competition, error)
	Update(ctx context.Context, p authz.Principal, id uuid.UUID, in UpdateInput) (Competition, error)

	Open(ctx context.Context, p authz.Principal, id uuid.UUID) (Competition, error)
	Start(ctx context.Context, p authz.Principal, id uuid.UUID) (Competition, error)
	Close(ctx context.Context, p authz.Principal, id uuid.UUID) (Competition, error)
	Reopen(ctx context.Context, p authz.Principal, id uuid.UUID) (Competition, error)
	Cancel(ctx context.Context, p authz.Principal, id uuid.UUID, reason string) (Competition, error)
	Archive(ctx context.Context, p authz.Principal, id uuid.UUID) error
	Restore(ctx context.Context, p authz.Principal, id uuid.UUID) (Competition, error)
	// History is who created, edited, moved, archived or copied the
	// Competition, latest first.
	History(ctx context.Context, p authz.Principal, id uuid.UUID) ([]HistoryEvent, error)

	AddEntrants(ctx context.Context, p authz.Principal, id uuid.UUID, ticketIDs []uuid.UUID) ([]Entrant, error)
	// AddTeam adds a team of the Tickets by name, ChangeTeam renames one and
	// takes members out and in; nobody changes a team they are in, or puts
	// themselves into one that is there.
	AddTeam(ctx context.Context, p authz.Principal, id uuid.UUID, name string, ticketIDs []uuid.UUID) (Entrant, error)
	ChangeTeam(ctx context.Context, p authz.Principal, id, entrantID uuid.UUID, in TeamInput) (Entrant, error)
	// ImportTeams makes the teams of a list (docs/competitions.md "Teams from
	// a list"), or with dryRun only says what it would make. A list with a bad
	// row writes nothing: TeamImportRefusedError.
	ImportTeams(ctx context.Context, p authz.Principal, id uuid.UUID, text string, dryRun bool) (TeamImport, error)
	// AddEntrantsFromAttendance adds the Event's Tickets of scope that are
	// not in the Competition yet; the others are counted, not refused.
	AddEntrantsFromAttendance(ctx context.Context, p authz.Principal, id uuid.UUID, scope AttendanceScope) (AttendanceEntrants, error)
	Entrants(ctx context.Context, p authz.Principal, id uuid.UUID) ([]Entrant, error)
	// Withdraw and Disqualify take an Entrant out of the standings,
	// Reinstate brings it back; its ledger rows stay as they are. Each needs
	// a reason, and nobody does it to an Entrant they are in.
	Withdraw(ctx context.Context, p authz.Principal, id, entrantID uuid.UUID, reason string) (Entrant, error)
	Disqualify(ctx context.Context, p authz.Principal, id, entrantID uuid.UUID, reason string) (Entrant, error)
	Reinstate(ctx context.Context, p authz.Principal, id, entrantID uuid.UUID, reason string) (Entrant, error)

	SetScore(ctx context.Context, p authz.Principal, id uuid.UUID, in ScoreInput) (Entry, error)
	// SetScores is SetScore for several Entrants, all or none: on SetScore's
	// terms for each (*ScoresError names the refused ones), but a live score
	// is only replaced by the item that names it.
	SetScores(ctx context.Context, p authz.Principal, id uuid.UUID, in ScoresInput) ([]Entry, error)
	Revoke(ctx context.Context, p authz.Principal, id, entryID uuid.UUID, reason string) (Entry, error)
	// RestoreEntry writes a revoked row's score or verdict again, as a new
	// row. replacesID is the live score the caller saw and means to replace;
	// with nil a live score is never overwritten (ErrScoreChanged). A verdict
	// replaces nothing, and comes back once (ErrConflict).
	RestoreEntry(ctx context.Context, p authz.Principal, id, entryID uuid.UUID, replacesID *uuid.UUID, reason string) (Entry, error)
	Entries(ctx context.Context, p authz.Principal, id uuid.UUID) ([]Entry, error)

	// A Stage's strategy and its Items (stage.go).
	//
	// Strategies are the ones a Stage may be given, by key.
	Strategies() []string
	// UpdateStage changes how the Stage is scored; the standings are the new
	// setting's from then on. ErrReasonRequired once there is a result that
	// changes with it (rescoreNeedsReason).
	UpdateStage(ctx context.Context, p authz.Principal, id, stageID uuid.UUID, in StageInput) (Competition, error)
	// Items are the Stage's, the archived ones included.
	Items(ctx context.Context, p authz.Principal, id, stageID uuid.UUID) ([]Item, error)
	CreateItem(ctx context.Context, p authz.Principal, id, stageID uuid.UUID, in ItemInput) (Item, error)
	UpdateItem(ctx context.Context, p authz.Principal, id, stageID, itemID uuid.UUID, in ItemInput) (Item, error)
	// AddVerdict writes what became of an Entrant's submission to an Item,
	// on SetScore's terms; Revoke takes one back.
	AddVerdict(ctx context.Context, p authz.Principal, id, stageID uuid.UUID, in VerdictInput) (Entry, error)

	// Several Stages (advancement.go, composite.go). A Competition starts with
	// one.
	//
	// AddStage adds a Stage after the ones there are, with nobody in it:
	// ErrStageOverlap when it would start before one of them ends.
	AddStage(ctx context.Context, p authz.Principal, id uuid.UUID, in AddStageInput) (Competition, error)
	// ArchiveStage takes a Stage nobody is advanced to or from out of the
	// Competition; its ledger rows stay and count nowhere. The first one stays
	// (ErrFirstStage).
	ArchiveStage(ctx context.Context, p authz.Principal, id, stageID uuid.UUID, reason string) (Competition, error)
	// SetComposite replaces how the result is made of the Stages.
	SetComposite(ctx context.Context, p authz.Principal, id uuid.UUID, in CompositeInput) (Competition, error)
	// Advance takes the Entrants that meet the rule to the next Stage, once:
	// ErrAdvanced until the Advancement there is is taken back.
	Advance(ctx context.Context, p authz.Principal, id, stageID uuid.UUID, in AdvanceInput) (Advancement, error)
	// RevokeAdvancement takes an Advancement back, whatever the next Stage has
	// by then: its ledger rows stay, and count again for whoever advances
	// again. ErrAdvanced while the next Stage has an Advancement of its own.
	RevokeAdvancement(ctx context.Context, p authz.Principal, id, advancementID uuid.UUID, reason string) (Advancement, error)
	// Advancements are the Competition's, revoked ones included, the latest
	// first.
	Advancements(ctx context.Context, p authz.Principal, id uuid.UUID) ([]Advancement, error)

	// PreviewImport is what ImportResults would write of the file, and
	// writes nothing; both on SetScore's terms (import.go).
	PreviewImport(ctx context.Context, p authz.Principal, id uuid.UUID, in ImportInput) (ImportPreview, error)
	// ImportResults writes the previewed rows, all or none:
	// ErrImportChanged when they are others by now, *ImportRefusedError when
	// some cannot be written and in.SkipRefused is false.
	ImportResults(ctx context.Context, p authz.Principal, id uuid.UUID, in ImportInput) (Import, error)
	Imports(ctx context.Context, p authz.Principal, id uuid.UUID) ([]Import, error)
	// RevertImport revokes every live row of the import; one that a typed
	// score replaced since stays replaced.
	RevertImport(ctx context.Context, p authz.Principal, id, importID uuid.UUID, reason string) (Import, error)

	// Adjust writes a penalty, a bonus or a tiebreak, RevokeAdjustment
	// takes one back; both on SetScore's terms.
	Adjust(ctx context.Context, p authz.Principal, id uuid.UUID, in AdjustmentInput) (Adjustment, error)
	RevokeAdjustment(ctx context.Context, p authz.Principal, id, adjustmentID uuid.UUID, reason string) (Adjustment, error)
	Adjustments(ctx context.Context, p authz.Principal, id uuid.UUID) ([]Adjustment, error)
	// EntrantCandidates are the Event's Tickets an organizer may add, with
	// no personal data beyond the name (Candidate).
	EntrantCandidates(ctx context.Context, p authz.Principal, id uuid.UUID, filter CandidateFilter) ([]Candidate, error)
	Leaderboard(ctx context.Context, p authz.Principal, id uuid.UUID) (Leaderboard, error)
	// LeaderboardAt is a Stage's Leaderboard, the first one's on nil, at an
	// earlier moment (Past.at), nil for now.
	LeaderboardAt(ctx context.Context, p authz.Principal, id uuid.UUID, stageID *uuid.UUID, asOf *time.Time) (Leaderboard, error)
	// ExportLeaderboard is Leaderboard for a file. The Entrants' e-mail
	// addresses come only when asked for, to who may read the Event's
	// Tickets, and the lifecycle record says who took them.
	ExportLeaderboard(ctx context.Context, p authz.Principal, id uuid.UUID, stageID *uuid.UUID, withEmail bool) (LeaderboardExport, error)

	// Awards are the Competition's Awards, archived ones included. The
	// writes below take a Competition that takes a score; a published
	// version keeps the Awards it gave.
	Awards(ctx context.Context, p authz.Principal, id uuid.UUID) ([]Award, error)
	CreateAward(ctx context.Context, p authz.Principal, id uuid.UUID, kind string, in AwardInput) (Award, error)
	UpdateAward(ctx context.Context, p authz.Principal, id, awardID uuid.UUID, in AwardInput) (Award, error)
	// DeleteAward deletes one no published version names (ErrAwardPublished).
	DeleteAward(ctx context.Context, p authz.Principal, id, awardID uuid.UUID) error
	// ArchiveAward leaves the Award out of the versions to come,
	// RestoreAward takes it back in, with its recipients.
	ArchiveAward(ctx context.Context, p authz.Principal, id, awardID uuid.UUID) (Award, error)
	RestoreAward(ctx context.Context, p authz.Principal, id, awardID uuid.UUID) (Award, error)
	// GiveAward gives a manual Award to an active Entrant, TakeAward takes
	// it back. Nobody does it for an Entrant they are in.
	GiveAward(ctx context.Context, p authz.Principal, id, awardID, entrantID uuid.UUID) (Award, error)
	TakeAward(ctx context.Context, p authz.Principal, id, awardID, entrantID uuid.UUID) (Award, error)

	// PreviewResult is what publishing the result now would write, and the
	// digest PublishResult names.
	PreviewResult(ctx context.Context, p authz.Principal, id uuid.UUID) (ResultPreview, error)
	// PublishResult writes the previewed result as the Competition's next
	// version, a snapshot no later change touches; a running Competition is
	// closed with it.
	PublishResult(ctx context.Context, p authz.Principal, id uuid.UUID, in PublishInput) (Result, error)
	Results(ctx context.Context, p authz.Principal, id uuid.UUID) ([]ResultVersion, error)
	Result(ctx context.Context, p authz.Principal, id uuid.UUID, version int) (Result, error)
	// HideName keeps an Entrant's name off every published version, the
	// ones there are and the ones to come, for good.
	HideName(ctx context.Context, p authz.Principal, id, entrantID uuid.UUID, reason string) error
	// HideMemberName is HideName for one member of a team, by Ticket.
	HideMemberName(ctx context.Context, p authz.Principal, id, entrantID, ticketID uuid.UUID, reason string) error

	// The Series and the Competitions in them (series.go).
	CreateSeries(ctx context.Context, p authz.Principal, in SeriesInput) (Series, error)
	ListSeries(ctx context.Context, p authz.Principal, ownerTeam string, visibility lifecycle.Visibility) ([]Series, error)
	GetSeries(ctx context.Context, p authz.Principal, id uuid.UUID) (Series, error)
	UpdateSeries(ctx context.Context, p authz.Principal, id uuid.UUID, in SeriesInput) (Series, error)
	// SetSeriesPeriods replaces the whole list; *PeriodError names a refused
	// one.
	SetSeriesPeriods(ctx context.Context, p authz.Principal, id uuid.UUID, periods []SeriesPeriod, basedOn *time.Time) (Series, error)
	ArchiveSeries(ctx context.Context, p authz.Principal, id uuid.UUID) error
	RestoreSeries(ctx context.Context, p authz.Principal, id uuid.UUID) (Series, error)
	SeriesHistory(ctx context.Context, p authz.Principal, id uuid.UUID) ([]HistoryEvent, error)
	// HideSeriesName keeps the name of the Entrant's person off every public
	// result of the Series, the ones there are and the ones to come;
	// ShowSeriesName takes that back. ticketID names a member of a team.
	// ErrPersonUnknown for a team without one, and for someone no other
	// Ticket can be matched to.
	HideSeriesName(ctx context.Context, p authz.Principal, seriesID, entrantID uuid.UUID, ticketID *uuid.UUID) error
	ShowSeriesName(ctx context.Context, p authz.Principal, seriesID, entrantID uuid.UUID, ticketID *uuid.UUID) error
	// SeriesLeaderboard adds up the published results only.
	SeriesLeaderboard(ctx context.Context, p authz.Principal, id uuid.UUID, f LeaderboardFilter) (SeriesLeaderboard, error)
	// CreateInSeries is Create in the Series, by the Event's name on "".
	CreateInSeries(ctx context.Context, p authz.Principal, seriesID, eventID uuid.UUID, name string) (Competition, error)
	// SetSeries puts the Competition into the Series, or out of its one on
	// nil.
	SetSeries(ctx context.Context, p authz.Principal, id uuid.UUID, seriesID *uuid.UUID) (Competition, error)

	// Mine are the Competitions the caller's own Tickets are in, the
	// latest Event first. Not an organizer's call: any signed-in person's.
	Mine(ctx context.Context, p authz.Principal) ([]MyCompetition, error)

	StaffService
}

// Limits of what an organizer types in.
const (
	MaxNameRunes        = 200
	MaxDescriptionRunes = 5000
	MaxReasonRunes      = 1000
	// MaxEntrantsPerRequest bounds one AddEntrants call.
	MaxEntrantsPerRequest = 500
)

// What each status allows (spec §7): Entrants join while the Competition is
// a draft, open or running; scores are written in every status but
// cancelled, closed included, since results are mostly typed in after the
// Event; an Entrant is withdrawn, disqualified or reinstated whenever a
// score may be written.
var (
	entrantStatuses = []Status{StatusDraft, StatusOpen, StatusRunning}
	scoreStatuses   = []Status{StatusDraft, StatusOpen, StatusRunning, StatusClosed}
)

type service struct {
	store  Store
	events event.Store
	authz  authz.Authorizer
	teams  *ownerteam.Rule
	people StaffPeople
	// publicOff is whether the public pages are off (WithPublic).
	publicOff bool
	// judges is set while judges score (WithJudging).
	judges JudgeQueues
	// predictions is whether files of predictions are scored (WithPredictions).
	predictions bool
	// flags is whether tasks are solved by their flags (WithFlags).
	flags bool
}

// Option configures the Service.
type Option func(*service)

// WithOwnerTeams checks a Series' Owner team and finds its Sub-teams by rule.
// Without it a code is kept as given and no team has Sub-teams.
func WithOwnerTeams(rule *ownerteam.Rule) Option {
	return func(s *service) { s.teams = rule }
}

// WithPublic tells whether the public pages are on: with p nil nobody but the
// organizers sees a table. Without it they are.
func WithPublic(p *Public) Option {
	return func(s *service) { s.publicOff = p == nil }
}

// WithJudging lets a Stage be scored by judges (docs/competition-judging.md),
// and keeps its table from one who has something left in judges. Without it no
// Stage is made one.
func WithJudging(judges JudgeQueues) Option {
	return func(s *service) { s.judges = judges }
}

// WithPredictions lets files of predictions score a Stage
// (docs/competition-predictions.md). Without it no Stage is made one.
func WithPredictions() Option {
	return func(s *service) { s.predictions = true }
}

// WithFlags lets tasks solved by their flags score a Stage
// (docs/competition-flags.md). Without it no Stage is made one.
func WithFlags() Option {
	return func(s *service) { s.flags = true }
}

func NewService(store Store, events event.Store, az authz.Authorizer, options ...Option) Service {
	s := &service{store: store, events: events, authz: az}
	for _, option := range options {
		option(s)
	}
	return s
}

// eventFor is the Competition's Event; an archived Event hides its
// Competitions (spec §7), and so does a draft from whoever may not see it
// (ADR 0066, event.VisibleTo).
func (s *service) eventFor(ctx context.Context, p authz.Principal, eventID uuid.UUID) (event.Event, error) {
	return s.visibleEvent(ctx, p, eventID, s.events.Get)
}

// visibleEvent is the Event get reads, as p may see it.
func (s *service) visibleEvent(ctx context.Context, p authz.Principal, eventID uuid.UUID, get func(context.Context, uuid.UUID) (event.Event, error)) (event.Event, error) {
	if eventID == uuid.Nil {
		return event.Event{}, ErrNotFound
	}
	ev, err := get(ctx, eventID)
	if errors.Is(err, event.ErrNotFound) {
		return event.Event{}, ErrNotFound
	}
	if err != nil {
		return event.Event{}, err
	}
	if !event.VisibleTo(s.authz, &p, ev) {
		return event.Event{}, ErrNotFound
	}
	return ev, nil
}

func (s *service) allow(p authz.Principal, ev event.Event, action authz.Action) error {
	if !s.authz.Allow(p, event.AuthzResource(ev, authz.TypeCompetition, time.Now()), action) {
		return ErrForbidden
	}
	return nil
}

// actor is p in the lifecycle record of ev's Competitions.
func (s *service) actor(p authz.Principal, ev event.Event) audit.Actor {
	return audit.Actor{
		ID:    lifecycle.ActorID(p.ID),
		Basis: string(s.authz.CompetitionBasis(p, event.AuthzResource(ev, authz.TypeCompetition, time.Now()))),
	}
}

// load is a Competition the caller may act on, with its Owner team.
func (s *service) load(ctx context.Context, p authz.Principal, id uuid.UUID, action authz.Action, includeArchived bool) (Competition, error) {
	c, _, err := s.loadToChange(ctx, p, id, action, includeArchived)
	return c, err
}

// loadToChange is load for a change the lifecycle record keeps.
func (s *service) loadToChange(ctx context.Context, p authz.Principal, id uuid.UUID, action authz.Action, includeArchived bool) (Competition, audit.Actor, error) {
	c, ev, err := s.fetch(ctx, p, id, includeArchived)
	if err != nil {
		return Competition{}, audit.Actor{}, err
	}
	if err := s.allow(p, ev, action); err != nil {
		return Competition{}, audit.Actor{}, err
	}
	return c, s.actor(p, ev), nil
}

// loadArchived is loadToChange for what does not wait for the Competition: one
// archived or not, of an Event archived or not.
func (s *service) loadArchived(ctx context.Context, p authz.Principal, id uuid.UUID, action authz.Action) (Competition, audit.Actor, error) {
	c, err := s.store.GetIncludingArchived(ctx, id)
	if err != nil {
		return Competition{}, audit.Actor{}, err
	}
	ev, err := s.visibleEvent(ctx, p, c.EventID, s.events.GetIncludingArchived)
	if err == nil {
		ev, err = s.withStaff(ctx, p, ev, c.ID)
	}
	if err != nil {
		return Competition{}, audit.Actor{}, err
	}
	if err := s.allow(p, ev, action); err != nil {
		return Competition{}, audit.Actor{}, err
	}
	return s.of(p, ev, c), s.actor(p, ev), nil
}

// loadWriter is load for a write the ledger keeps, with the basis the
// caller writes on (authz.CompetitionBasis); the decision is Update's.
func (s *service) loadWriter(ctx context.Context, p authz.Principal, id uuid.UUID) (Competition, authz.CompetitionBasis, error) {
	c, ev, err := s.fetch(ctx, p, id, false)
	if err != nil {
		return Competition{}, "", err
	}
	basis := s.authz.CompetitionBasis(p, event.AuthzResource(ev, authz.TypeCompetition, time.Now()))
	if basis == "" {
		return Competition{}, "", ErrForbidden
	}
	return c, basis, nil
}

// fetch is the Competition and its Event, as the caller may see them; the
// Event says whether the caller is staff of this Competition (withStaff).
func (s *service) fetch(ctx context.Context, p authz.Principal, id uuid.UUID, includeArchived bool) (Competition, event.Event, error) {
	get := s.store.Get
	if includeArchived {
		get = s.store.GetIncludingArchived
	}
	c, err := get(ctx, id)
	if err != nil {
		return Competition{}, event.Event{}, err
	}
	ev, err := s.eventFor(ctx, p, c.EventID)
	if err == nil {
		ev, err = s.withStaff(ctx, p, ev, c.ID)
	}
	if err != nil {
		return Competition{}, event.Event{}, err
	}
	return s.of(p, ev, c), ev, nil
}

// of is c with what it takes from its Event and the caller.
func (s *service) of(p authz.Principal, ev event.Event, c Competition) Competition {
	c.OwnerTeam = ev.OwnerTeam
	c.markOutside(ev.StartDate, ev.EndDate)
	c.Can.Publish = s.allow(p, ev, authz.Publish) == nil
	c.Can.AssignStaff = s.allow(p, ev, authz.Assign) == nil
	c.Can.AssignJudges = s.judges != nil && c.Can.AssignStaff
	c.Can.Archive = s.allow(p, ev, authz.Delete) == nil
	c.Can.AttachSeries = ev.OwnerTeam != "" && s.allow(p, ev, authz.Create) == nil &&
		(c.SeriesID == nil || s.authz.Allow(p, Series{OwnerTeam: c.seriesTeam}.resource(), authz.Create))
	return c
}

// inEntrant reports whether p owns one of e's Tickets.
func inEntrant(p authz.Principal, e Entrant) bool {
	id, err := uuid.Parse(p.ID)
	return err == nil && owns(id, e)
}

// owns reports whether the person owns one of e's Tickets.
func owns(person uuid.UUID, e Entrant) bool {
	return slices.ContainsFunc(e.Members, func(m Member) bool { return m.OwnerID != nil && *m.OwnerID == person })
}

// answer is the Competition as the API answers it: got, as the store gave it,
// with what loaded, the same Competition or one of its Event, has beyond it.
func (s *service) answer(ctx context.Context, loaded, got Competition, err error) (Competition, error) {
	if err != nil {
		return Competition{}, err
	}
	got.OwnerTeam, got.Can = loaded.OwnerTeam, loaded.Can
	got.markOutside(loaded.eventStarts, loaded.eventEnds)
	// An archived Series is nowhere to be read, so nothing points to it.
	if got.seriesArchived {
		got.SeriesID, got.ScorePresets = nil, []scoring.Points{}
	}
	if got.UnpublishedChanges, err = s.unpublishedChanges(ctx, got); err != nil {
		return Competition{}, err
	}
	return got, nil
}

func cleanName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", ErrNameRequired
	}
	if utf8.RuneCountInString(name) > MaxNameRunes {
		return "", ErrNameTooLong
	}
	return name, nil
}

func cleanDescription(raw string) (string, error) {
	desc := strings.TrimSpace(raw)
	if utf8.RuneCountInString(desc) > MaxDescriptionRunes {
		return "", ErrDescriptionTooLong
	}
	return desc, nil
}

// cleanReason is a reason the caller must give: ErrReasonRequired when
// empty.
func cleanReason(raw string) (string, error) {
	reason := strings.TrimSpace(raw)
	if reason == "" {
		return "", ErrReasonRequired
	}
	if utf8.RuneCountInString(reason) > MaxReasonRunes {
		return "", ErrReasonTooLong
	}
	return reason, nil
}

func (s *service) Create(ctx context.Context, p authz.Principal, eventID uuid.UUID, in CreateInput) (Competition, error) {
	ev, err := s.eventFor(ctx, p, eventID)
	if err != nil {
		return Competition{}, err
	}
	if err := s.allow(p, ev, authz.Create); err != nil {
		return Competition{}, err
	}
	return s.create(ctx, p, ev, in, nil)
}

// create is Create once the caller may, in the Series when one is given.
func (s *service) create(ctx context.Context, p authz.Principal, ev event.Event, in CreateInput, seriesID *uuid.UUID) (Competition, error) {
	name, err := cleanName(in.Name)
	if err != nil {
		return Competition{}, err
	}
	desc, err := cleanDescription(in.Description)
	if err != nil {
		return Competition{}, err
	}
	mode := ModeIndividual
	if in.EntrantMode != "" {
		if mode, err = cleanEntrantMode(in.EntrantMode); err != nil {
			return Competition{}, err
		}
	}
	least, most := teamLimit(in.TeamMin), teamLimit(in.TeamMax)
	if err := checkTeamSize(least, most); err != nil {
		return Competition{}, err
	}
	strategy, _ := scoring.Lookup(scoring.SourceManual)
	config := json.RawMessage(`{}`)
	if err := strategy.Validate(config); err != nil {
		return Competition{}, err
	}
	created, err := s.store.Create(ctx, Competition{
		EventID: ev.ID, Name: name, Description: desc, EntrantMode: mode, TeamMin: least, TeamMax: most,
		Status: StatusDraft, SeriesID: seriesID,
	}, Stage{Position: 1, Strategy: strategy.Key(), Config: config, ConfigVersion: 1, Visibility: VisibilityHidden}, s.actor(p, ev))
	return s.answer(ctx, s.of(p, ev, created), created, err)
}

func (s *service) Copy(ctx context.Context, p authz.Principal, eventID uuid.UUID, in CopyInput) (Competition, bool, error) {
	target, err := s.eventFor(ctx, p, eventID)
	if err != nil {
		return Competition{}, false, err
	}
	if err := s.allow(p, target, authz.Create); err != nil {
		return Competition{}, false, err
	}
	if in.ID == uuid.Nil || in.SourceID == uuid.Nil {
		return Competition{}, false, ErrInvalid
	}
	if in.Name != nil {
		name, err := cleanName(*in.Name)
		if err != nil {
			return Competition{}, false, err
		}
		in.Name = &name
	}
	// A retried request finds its copy whatever became of the source or of
	// the Event since.
	if made, ok, err := s.madeCopy(ctx, p, target, in); ok || err != nil {
		return made, false, err
	}
	// Whoever may not even read the source is not told that it is there.
	_, source, err := s.fetch(ctx, p, in.SourceID, false)
	if err != nil {
		return Competition{}, false, err
	}
	if s.allow(p, source, authz.Read) != nil {
		return Competition{}, false, ErrNotFound
	}
	if err := s.allow(p, source, authz.Update); err != nil {
		return Competition{}, false, err
	}
	copied, err := s.store.Copy(ctx, CopyWrite{
		ID: in.ID, SourceID: in.SourceID, EventID: target.ID, Name: in.Name, By: s.actor(p, target), Off: s.off(),
	})
	if errors.Is(err, ErrConflict) {
		// Another request took the id meanwhile: the same copy, or not.
		if made, ok, err := s.madeCopy(ctx, p, target, in); ok || err != nil {
			return made, false, err
		}
	}
	copied, err = s.answer(ctx, s.of(p, target, Competition{}), copied, err)
	return copied, err == nil, err
}

// madeCopy finds the copy a request with the id made already: ok when the id
// is a current Competition of the target copied from the same source,
// ErrConflict when it is any other, nothing when the id is free.
func (s *service) madeCopy(ctx context.Context, p authz.Principal, target event.Event, in CopyInput) (Competition, bool, error) {
	existing, err := s.store.GetIncludingArchived(ctx, in.ID)
	if errors.Is(err, ErrNotFound) {
		return Competition{}, false, nil
	}
	if err != nil {
		return Competition{}, false, err
	}
	history, err := s.store.History(ctx, in.ID)
	if err != nil {
		return Competition{}, false, err
	}
	if existing.ArchivedAt != nil || existing.EventID != target.ID || !slices.ContainsFunc(history, func(e HistoryEvent) bool {
		return e.Kind == audit.CopiedFrom && e.Data.CompetitionID != nil && *e.Data.CompetitionID == in.SourceID
	}) {
		return Competition{}, false, ErrConflict
	}
	existing, err = s.answer(ctx, s.of(p, target, existing), existing, nil)
	return existing, err == nil, err
}

func (s *service) ListByEvent(ctx context.Context, p authz.Principal, eventID uuid.UUID, visibility lifecycle.Visibility) ([]Competition, error) {
	ev, err := s.eventFor(ctx, p, eventID)
	if err != nil {
		return nil, err
	}
	if err := s.allow(p, ev, authz.Read); err != nil {
		return nil, err
	}
	list, err := s.store.ListByEvent(ctx, ev.ID, visibility)
	if err != nil {
		return nil, err
	}
	for i, c := range list {
		if list[i], err = s.answer(ctx, s.of(p, ev, c), c, nil); err != nil {
			return nil, err
		}
	}
	return list, nil
}

func (s *service) Get(ctx context.Context, p authz.Principal, id uuid.UUID) (Competition, error) {
	c, err := s.load(ctx, p, id, authz.Read, false)
	return s.answer(ctx, c, c, err)
}

func (s *service) Update(ctx context.Context, p authz.Principal, id uuid.UUID, in UpdateInput) (Competition, error) {
	c, by, err := s.loadToChange(ctx, p, id, authz.Update, false)
	if err != nil {
		return Competition{}, err
	}
	if c.Status == StatusCancelled {
		return Competition{}, ErrStatus
	}
	if in.Name != nil {
		name, err := cleanName(*in.Name)
		if err != nil {
			return Competition{}, err
		}
		in.Name = &name
	}
	if in.Description != nil {
		desc, err := cleanDescription(*in.Description)
		if err != nil {
			return Competition{}, err
		}
		in.Description = &desc
	}
	if in.EntrantMode != nil {
		if _, err := cleanEntrantMode(*in.EntrantMode); err != nil {
			return Competition{}, err
		}
	}
	if in.Slug != nil && !validSlug(*in.Slug) {
		return Competition{}, ErrSlugInvalid
	}
	updated, err := s.store.Update(ctx, c.ID, in, by)
	return s.answer(ctx, c, updated, err)
}

func (s *service) transition(ctx context.Context, p authz.Principal, id uuid.UUID, from []Status, to Status, reason string) (Competition, error) {
	c, by, err := s.loadToChange(ctx, p, id, authz.Update, false)
	if err != nil {
		return Competition{}, err
	}
	moved, err := s.store.Transition(ctx, id, from, to, reason, by)
	return s.answer(ctx, c, moved, err)
}

func (s *service) Open(ctx context.Context, p authz.Principal, id uuid.UUID) (Competition, error) {
	return s.transition(ctx, p, id, []Status{StatusDraft}, StatusOpen, "")
}

func (s *service) Start(ctx context.Context, p authz.Principal, id uuid.UUID) (Competition, error) {
	return s.transition(ctx, p, id, []Status{StatusDraft, StatusOpen}, StatusRunning, "")
}

func (s *service) Close(ctx context.Context, p authz.Principal, id uuid.UUID) (Competition, error) {
	return s.transition(ctx, p, id, []Status{StatusDraft, StatusOpen, StatusRunning}, StatusClosed, "")
}

// Reopen takes a closed Competition back to running, to add a forgotten
// Entrant.
func (s *service) Reopen(ctx context.Context, p authz.Principal, id uuid.UUID) (Competition, error) {
	return s.transition(ctx, p, id, []Status{StatusClosed}, StatusRunning, "")
}

// Cancel is final and needs its reason.
func (s *service) Cancel(ctx context.Context, p authz.Principal, id uuid.UUID, reason string) (Competition, error) {
	if _, err := s.load(ctx, p, id, authz.Update, false); err != nil {
		return Competition{}, err
	}
	why, err := cleanReason(reason)
	if err != nil {
		return Competition{}, err
	}
	return s.transition(ctx, p, id, []Status{StatusDraft, StatusOpen, StatusRunning, StatusClosed}, StatusCancelled, why)
}

func (s *service) Archive(ctx context.Context, p authz.Principal, id uuid.UUID) error {
	_, by, err := s.loadToChange(ctx, p, id, authz.Delete, true)
	if err != nil {
		return err
	}
	return s.store.Archive(ctx, id, by)
}

func (s *service) Restore(ctx context.Context, p authz.Principal, id uuid.UUID) (Competition, error) {
	c, by, err := s.loadToChange(ctx, p, id, authz.Delete, true)
	if err != nil {
		return Competition{}, err
	}
	if err := s.store.Restore(ctx, id, by); err != nil {
		return Competition{}, err
	}
	restored, err := s.store.Get(ctx, id)
	return s.answer(ctx, c, restored, err)
}

func (s *service) History(ctx context.Context, p authz.Principal, id uuid.UUID) ([]HistoryEvent, error) {
	c, err := s.load(ctx, p, id, authz.Read, false)
	if err != nil {
		return nil, err
	}
	history, err := s.store.History(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	return s.historyFor(ctx, p, c.ID, history)
}

func allowed(status Status, in []Status) bool {
	for _, s := range in {
		if s == status {
			return true
		}
	}
	return false
}

func (s *service) AddEntrants(ctx context.Context, p authz.Principal, id uuid.UUID, ticketIDs []uuid.UUID) ([]Entrant, error) {
	c, err := s.load(ctx, p, id, authz.Update, false)
	if err != nil {
		return nil, err
	}
	if !allowed(c.Status, entrantStatuses) {
		return nil, ErrStatus
	}
	if _, err := s.eventTickets(ctx, c, ticketIDs); err != nil {
		return nil, err
	}
	newIDs, err := s.store.AddIndividuals(ctx, c.ID, ticketIDs, lifecycle.ActorID(p.ID))
	if err != nil {
		return nil, err
	}
	return s.entrantsOf(ctx, c.ID, newIDs)
}

func (s *service) Entrants(ctx context.Context, p authz.Principal, id uuid.UUID) ([]Entrant, error) {
	c, err := s.load(ctx, p, id, authz.Read, false)
	if err != nil {
		return nil, err
	}
	return s.store.Entrants(ctx, c.ID)
}

// stageOf is the Stage named, or the first one.
func stageOf(c Competition, stageID *uuid.UUID) (Stage, error) {
	if len(c.Stages) == 0 {
		return Stage{}, fmt.Errorf("competition %s has no stage", c.ID)
	}
	if stageID == nil {
		return c.Stages[0], nil
	}
	for _, st := range c.Stages {
		if st.ID == *stageID {
			return st, nil
		}
	}
	return Stage{}, ErrUnknownStage
}

func (s *service) SetScore(ctx context.Context, p authz.Principal, id uuid.UUID, in ScoreInput) (Entry, error) {
	c, basis, err := s.loadWriter(ctx, p, id)
	if err != nil {
		return Entry{}, err
	}
	if !allowed(c.Status, scoreStatuses) {
		return Entry{}, ErrStatus
	}
	stage, err := stageOf(c, in.StageID)
	if err != nil {
		return Entry{}, err
	}
	if stage.Strategy != scoring.SourceManual {
		return Entry{}, ErrStageNotManual
	}
	if in.Points > scoring.MaxPoints || in.Points < -scoring.MaxPoints {
		return Entry{}, fmt.Errorf("%w: %w", ErrInvalid, scoring.ErrInvalidPoints)
	}
	entrants, err := s.store.Entrants(ctx, c.ID)
	if err != nil {
		return Entry{}, err
	}
	active, own := false, false
	for _, e := range entrants {
		if e.ID == in.EntrantID {
			active, own = e.Status == EntrantActive, inEntrant(p, e)
		}
	}
	if !active {
		return Entry{}, ErrUnknownEntrant
	}
	if !stage.has(in.EntrantID) {
		return Entry{}, ErrNotInStage
	}
	if own {
		return Entry{}, ErrOwnEntrant
	}
	reason := strings.TrimSpace(in.Reason)
	if utf8.RuneCountInString(reason) > MaxReasonRunes {
		return Entry{}, ErrReasonTooLong
	}
	return s.store.SetManualScore(ctx, ManualScore{
		CompetitionID: c.ID, StageID: stage.ID, EntrantID: in.EntrantID, ReplacesID: in.ReplacesID,
		Points: in.Points, Reason: reason, Actor: lifecycle.ActorID(p.ID), Basis: string(basis),
	})
}

func (s *service) Revoke(ctx context.Context, p authz.Principal, id, entryID uuid.UUID, reason string) (Entry, error) {
	c, basis, err := s.loadWriter(ctx, p, id)
	if err != nil {
		return Entry{}, err
	}
	if !allowed(c.Status, scoreStatuses) {
		return Entry{}, ErrStatus
	}
	why, err := cleanReason(reason)
	if err != nil {
		return Entry{}, err
	}
	own, err := s.ownEntry(ctx, p, c.ID, entryID)
	if err != nil {
		return Entry{}, err
	}
	if own {
		return Entry{}, ErrOwnEntrant
	}
	return s.store.Revoke(ctx, c.ID, entryID, lifecycle.ActorID(p.ID), string(basis), why)
}

func (s *service) RestoreEntry(ctx context.Context, p authz.Principal, id, entryID uuid.UUID, replacesID *uuid.UUID, reason string) (Entry, error) {
	c, basis, err := s.loadWriter(ctx, p, id)
	if err != nil {
		return Entry{}, err
	}
	if !allowed(c.Status, scoreStatuses) {
		return Entry{}, ErrStatus
	}
	why, err := cleanReason(reason)
	if err != nil {
		return Entry{}, err
	}
	ledger, err := s.store.Entries(ctx, c.ID)
	if err != nil {
		return Entry{}, err
	}
	at := slices.IndexFunc(ledger, func(e Entry) bool { return e.ID == entryID })
	if at < 0 {
		return Entry{}, ErrNotFound
	}
	row := ledger[at]
	if row.RevokedAt == nil {
		return Entry{}, ErrConflict
	}
	if row.Verdict == "" && (row.Points == nil || row.Source == scoring.SourceNative) {
		return Entry{}, ErrStageNotManual
	}
	entrant, err := s.entrant(ctx, c.ID, row.EntrantID)
	if err != nil {
		return Entry{}, err
	}
	if entrant.Status != EntrantActive {
		return Entry{}, ErrUnknownEntrant
	}
	if inEntrant(p, entrant) {
		return Entry{}, ErrOwnEntrant
	}
	if row.Verdict != "" {
		return s.restoreVerdict(ctx, row, replacesID, why, lifecycle.ActorID(p.ID), string(basis))
	}
	return s.store.SetManualScore(ctx, ManualScore{
		CompetitionID: c.ID, StageID: row.StageID, EntrantID: row.EntrantID, ReplacesID: replacesID, RestoresID: &row.ID,
		Points: *row.Points, ExternalRank: row.ExternalRank, Reason: why, Actor: lifecycle.ActorID(p.ID), Basis: string(basis),
	})
}

// entrant is one Entrant of the Competition.
func (s *service) entrant(ctx context.Context, competitionID, entrantID uuid.UUID) (Entrant, error) {
	all, err := s.store.Entrants(ctx, competitionID)
	if err != nil {
		return Entrant{}, err
	}
	at := slices.IndexFunc(all, func(e Entrant) bool { return e.ID == entrantID })
	if at < 0 {
		return Entrant{}, ErrNotFound
	}
	return all[at], nil
}

func (s *service) Withdraw(ctx context.Context, p authz.Principal, id, entrantID uuid.UUID, reason string) (Entrant, error) {
	return s.setEntrantStatus(ctx, p, id, entrantID, []string{EntrantActive}, EntrantWithdrawn, reason)
}

func (s *service) Disqualify(ctx context.Context, p authz.Principal, id, entrantID uuid.UUID, reason string) (Entrant, error) {
	return s.setEntrantStatus(ctx, p, id, entrantID, []string{EntrantActive, EntrantWithdrawn}, EntrantDisqualified, reason)
}

func (s *service) Reinstate(ctx context.Context, p authz.Principal, id, entrantID uuid.UUID, reason string) (Entrant, error) {
	return s.setEntrantStatus(ctx, p, id, entrantID, []string{EntrantWithdrawn, EntrantDisqualified}, EntrantActive, reason)
}

func (s *service) setEntrantStatus(ctx context.Context, p authz.Principal, id, entrantID uuid.UUID, from []string, to, reason string) (Entrant, error) {
	c, basis, err := s.loadWriter(ctx, p, id)
	if err != nil {
		return Entrant{}, err
	}
	if !allowed(c.Status, scoreStatuses) {
		return Entrant{}, ErrStatus
	}
	why, err := cleanReason(reason)
	if err != nil {
		return Entrant{}, err
	}
	e, err := s.entrant(ctx, c.ID, entrantID)
	if err != nil {
		return Entrant{}, err
	}
	if inEntrant(p, e) {
		return Entrant{}, ErrOwnEntrant
	}
	if err := s.store.SetEntrantStatus(ctx, EntrantStatusChange{
		CompetitionID: c.ID, EntrantID: e.ID, From: from, To: to, Reason: why,
		By: audit.Actor{ID: lifecycle.ActorID(p.ID), Basis: string(basis)},
	}); err != nil {
		return Entrant{}, err
	}
	return s.entrant(ctx, c.ID, e.ID)
}

// ownEntry reports whether the ledger row entryID is of an Entrant p is in;
// a row that is not the Competition's is the store's to refuse.
func (s *service) ownEntry(ctx context.Context, p authz.Principal, competitionID, entryID uuid.UUID) (bool, error) {
	ledger, err := s.store.Entries(ctx, competitionID)
	if err != nil {
		return false, err
	}
	var entrantID uuid.UUID
	for _, row := range ledger {
		if row.ID == entryID {
			entrantID = row.EntrantID
		}
	}
	if entrantID == uuid.Nil {
		return false, nil
	}
	entrants, err := s.store.Entrants(ctx, competitionID)
	if err != nil {
		return false, err
	}
	for _, e := range entrants {
		if e.ID == entrantID {
			return inEntrant(p, e), nil
		}
	}
	return false, nil
}

// MaxCandidateQueryRunes is the longest name part a candidate search takes.
const MaxCandidateQueryRunes = 100

func (s *service) EntrantCandidates(ctx context.Context, p authz.Principal, id uuid.UUID, filter CandidateFilter) ([]Candidate, error) {
	q := strings.ToLower(strings.TrimSpace(filter.Query))
	if utf8.RuneCountInString(q) > MaxCandidateQueryRunes {
		return nil, ErrCandidateQueryTooLong
	}
	// Who adds Entrants (Update), not who reads the Competition: the list
	// serves adding them.
	c, err := s.load(ctx, p, id, authz.Update, false)
	if err != nil {
		return nil, err
	}
	all, err := s.store.Candidates(ctx, c.ID, c.EventID)
	if err != nil {
		return nil, err
	}
	out := make([]Candidate, 0, len(all))
	for _, cand := range all {
		if filter.CheckedIn != nil && cand.CheckedIn != *filter.CheckedIn {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(cand.DisplayName), q) {
			continue
		}
		out = append(out, cand)
	}
	return out, nil
}

func (s *service) Entries(ctx context.Context, p authz.Principal, id uuid.UUID) ([]Entry, error) {
	c, err := s.load(ctx, p, id, authz.Read, false)
	if err != nil {
		return nil, err
	}
	return s.store.Entries(ctx, c.ID)
}

// Leaderboard is the first Stage's live standings, recomputed from the
// ledger on every read: ranked Entrants first, then the active ones
// without a score.
func (s *service) Leaderboard(ctx context.Context, p authz.Principal, id uuid.UUID) (Leaderboard, error) {
	return s.LeaderboardAt(ctx, p, id, nil, nil)
}

// table is the Stage's standings as they are shown: the ranked Entrants in
// their order, then the Stage's active ones without a score.
func (l stageLedger) table(stage Stage, standings []scoring.Ranked) []LeaderboardRow {
	live := map[uuid.UUID]uuid.UUID{}
	for _, row := range l.entries {
		if stage.Strategy == scoring.SourceManual && row.isLiveScore(stage.ID) {
			live[row.EntrantID] = row.ID
		}
	}
	adjusted := map[uuid.UUID]*scoring.Points{}
	for _, a := range l.adjustments {
		if a.StageID != stage.ID || a.RevokedAt != nil || a.Points == nil {
			continue
		}
		total := a.effect()
		if sum := adjusted[a.EntrantID]; sum != nil {
			total += *sum
		}
		adjusted[a.EntrantID] = &total
	}
	byID := map[uuid.UUID]Entrant{}
	for _, e := range l.entrants {
		byID[e.ID] = e
	}
	out := []LeaderboardRow{}
	ranked := map[uuid.UUID]bool{}
	for _, r := range standings {
		e := byID[r.EntrantID]
		rank, score, raw := r.Rank, r.Score, r.Score
		if sum := adjusted[e.ID]; sum != nil {
			raw -= *sum
		}
		row := LeaderboardRow{Rank: &rank, EntrantID: e.ID, Kind: e.Kind, DisplayName: e.DisplayName, Members: e.Members, Score: &score, RawScore: &raw, Adjustments: adjusted[e.ID], PenaltyTime: r.PenaltyTime, PenaltySeconds: r.PenaltySeconds, Items: r.Items, PartiallyJudged: r.PartiallyJudged, PublicScore: r.PublicScore, TieReopened: r.TieReopened}
		if id, ok := live[e.ID]; ok {
			row.EntryID = &id
		}
		out = append(out, row)
		ranked[e.ID] = true
	}
	for _, e := range l.entrants {
		if e.Status == EntrantActive && stage.has(e.ID) && !ranked[e.ID] {
			out = append(out, LeaderboardRow{EntrantID: e.ID, Kind: e.Kind, DisplayName: e.DisplayName, Members: e.Members, Adjustments: adjusted[e.ID]})
		}
	}
	return out
}
