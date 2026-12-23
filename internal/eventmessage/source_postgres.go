package eventmessage

import (
	"context"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

type deliveryCheck struct {
	event   event.Event
	allowed bool
	tickets []ticket.Ticket
}

// deliveryCheck reads only this recipient's Tickets and the current Event.
// Recheck guest collisions across the Event, including other audiences.
// Reserve checks the precise Ticket versions again under its claim lock.
func (s *PostgresStore) deliveryCheck(ctx context.Context, id uuid.UUID, r Recipient) (deliveryCheck, error) {
	rows, err := s.pool.Query(ctx, `
 SELECT e.id,e.status,e.start_date,e.end_date,e.archived_at,e.cancelled_at,
 CASE WHEN $3::uuid='00000000-0000-0000-0000-000000000000' THEN NOT EXISTS (
    SELECT 1 FROM tickets other LEFT JOIN users u ON u.id=other.owner_id
    WHERE other.event_id=$1 AND other.owner_id IS NOT NULL
      AND (lower(btrim(u.email))=$4 OR (other.ticket_type='GUEST' AND lower(btrim(other.guest_email))=$4))
 ) ELSE EXISTS (
    SELECT 1 FROM users u WHERE u.id=$3 AND u.account_state='active'
     AND NOT EXISTS(SELECT 1 FROM account_deletion_requests d WHERE d.subject_id=u.id)
 ) END,
 t.id,coalesce(t.ticket_type,''),t.owner_id,coalesce(t.status,''),t.status_changed_at,
 coalesce(t.created_at,'epoch'::timestamptz),coalesce(t.updated_at,'epoch'::timestamptz),coalesce(t.guest_email,''),
 CASE WHEN $3='00000000-0000-0000-0000-000000000000'::uuid AND t.owner_id IS NULL
      AND t.ticket_type='GUEST' THEN coalesce(t.access_key,'') ELSE '' END
 FROM events e LEFT JOIN tickets t ON t.event_id=e.id AND t.id=ANY($2::uuid[])
 WHERE e.id=$1`, id, r.TicketIDs, r.Sub, r.Email)
	if err != nil {
		return deliveryCheck{}, err
	}
	defer rows.Close()
	var check deliveryCheck
	e := &check.event
	for rows.Next() {
		var tid *uuid.UUID
		t := ticket.Ticket{EventID: id}
		if err := rows.Scan(&e.ID, &e.Status, &e.StartDate, &e.EndDate, &e.ArchivedAt, &e.CancelledAt, &check.allowed, &tid, &t.TicketType, &t.OwnerID, &t.Status, &t.StatusChangedAt, &t.CreatedAt, &t.UpdatedAt, &t.GuestEmail, &t.AccessKey); err != nil {
			return deliveryCheck{}, err
		}
		if tid != nil {
			t.ID = *tid
			check.tickets = append(check.tickets, t)
		}
	}
	if err := rows.Err(); err != nil {
		return deliveryCheck{}, err
	}
	if e.ID == uuid.Nil {
		return deliveryCheck{}, ErrNotFound
	}
	return check, nil
}
