package mail

import (
	"context"
)

// DefaultCertificateAutoFinalizedTemplateKey is the SkyNotify template that
// tells an Event's publisher its attendance closed by itself
// (docs/certificate-rule.md, S6). Variables FirstName, EventName, EventId,
// CertificateCount (the certificates queued) and OwnerTeam (the organizer
// as the club shows it).
const DefaultCertificateAutoFinalizedTemplateKey = "core.certificate-auto-finalized"

const kindCertificateAutoFinalized = "certificate_auto_finalized"

// CertificateAutoFinalizedMail posts the mail by template key under
// idempotencyKey, the same on every try of one row of core's mail outbox
// (docs/mail-outbox.md), and reports what SkyNotify answered, as
// ConsentConfirmationMail does. An empty key
// (SKYNOTIFY_CERTIFICATE_AUTO_FINALIZED_TEMPLATE_KEY="") turns it off:
// ErrTemplateUnconfigured.
func (s *SkyNotify) CertificateAutoFinalizedMail(ctx context.Context, idempotencyKey, recipientEmail, fullName string, vars map[string]string) error {
	if s == nil {
		return ErrTemplateUnconfigured
	}
	return s.keyedByTemplateKey(ctx, kindCertificateAutoFinalized, idempotencyKey, s.CertificateAutoFinalizedTemplateKey, recipientEmail, fullName, vars)
}
