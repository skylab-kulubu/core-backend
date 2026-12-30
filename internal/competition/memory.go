package competition

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// UserReader reads a Ticket owner's name and account state.
type UserReader interface {
	Get(ctx context.Context, id uuid.UUID) (user.User, error)
}

// EventReader reads a Competition's Event.
type EventReader interface {
	Get(ctx context.Context, id uuid.UUID) (event.Event, error)
	ListDays(ctx context.Context, eventID uuid.UUID) ([]event.Day, error)
	ListSessions(ctx context.Context, eventDayID uuid.UUID) ([]event.Session, error)
}

// adjustmentRequest is what the database's unique index keeps one
// adjustment for.
type adjustmentRequest struct {
	competitionID, actor uuid.UUID
	hash                 string
}

// MemoryStore is the Store for tests and the in-memory server. It keeps the
// same rules as the database: one Entrant per Ticket, one live manual score
// per Entrant and Stage, rows only revoked.
type MemoryStore struct {
	mu           sync.Mutex
	events       EventReader
	tickets      ticket.Store
	users        UserReader
	competitions map[uuid.UUID]Competition
	entrants     map[uuid.UUID][]memoryEntrant
	entries      map[uuid.UUID][]Entry
	history      map[uuid.UUID][]HistoryEvent
	adjustments  map[uuid.UUID][]Adjustment
	// requests are the ids of the adjustments written with a key.
	requests map[adjustmentRequest]uuid.UUID
	// results are the published versions, version n at n-1.
	results map[uuid.UUID][]Result
	series  map[uuid.UUID]Series
	// awards are each Competition's, in order.
	awards map[uuid.UUID][]Award
	// hidden are the Tickets of team members whose name is not shown, by
	// Competition; a list is never written over.
	hidden map[uuid.UUID][]uuid.UUID
	// hiddenInRounds are the Tickets whose name a Series hides, by
	// Competition.
	hiddenInRounds map[uuid.UUID][]uuid.UUID
	// imports are each Competition's, the latest first, without Live.
	imports map[uuid.UUID][]Import
	staff   []staffRow
	// past are the Stages of each Competition as they were scored before.
	past map[uuid.UUID][]pastStage
	// advancements are each Competition's, the latest first.
	advancements map[uuid.UUID][]Advancement
}

type memoryEntrant struct {
	Entrant
	ticketIDs []uuid.UUID
	// hidden is the Competition's MemoryStore.hidden.
	hidden []uuid.UUID
}

func NewMemoryStore(events EventReader, tickets ticket.Store, users UserReader) *MemoryStore {
	return &MemoryStore{
		events: events, tickets: tickets, users: users,
		competitions: map[uuid.UUID]Competition{},
		entrants:     map[uuid.UUID][]memoryEntrant{},
		entries:      map[uuid.UUID][]Entry{},
		history:      map[uuid.UUID][]HistoryEvent{},
		adjustments:  map[uuid.UUID][]Adjustment{},
		requests:     map[adjustmentRequest]uuid.UUID{},
		results:      map[uuid.UUID][]Result{},
		series:       map[uuid.UUID]Series{},
		awards:       map[uuid.UUID][]Award{},
		hidden:       map[uuid.UUID][]uuid.UUID{},
		past:         map[uuid.UUID][]pastStage{},
		imports:      map[uuid.UUID][]Import{},
		advancements: map[uuid.UUID][]Advancement{},

		hiddenInRounds: map[uuid.UUID][]uuid.UUID{},
	}
}

// record adds a row to the Competition's lifecycle record; the caller holds
// mu.
func (s *MemoryStore) record(id uuid.UUID, kind audit.Kind, by audit.Actor, data audit.Data) {
	s.history[id] = append(s.history[id], HistoryEvent{
		ID: uuid.New(), Kind: kind, At: time.Now().UTC(), ActorID: by.ID, Basis: by.Basis, Data: data,
	})
}

func (s *MemoryStore) History(ctx context.Context, id uuid.UUID) ([]HistoryEvent, error) {
	s.mu.Lock()
	out := slices.Clone(s.history[id])
	s.mu.Unlock()
	slices.Reverse(out)
	for i, e := range out {
		u, err := s.account(ctx, e.ActorID)
		if err != nil {
			return nil, err
		}
		out[i].ActorName = actorName(u.AccountState, u.FirstName, u.LastName)
		if u.AccountState != user.AccountActive {
			out[i].ActorID = nil
		}
		if out[i].PersonName, err = s.staffName(ctx, e.Data.StaffID); err != nil {
			return nil, err
		}
	}
	if out == nil {
		out = []HistoryEvent{}
	}
	return out, nil
}

