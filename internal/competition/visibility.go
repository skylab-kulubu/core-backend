package competition

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/event"
)

// Who sees a Stage's table before the result is published
// (docs/competitions.md "Who sees the table"). After it everyone sees the
// published version alone.
const (
	VisibilityHidden = "hidden"
	VisibilityLive   = "live"
	// VisibilityFrozen is live until the Stage's FreezeAt, and the table of
	// that moment from then on.
	VisibilityFrozen = "frozen"
	// VisibilityParticipants shows the live table to the signed-in people
	// who are in the Competition.
	VisibilityParticipants = "participants"
)

const (
	ErrVisibilityUnknown InvalidReason = "stage_visibility_unknown"
	// ErrFreezeRequired is a frozen table without its moment, ErrFreeze a
	// moment outside the Stage's dates or for a table that does not freeze.
	ErrFreezeRequired InvalidReason = "stage_freeze_required"
	ErrFreeze         InvalidReason = "stage_freeze_invalid"
	// ErrJudgedTable is a table of the judges' scores shown to anyone but the
	// organizers: nobody sees those before the result is published.
	ErrJudgedTable InvalidReason = "stage_visibility_judged"
)

// What the table outside the organizers' screens is now.
const (
	TableHidden = "hidden"
	TableLive   = "live"
	TableFrozen = "frozen"
	// TableEnded is the table as it was last seen: the Competition is closed
	// and its result not published.
	TableEnded     = "ended"
	TablePublished = "published"
)

// Who sees it.
const (
	AudienceNobody       = "nobody"
	AudienceParticipants = "participants"
	AudienceEveryone     = "everyone"
)

// TableView is what the Competition's table is outside the organizers'
// screens.
type TableView struct {
	State    string `json:"state" enums:"hidden,live,frozen,ended,published" example:"frozen"`
	Audience string `json:"audience" enums:"nobody,participants,everyone" example:"everyone"`
	// AsOf is the moment its records end at (frozen, ended); null in the
	// other states.
	AsOf *time.Time `json:"asOf"`
	// StageID is the Stage the table is of, hidden or not; absent in a
	// Competition with one, and once the result is published.
	StageID *uuid.UUID `json:"stageId,omitempty"`

	// until is the last moment whose records it may ever show, zero for none:
	// AsOf, set while the table is still live too, so that no clock decides
	// what a frozen table leaves out.
	until time.Time
}

// tableView is the one rule of who sees c's table and up to when; shown is
// whether the public pages show what is on its Event. Of several Stages the
// table is the shownStage's.
func tableView(c Competition, shown bool, now time.Time) TableView {
	hidden := TableView{State: TableHidden, Audience: AudienceNobody}
	if !shown || c.ArchivedAt != nil || c.Status != StatusRunning && c.Status != StatusClosed || len(c.Stages) == 0 {
		return hidden
	}
	stage := c.shownStage()
	audience := AudienceNobody
	switch {
	case stage.Visibility == VisibilityParticipants:
		audience = AudienceParticipants
	case c.PublicResults && stage.Visibility != VisibilityHidden:
		audience = AudienceEveryone
	}
	if c.LatestResult != nil {
		if c.PublicResults {
			audience = AudienceEveryone
		}
		return TableView{State: TablePublished, Audience: audience}
	}
	// A closed one without the moment of its closing has no last seen table.
	if audience == AudienceNobody || c.Status == StatusClosed && c.closedAt == nil {
		return hidden
	}
	v := TableView{State: TableLive, Audience: audience, until: c.tableEnds(stage)}
	switch {
	case c.Status == StatusClosed:
		v.State = TableEnded
	case !v.until.IsZero() && !now.Before(v.until):
		v.State = TableFrozen
	}
	if v.State != TableLive {
		v.AsOf = new(v.until.UTC())
	}
	return v
}

