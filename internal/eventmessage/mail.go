package eventmessage

import (
	"context"

	"github.com/skylab-kulubu/core-backend/internal/mail"
)

// MailSender adapts SkyNotify to Worker.Send. ExpiresAt bounds this attempt,
// not how long an accepted message stays in the member's inbox.
func MailSender(client *mail.SkyNotify) func(context.Context, Delivery) error {
	return func(ctx context.Context, d Delivery) error {
		call, cancel := context.WithDeadline(ctx, d.ExpiresAt)
		defer cancel()
		return client.EventMessage(call, d.Key, mail.TicketHolder{Sub: d.Sub, Email: d.Email}, d.AllowedChannels, d.Variables)
	}
}
