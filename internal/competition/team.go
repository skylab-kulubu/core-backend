package competition

import (
	"context"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Limits of a team Entrant.
const (
	MaxTeamNameRunes = 100
	// MaxTeamSize is the most teamMin and teamMax may say.
	MaxTeamSize = 100
)

// teamSettingStatuses are the statuses a Competition's entrantMode, teamMin
// and teamMax change in.
var teamSettingStatuses = []Status{StatusDraft, StatusOpen}

// TeamWrite is a new team Entrant and its members.
type TeamWrite struct {
	Name      string
	TicketIDs []uuid.UUID
}

// TeamInput changes what is given of a team Entrant. Reason is optional and
// kept in the history with each change.
type TeamInput struct {
	Name            *string
	AddTicketIDs    []uuid.UUID
	RemoveTicketIDs []uuid.UUID
	Reason          string
}

// TeamChange is what the store writes for a TeamInput.
type TeamChange struct {
	TeamInput
	CompetitionID uuid.UUID
	EntrantID     uuid.UUID
	By            audit.Actor
}

// statuses are those the change is allowed in: members come and go while
// Entrants join, a name is corrected as long as a score is.
func (in TeamChange) statuses() []Status {
	if len(in.AddTicketIDs)+len(in.RemoveTicketIDs) > 0 {
		return entrantStatuses
	}
	return scoreStatuses
}

// takesKind refuses an Entrant of a kind the Competition's entrantMode does
// not take.
func takesKind(mode, kind string) error {
	if mode != ModeBoth && (mode == ModeTeam) != (kind == KindTeam) {
		return ErrEntrantMode
	}
	return nil
}

// cleanTeamName is raw with its runs of blanks as one space.
func cleanTeamName(raw string) (string, error) {
	name := strings.Join(strings.Fields(raw), " ")
	switch {
	case name == "":
		return "", ErrTeamNameRequired
	case utf8.RuneCountInString(name) > MaxTeamNameRunes:
		return "", ErrTeamNameTooLong
	case !dbText(name) || strings.ContainsFunc(name, unicode.IsControl):
		return "", ErrTeamNameInvalid
	}
	return name, nil
}

// teamNameKey is what two team names are compared by: case aside, with the
// Turkish i's as one, since "KEDİLER" and "KEDILER" are both written for
// "Kediler". Other letters stay apart: "Şahin" is not "Sahin".
func teamNameKey(name string) string {
	return strings.ToLower(turkishI.Replace(name))
}

// turkishI makes every i one; the combining dot is what is left of a
// decomposed İ.
var turkishI = strings.NewReplacer("İ", "i", "I", "i", "ı", "i", "\u0307", "")

func cleanEntrantMode(raw string) (string, error) {
	switch raw {
	case ModeIndividual, ModeTeam, ModeBoth:
		return raw, nil
	}
	return "", ErrEntrantModeInvalid
}

// teamLimit is a teamMin or teamMax as it is stored: nil for 0, no limit.
func teamLimit(n int) *int {
	if n == 0 {
		return nil
	}
	return &n
}

// checkTeamSize refuses limits out of range, or a least above the most.
func checkTeamSize(least, most *int) error {
	for _, n := range []*int{least, most} {
		if n != nil && (*n < 1 || *n > MaxTeamSize) {
			return ErrTeamSize
		}
	}
	if least != nil && most != nil && *least > *most {
		return ErrTeamSize
	}
	return nil
}

// checkEntrantSettings refuses, the same in every store, an edit of old that
// changes who may enter when old no longer takes it.
func (in UpdateInput) checkEntrantSettings(old Competition, hasEntrants func() (bool, error)) error {
	edited, fields := in.apply(old)
	changes := func(field string) bool { return slices.Contains(fields, field) }
	if !changes("entrantMode") && !changes("teamMin") && !changes("teamMax") {
		return nil
	}
	if !allowed(old.Status, teamSettingStatuses) {
		return ErrStatus
	}
	if err := checkTeamSize(edited.TeamMin, edited.TeamMax); err != nil {
		return err
	}
	if !changes("entrantMode") {
		return nil
	}
	has, err := hasEntrants()
	if err != nil {
		return err
	}
	if has {
		return ErrEntrantsExist
	}
	return nil
}

func sameInt(a, b *int) bool { return a == b || a != nil && b != nil && *a == *b }

func (s *service) AddTeam(ctx context.Context, p authz.Principal, id uuid.UUID, name string, ticketIDs []uuid.UUID) (Entrant, error) {
	c, err := s.load(ctx, p, id, authz.Update, false)
	if err != nil {
		return Entrant{}, err
	}
	if !allowed(c.Status, entrantStatuses) {
		return Entrant{}, ErrStatus
	}
	if name, err = cleanTeamName(name); err != nil {
		return Entrant{}, err
	}
	if _, err := s.eventTickets(ctx, c, ticketIDs); err != nil {
		return Entrant{}, err
	}
	added, err := s.store.AddTeams(ctx, c.ID, []TeamWrite{{Name: name, TicketIDs: ticketIDs}}, lifecycle.ActorID(p.ID))
	if err != nil {
		return Entrant{}, err
	}
	return s.entrant(ctx, c.ID, added[0])
}

func (s *service) ChangeTeam(ctx context.Context, p authz.Principal, id, entrantID uuid.UUID, in TeamInput) (Entrant, error) {
	c, by, err := s.loadToChange(ctx, p, id, authz.Update, false)
	if err != nil {
		return Entrant{}, err
	}
	if in.Name != nil {
		name, err := cleanTeamName(*in.Name)
		if err != nil {
			return Entrant{}, err
		}
		in.Name = &name
	}
	if in.Reason = strings.TrimSpace(in.Reason); utf8.RuneCountInString(in.Reason) > MaxReasonRunes {
		return Entrant{}, ErrReasonTooLong
	}
	change := TeamChange{TeamInput: in, CompetitionID: c.ID, EntrantID: entrantID, By: by}
	if !allowed(c.Status, change.statuses()) {
		return Entrant{}, ErrStatus
	}
	e, err := s.entrant(ctx, c.ID, entrantID)
	if err != nil {
		return Entrant{}, err
	}
	if e.Kind != KindTeam {
		return Entrant{}, ErrNotTeam
	}
	if inEntrant(p, e) {
		return Entrant{}, ErrOwnEntrant
	}
	if err := checkTicketIDs(slices.Concat(in.AddTicketIDs, in.RemoveTicketIDs)); err != nil {
		return Entrant{}, err
	}
	if len(in.AddTicketIDs) > 0 {
		added, err := s.eventTickets(ctx, c, in.AddTicketIDs)
		if err != nil {
			return Entrant{}, err
		}
		// Nobody joins a team that may have a score by their own hand.
		for _, t := range added {
			if t.OwnerID != nil && t.OwnerID.String() == p.ID {
				return Entrant{}, ErrOwnEntrant
			}
		}
	}
	if err := s.store.ChangeTeam(ctx, change); err != nil {
		return Entrant{}, err
	}
	return s.entrant(ctx, c.ID, entrantID)
}

// checkTicketIDs refuses a list with a Ticket twice or without its id, or
// too long a one.
func checkTicketIDs(ids []uuid.UUID) error {
	if len(ids) > MaxEntrantsPerRequest {
		return ErrTooManyTickets
	}
	seen := make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		if id == uuid.Nil {
			return ErrTicketIDRequired
		}
		if seen[id] {
			return ErrDuplicateTicket
		}
		seen[id] = true
	}
	return nil
}