// tableEnds is the last moment whose records the Stage's table ever shows
// outside the organizers' screens before a result is published: its freeze or
// c's closing, the earlier one; zero while there is neither.
func (c Competition) tableEnds(stage Stage) time.Time {
	var ends time.Time
	if stage.Visibility == VisibilityFrozen && stage.FreezeAt != nil {
		ends = *stage.FreezeAt
	}
	if c.Status == StatusClosed && c.closedAt != nil && (ends.IsZero() || c.closedAt.Before(ends)) {
		ends = *c.closedAt
	}
	return ends
}

// shownEvent reports whether the public pages show what is on ev; an archived
// one is not read at all.
func shownEvent(ev event.Event) bool { return ev.Status == event.StatusPublished }

// to reports whether v is shown to who asks: AudienceEveryone for anyone,
// AudienceParticipants for a person who is in the Competition.
func (v TableView) to(asks string) bool {
	return v.Audience == AudienceEveryone || v.Audience == AudienceParticipants && asks == AudienceParticipants
}

// behind reports whether an organizer's table of asOf, nil for now, may have
// records the one v shows has not. That of an earlier moment may have what was
// taken back before anyone could see the table, so it is the public one only at
// the very moment v stands still at.
func (v TableView) behind(asOf *time.Time) bool {
	switch {
	case v.Audience != AudienceEveryone:
		return true
	case v.State == TableLive:
		return asOf != nil
	}
	return v.AsOf == nil || asOf == nil || !asOf.Equal(momentOf(*v.AsOf))
}

// keptBack reports whether rows, the organizers' table of l, have what a table
// outside their screens never has at now: an Entrant without a score, a name
// not everyone sees, or a submission typed in ahead of its time.
func (l stageLedger) keptBack(rows []LeaderboardRow, now time.Time) bool {
	hidden := map[uuid.UUID]bool{}
	for _, e := range l.entrants {
		hidden[e.ID] = e.NameHidden || e.NameHiddenInSeries ||
			slices.ContainsFunc(e.Members, func(m Member) bool { return m.NameHidden || m.NameHiddenInSeries })
	}
	if slices.ContainsFunc(rows, func(r LeaderboardRow) bool { return r.Rank == nil || hidden[r.EntrantID] }) {
		return true
	}
	occurred := l.occurredBy(now)
	return len(occurred.entries) < len(l.entries) || len(occurred.adjustments) < len(l.adjustments)
}

// occurredBy is l without what occurs after now: an organizer may type a
// submission in a little ahead of its time (verdictClockSkew).
func (l stageLedger) occurredBy(now time.Time) stageLedger {
	l.entries = slices.DeleteFunc(slices.Clone(l.entries), func(row Entry) bool { return row.OccurredAt.After(now) })
	l.adjustments = slices.DeleteFunc(slices.Clone(l.adjustments), func(a Adjustment) bool { return a.OccurredAt.After(now) })
	return l
}

// showTo changes who sees the Stage's table. A visibility that does not
// freeze drops the moment of the old one.
func (in StageInput) showTo(stage *Stage, data *audit.Data) error {
	to, at := stage.Visibility, stage.FreezeAt
	if in.Visibility != nil {
		to = *in.Visibility
		if !slices.Contains([]string{VisibilityHidden, VisibilityLive, VisibilityFrozen, VisibilityParticipants}, to) {
			return &SettingError{Reason: ErrVisibilityUnknown, Fields: []string{"visibility"}}
		}
		if to != VisibilityFrozen {
			at = nil
		}
	}
	if in.FreezeAt.Set {
		at = nil
		if !in.FreezeAt.Null {
			at = new(momentOf(in.FreezeAt.Value))
		}
	}
	switch {
	case to == VisibilityFrozen && at == nil:
		return &SettingError{Reason: ErrFreezeRequired, Fields: []string{"freezeAt"}}
	case to != VisibilityFrozen && at != nil:
		return &SettingError{Reason: ErrFreeze, Fields: []string{"freezeAt"}}
	}
	if to != stage.Visibility {
		data.Changed("visibility", stage.Visibility, to)
		stage.Visibility = to
	}
	if !sameMoment(at, stage.FreezeAt) {
		data.Changed("freezeAt", inUTC(stage.FreezeAt), at)
		stage.FreezeAt = at
	}
	return nil
}

