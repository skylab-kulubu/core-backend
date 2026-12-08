package mail

import (
	"context"
	"strings"
)

// kindConsentConfirmation is the mail that asks a person to confirm a
// contact consent given for their address (docs/contact-consents.md).
const kindConsentConfirmation = "consent_confirmation"

// ConsentConfirmationMail posts the confirmation mail of a pending contact
// consent by template key under idempotencyKey, the same on every try of
// one row of core's mail outbox (docs/mail-outbox.md). It carries no name:
// whoever typed the address may have typed any name with it. It reports
// what SkyNotify answered: nil once it took the mail, ErrTemplateUnconfigured
// with no template key, no address or no SkyNotify, else a *SendError
// (Status 0: SkyNotify was not reached).
func (s *SkyNotify) ConsentConfirmationMail(ctx context.Context, idempotencyKey, templateKey, recipient string, vars map[string]string) error {
	return s.keyedByTemplateKey(ctx, kindConsentConfirmation, idempotencyKey, templateKey, recipient, "", vars)
}

// keyedByTemplateKey posts one mail task by template key under
// idempotencyKey and reports what SkyNotify answered (ConsentConfirmationMail).
func (s *SkyNotify) keyedByTemplateKey(ctx context.Context, kind, idempotencyKey, templateKey, recipient, fullName string, vars map[string]string) error {
	templateKey = strings.TrimSpace(templateKey)
	if s == nil || s.noBaseURL() || templateKey == "" || strings.TrimSpace(recipient) == "" {
		return ErrTemplateUnconfigured
	}
	token, err := s.Tokens.Token(ctx)
	if err != nil || token == "" {
		return &SendError{}
	}
	status, _, code := s.postTask(ctx, kind, token, idempotencyKey, template{key: templateKey}.task(recipient, fullName, vars))
	if succeeded(status) {
		return nil
	}
	return &SendError{Status: status, Code: code}
}
