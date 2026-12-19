package mail

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
)

// The SkyNotify templates of the Event status mails: a cancelled
// Event's Ticket holders are told of it, and of the cancellation undone.
const (
	DefaultEventCancelledTemplateKey  = "core.event-cancelled"
	DefaultEventReinstatedTemplateKey = "core.event-reinstated"
)

// EventStatusKind is one of the Event status mails.
type EventStatusKind string

const (
	EventStatusCancelled  EventStatusKind = "cancelled"
	EventStatusReinstated EventStatusKind = "reinstated"
)

// EventStatusTemplateKey is kind's template key, empty when it is off.
func (s *SkyNotify) EventStatusTemplateKey(kind EventStatusKind) string {
	if s == nil {
		return ""
	}
	switch kind {
	case EventStatusCancelled:
		return strings.TrimSpace(s.EventCancelledTemplateKey)
	case EventStatusReinstated:
		return strings.TrimSpace(s.EventReinstatedTemplateKey)
	default:
		return ""
	}
}

// EventStatusConfigured reports whether kind's mail has a template key.
func (s *SkyNotify) EventStatusConfigured(kind EventStatusKind) bool {
	return s.EventStatusTemplateKey(kind) != ""
}

// EventStatusRecipient is whom an Event status mail goes to: a member's
// subject (uuid.Nil for a guest), and the address and name core read.
type EventStatusRecipient struct {
	Sub             uuid.UUID
	Email, FullName string
}

// EventStatus sends kind's mail and reports what SkyNotify answered, as
// Membership does: the mail waits in core's queue until SkyNotify has taken
// it (internal/eventstatusmail). A refusal is warned about in the log with
// the kind event_cancelled or event_reinstated and no recipient.
//
// With EventStatusNotification on, a member's mail is a Notification of the
// template's type under idempotencyKey, so it lands in their inbox too;
// EventId fills the inbox item's link, and the item goes at expiresAt. A
// guest's mail, and every mail while it is off, is the template by address
// (/v1/mail_tasks/single, which reads no key).
func (s *SkyNotify) EventStatus(ctx context.Context, kind EventStatusKind, idempotencyKey string, to EventStatusRecipient, eventID uuid.UUID, vars map[string]string, expiresAt *time.Time) error {
	key := s.EventStatusTemplateKey(kind)
	if key == "" || s.noBaseURL() {
		return ErrTemplateUnconfigured
	}
	if s.EventStatusNotification && to.Sub != uuid.Nil {
		variables := make(map[string]any, len(vars)+1)
		for name, value := range vars {
			variables[name] = value
		}
		variables["EventId"] = eventID.String()
		return s.Notify(ctx, "event_"+string(kind), idempotencyKey, Notification{
			Type:       key,
			Recipients: []NotificationRecipient{{Sub: to.Sub, Email: to.Email, Name: to.FullName}},
			Variables:  variables,
			Source:     &NotificationSource{Kind: "event", Ref: eventID.String()},
			ExpiresAt:  expiresAt,
		})
	}
	token, err := s.Tokens.Token(ctx)
	if err != nil || token == "" {
		return &SendError{}
	}
	status := s.post(ctx, "event_"+string(kind), token, template{key: key}.task(to.Email, to.FullName, vars))
	if succeeded(status) {
		return nil
	}
	return &SendError{Status: status}
}
