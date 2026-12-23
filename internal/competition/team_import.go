package competition

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Codes of a row a list of teams is refused for (TeamImportError), beside the
// InvalidReason of its team name.
const (
	// ImportTicketInvalid is a Ticket id or an e-mail with no active Ticket
	// of the Event.
	ImportTicketInvalid = "ticket_invalid"
	// ImportEmailAmbiguous is an e-mail with more than one.
	ImportEmailAmbiguous = "email_ambiguous"
	// ImportTicketTaken is a Ticket already in an Entrant.
	ImportTicketTaken = "ticket_taken"
	// ImportDuplicateTicket is a Ticket an earlier row has.
	ImportDuplicateTicket = "duplicate_ticket"
	// ImportTeamNameTaken is the name of a team the Competition has.
	ImportTeamNameTaken = "team_name_taken"
)

// TeamImport is what a list of teams makes: the teams and the rows that
// refuse it. An e-mail of the list is in neither.
type TeamImport struct {
	// DryRun is whether nothing was written.
	DryRun bool              `json:"dryRun"`
	Teams  []ImportedTeam    `json:"teams"`
	Errors []TeamImportError `json:"errors"`
}

// ImportedTeam is a team of the list, with the members whose rows are good.
type ImportedTeam struct {
	// EntrantID is absent in a dry run.
	EntrantID *uuid.UUID       `json:"entrantId,omitempty"`
	TeamName  string           `json:"teamName" example:"Kediler"`
	Members   []ImportedMember `json:"members"`
}

// ImportedMember is a member and the line of the list that names them.
type ImportedMember struct {
	Line        int       `json:"line" example:"2"`
	TicketID    uuid.UUID `json:"ticketId"`
	DisplayName string    `json:"displayName" example:"Ayşe Işık"`
}

// TeamImportError is a row that refuses the list.
type TeamImportError struct {
	Line int    `json:"line" example:"3"`
	Code string `json:"code" enums:"team_name_required,team_name_too_long,team_name_invalid,team_name_taken,ticket_invalid,email_ambiguous,ticket_taken,duplicate_ticket" example:"ticket_invalid"`
}

// TeamImportRefusedError is a list with bad rows that was to be written.
// Nothing is.
type TeamImportRefusedError struct{ Rows []TeamImportError }

func (e *TeamImportRefusedError) Error() string {
	return "competition: the list of teams has rows that cannot be written"
}

// teamRow is a row of the list: its team and the member's Ticket or e-mail.
type teamRow struct {
	line   int
	team   string
	member string
}

// teamColumns and the two after are the header's names, folded
// (ticket.FoldHeader).
var (
	teamColumns     = []string{"takim", "takimadi", "takiminadi", "team", "teamname"}
	ticketIDColumns = []string{"ticketid", "biletid", "bilet", "biletkimligi"}
	emailColumns    = []string{"eposta", "epostaadresi", "email", "emailadresi", "emailaddress", "mail"}
)

// parseTeams reads the list's rows and whether they name the members by
// e-mail. A list with a Ticket id column is read by it.
func parseTeams(text string) (rows []teamRow, byEmail bool, err error) {
	list, err := ticket.ReadList(text)
	if err != nil {
		return nil, false, err
	}
	column := func(names []string) int {
		return slices.IndexFunc(list[0].Cells, func(cell string) bool { return slices.Contains(names, ticket.FoldHeader(cell)) })
	}
	team, member := column(teamColumns), column(ticketIDColumns)
	if member < 0 {
		member, byEmail = column(emailColumns), true
	}
	if team < 0 || member < 0 {
		return nil, false, ErrImportColumns
	}
	if list = list[1:]; len(list) == 0 {
		return nil, false, ticket.ErrImportEmpty
	}
	if len(list) > ticket.MaxImportRows {
		return nil, false, ticket.ErrImportTooManyRows
	}
	for _, row := range list {
		cell := func(at int) string {
			if at < len(row.Cells) {
				return row.Cells[at]
			}
			return ""
		}
		rows = append(rows, teamRow{line: row.Line, team: cell(team), member: strings.ToLower(cell(member))})
	}
	return rows, byEmail, nil
}