func cloneCompetition(c Competition) Competition {
	c.Stages = slices.Clone(c.Stages)
	return c
}

func (s *MemoryStore) Create(ctx context.Context, c Competition, first Stage, by audit.Actor) (Competition, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ev, err := s.liveEvent(ctx, c.EventID)
	if err != nil {
		return Competition{}, err
	}
	if ev.Status == event.StatusCancelled {
		return Competition{}, event.ErrCancelled
	}
	seriesID := c.SeriesID
	if seriesID != nil {
		if sr, ok := s.series[*seriesID]; !ok || sr.ArchivedAt != nil {
			return Competition{}, ErrSeriesNotFound
		}
		c.SeriesID = nil
	}
	now := time.Now().UTC()
	c.ID, c.Slug = uuid.New(), newSlug(c.Name)
	c.CreatedBy, c.CreatedAt, c.UpdatedAt = by.ID, now, now
	c.PublicResults = true
	first.ID = uuid.New()
	first.CompetitionID = c.ID
	first.Visibility, first.FreezeAt = VisibilityHidden, nil
	first.CreatedAt, first.UpdatedAt = now, now
	c.Stages = []Stage{first}
	s.competitions[c.ID] = c
	s.record(c.ID, audit.Created, by, audit.Data{})
	if seriesID != nil {
		if err := s.attach(c.ID, *seriesID, by); err != nil {
			return Competition{}, err
		}
	}
	return s.get(c.ID, false)
}

func (s *MemoryStore) get(id uuid.UUID, includeArchived bool) (Competition, error) {
	c, ok := s.competitions[id]
	if !ok || (!includeArchived && c.ArchivedAt != nil) {
		return Competition{}, ErrNotFound
	}
	return s.withSeries(c), nil
}

// withSeries is c with what it has of its Series, as it is answered; the
// caller holds mu.
func (s *MemoryStore) withSeries(c Competition) Competition {
	c = cloneCompetition(c)
	c.ScorePresets, c.seriesTeam, c.seriesArchived, c.seriesAggregation = []scoring.Points{}, "", false, ""
	if c.SeriesID != nil {
		sr := cloneSeries(s.series[*c.SeriesID])
		c.ScorePresets, c.seriesTeam, c.seriesArchived, c.seriesAggregation = sr.ScorePresets, sr.OwnerTeam, sr.ArchivedAt != nil, sr.Aggregation
	}
	c.showComposite()
	return c
}

func (s *MemoryStore) Get(_ context.Context, id uuid.UUID) (Competition, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.get(id, false)
}

func (s *MemoryStore) GetIncludingArchived(_ context.Context, id uuid.UUID) (Competition, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.get(id, true)
}