// eventTickets are the Tickets of ids, each an active one of c's Event.
func (s *service) eventTickets(ctx context.Context, c Competition, ids []uuid.UUID) ([]TicketRef, error) {
	if len(ids) == 0 {
		return nil, ErrTicketListEmpty
	}
	if err := checkTicketIDs(ids); err != nil {
		return nil, err
	}
	refs, err := s.store.Tickets(ctx, ids)
	if err != nil {
		return nil, err
	}
	if len(refs) != len(ids) || slices.ContainsFunc(refs, func(t TicketRef) bool { return t.EventID != c.EventID }) {
		return nil, ErrTicketInvalid
	}
	return refs, nil
}

// resultMembers are the Entrant's members in a result: a team's, none for a
// person.
func resultMembers(e Entrant) []ResultMember {
	if e.Kind != KindTeam {
		return nil
	}
	out := make([]ResultMember, len(e.Members))
	for i, m := range e.Members {
		out[i] = ResultMember{TicketID: m.TicketID, NameState: NameShown}
		switch {
		case m.NameHidden:
			out[i].NameState = NameHidden
		case m.DisplayName == user.DeletedDisplayName:
			out[i].NameState = NameErased
		}
		out[i].DisplayName = shownName(out[i].NameState, m.DisplayName)
	}
	return out
}

// teamsOutOfSize are the teams of rows below c's least and above its most.
func teamsOutOfSize(c Competition, rows []ResultRow) (small, large []uuid.UUID) {
	for _, row := range rows {
		if row.TeamName == "" && row.Members == nil {
			continue
		}
		if c.TeamMin != nil && len(row.Members) < *c.TeamMin {
			small = append(small, row.EntrantID)
		}
		if c.TeamMax != nil && len(row.Members) > *c.TeamMax {
			large = append(large, row.EntrantID)
		}
	}
	return small, large
}
