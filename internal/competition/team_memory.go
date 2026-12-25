package competition

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// takesKind is takesKind for the Competition; the caller holds mu.
func (s *MemoryStore) takesKind(competitionID uuid.UUID, kind string) error {
	return takesKind(s.competitions[competitionID].EntrantMode, kind)
}

// takesTickets refuses a Ticket that is not active or nobody's, or already is in an
// Entrant of the Competition; the caller holds mu.
func (s *MemoryStore) takesTickets(ctx context.Context, competitionID uuid.UUID, ids []uuid.UUID) error {
	active, err := s.Tickets(ctx, ids)
	if err != nil {
		return err
	}
	if len(active) != len(ids) {
		return ErrTicketInvalid
	}
	for _, id := range ids {
		m, err := s.member(ctx, id)
		if err != nil {
			return err
		}
		if m.DisplayName == user.DeletedDisplayName {
			return ErrTicketInvalid
		}
	}
	if slices.ContainsFunc(ids, func(id uuid.UUID) bool { return s.taken(competitionID, id) }) {
		return ErrTicketTaken
	}
	return nil
}

// teamNamed reports whether another Entrant of the Competition has the name,
// as teamNameKey compares; the caller holds mu.
func (s *MemoryStore) teamNamed(competitionID, except uuid.UUID, name string) bool {
	return slices.ContainsFunc(s.entrants[competitionID], func(e memoryEntrant) bool {
		return e.ID != except && e.Kind == KindTeam && teamNameKey(e.TeamName) == teamNameKey(name)
	})
}

func (s *MemoryStore) AddTeams(ctx context.Context, competitionID uuid.UUID, teams []TeamWrite, actor *uuid.UUID) ([]uuid.UUID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.takesWrite(competitionID, entrantStatuses); err != nil {
		return nil, err
	}
	if err := s.takesKind(competitionID, KindTeam); err != nil {
		return nil, err
	}
	for _, team := range teams {
		if err := s.takesTickets(ctx, competitionID, team.TicketIDs); err != nil {
			return nil, err
		}
		if s.teamNamed(competitionID, uuid.Nil, team.Name) {
			return nil, ErrTeamNameTaken
		}
	}
	ids := make([]uuid.UUID, len(teams))
	for i, team := range teams {
		ids[i] = uuid.New()
		s.entrants[competitionID] = append(s.entrants[competitionID], memoryEntrant{
			Entrant: Entrant{
				ID: ids[i], CompetitionID: competitionID, Kind: KindTeam, TeamName: team.Name,
				Status: EntrantActive, CreatedAt: time.Now().UTC(), addedBy: actor,
			},
			ticketIDs: slices.Clone(team.TicketIDs), hidden: s.hidden[competitionID],
		})
	}
	return ids, nil
}

func (s *MemoryStore) TicketsByEmail(ctx context.Context, eventID uuid.UUID, emails []string) (map[string][]uuid.UUID, error) {
	tickets, err := s.tickets.ListByEvent(ctx, eventID)
	if err != nil {
		return nil, err
	}
	out := map[string][]uuid.UUID{}
	for _, t := range tickets {
		addresses := []string{}
		if t.TicketType == ticket.Guest {
			addresses = append(addresses, t.GuestEmail)
		}
		if t.OwnerID != nil {
			u, err := s.users.Get(ctx, *t.OwnerID)
			if err != nil && !errors.Is(err, user.ErrNotFound) {
				return nil, err
			}
			if u.AccountState == user.AccountActive {
				addresses = append(addresses, u.Email, u.SchoolEmail)
			}
		}
		for _, email := range addresses {
			email = strings.ToLower(strings.TrimSpace(email))
			if email != "" && slices.Contains(emails, email) && !slices.Contains(out[email], t.ID) {
				out[email] = append(out[email], t.ID)
			}
		}
	}
	return out, nil
}

func (s *MemoryStore) ChangeTeam(ctx context.Context, in TeamChange) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.takesWrite(in.CompetitionID, in.statuses()); err != nil {
		return err
	}
	list := s.entrants[in.CompetitionID]
	at := slices.IndexFunc(list, func(e memoryEntrant) bool { return e.ID == in.EntrantID })
	if at < 0 {
		return ErrNotFound
	}
	team := list[at]
	if team.Kind != KindTeam {
		return ErrNotTeam
	}
	renamed := in.Name != nil && *in.Name != team.TeamName
	if renamed {
		if s.teamNamed(in.CompetitionID, team.ID, *in.Name) {
			return ErrTeamNameTaken
		}
		team.TeamName = *in.Name
	}
	for _, id := range in.RemoveTicketIDs {
		if !slices.Contains(team.ticketIDs, id) {
			return ErrTicketNotMember
		}
	}
	team.ticketIDs = slices.DeleteFunc(slices.Clone(team.ticketIDs), func(id uuid.UUID) bool {
		return slices.Contains(in.RemoveTicketIDs, id)
	})
	if err := s.takesTickets(ctx, in.CompetitionID, in.AddTicketIDs); err != nil {
		return err
	}
	team.ticketIDs = append(team.ticketIDs, in.AddTicketIDs...)
	if len(team.ticketIDs) == 0 && team.Status != EntrantWithdrawn {
		return ErrTeamEmpty
	}
	list[at] = team
	record := func(kind audit.Kind, ticketID *uuid.UUID) {
		s.record(in.CompetitionID, kind, in.By, audit.Data{EntrantID: &in.EntrantID, TicketID: ticketID, Reason: in.Reason})
	}
	if renamed {
		record(audit.EntrantRenamed, nil)
	}
	for _, id := range in.RemoveTicketIDs {
		record(audit.MemberLeft, &id)
	}
	for _, id := range in.AddTicketIDs {
		record(audit.MemberJoined, &id)
	}
	return nil
}

func (s *MemoryStore) HideMemberName(_ context.Context, in NameHiding, ticketID uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	entrants := s.entrants[in.CompetitionID]
	at := slices.IndexFunc(entrants, func(e memoryEntrant) bool { return e.ID == in.EntrantID && e.Kind == KindTeam })
	if at < 0 {
		return ErrNotFound
	}
	ofTicket := func(m ResultMember) bool { return m.TicketID == ticketID }
	member := slices.Contains(entrants[at].ticketIDs, ticketID)
	for _, r := range s.results[in.CompetitionID] {
		member = member || slices.ContainsFunc(r.Rows, func(row ResultRow) bool {
			return row.EntrantID == in.EntrantID && slices.ContainsFunc(row.Members, ofTicket)
		})
	}
	if !member {
		return ErrNotFound
	}
	if slices.Contains(s.hidden[in.CompetitionID], ticketID) {
		return nil
	}
	hidden := append(slices.Clone(s.hidden[in.CompetitionID]), ticketID)
	s.hidden[in.CompetitionID] = hidden
	for i := range entrants {
		entrants[i].hidden = hidden
	}
	for _, r := range s.results[in.CompetitionID] {
		for _, row := range r.Rows {
			for i := range row.Members {
				if m := &row.Members[i]; m.TicketID == ticketID && m.NameState == NameShown {
					m.NameState, m.DisplayName = NameHidden, HiddenDisplayName
				}
			}
		}
	}
	s.record(in.CompetitionID, audit.NameHidden, in.By,
		audit.Data{EntrantID: &in.EntrantID, TicketID: &ticketID, Reason: in.Reason})
	return nil
}