func (s *MemoryStore) ListByEvent(_ context.Context, eventID uuid.UUID, visibility lifecycle.Visibility) ([]Competition, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Competition{}
	for _, c := range s.competitions {
		if c.EventID == eventID && visibility.Matches(c.ArchivedAt != nil) {
			out = append(out, s.withSeries(c))
		}
	}
	slices.SortFunc(out, func(a, b Competition) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out, nil
}

func (s *MemoryStore) Update(_ context.Context, id uuid.UUID, in UpdateInput, by audit.Actor) (Competition, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, err := s.get(id, false)
	if err != nil {
		return Competition{}, err
	}
	if old.LatestResult == nil && !s.tableOpened(old) && in.outdatesSlug(old) {
		in.Slug = new(newSlug(*in.Name))
	}
	if err := in.checkEntrantSettings(old, func() (bool, error) { return len(s.entrants[id]) > 0, nil }); err != nil {
		return Competition{}, err
	}
	edited, fields := in.apply(old)
	if edited.Slug != old.Slug {
		if old.LatestResult != nil {
			return Competition{}, ErrSlugFixed
		}
		for _, c := range s.competitions {
			if c.Slug == edited.Slug {
				return Competition{}, ErrSlugTaken
			}
		}
	}
	if len(fields) > 0 {
		s.record(id, audit.Updated, by, audit.Data{Fields: fields})
	}
	edited.UpdatedAt = time.Now().UTC()
	s.competitions[id] = edited
	return cloneCompetition(edited), nil
}

func (s *MemoryStore) Transition(_ context.Context, id uuid.UUID, from []Status, to Status, reason string, by audit.Actor) (Competition, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	got, err := s.get(id, false)
	if err != nil {
		return Competition{}, err
	}
	if !slices.Contains(from, got.Status) {
		return Competition{}, ErrStatus
	}
	s.record(id, audit.Status, by, audit.Data{From: string(got.Status), To: string(to), Reason: reason})
	got.Status, got.UpdatedAt = to, time.Now().UTC()
	switch to {
	case StatusCancelled:
		got.CancelReason = reason
	case StatusClosed:
		got.closedAt = &got.UpdatedAt
	default:
		got.closedAt = nil
	}
	s.competitions[id] = got
	return cloneCompetition(got), nil
}

func (s *MemoryStore) Archive(_ context.Context, id uuid.UUID, by audit.Actor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	got, err := s.get(id, true)
	if err != nil {
		return err
	}
	if got.ArchivedAt == nil {
		now := time.Now().UTC()
		got.ArchivedAt, got.ArchivedBy, got.UpdatedAt = &now, by.ID, now
		s.competitions[id] = got
		s.record(id, audit.Archived, by, audit.Data{})
	}
	return nil
}

func (s *MemoryStore) Restore(ctx context.Context, id uuid.UUID, by audit.Actor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	got, err := s.get(id, true)
	if err != nil {
		return err
	}
	ev, err := s.liveEvent(ctx, got.EventID)
	if err != nil {
		return err
	}
	if got.ArchivedAt != nil {
		if ev.Status == event.StatusCancelled && got.Status != StatusCancelled {
			return event.ErrCancelled
		}
		got.ArchivedAt, got.ArchivedBy = nil, nil
		s.competitions[id] = got
		s.record(id, audit.Restored, by, audit.Data{})
	}
	return nil
}

func (s *MemoryStore) Tickets(ctx context.Context, ids []uuid.UUID) ([]TicketRef, error) {
	out := make([]TicketRef, 0, len(ids))
	for _, id := range ids {
		t, err := s.tickets.Get(ctx, id)
		if errors.Is(err, ticket.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !t.Active() {
			continue
		}
		out = append(out, TicketRef{ID: t.ID, EventID: t.EventID, OwnerID: t.OwnerID})
	}
	return out, nil
}

func (s *MemoryStore) AddIndividuals(ctx context.Context, competitionID uuid.UUID, ticketIDs []uuid.UUID, actor *uuid.UUID) ([]uuid.UUID, error) {
	usable := 0
	for _, tid := range ticketIDs {
		t, err := s.tickets.Get(ctx, tid)
		if errors.Is(err, ticket.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		gone, err := s.holdersGone(ctx, []ticket.Ticket{t})
		if err != nil {
			return nil, err
		}
		if t.Active() && !gone[t.ID] {
			usable++
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.takesWrite(competitionID, entrantStatuses); err != nil {
		return nil, err
	}
	if usable != len(ticketIDs) {
		return nil, ErrTicketInvalid
	}
	if err := s.takesKind(competitionID, KindIndividual); err != nil {
		return nil, err
	}
	for _, tid := range ticketIDs {
		if s.taken(competitionID, tid) {
			return nil, ErrTicketTaken
		}
	}
	return s.addIndividuals(competitionID, ticketIDs, actor), nil
}

// taken reports whether the Ticket is in an Entrant of the Competition; the
// caller holds mu.
func (s *MemoryStore) taken(competitionID, ticketID uuid.UUID) bool {
	return slices.ContainsFunc(s.entrants[competitionID], func(e memoryEntrant) bool { return slices.Contains(e.ticketIDs, ticketID) })
}

func (s *MemoryStore) AddFromAttendance(ctx context.Context, competitionID, eventID uuid.UUID, scope AttendanceScope, actor *uuid.UUID) ([]uuid.UUID, int, error) {
	tickets, err := s.tickets.ListByEvent(ctx, eventID)
	if err != nil {
		return nil, 0, err
	}
	came, err := s.came(ctx, eventID)
	if err != nil {
		return nil, 0, err
	}
	gone, err := s.holdersGone(ctx, tickets)
	if err != nil {
		return nil, 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.takesWrite(competitionID, entrantStatuses); err != nil {
		return nil, 0, err
	}
	if err := s.takesKind(competitionID, KindIndividual); err != nil {
		return nil, 0, err
	}
	var ids []uuid.UUID
	skipped := 0
	for _, t := range tickets {
		switch {
		case !t.Active() || (scope == AttendanceCheckedIn && !came(t)):
		case s.taken(competitionID, t.ID) || gone[t.ID]:
			skipped++
		default:
			ids = append(ids, t.ID)
		}
	}
	return s.addIndividuals(competitionID, ids, actor), skipped, nil
}

// holdersGone is holderGone for each Ticket.
func (s *MemoryStore) holdersGone(ctx context.Context, tickets []ticket.Ticket) (map[uuid.UUID]bool, error) {
	gone := map[uuid.UUID]bool{}
	for _, t := range tickets {
		var state user.AccountState
		if t.OwnerID != nil {
			u, err := s.users.Get(ctx, *t.OwnerID)
			if err != nil && !errors.Is(err, user.ErrNotFound) {
				return nil, err
			}
			state = u.AccountState
		}
		gone[t.ID] = holderGone(t.TicketType, state, t.GuestFirstName, t.GuestLastName)
	}
	return gone, nil
}

// came is cameSQL for the Event's Tickets.
func (s *MemoryStore) came(ctx context.Context, eventID uuid.UUID) (func(ticket.Ticket) bool, error) {
	live := map[uuid.UUID]bool{}
	days, err := s.events.ListDays(ctx, eventID)
	if err != nil {
		return nil, err
	}
	for _, day := range days {
		sessions, err := s.events.ListSessions(ctx, day.ID)
		if err != nil {
			return nil, err
		}
		for _, sess := range sessions {
			if !sess.Cancelled {
				live[sess.ID] = true
			}
		}
	}
	if len(live) > 0 {
		return func(t ticket.Ticket) bool {
			return slices.ContainsFunc(t.CheckIns, func(c ticket.CheckIn) bool { return live[c.SessionID] })
		}, nil
	}
	entered := map[uuid.UUID]bool{}
	dates, err := s.tickets.VenueEntryDays(ctx, eventID)
	if err != nil {
		return nil, err
	}
	for _, day := range dates {
		entries, err := s.tickets.VenueEntriesOn(ctx, eventID, day.Date)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			entered[e.TicketID] = true
		}
	}
	return func(t ticket.Ticket) bool { return entered[t.ID] }, nil
}

// addIndividuals writes an individual Entrant per Ticket; the caller holds
// mu.
func (s *MemoryStore) addIndividuals(competitionID uuid.UUID, ticketIDs []uuid.UUID, actor *uuid.UUID) []uuid.UUID {
	now := time.Now().UTC()
	out := make([]uuid.UUID, 0, len(ticketIDs))
	for i, tid := range ticketIDs {
		e := memoryEntrant{
			Entrant: Entrant{
				ID: uuid.New(), CompetitionID: competitionID, Kind: KindIndividual, Status: EntrantActive,
				// Keeps the Tickets' order among Entrants written at once.
				CreatedAt: now.Add(time.Duration(i) * time.Microsecond), addedBy: actor,
			},
			ticketIDs: []uuid.UUID{tid},
		}
		s.entrants[competitionID] = append(s.entrants[competitionID], e)
		out = append(out, e.ID)
	}
	return out
}

// takesWrite is the database's check in the write's transaction; the caller
// holds mu.
func (s *MemoryStore) takesWrite(id uuid.UUID, in []Status) error {
	c, ok := s.competitions[id]
	if !ok || c.ArchivedAt != nil {
		return ErrNotFound
	}
	if !allowed(c.Status, in) {
		return ErrStatus
	}
	return nil
}

func (s *MemoryStore) SetEntrantStatus(ctx context.Context, in EntrantStatusChange) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.takesWrite(in.CompetitionID, scoreStatuses); err != nil {
		return err
	}
	list := s.entrants[in.CompetitionID]
	at := slices.IndexFunc(list, func(e memoryEntrant) bool { return e.ID == in.EntrantID })
	if at < 0 {
		return ErrNotFound
	}
	from := list[at].Status
	if !slices.Contains(in.From, from) {
		return ErrEntrantStatus
	}
	if in.To == EntrantActive {
		if len(list[at].ticketIDs) == 0 {
			return ErrTeamEmpty
		}
		for _, tid := range list[at].ticketIDs {
			t, err := s.tickets.Get(ctx, tid)
			if err != nil {
				return err
			}
			if !t.Active() {
				return ErrEntrantTicket
			}
		}
	}
	now := time.Now().UTC()
	list[at].Status, list[at].StatusReason, list[at].StatusChangedAt = in.To, in.Reason, &now
	list[at].StatusChangedBy, list[at].StatusBasis = in.By.ID, in.By.Basis
	s.record(in.CompetitionID, audit.EntrantStatus, in.By,
		audit.Data{EntrantID: &in.EntrantID, From: from, To: in.To, Reason: in.Reason})
	return nil
}

func (s *MemoryStore) Entrants(ctx context.Context, competitionID uuid.UUID) ([]Entrant, error) {
	s.mu.Lock()
	list := slices.Clone(s.entrants[competitionID])
	hidden, err := s.hiddenInSeries(ctx, competitionID)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	out, err := s.named(ctx, list)
	hidden.markEntrants(out)
	return out, err
}

// named are the Entrants with their members and names as they are now.
func (s *MemoryStore) named(ctx context.Context, list []memoryEntrant) ([]Entrant, error) {
	out := make([]Entrant, 0, len(list))
	for _, e := range list {
		entrant := e.Entrant
		entrant.Members = make([]Member, 0, len(e.ticketIDs))
		for _, tid := range e.ticketIDs {
			m, err := s.member(ctx, tid)
			if err != nil {
				return nil, err
			}
			m.NameHidden = slices.Contains(e.hidden, tid)
			entrant.Members = append(entrant.Members, m)
		}
		entrant.DisplayName = entrantName(entrant)
		out = append(out, entrant)
	}
	return out, nil
}

func (s *MemoryStore) member(ctx context.Context, ticketID uuid.UUID) (Member, error) {
	t, err := s.tickets.Get(ctx, ticketID)
	if err != nil {
		return Member{}, err
	}
	var state user.AccountState
	var first, last string
	if t.OwnerID != nil {
		u, err := s.users.Get(ctx, *t.OwnerID)
		if err != nil && !errors.Is(err, user.ErrNotFound) {
			return Member{}, err
		}
		state, first, last = u.AccountState, u.FirstName, u.LastName
	}
	return Member{
		TicketID: t.ID, TicketType: t.TicketType,
		DisplayName: memberName(t.TicketType, state, first, last, t.GuestFirstName, t.GuestLastName),
		OwnerID:     t.OwnerID,
	}, nil
}

func (s *MemoryStore) Candidates(ctx context.Context, competitionID, eventID uuid.UUID) ([]Candidate, error) {
	s.mu.Lock()
	taken := map[uuid.UUID]bool{}
	for _, e := range s.entrants[competitionID] {
		for _, tid := range e.ticketIDs {
			taken[tid] = true
		}
	}
	s.mu.Unlock()
	tickets, err := s.tickets.ListByEvent(ctx, eventID)
	if err != nil {
		return nil, err
	}
	came, err := s.came(ctx, eventID)
	if err != nil {
		return nil, err
	}
	gone, err := s.holdersGone(ctx, tickets)
	if err != nil {
		return nil, err
	}
	out := make([]Candidate, 0, len(tickets))
	for _, t := range tickets {
		if gone[t.ID] {
			continue
		}
		m, err := s.member(ctx, t.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, Candidate{
			TicketID: t.ID, DisplayName: m.DisplayName, TicketType: t.TicketType,
			CheckedIn: came(t), Entrant: taken[t.ID],
		})
	}
	return out, nil
}

func (s *MemoryStore) ListByTicketOwner(ctx context.Context, owner uuid.UUID) ([]MyCompetition, error) {
	type entry struct {
		competition Competition
		entrant     memoryEntrant
		result      *MyResult
	}
	s.mu.Lock()
	entries := []entry{}
	// published is each member's team in the last version, by Competition.
	published := map[uuid.UUID]map[uuid.UUID]uuid.UUID{}
	for id, list := range s.entrants {
		c := s.competitions[id]
		if c.Status == StatusDraft || c.ArchivedAt != nil {
			continue
		}
		published[id] = s.publishedTeams(c)
		for _, e := range list {
			if e.Status == EntrantActive {
				entries = append(entries, entry{cloneCompetition(c), e, s.myResult(c, e.ID)})
			}
		}
	}
	s.mu.Unlock()
	slices.SortFunc(entries, func(a, b entry) int {
		return b.competition.CreatedAt.Compare(a.competition.CreatedAt)
	})
	out := []MyCompetition{}
	for _, e := range entries {
		own, inResult := false, e.entrant.Kind != KindTeam
		teams := published[e.competition.ID]
		tickets := slices.DeleteFunc(slices.Clone(e.entrant.ticketIDs), func(id uuid.UUID) bool {
			_, elsewhere := teams[id]
			return elsewhere
		})
		for id, team := range teams {
			if team == e.entrant.ID {
				tickets = append(tickets, id)
			}
		}
		for _, tid := range tickets {
			t, err := s.tickets.Get(ctx, tid)
			if err != nil && !errors.Is(err, ticket.ErrNotFound) {
				return nil, err
			}
			if err == nil && t.Active() && t.OwnerID != nil && *t.OwnerID == owner {
				own, inResult = true, inResult || teams[tid] == e.entrant.ID
			}
		}
		if !own {
			continue
		}
		if !inResult {
			e.result = nil
		}
		ev, err := s.events.Get(ctx, e.competition.EventID)
		if errors.Is(err, event.ErrNotFound) || (err == nil && ev.Status == event.StatusDraft) {
			continue
		}
		if err != nil {
			return nil, err
		}
		m := MyCompetition{
			Competition: MyCompetitionInfo{ID: e.competition.ID, Name: e.competition.Name, Status: e.competition.Status},
			Event:       MyCompetitionEvent{ID: ev.ID, Name: ev.Name, StartDate: ev.StartDate, EndDate: ev.EndDate},
			Entrant:     MyEntrant{ID: e.entrant.ID, Kind: e.entrant.Kind, EnteredAt: e.entrant.CreatedAt},
			Result:      e.result,
		}
		if e.entrant.TeamName != "" {
			m.Entrant.TeamName = &e.entrant.TeamName
		}
		out = append(out, m)
	}
	slices.SortStableFunc(out, func(a, b MyCompetition) int { return laterEventFirst(a.Event, b.Event) })
	return out, nil
}

// laterEventFirst orders by the Event's start, the last first, one without a
// date last.
func laterEventFirst(a, b MyCompetitionEvent) int {
	switch x, y := a.StartDate, b.StartDate; {
	case x == nil && y == nil:
		return 0
	case x == nil:
		return 1
	case y == nil:
		return -1
	default:
		return y.Compare(*x)
	}
}

// myResult is the Entrant's place in c's last published version, nil without
// one; the caller holds mu.
func (s *MemoryStore) myResult(c Competition, entrantID uuid.UUID) *MyResult {
	list := s.results[c.ID]
	if len(list) == 0 || c.Status == StatusCancelled {
		return nil
	}
	last := list[len(list)-1]
	at := slices.IndexFunc(last.Rows, func(r ResultRow) bool { return r.EntrantID == entrantID })
	if at < 0 {
		return nil
	}
	return &MyResult{Rank: last.Rows[at].Rank, Score: last.Rows[at].Score.String(), Points: last.Rows[at].Score,
		Entrants: last.Entrants, Version: last.Version, PublishedAt: last.PublishedAt}
}

// publishedTeams are the members' teams, by Ticket, in c's last published
// version, those that are out left out; the caller holds mu.
func (s *MemoryStore) publishedTeams(c Competition) map[uuid.UUID]uuid.UUID {
	list := s.results[c.ID]
	if len(list) == 0 || c.Status == StatusCancelled {
		return nil
	}
	out := map[uuid.UUID]uuid.UUID{}
	for _, row := range list[len(list)-1].Rows {
		if !slices.ContainsFunc(s.entrants[c.ID], func(e memoryEntrant) bool { return e.ID == row.EntrantID && e.Status == EntrantActive }) {
			continue
		}
		for _, m := range row.Members {
			out[m.TicketID] = row.EntrantID
		}
	}
	return out
}

// entrantName is a team's name, or its one member's.
func entrantName(e Entrant) string {
	if e.Kind == KindTeam {
		return e.TeamName
	}
	if len(e.Members) == 0 {
		return user.DeletedDisplayName
	}
	return e.Members[0].DisplayName
}

func (s *MemoryStore) SetManualScore(_ context.Context, in ManualScore) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.takesWrite(in.CompetitionID, scoreStatuses); err != nil {
		return Entry{}, err
	}
	if !slices.ContainsFunc(s.entrants[in.CompetitionID], func(e memoryEntrant) bool {
		return e.ID == in.EntrantID && e.Status == EntrantActive
	}) {
		return Entry{}, ErrUnknownEntrant
	}
	st, err := s.takesScores(in.CompetitionID, in.StageID)
	if err != nil {
		return Entry{}, err
	}
	if !st.has(in.EntrantID) {
		return Entry{}, ErrNotInStage
	}
	return s.setManualScore(in)
}

func (s *MemoryStore) SetManualScores(_ context.Context, w ManualScores) ([]Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.takesWrite(w.CompetitionID, scoreStatuses); err != nil {
		return nil, err
	}
	ledger := s.entries[w.CompetitionID]
	if prior, err := w.prior(ledger); err != nil || prior != nil {
		return prior, err
	}
	st, err := s.takesScores(w.CompetitionID, w.StageID)
	if err != nil {
		return nil, err
	}
	active := map[uuid.UUID]bool{}
	for _, e := range s.entrants[w.CompetitionID] {
		active[e.ID] = e.Status == EntrantActive
	}
	if err := w.checkAll(st, active, w.live(ledger)); err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(w.Items))
	for _, item := range w.Items {
		entry, err := s.setManualScore(w.one(item))
		if err != nil {
			return nil, err
		}
		rows := s.entries[w.CompetitionID]
		rows[len(rows)-1].RequestHash = w.RequestHash
		out = append(out, entry)
	}
	return out, nil
}

// setManualScore writes the score by checkLive; the caller holds mu and
// checked the Competition and the Entrant.
func (s *MemoryStore) setManualScore(in ManualScore) (Entry, error) {
	rows := s.entries[in.CompetitionID]
	live := -1
	for i, row := range rows {
		if row.EntrantID == in.EntrantID && row.isLiveScore(in.StageID) {
			live = i
		}
	}
	if err := checkLive(in, live >= 0, func() *Entry { e := rows[live]; return &e }); err != nil {
		return Entry{}, err
	}
	now := time.Now().UTC()
	var replaces *uuid.UUID
	if live >= 0 {
		rows[live].RevokedAt, rows[live].RevokedBy, rows[live].RevokeReason = &now, in.Actor, in.Reason
		rows[live].RevokedBasis = in.Basis
		id := rows[live].ID
		replaces = &id
	}
	points := in.Points
	entry := Entry{
		ID: uuid.New(), CompetitionID: in.CompetitionID, StageID: in.StageID, EntrantID: in.EntrantID,
		Source: scoring.SourceManual, Points: &points, OccurredAt: now, RecordedAt: now,
		RecordedBy: in.Actor, Basis: in.Basis, ReplacesID: replaces, ExternalRank: in.ExternalRank,
	}
	if in.RestoresID != nil {
		entry.RestoresID, entry.RestoreReason = in.RestoresID, in.Reason
	}
	s.entries[in.CompetitionID] = append(rows, entry)
	return entry, nil
}

func (s *MemoryStore) Revoke(_ context.Context, competitionID, entryID uuid.UUID, actor *uuid.UUID, basis, reason string) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.takesWrite(competitionID, scoreStatuses); err != nil {
		return Entry{}, err
	}
	rows := s.entries[competitionID]
	for i, row := range rows {
		if row.ID != entryID {
			continue
		}
		if row.RevokedAt != nil {
			return Entry{}, ErrConflict
		}
		now := time.Now().UTC()
		rows[i].RevokedAt, rows[i].RevokedBy, rows[i].RevokeReason = &now, actor, reason
		rows[i].RevokedBasis = basis
		return rows[i], nil
	}
	return Entry{}, ErrNotFound
}

func (s *MemoryStore) Entries(_ context.Context, competitionID uuid.UUID) ([]Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.entries[competitionID])
	if out == nil {
		out = []Entry{}
	}
	return out, nil
}

