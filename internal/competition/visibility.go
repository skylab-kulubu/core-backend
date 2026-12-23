package competition

import (
	"cmp"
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

	// until is the last moment whose records it may ever show, zero for none:
	// AsOf, set while the table is still live too, so that no clock decides
	// what a frozen table leaves out.
	until time.Time
}

// tableView is the one rule of who sees c's table and up to when; shown is
// whether its Event is published and not archived.
func tableView(c Competition, shown bool, now time.Time) TableView {
	hidden := TableView{State: TableHidden, Audience: AudienceNobody}
	if !shown || c.ArchivedAt != nil || c.Status != StatusRunning && c.Status != StatusClosed || len(c.Stages) == 0 {
		return hidden
	}
	stage := c.Stages[0]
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
	v := TableView{State: TableLive, Audience: audience}
	if stage.Visibility == VisibilityFrozen && stage.FreezeAt != nil {
		v.until = *stage.FreezeAt
		if !now.Before(v.until) {
			v.State = TableFrozen
		}
	}
	if c.Status == StatusClosed {
		v.State = TableEnded
		if v.until.IsZero() || c.closedAt.Before(v.until) {
			v.until = *c.closedAt
		}
	}
	if v.State != TableLive {
		v.AsOf = new(v.until.UTC())
	}
	return v
}

// shownEvent reports whether the public pages show what is on ev; an archived
// one is not read at all.
func shownEvent(ev event.Event) bool { return ev.Status == event.StatusPublished }

// behind reports whether an organizer's table of asOf, nil for now, may have
// records the one v shows has not.
func (v TableView) behind(asOf *time.Time) bool {
	switch {
	case v.Audience != AudienceEveryone:
		return true
	case v.State == TableLive:
		return false
	}
	return v.AsOf == nil || asOf == nil || asOf.After(*v.AsOf)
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
	return slices.ContainsFunc(fields, func(f string) bool { return !slices.Contains(tableFields, f) })
}

// shows reports whether a change of fields changes who sees the table.
func shows(fields []string) bool {
	return slices.ContainsFunc(fields, func(f string) bool { return slices.Contains(tableFields, f) })
}

// Past is what a Competition's Stages and Entrants were before their changes:
// with it the ledger, whose rows carry their own times, gives the table of any
// moment (at).
type Past struct {
	// settings are the Stages as they were until until, earliest first.
	settings []pastStage
	// statuses are the Entrants' statuses until until, earliest first.
	statuses []pastStatus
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
// Stage nobody has a row in has an empty table at every moment before.
func keepsPast(old, changed Stage, ledger []Entry) bool {
	return old.ConfigVersion != changed.ConfigVersion &&
		slices.ContainsFunc(ledger, func(row Entry) bool { return row.StageID == old.ID })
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
	status := map[uuid.UUID]string{}
	for _, old := range p.statuses {
		if _, ok := status[old.entrant]; !ok && old.until.After(t) {
			status[old.entrant] = old.status
		}
	}
	var out stageLedger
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

// visibleTable is a Competition's table with who may read it; the board is
// empty when nobody may.
type visibleTable struct {
	audience string
	board    PublicLeaderboard
}

// newVisibleTable is c's table at now. published reads its last version's
// rows, ledger everything its standings are computed from: one of them at
// most, as the table needs.
func newVisibleTable(c Competition, ev PublicEvent, ownerTeam string, now time.Time,
	published func() ([]ResultRow, error), ledger func() (stageLedger, Past, error)) (visibleTable, error) {
	view := tableView(c, true, now)
	if view.Audience == AudienceNobody {
		return visibleTable{audience: view.Audience}, nil
	}
	board := PublicLeaderboard{Slug: c.Slug, Name: c.Name, Event: ev, OwnerTeam: publicTeam(ownerTeam), State: view.State}
	var rows []ResultRow
	var err error
	if view.State == TablePublished {
		board.PublishedAt, board.Version = &c.LatestResult.PublishedAt, c.LatestResult.Version
		rows, err = published()
	} else {
		board.FreezeAt = inUTC(c.Stages[0].FreezeAt)
		rows, err = standingRows(c, view.until, ledger)
	}
	if err != nil {
		return visibleTable{}, err
	}
	board.Rows = make([]PublicRow, len(rows))
	for i, r := range rows {
		board.Rows[i] = publicRow(r)
	}
	return visibleTable{audience: view.Audience, board: board}, nil
}

// standingRows are the rows a publication would have written at until, zero
// for now, without Awards: they are the publication's.
func standingRows(c Competition, until time.Time, ledger func() (stageLedger, Past, error)) ([]ResultRow, error) {
	l, past, err := ledger()
	if err != nil {
		return nil, err
	}
	stage := c.Stages[0]
	if !until.IsZero() {
		stage, l = past.at(stage, l, until)
	}
	l.awards = nil
	d, err := l.draft(Competition{ID: c.ID, Stages: []Stage{stage}})
	return d.rows, err
}

// PublicTableStore reads the tables of the Competitions PublicStore's rule
// lets out, published or not.
type PublicTableStore interface {
	// visibleTable is the table of the one with that slug at now, read as it
	// is at one moment; ErrNotFound without one.
	visibleTable(ctx context.Context, slug string, now time.Time) (visibleTable, error)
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
	t, err := p.table(ctx, slug)
	if err != nil || t.audience != AudienceEveryone {
		return PublicLeaderboard{}, cmp.Or(err, ErrNotFound)
	}
	return t.board, nil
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
	t, err := p.table(ctx, slug)
	if err != nil || t.audience == AudienceNobody {
		return PublicLeaderboard{}, cmp.Or(err, ErrNotFound)
	}
	return t.board, nil
}

func (p *Public) table(ctx context.Context, slug string) (visibleTable, error) {
	if !validSlug(slug) {
		return visibleTable{}, ErrNotFound
	}
	return cachedFor(p.tables, slug, func() (visibleTable, error) {
		// Others wait for this reading too: it does not stop with whoever
		// asked first.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tableReadLimit)
		defer cancel()
		return p.store.visibleTable(ctx, slug, time.Now())
	}, func(t visibleTable) time.Duration {
		switch t.board.State {
		case TableFrozen, TableEnded, TablePublished:
			return p.cache.ttl
		}
		return p.tables.ttl
	})
}

// LeaderboardAt is Leaderboard at an earlier moment (Past.at), nil for now.
func (s *service) LeaderboardAt(ctx context.Context, p authz.Principal, id uuid.UUID, asOf *time.Time) (Leaderboard, error) {
	c, ev, err := s.fetch(ctx, p, id, false)
	if err != nil {
		return Leaderboard{}, err
	}
	if err := s.allow(p, ev, authz.Read); err != nil {
		return Leaderboard{}, err
	}
	stage, err := stageOf(c, nil)
	if err != nil {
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
	}
	standings, err := l.rank(stage)
	if err != nil {
		return Leaderboard{}, err
	}
	view := tableView(c, shownEvent(ev), time.Now())
	out := Leaderboard{
		CompetitionID: c.ID, StageID: stage.ID, Strategy: stage.Strategy, AsOf: asOf,
		Public: view, AheadOfPublic: view.behind(asOf), Rows: l.table(stage, standings),
	}
	if asOf != nil {
		for i := range out.Rows {
			// A score to correct is the live one, not that moment's.
			out.Rows[i].EntryID = nil
		}
	}
	return out, nil
}
