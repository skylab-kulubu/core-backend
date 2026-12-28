package mail

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"
)

func (s *SkyNotify) Certificate(ctx context.Context, recipientEmail, fullName string, vars map[string]string) {
	if strings.TrimSpace(recipientEmail) == "" {
		return
	}
	s.send(ctx, kindCertificate, s.certificateTemplate(), recipientEmail, fullName, vars)
}

// CertificateMail posts the certificate mail under idempotencyKey, the same
// on every try of one queued mail (docs/certificate-mail.md): SkyNotify answers
// a repeat with its first answer, so core's queue tries again whenever no
// answer came. It reports what SkyNotify answered: nil once it took the mail,
// ErrTemplateUnconfigured when there is no address or template, else a
// *SendError (Status 0: SkyNotify was not reached).
//
// A template key SkyNotify does not know (404) falls back to the template id,
// as Certificate does, under the key with ":id" appended: the body differs,
// and SkyNotify refuses one key for two bodies.
func (s *SkyNotify) CertificateMail(ctx context.Context, idempotencyKey, recipientEmail, fullName string, vars map[string]string) error {
	return s.CertificateMailAttachments(ctx, idempotencyKey, recipientEmail, fullName, vars, nil)
}

// CertificateMailAttachments is CertificateMail with the certificate's PDF
// (CERTIFICATE_PDF_ATTACHMENT; docs/certificate-mail.md): attachments go in
// the body's "attachments" (SkyNotify README "Posta eki"), none leaves the
// field out. SkyNotify keeps them out of the Idempotency-Key's digest, so a
// try with the file and one without are the same mail.
func (s *SkyNotify) CertificateMailAttachments(ctx context.Context, idempotencyKey, recipientEmail, fullName string, vars map[string]string, attachments []Attachment) error {
	return s.certificateMail(ctx, kindCertificate, s.certificateTemplate(), idempotencyKey, recipientEmail, fullName, vars, attachments)
}

func (s *SkyNotify) certificateMail(ctx context.Context, kind string, tpl template, idempotencyKey, recipientEmail, fullName string, vars map[string]string, attachments []Attachment) error {
	if s.noBaseURL() || !tpl.configured() {
		return ErrTemplateUnconfigured
	}
	token, err := s.Tokens.Token(ctx)
	if err != nil || token == "" {
		return &SendError{}
	}
	if tpl.key != "" {
		status, _, code := s.postTask(ctx, kind, token, idempotencyKey, withAttachments(template{key: tpl.key}.task(recipientEmail, fullName, vars), attachments))
		if succeeded(status) {
			return nil
		}
		if status != http.StatusNotFound || tpl.id == uuid.Nil {
			return &SendError{Status: status, Code: code}
		}
		warn(s.Logger, eventCallFailed, kind, status, reasonKeyFallback, "")
		idempotencyKey += ":id"
	}
	status, _, code := s.postTask(ctx, kind, token, idempotencyKey, withAttachments(template{id: tpl.id}.task(recipientEmail, fullName, vars), attachments))
	if succeeded(status) {
		return nil
	}
	return &SendError{Status: status, Code: code}
}

// CertificateRecipient is whom a certificate Notification goes to: the
// account that owns the certificate, and the address and name on it.
type CertificateRecipient struct {
	Sub             uuid.UUID
	Email, FullName string
}

// maxNotificationName is SkyNotify's bound on a Notification recipient's
// name, in characters; a longer one is refused (400) for good. A mail by
// address has none.
const maxNotificationName = 200

// CertificateNotifiable reports whether the certificate mail can go as a
// Notification: its type is the template's key, so it needs one. A template
// addressed by id alone goes by CertificateMail.
func (s *SkyNotify) CertificateNotifiable() bool {
	return !s.noBaseURL() && s.certificateTemplate().key != ""
}

// CertificateNotification posts the certificate mail as a Notification of
// its template's type (CERTIFICATE_NOTIFICATION; docs/certificate-mail.md,
// "To the inbox"): SkyNotify sends the same mail, attachments included, and
// writes it to the inbox. certificate is the source it names, by id and not
// by serial. idempotencyKey and the answer are as in CertificateMail; there
// is no fallback to the template id. A name over maxNotificationName is cut:
// it is only how the recipient is addressed, the certificate keeps it whole.
func (s *SkyNotify) CertificateNotification(ctx context.Context, idempotencyKey string, to CertificateRecipient, certificate uuid.UUID, vars map[string]string, attachments []Attachment) error {
	if !s.CertificateNotifiable() {
		return ErrTemplateUnconfigured
	}
	return s.certificateNotification(ctx, kindCertificate, s.certificateTemplate().key, idempotencyKey, to, certificate, vars, attachments)
}

func (s *SkyNotify) certificateNotification(ctx context.Context, kind, notificationType, idempotencyKey string, to CertificateRecipient, certificate uuid.UUID, vars map[string]string, attachments []Attachment) error {
	variables := make(map[string]any, len(vars))
	for name, value := range vars {
		variables[name] = value
	}
	name := to.FullName
	if runes := []rune(name); len(runes) > maxNotificationName {
		name = string(runes[:maxNotificationName])
	}
	return s.notify(ctx, kind, idempotencyKey, Notification{
		Type:        notificationType,
		Recipients:  []NotificationRecipient{{Sub: to.Sub, Email: to.Email, Name: name}},
		Variables:   variables,
		Source:      &NotificationSource{Kind: "certificate", Ref: certificate.String()},
		Attachments: attachments,
	})
}

// DefaultAwardCertificateTemplateKey is the SkyNotify template of an Award
// certificate's mail, unless SKYNOTIFY_AWARD_CERTIFICATE_TEMPLATE_KEY says
// otherwise.
const DefaultAwardCertificateTemplateKey = "core.award-certificate"

func (s *SkyNotify) awardCertificateTemplate() template {
	return template{key: strings.TrimSpace(s.AwardCertificateTemplateKey)}
}

// AwardCertificateConfigured reports whether an Award certificate's mail has
// a template to go with (docs/award-certificates.md).
func (s *SkyNotify) AwardCertificateConfigured() bool {
	return !s.noBaseURL() && s.awardCertificateTemplate().configured()
}

// AwardCertificateMail is CertificateMailAttachments for an Award
// certificate, a guest's.
func (s *SkyNotify) AwardCertificateMail(ctx context.Context, idempotencyKey, recipientEmail, fullName string, vars map[string]string, attachments []Attachment) error {
	return s.certificateMail(ctx, kindAwardCertificate, s.awardCertificateTemplate(), idempotencyKey, recipientEmail, fullName, vars, attachments)
}

// AwardCertificateNotification is CertificateNotification for an Award
// certificate, an account's.
func (s *SkyNotify) AwardCertificateNotification(ctx context.Context, idempotencyKey string, to CertificateRecipient, certificate uuid.UUID, vars map[string]string, attachments []Attachment) error {
	if !s.AwardCertificateConfigured() {
		return ErrTemplateUnconfigured
	}
	return s.certificateNotification(ctx, kindAwardCertificate, s.awardCertificateTemplate().key, idempotencyKey, to, certificate, vars, attachments)
}

// withAttachments puts attachments into a /mail_tasks/single body; none
// leaves the body as it was.
func withAttachments(task map[string]any, attachments []Attachment) map[string]any {
	if len(attachments) > 0 {
		task["attachments"] = attachments
	}
	return task
}