func (s *MemoryStore) AdjustmentByRequest(_ context.Context, competitionID, actor uuid.UUID, hash string) (Adjustment, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, found := s.adjustmentByRequest(adjustmentRequest{competitionID, actor, hash})
	return a, found, nil
}

// adjustmentByRequest is AdjustmentByRequest for a caller that holds mu.
func (s *MemoryStore) adjustmentByRequest(r adjustmentRequest) (Adjustment, bool) {
	id, ok := s.requests[r]
	if !ok {
		return Adjustment{}, false
	}
	list := s.adjustments[r.competitionID]
	return list[slices.IndexFunc(list, func(a Adjustment) bool { return a.ID == id })], true
}

func (s *MemoryStore) AddAdjustment(ctx context.Context, stage Stage, w AdjustmentWrite) (Adjustment, error) {
	a := w.Adjustment
	if a.Kind == AdjustmentTiebreak {
		l := stageLedger{}
		var err error
		if l.entrants, err = s.Entrants(ctx, a.CompetitionID); err != nil {
			return Adjustment{}, err
		}
		if l.entries, err = s.Entries(ctx, a.CompetitionID); err != nil {
			return Adjustment{}, err
		}
		if l.adjustments, err = s.Adjustments(ctx, a.CompetitionID); err != nil {
			return Adjustment{}, err
		}
		if a.AheadOf, err = l.decideOver(stage, a.EntrantID, w.SeenAheadOf); err != nil {
			return Adjustment{}, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !allowed(s.competitions[a.CompetitionID].Status, scoreStatuses) {
		return Adjustment{}, ErrStatus
	}
	var request adjustmentRequest
	if w.RequestHash != "" && a.RecordedBy != nil {
		request = adjustmentRequest{a.CompetitionID, *a.RecordedBy, w.RequestHash}
		if prior, found := s.adjustmentByRequest(request); found {
			return prior, nil
		}
	}
	list := s.entrants[a.CompetitionID]
	at := slices.IndexFunc(list, func(e memoryEntrant) bool { return e.ID == a.EntrantID })
	if at < 0 {
		return Adjustment{}, ErrUnknownEntrant
	}
	if list[at].Status != EntrantActive {
		return Adjustment{}, ErrEntrantStatus
	}
	if now, _, err := s.stage(a.CompetitionID, a.StageID); err != nil {
		return Adjustment{}, err
	} else if !now.has(a.EntrantID) {
		return Adjustment{}, ErrNotInStage
	}
	now := time.Now().UTC()
	a.ID, a.OccurredAt, a.RecordedAt = uuid.New(), now, now
	if request.hash != "" {
		s.requests[request] = a.ID
	}
	s.adjustments[a.CompetitionID] = append(s.adjustments[a.CompetitionID], a)
	return a, nil
}

func (s *MemoryStore) RevokeAdjustment(_ context.Context, competitionID, adjustmentID uuid.UUID, actor *uuid.UUID, basis, reason string) (Adjustment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !allowed(s.competitions[competitionID].Status, scoreStatuses) {
		return Adjustment{}, ErrStatus
	}
	for i, a := range s.adjustments[competitionID] {
		if a.ID != adjustmentID {
			continue
		}
		if a.RevokedAt != nil {
			return Adjustment{}, ErrConflict
		}
		now := time.Now().UTC()
		a.RevokedAt, a.RevokedBy, a.RevokeReason, a.RevokedBasis = &now, actor, reason, basis
		s.adjustments[competitionID][i] = a
		return a, nil
	}
	return Adjustment{}, ErrNotFound
}

func (s *MemoryStore) Adjustments(_ context.Context, competitionID uuid.UUID) ([]Adjustment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Adjustment{}, s.adjustments[competitionID]...), nil
}

// JudgedScores are none: what Entrants hand in is in the database alone.
func (s *MemoryStore) JudgedScores(context.Context, uuid.UUID) ([]JudgedScore, error) {
	return nil, nil
}

// Predictions are none, as JudgedScores.
func (s *MemoryStore) Predictions(context.Context, uuid.UUID) ([]Prediction, error) {
	return nil, nil
}