// tableFields are the changes of a Stage that say who sees its table: they
// score nothing.
var tableFields = []string{"visibility", "freezeAt"}

// scores reports whether a change of fields is one of how the Stage is
// scored, or of its Items.
func scores(fields []string) bool {
	return slices.ContainsFunc(fields, func(f string) bool { return f != "name" && !slices.Contains(tableFields, f) })
}

// shows reports whether a change of fields changes who sees the table.
func shows(fields []string) bool {
	return slices.ContainsFunc(fields, func(f string) bool { return slices.Contains(tableFields, f) })
}

// anyRow reports whether the fields of any row of one change are such.
func anyRow(rows []audit.Data, are func(fields []string) bool) bool {
	return slices.ContainsFunc(rows, func(d audit.Data) bool { return are(d.Fields) })
}

// Past is what a Competition's Stages and Entrants were before their changes:
// with it the ledger, whose rows carry their own times, gives the table of any
// moment (at).
type Past struct {
	// settings are the Stages as they were until until, earliest first.
	settings []pastStage
	// statuses are the Entrants' statuses until until, earliest first.
	statuses []pastStatus
	// advancements are who was in a later Stage, by their own times.
	advancements []Advancement
}

type pastStage struct {
	stage Stage
	until time.Time
}

type pastStatus struct {
	entrant uuid.UUID
	status  string
	until   time.Time
}

// keepsPast reports whether a change of how old is scored must keep old: a
// Stage nobody has a row in has an empty table at every moment before. The
// ledger does not have what judges gave, nor the predictions.
func keepsPast(old, changed Stage, ledger []Entry) bool {
	return old.ConfigVersion != changed.ConfigVersion &&
		(old.closed() || slices.ContainsFunc(ledger, func(row Entry) bool { return row.StageID == old.ID }))
}

// at is the Stage and the ledger as they were at t: what was written, revoked
// or changed later did not happen, and what occurred later is not in it even
// if it was written before. Who is in a team, and every name, are as they are
// now.
func (p Past) at(stage Stage, l stageLedger, t time.Time) (Stage, stageLedger) {
	for _, old := range p.settings {
		if old.stage.ID == stage.ID && old.until.After(t) {
			was := old.stage
			stage.Strategy, stage.Config, stage.ConfigVersion = was.Strategy, was.Config, was.ConfigVersion
			stage.StartsAt, stage.EndsAt, stage.items = was.StartsAt, was.EndsAt, was.items
			break
		}
	}
	stage.advanced = advancedTo(stage.ID, p.advancements, t)
	status := map[uuid.UUID]string{}
	for _, old := range p.statuses {
		if _, ok := status[old.entrant]; !ok && old.until.After(t) {
			status[old.entrant] = old.status
		}
	}
	out := stageLedger{private: l.private}
	for _, e := range l.entrants {
		if e.CreatedAt.After(t) {
			continue
		}
		if was, ok := status[e.ID]; ok {
			e.Status = was
		}
		out.entrants = append(out.entrants, e)
	}
	live := func(revoked *time.Time) *time.Time {
		if revoked != nil && revoked.After(t) {
			return nil
		}
		return revoked
	}
	for _, row := range l.entries {
		if row.RecordedAt.After(t) || row.OccurredAt.After(t) {
			continue
		}
		row.RevokedAt = live(row.RevokedAt)
		out.entries = append(out.entries, row)
	}
	for _, a := range l.adjustments {
		if a.RecordedAt.After(t) || a.OccurredAt.After(t) {
			continue
		}
		a.RevokedAt = live(a.RevokedAt)
		out.adjustments = append(out.adjustments, a)
	}
	for _, given := range l.judged {
		if !given.RecordedAt.After(t) {
			given.RevokedAt = live(given.RevokedAt)
			out.judged = append(out.judged, given)
		}
	}
	// One sent before t counts whenever it was scored. What the Entrants chose
	// for the result is known as it is now.
	for _, sent := range l.predictions {
		if !sent.SubmittedAt.After(t) {
			out.predictions = append(out.predictions, sent)
		}
	}
	return stage, out
}