func (s *service) ImportTeams(ctx context.Context, p authz.Principal, id uuid.UUID, text string, dryRun bool) (TeamImport, error) {
	c, err := s.load(ctx, p, id, authz.Update, false)
	if err != nil {
		return TeamImport{}, err
	}
	if !allowed(c.Status, entrantStatuses) {
		return TeamImport{}, ErrStatus
	}
	if err := takesKind(c.EntrantMode, KindTeam); err != nil {
		return TeamImport{}, err
	}
	rows, byEmail, err := parseTeams(text)
	if err != nil {
		return TeamImport{}, err
	}
	out, err := s.resolveTeams(ctx, c, rows, byEmail)
	if err != nil {
		return TeamImport{}, err
	}
	if out.DryRun = dryRun; dryRun {
		return out, nil
	}
	if len(out.Errors) > 0 {
		return TeamImport{}, &TeamImportRefusedError{Rows: out.Errors}
	}
	teams := make([]TeamWrite, len(out.Teams))
	for i, t := range out.Teams {
		teams[i] = TeamWrite{Name: t.TeamName}
		for _, m := range t.Members {
			teams[i].TicketIDs = append(teams[i].TicketIDs, m.TicketID)
		}
	}
	ids, err := s.store.AddTeams(ctx, c.ID, teams, lifecycle.ActorID(p.ID))
	if err != nil {
		return TeamImport{}, err
	}
	for i := range out.Teams {
		out.Teams[i].EntrantID = &ids[i]
	}
	return out, nil
}

// resolveTeams finds each row's team and Ticket. Rows of one name, as
// teamNameKey compares, are one team, called as the first of them is.
func (s *service) resolveTeams(ctx context.Context, c Competition, rows []teamRow, byEmail bool) (TeamImport, error) {
	candidates, err := s.store.Candidates(ctx, c.ID, c.EventID)
	if err != nil {
		return TeamImport{}, err
	}
	tickets := make(map[uuid.UUID]Candidate, len(candidates))
	for _, t := range candidates {
		if t.DisplayName != user.DeletedDisplayName {
			tickets[t.TicketID] = t
		}
	}
	var byAddress map[string][]uuid.UUID
	if byEmail {
		addresses := make([]string, len(rows))
		for i, row := range rows {
			addresses[i] = row.member
		}
		if byAddress, err = s.store.TicketsByEmail(ctx, c.EventID, addresses); err != nil {
			return TeamImport{}, err
		}
	}
	find := func(member string) (Candidate, string) {
		var ids []uuid.UUID
		if byEmail {
			ids = byAddress[member]
		} else if id, err := uuid.Parse(member); err == nil {
			ids = []uuid.UUID{id}
		}
		if len(ids) > 1 {
			return Candidate{}, ImportEmailAmbiguous
		}
		if len(ids) == 0 || tickets[ids[0]].TicketID == uuid.Nil {
			return Candidate{}, ImportTicketInvalid
		}
		if t := tickets[ids[0]]; !t.Entrant {
			return t, ""
		}
		return Candidate{}, ImportTicketTaken
	}

	entrants, err := s.store.Entrants(ctx, c.ID)
	if err != nil {
		return TeamImport{}, err
	}
	taken := map[string]bool{}
	for _, e := range entrants {
		if e.Kind == KindTeam {
			taken[teamNameKey(e.TeamName)] = true
		}
	}
	out := TeamImport{Teams: []ImportedTeam{}, Errors: []TeamImportError{}}
	at, seen := map[string]int{}, map[uuid.UUID]bool{}
	for _, row := range rows {
		refuse := func(code string) { out.Errors = append(out.Errors, TeamImportError{Line: row.line, Code: code}) }
		name, err := cleanTeamName(row.team)
		if reason := InvalidReason(""); errors.As(err, &reason) {
			refuse(string(reason))
			continue
		}
		key := teamNameKey(name)
		t, code := find(row.member)
		switch {
		case taken[key]:
			refuse(ImportTeamNameTaken)
			continue
		case code != "":
			refuse(code)
			continue
		case seen[t.TicketID]:
			refuse(ImportDuplicateTicket)
			continue
		}
		seen[t.TicketID] = true
		i, ok := at[key]
		if !ok {
			i = len(out.Teams)
			at[key] = i
			out.Teams = append(out.Teams, ImportedTeam{TeamName: name})
		}
		out.Teams[i].Members = append(out.Teams[i].Members, ImportedMember{Line: row.line, TicketID: t.TicketID, DisplayName: t.DisplayName})
	}
	return out, nil
}
