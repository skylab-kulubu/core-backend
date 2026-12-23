package competition

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/event"
)

// LeaderboardExport is a Leaderboard with what its file says beside the rows
// (attendeeexport.MakeLeaderboard).
type LeaderboardExport struct {
	Leaderboard
	// CompetitionName is for the file's name.
	CompetitionName string
	// Items are the Stage's live Items, in order.
	Items []Item
	// Emails are the Entrants' addresses, a team's of all its members; nil
	// when they were not asked for.
	Emails map[uuid.UUID][]string
}

func (s *service) ExportLeaderboard(ctx context.Context, p authz.Principal, id uuid.UUID, withEmail bool) (LeaderboardExport, error) {
	c, err := s.load(ctx, p, id, authz.Read, false)
	if err != nil {
		return LeaderboardExport{}, err
	}
	stage, err := stageOf(c, nil)
	if err != nil {
		return LeaderboardExport{}, err
	}
	out := LeaderboardExport{CompetitionName: c.Name}
	for _, item := range stage.items {
		if item.ArchivedAt == nil {
			out.Items = append(out.Items, item)
		}
	}
	if withEmail {
		// The right an attendee export needs: the Competition's staff and
		// the members its team's setting lets manage it have none.
		ev, err := s.eventFor(ctx, p, c.EventID)
		if err != nil {
			return LeaderboardExport{}, err
		}
		if p.Product != "" || !s.authz.Allow(p, event.AuthzResource(ev, authz.TypeTicket, time.Now()), authz.Read) {
			return LeaderboardExport{}, ErrForbidden
		}
		if out.Emails, err = s.store.ExportEmails(ctx, c.ID, s.actor(p, ev)); err != nil {
			return LeaderboardExport{}, err
		}
	}
	out.Leaderboard, err = s.Leaderboard(ctx, p, id)
	return out, err
}

func (s *PostgresStore) ExportEmails(ctx context.Context, competitionID uuid.UUID, by audit.Actor) (map[uuid.UUID][]string, error) {
	out := map[uuid.UUID][]string{}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT m.entrant_id, held.email
			FROM competition_entrant_members m
			JOIN tickets t ON t.id = m.ticket_id
			LEFT JOIN users u ON u.id = t.owner_id AND u.account_state = 'active'
			CROSS JOIN LATERAL (SELECT CASE WHEN t.ticket_type = 'GUEST' THEN btrim(t.guest_email) ELSE u.email END AS email) held
			WHERE m.competition_id = $1 AND held.email <> ''
			ORDER BY m.entrant_id, held.email`, competitionID)
		if err != nil {
			return err
		}
		var entrant uuid.UUID
		var email string
		tag, err := pgx.ForEachRow(rows, []any{&entrant, &email}, func() error {
			out[entrant] = append(out[entrant], email)
			return nil
		})
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, competitionID, audit.EmailsExported, by, audit.Data{Rows: int(tag.RowsAffected())})
	})
	if err != nil {
		return nil, writeErr(err)
	}
	return out, nil
}

func (s *MemoryStore) ExportEmails(ctx context.Context, competitionID uuid.UUID, by audit.Actor) (map[uuid.UUID][]string, error) {
	entrants, err := s.Entrants(ctx, competitionID)
	if err != nil {
		return nil, err
	}
	out, n := map[uuid.UUID][]string{}, 0
	for _, e := range entrants {
		for _, m := range e.Members {
			tk, err := s.tickets.Get(ctx, m.TicketID)
			if err != nil {
				return nil, err
			}
			email := tk.GuestEmail
			if tk.OwnerID != nil {
				u, err := s.users.Get(ctx, *tk.OwnerID)
				if err != nil {
					return nil, err
				}
				email = u.Email
			}
			if email != "" {
				out[e.ID] = append(out[e.ID], email)
				n++
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.record(competitionID, audit.EmailsExported, by, audit.Data{Rows: n})
	return out, nil
}