// PublicLeaderboard is a Competition's table outside the organizers' screens:
// the live or the frozen one until its result is published, the published
// version from then on. What it does not show it does not hint at: no moment
// of a change, no count, and no word that something was left out but State.
type PublicLeaderboard struct {
	Slug      string      `json:"slug" example:"agc-hafta-1-1f9c2e"`
	Name      string      `json:"name" example:"AGC Hafta 1"`
	Event     PublicEvent `json:"event"`
	OwnerTeam PublicTeam  `json:"ownerTeam"`
	// State is live, frozen (nothing after FreezeAt is in the rows), ended
	// (the table as it was last seen, its result not published yet) or
	// published.
	State string `json:"state" enums:"live,frozen,ended,published" example:"live"`
	// Stage is the name of the Stage the table is of; absent in a Competition
	// with one, for a Stage without a name, and once the result is published,
	// which is all Stages'.
	Stage string `json:"stage,omitempty" example:"Final"`
	// FreezeAt is when the table freezes, or froze; absent for one that does
	// not, and once the result is published.
	FreezeAt *time.Time `json:"freezeAt,omitempty"`
	// PublishedAt and Version are the published version's, absent before.
	PublishedAt *time.Time `json:"publishedAt,omitempty"`
	Version     int        `json:"version,omitempty" example:"1"`
	// Rows are the Entrants with a score. Awards are the published
	// version's: empty before.
	Rows []PublicRow `json:"rows"`
}

// newVisibleTable is c's table at now for who asks (TableView.to), ErrNotFound
// for one that is not shown to them. published reads its last version's rows,
// ledger everything its standings are computed from: one of them at most, as
// the table needs, and neither for ErrNotFound.
func newVisibleTable(c Competition, ev PublicEvent, ownerTeam, asks string, now time.Time,
	published func() ([]ResultRow, error), ledger func() (stageLedger, Past, error)) (PublicLeaderboard, error) {
	view := tableView(c, true, now)
	if !view.to(asks) {
		return PublicLeaderboard{}, ErrNotFound
	}
	board := PublicLeaderboard{Slug: c.Slug, Name: c.Name, Event: ev, OwnerTeam: publicTeam(ownerTeam), State: view.State}
	var rows []ResultRow
	var err error
	if view.State == TablePublished {
		board.PublishedAt, board.Version = &c.LatestResult.PublishedAt, c.LatestResult.Version
		rows, err = published()
	} else {
		stage := c.shownStage()
		board.FreezeAt = inUTC(stage.FreezeAt)
		if len(c.Stages) > 1 {
			board.Stage = stage.Name
		}
		rows, err = standingRows(c, view.until, now, ledger)
	}
	if err != nil {
		return PublicLeaderboard{}, err
	}
	board.Rows = make([]PublicRow, len(rows))
	for i, r := range rows {
		board.Rows[i] = publicRow(r)
	}
	return board, nil
}

// standingRows are the rows of the shownStage's table at until, zero for now,
// as a publication would write them, without Awards: they are the
// publication's. What occurs after now is not in them either: the table at
// the end would take it back.
func standingRows(c Competition, until, now time.Time, ledger func() (stageLedger, Past, error)) ([]ResultRow, error) {
	l, past, err := ledger()
	if err != nil {
		return nil, err
	}
	stage := c.shownStage()
	if !until.IsZero() {
		stage, l = past.at(stage, l, until)
	}
	l = l.occurredBy(now)
	// Nobody sees what the judges gave, or the private scores, before the
	// publication.
	l.awards, l.judged, l.private = nil, nil, false
	d, err := l.draft(Competition{ID: c.ID, Stages: []Stage{stage}})
	return d.rows, err
}

// PublicTableStore reads the tables of the Competitions PublicStore's rule
// lets out, published or not.
type PublicTableStore interface {
	// visibleTable is the table of the one with that slug at now, read as it
	// is at one moment; ErrNotFound without one that is shown to who asks
	// (TableView.to). Then nothing of the table is read, and for
	// AudienceEveryone a table that is there costs what none costs.
	visibleTable(ctx context.Context, slug, asks string, now time.Time) (PublicLeaderboard, error)
	// entrantSlug is the slug of the Competition when an active Ticket of
	// owner is in an active Entrant of it, ErrNotFound otherwise.
	entrantSlug(ctx context.Context, competitionID, owner uuid.UUID) (string, error)
}

