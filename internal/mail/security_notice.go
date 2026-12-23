package mail

import (
	"context"
	"net/http"

	"github.com/google/uuid"
)

// The Notification types (and e-mail template keys) of the account security
// notices (docs/account-security-notices.md): SecurityAlertType tells the
// person, by e-mail and inbox, that their account changed;
// PrimaryEmailChangedType tells the address the Primary e-mail was, by
// e-mail alone.
const (
	SecurityAlertType       = "account.security-alert"
	PrimaryEmailChangedType = "account.primary-email-changed"
)

const kindSecurityNotice = "security_notice"

// SecurityNotice is one account security notice to one person.
type SecurityNotice struct {
	Type   string
	Person uuid.UUID
	// Email is the address it goes to. Empty: the person's Primary e-mail,
	// which SkyNotify reads.
	Email string
	// Closed: the account is disabled. SkyNotify sends such a person no
	// Notification, so the type's e-mail goes to Email by itself.
	Closed    bool
	Variables map[string]string
}

// SecurityNotice sends n under key, the same on every try of it.
func (s *SkyNotify) SecurityNotice(ctx context.Context, key string, n SecurityNotice) error {
	if s.noBaseURL() || s.Tokens == nil {
		return ErrTemplateUnconfigured
	}
	if n.Type == "" || n.Person == uuid.Nil || key == "" || n.Closed && n.Email == "" {
		return &SendError{Status: http.StatusBadRequest}
	}
	if n.Closed {
		token, err := s.Tokens.Token(ctx)
		if err != nil || token == "" {
			return &SendError{}
		}
		status, _, code := s.postTask(ctx, kindSecurityNotice, token, key, template{key: n.Type}.task(n.Email, "", n.Variables))
		if succeeded(status) {
			return nil
		}
		return &SendError{Status: status, Code: code}
	}
	recipient := NotificationRecipient{Sub: n.Person, Email: n.Email}
	if n.Type == SecurityAlertType {
		// As app.problem-reported: e-mail and inbox, whatever the type's
		// defaults later become.
		recipient.AllowedChannels = &[]string{"email", "inbox"}
	}
	variables := make(map[string]any, len(n.Variables))
	for name, value := range n.Variables {
		variables[name] = value
	}
	return s.notify(ctx, kindSecurityNotice, key, Notification{
		Type: n.Type, Recipients: []NotificationRecipient{recipient}, Variables: variables,
	})
}
