// Package recordnotice tells a person what others did to their own records
// (docs/record-notices.md): guest Tickets and certificates linked to their
// account. The change queues the notice in its own transaction (mail_outbox);
// a Deliverer of each kind reads here what it says when it is sent.
package recordnotice

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
)

// Mailer posts a notice (mail.SkyNotify).
type Mailer interface {
	RecordNotice(ctx context.Context, typ, key string, person uuid.UUID, vars map[string]any) error
}

// Notices sends the notices of people's own records.
type Notices struct {
	pool *pgxpool.Pool
	mail Mailer
}

// New sends the notices queued in pool through sender.
func New(pool *pgxpool.Pool, sender Mailer) (*Notices, error) {
	if pool == nil || sender == nil {
		return nil, errors.New("record notices need the database and SkyNotify")
	}
	return &Notices{pool: pool, mail: sender}, nil
}

// Deliverers are the senders, by the kind each one sends.
func (n *Notices) Deliverers() map[mailoutbox.Kind]mailoutbox.Deliverer {
	return map[mailoutbox.Kind]mailoutbox.Deliverer{
		mailoutbox.KindGuestItemsLinked: deliver(n.guestItemsLinked),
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