// tableReadLimit bounds one reading of a table, which every request that
// waits for it shares.
const tableReadLimit = 10 * time.Second

// Leaderboard is the table anyone may see of the Competition with that slug,
// ErrNotFound for one that may not be shown and for none alike.
func (p *Public) Leaderboard(ctx context.Context, slug string) (PublicLeaderboard, error) {
	return p.table(ctx, slug, AudienceEveryone)
}

// MyLeaderboard is the table a person who is in the Competition may see: the
// participants', or the one anyone sees.
func (p *Public) MyLeaderboard(ctx context.Context, caller authz.Principal, id uuid.UUID) (PublicLeaderboard, error) {
	owner, err := ownID(caller)
	if err != nil {
		return PublicLeaderboard{}, err
	}
	slug, err := p.store.entrantSlug(ctx, id, owner)
	if err != nil {
		return PublicLeaderboard{}, err
	}
	return p.table(ctx, slug, AudienceParticipants)
}

// table is the one with that slug for who asks, kept apart from the others':
// how fast anyone is told there is none does not tell that a participant was
// just shown one.
func (p *Public) table(ctx context.Context, slug, asks string) (PublicLeaderboard, error) {
	if !validSlug(slug) {
		return PublicLeaderboard{}, ErrNotFound
	}
	return cachedFor(p.tables, asks+" "+slug, func() (PublicLeaderboard, error) {
		// Others wait for this reading too: it does not stop with whoever
		// asked first.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tableReadLimit)
		defer cancel()
		return p.store.visibleTable(ctx, slug, asks, time.Now())
	}, func(board PublicLeaderboard) time.Duration {
		if board.State == TableLive {
			return p.tables.ttl
		}
		return p.cache.ttl
	})
}

func (s *service) LeaderboardAt(ctx context.Context, p authz.Principal, id uuid.UUID, stageID *uuid.UUID, asOf *time.Time) (Leaderboard, error) {
	c, ev, err := s.fetch(ctx, p, id, false)
	if err != nil {
		return Leaderboard{}, err
	}
	if err := s.allow(p, ev, authz.Read); err != nil {
		return Leaderboard{}, err
	}
	stage, err := stageOf(c, stageID)
	if err != nil {
		return Leaderboard{}, err
	}
	if err := s.seesJudged(ctx, p, c, stage); err != nil {
		return Leaderboard{}, err
	}
	l, err := s.ledger(ctx, c.ID)
	if err != nil {
		return Leaderboard{}, err
	}
	if asOf != nil {
		// As fine as a freeze is kept: the table asked for at its moment is
		// the frozen one.
		asOf = new(momentOf(*asOf))
		past, err := s.store.Past(ctx, c.ID)
		if err != nil {
			return Leaderboard{}, err
		}
		stage, l = past.at(stage, l, *asOf)
		// Judges may have scored it then who do not now.
		if err := s.seesJudged(ctx, p, c, stage); err != nil {
			return Leaderboard{}, err
		}
	}
	standings, err := l.rank(stage)
	if err != nil {
		return Leaderboard{}, err
	}
	now := time.Now()
	view, shown := tableView(c, !s.publicOff && shownEvent(ev), now), c.shownStage()
	if len(c.Stages) > 1 && view.State != TablePublished {
		view.StageID = &shown.ID
	}
	rows := l.table(stage, standings)
	out := Leaderboard{
		CompetitionID: c.ID, StageID: stage.ID, Strategy: stage.Strategy, AsOf: asOf,
		Public: view, AheadOfPublic: stage.ID != shown.ID || stage.predicts() || view.behind(asOf) || l.keptBack(rows, now), Rows: rows,
	}
	if asOf != nil {
		for i := range out.Rows {
			// A score to correct is the live one, not that moment's.
			out.Rows[i].EntryID = nil
		}
	}
	return out, nil
}
