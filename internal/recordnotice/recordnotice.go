// Package recordnotice tells a person what others did to their own records
// (docs/record-notices.md): guest Tickets and certificates linked to their
// account, an app role given to them or taken back, their certificate
// revoked, a competition entry made or removed for them. The change queues
// the notice in its own transaction (mail_outbox); a Deliverer of each kind
// reads here what it says when it is sent.
package recordnotice

import (
	"context"
	"errors"
	"strings"
	"time"
	_ "time/tzdata" // A notice's dates are Istanbul's whatever the image carries.

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/organizer"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// Mailer posts a notice (mail.SkyNotify).
type Mailer interface {
	RecordNotice(ctx context.Context, typ, key string, person uuid.UUID, vars map[string]any) error
	// RecordMail reaches a guest by address.
	RecordMail(ctx context.Context, typ, key, email, fullName string, vars map[string]string) error
}

// Notices sends the notices of people's own records.
type Notices struct {
	pool     *pgxpool.Pool
	mail     Mailer
	events   *event.PostgresStore
	roles    identity.EffectiveRoles
	apps     []authz.App
	location *time.Location
}

// New sends the notices queued in pool through sender. roles is Keycloak.
func New(pool *pgxpool.Pool, sender Mailer, roles identity.EffectiveRoles) (*Notices, error) {
	if pool == nil || sender == nil || roles == nil {
		return nil, errors.New("record notices need the database, SkyNotify and Keycloak")
	}
	apps, err := authz.LoadApps()
	if err != nil {
		return nil, err
	}
	location, err := time.LoadLocation("Europe/Istanbul")
	if err != nil {
		return nil, err
	}
	return &Notices{pool: pool, mail: sender, roles: roles, events: event.NewPostgresStore(pool), apps: apps, location: location}, nil
}

// Deliverers are the senders, by the kind each one sends.
func (n *Notices) Deliverers() map[mailoutbox.Kind]mailoutbox.Deliverer {
	return map[mailoutbox.Kind]mailoutbox.Deliverer{
		mailoutbox.KindGuestItemsLinked:        deliver(n.guestItemsLinked),
		mailoutbox.KindAppRoleChanged:          deliver(n.appRoleChanged),
		mailoutbox.KindCertificateRevoked:      deliver(n.certificateRevoked),
		mailoutbox.KindCompetitionEntryAdded:   deliver(n.competitionEntry(mail.CompetitionEntryAddedType, false)),
		mailoutbox.KindCompetitionEntryRemoved: deliver(n.competitionEntry(mail.CompetitionEntryRemovedType, true)),
	}
}

type deliver func(ctx context.Context, ref uuid.UUID, key string) error

func (d deliver) DeliverMail(ctx context.Context, ref uuid.UUID, key string) error {
	return d(ctx, ref, key)
}

// guestItemsLinked tells person how many guest Tickets and certificates the
// user sync has linked to their account since the notice was queued and they
// still own. None left, or an account being erased, is told nothing.
func (n *Notices) guestItemsLinked(ctx context.Context, person uuid.UUID, key string) error {
	var count int
	err := n.pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM tickets t
				WHERE t.owner_id = m.ref_id AND t.owner_link_source = 'sync' AND t.owner_linked_at >= m.created_at)
			+ (SELECT count(*) FROM certificates c
				WHERE c.owner_id = m.ref_id AND c.owner_link_source = 'sync' AND c.owner_linked_at >= m.created_at)
		FROM mail_outbox m
		JOIN users u ON u.id = m.ref_id AND u.account_state = 'active'
		WHERE m.kind = $1 AND m.ref_id = $2 AND m.done_at IS NULL
		  AND NOT EXISTS (SELECT 1 FROM account_deletion_requests d WHERE d.subject_id = m.ref_id)`,
		string(mailoutbox.KindGuestItemsLinked), person).Scan(&count)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && count == 0 {
		return mailoutbox.ErrNothingToSend
	}
	if err != nil {
		return err
	}
	return n.mail.RecordNotice(ctx, mail.GuestItemsLinkedType, key, person, map[string]any{"Count": count})
}

// appRoleChanged tells the person of audit row ref (an app assignment or a
// direct role change) which app role they were given or lost, when and by
// whom (no name for an account that is not active). Only the last change of a
// role is told, none that Keycloak's console has changed since, and none that
// left the person's access as it was: a role taken that they still hold in
// effect, one given that they do not. While Keycloak cannot say, the notice
// waits; a person or app it does not know is asked for twice. A person whose account is being erased is told nothing.
func (n *Notices) appRoleChanged(ctx context.Context, ref uuid.UUID, key string) error {
	var person uuid.UUID
	var assigned bool
	var name, actor string
	var at time.Time
	var tries int
	err := n.pool.QueryRow(ctx, `
		SELECT r.target_user_id, `+teamaudit.RoleGivenSQL+`, `+teamaudit.RoleKeySQL+`, r.occurred_at,
			COALESCE(btrim(concat_ws(' ', NULLIF(btrim(a.first_name), ''), NULLIF(btrim(a.last_name), ''))), ''),
			COALESCE((SELECT max(m.attempts) FROM mail_outbox m WHERE m.kind = $2 AND m.ref_id = r.id AND m.done_at IS NULL), 0)
		FROM team_audit_records r
		LEFT JOIN users a ON a.id = r.actor_id AND a.account_state = 'active'
		WHERE r.id = $1 AND r.outcome = 'ok' AND r.target_user_id IS NOT NULL
		  AND r.action IN ('app.assign', 'app.unassign', 'user.roles')
		  AND NOT EXISTS (SELECT 1 FROM users u WHERE u.id = r.target_user_id AND u.account_state <> 'active')
		  AND NOT EXISTS (SELECT 1 FROM account_deletion_requests d WHERE d.subject_id = r.target_user_id)
		  AND NOT EXISTS (
			SELECT 1 FROM team_audit_records later
			WHERE later.target_user_id = r.target_user_id AND later.outcome = 'ok' AND later.occurred_at > r.occurred_at
			  AND `+teamaudit.RoleNamedSQL("later", teamaudit.RoleKeySQL)+`)`,
		ref, string(mailoutbox.KindAppRoleChanged)).Scan(&person, &assigned, &name, &at, &actor, &tries)
	if errors.Is(err, pgx.ErrNoRows) {
		return mailoutbox.ErrNothingToSend
	}
	if err != nil {
		return err
	}
	client, role, _ := strings.Cut(name, ":")
	app, _ := authz.AppOf(n.apps, client)
	label := app.RoleLabel(role)
	if label == "" {
		// No label: a role of no app of the catalogue, or one it has
		// dropped since.
		return mailoutbox.ErrNothingToSend
	}
	held, err := identity.HoldsInEffect(ctx, n.roles, person, identity.ClientRole{ClientID: client, Role: role})
	if errors.Is(err, identity.ErrNotFound) && tries > 1 || err == nil && held != assigned {
		// The person or the app is gone from Keycloak, or nothing changed.
		return mailoutbox.ErrNothingToSend
	}
	if err != nil {
		return err
	}
	action := "removed"
	if assigned {
		action = "added"
	}
	return n.mail.RecordNotice(ctx, mail.AppRoleType, key, person, map[string]any{
		"AppName": app.Name, "RoleName": label, "Action": action,
		"EffectiveAt": at.In(n.location).Format("02.01.2006"), "ActorName": actor,
	})
}

// certificateRevoked tells whose certificate ref was that it is revoked: its
// owner, as the certificate's own mail reaches them, and by address the guest
// of a guest Ticket, one linked to an account too. AwardName tells an Award
// certificate from the participation one and from another Award's; it is empty
// for a participation certificate. Nothing goes once another certificate of
// the same kind and Award was issued for the same Ticket.
func (n *Notices) certificateRevoked(ctx context.Context, ref uuid.UUID, key string) error {
	var owner *uuid.UUID
	var guest bool
	var eventID uuid.UUID
	var name, email, eventName, serial, team, award string
	err := n.pool.QueryRow(ctx, `
		SELECT c.owner_id, t.ticket_type = 'GUEST', c.event_id, c.recipient_name, btrim(c.recipient_email), c.event_name, c.serial, c.owner_team, COALESCE(c.award_title, '')
		FROM certificates c
		JOIN tickets t ON t.id = c.ticket_id
		LEFT JOIN users u ON u.id = c.owner_id
		WHERE c.id = $1 AND c.revoked_at IS NOT NULL
		  AND (c.owner_id IS NULL OR u.account_state = 'active'
			AND NOT EXISTS (SELECT 1 FROM account_deletion_requests d WHERE d.subject_id = c.owner_id))
		  AND NOT EXISTS (SELECT 1 FROM certificates newer WHERE newer.ticket_id = c.ticket_id AND newer.award_id IS NOT DISTINCT FROM c.award_id AND newer.id <> c.id AND newer.issued_at >= c.revoked_at)`,
		ref).Scan(&owner, &guest, &eventID, &name, &email, &eventName, &serial, &team, &award)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (guest || owner == nil) && email == "" {
		return mailoutbox.ErrNothingToSend
	}
	if err != nil {
		return err
	}
	ev, err := n.events.GetIncludingArchived(ctx, eventID)
	if err != nil && !errors.Is(err, event.ErrNotFound) {
		return err
	}
	first := ""
	if parts := strings.Fields(name); len(parts) > 0 {
		first = parts[0]
	}
	vars := event.WithMailLook(map[string]string{"FirstName": first, "EventName": eventName, "AwardName": award, "Serial": serial, "OwnerTeam": organizer.Name(team)}, ev)
	return tell(ctx, n.mail, mail.CertificateRevokedType, key, owner, guest, email, name, vars)
}

// tell sends typ to an account, or by address to a guest.
func tell(ctx context.Context, sender Mailer, typ, key string, owner *uuid.UUID, guest bool, email, name string, vars map[string]string) error {
	if guest || owner == nil {
		return sender.RecordMail(ctx, typ, key, email, name, vars)
	}
	variables := make(map[string]any, len(vars))
	for k, v := range vars {
		variables[k] = v
	}
	return sender.RecordNotice(ctx, typ, key, *owner, variables)
}

// competitionEntry tells the person of competitor ref of their entry in a
// published Event while it still stands as typ says: withdrawn or not. An Event
// that has ended is told to nobody: an entry then is made for its result.
func (n *Notices) competitionEntry(typ string, withdrawn bool) deliver {
	return func(ctx context.Context, ref uuid.UUID, key string) error {
		var person, eventID uuid.UUID
		err := n.pool.QueryRow(ctx, `
			SELECT c.user_id, c.event_id FROM competitors c
			JOIN events e ON e.id = c.event_id AND e.status = 'published' AND e.archived_at IS NULL
			JOIN users u ON u.id = c.user_id AND u.account_state = 'active'
			WHERE c.id = $1 AND (c.withdrawn_at IS NOT NULL) = $2
			  AND NOT EXISTS (SELECT 1 FROM account_deletion_requests d WHERE d.subject_id = c.user_id)`,
			ref, withdrawn).Scan(&person, &eventID)
		if errors.Is(err, pgx.ErrNoRows) {
			return mailoutbox.ErrNothingToSend
		}
		if err != nil {
			return err
		}
		ev, err := n.events.Get(ctx, eventID)
		if errors.Is(err, event.ErrNotFound) || err == nil && ev.EndedAt(time.Now()) {
			return mailoutbox.ErrNothingToSend
		}
		if err != nil {
			return err
		}
		date := ""
		if ev.StartDate != nil {
			date = ev.StartDate.In(n.location).Format("02.01.2006 15:04")
		}
		vars := event.WithMailLook(map[string]string{
			"EventId": eventID.String(), "EventName": ev.Name, "EventDate": date, "Venue": ev.Location, "OwnerTeam": organizer.Name(ev.OwnerTeam),
		}, ev)
		return tell(ctx, n.mail, typ, key, &person, false, "", "", vars)
	}
}
