package recordnotice

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/organizer"
)

// Results tells the people in a Competition that its result was published
// (docs/competitions.md "Telling the competitors"). The first publication
// queues a notice for each Entrant (mail_outbox).
type Results struct {
	pool         *pgxpool.Pool
	mail         Mailer
	events       *event.PostgresStore
	competitions *competition.PostgresStore
	site         string
}

// NewResults sends the notices queued in pool through sender. site is the
// root of the club's site while the public pages are on; without it no notice
// links to a result.
func NewResults(pool *pgxpool.Pool, sender Mailer, site string) (*Results, error) {
	if pool == nil || sender == nil {
		return nil, errors.New("result notices need the database and SkyNotify")
	}
	return &Results{pool: pool, mail: sender, events: event.NewPostgresStore(pool), competitions: competition.NewPostgresStore(pool), site: site}, nil
}

// resultURL is the public page of the result with slug, "" without a site or
// a slug.
func resultURL(site, slug string) string {
	if site == "" || slug == "" {
		return ""
	}
	return site + "/yarisma/" + slug
}

// competitor is a person of an Entrant, by the Ticket they are in with.
type competitor struct {
	ticket      uuid.UUID
	owner       *uuid.UUID
	guest       bool
	email, name string
}

// competitorsSQL are the people of Entrant $1 in the last version of its
// Competition's result, as that version has its teams: a person holds one
// Ticket of an Event, and a Ticket is in a result once. A cancelled or
// archived Competition, one of an Event nobody sees, an Entrant that is out
// and a person whose account is being erased have none.
const competitorsSQL = `
	SELECT t.id, t.owner_id, t.ticket_type = 'GUEST', btrim(t.guest_email),
		btrim(concat_ws(' ', btrim(t.guest_first_name), btrim(t.guest_last_name)))
	FROM competition_entrants e
	JOIN competitions c ON c.id = e.competition_id AND c.status <> 'cancelled' AND c.archived_at IS NULL
	JOIN events ev ON ev.id = c.event_id AND ev.status = 'published' AND ev.archived_at IS NULL
	CROSS JOIN LATERAL (SELECT v.id FROM competition_results v WHERE v.competition_id = c.id ORDER BY v.version DESC LIMIT 1) r
	JOIN competition_result_rows w ON w.result_id = r.id AND w.entrant_id = e.id
	JOIN tickets t ON t.status = 'active' AND t.id IN (
		SELECT m.ticket_id FROM competition_entrant_members m WHERE m.entrant_id = e.id AND e.kind = 'individual'
		UNION ALL
		SELECT p.ticket_id FROM competition_result_members p WHERE p.result_id = r.id AND p.entrant_id = e.id)
	LEFT JOIN users u ON u.id = t.owner_id
	WHERE e.id = $1 AND e.status = 'active'
	  AND CASE WHEN t.ticket_type = 'GUEST' THEN btrim(t.guest_email) <> '' ELSE t.owner_id IS NOT NULL END
	  AND (t.owner_id IS NULL OR u.account_state = 'active'
		AND NOT EXISTS (SELECT 1 FROM account_deletion_requests d WHERE d.subject_id = t.owner_id))
	ORDER BY t.id`

// DeliverMail tells the people of Entrant ref that the result is out, not
// what it says: that is in the app. Each is told under a key of their own, so
// a try that reached some of them repeats none. A person SkyNotify refuses
// keeps nobody else from being told.
func (r *Results) DeliverMail(ctx context.Context, ref uuid.UUID, key string) error {
	rows, err := r.pool.Query(ctx, competitorsSQL, ref)
	if err != nil {
		return err
	}
	people, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (competitor, error) {
		var c competitor
		return c, row.Scan(&c.ticket, &c.owner, &c.guest, &c.email, &c.name)
	})
	if err != nil {
		return err
	}
	if len(people) == 0 {
		return mailoutbox.ErrNothingToSend
	}
	var competitionID, eventID uuid.UUID
	var name string
	err = r.pool.QueryRow(ctx, `SELECT c.id, c.name, c.event_id FROM competitions c JOIN competition_entrants e ON e.competition_id = c.id WHERE e.id = $1`,
		ref).Scan(&competitionID, &name, &eventID)
	if err != nil {
		return err
	}
	ev, err := r.events.Get(ctx, eventID)
	if errors.Is(err, event.ErrNotFound) {
		return mailoutbox.ErrNothingToSend
	}
	if err != nil {
		return err
	}
	slug, err := r.competitions.PublicSlug(ctx, competitionID)
	if err != nil {
		return err
	}
	vars := event.WithMailLook(map[string]string{
		"ResultUrl": resultURL(r.site, slug), "CompetitionId": competitionID.String(), "CompetitionName": name,
		"EventId": eventID.String(), "EventName": ev.Name, "OwnerTeam": organizer.Name(ev.OwnerTeam),
	}, ev)
	var failed, refused error
	for _, p := range people {
		err := tell(ctx, r.mail, mail.CompetitionResultPublishedType, key+":"+p.ticket.String(), p.owner, p.guest, p.email, p.name, vars)
		var answer *mail.SendError
		switch {
		case err == nil, errors.As(err, &answer) && answer.KeyReused():
			// Told, now or by an earlier try.
		case answer != nil && answer.Permanent():
			refused = err
		default:
			failed = err
		}
	}
	if failed != nil {
		return failed
	}
	return refused
}
