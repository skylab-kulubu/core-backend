package ticketpage

import (
	"context"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// What the preview shows in a Ticket's place.
const (
	SampleHolder = "Ad Soyad"
	SampleCode   = "XXXX-XXXX"
	// SampleQR is plain text, not a token: no signature, no Ticket and no
	// Event in it, so no door can read it as a Ticket QR.
	SampleQR = "SKY LAB örnek bilet: kapıda geçmez"
)

// Preview is the Event's PDF ticket for a sample holder, for whoever may
// edit the Event: the Event as it is saved, drawn as a real Ticket's PDF
// is, and never kept. A draft and a cancelled Event have one too. A draft p
// may not see is event.ErrNotFound (ADR 0066), an Event p may not edit
// event.ErrForbidden.
func (s *Service) Preview(ctx context.Context, p authz.Principal, eventID uuid.UUID) (string, []byte, error) {
	ev, err := s.events.Get(ctx, eventID)
	if err != nil {
		return "", nil, err
	}
	if s.Authz == nil {
		return "", nil, event.ErrForbidden
	}
	if !event.VisibleTo(s.Authz, &p, ev) {
		return "", nil, event.ErrNotFound
	}
	if !s.Authz.Allow(p, event.AuthzResource(ev, authz.TypeEvent, s.now()), authz.Update) {
		return "", nil, event.ErrForbidden
	}
	pdf, err := s.draw(ctx, opened{ticket: ticket.Ticket{Code: SampleCode}, event: ev, holder: SampleHolder}, SampleQR, s.previews, s.slots)
	if err != nil {
		return "", nil, err
	}
	return "ornek-" + FileName(ev.Name), pdf, nil
}
