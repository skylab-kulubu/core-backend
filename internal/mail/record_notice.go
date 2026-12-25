package mail

import (
	"context"
	"net/http"

	"github.com/google/uuid"
)

// The Notification types (and e-mail template keys) of what others did to a
// person's own records (docs/record-notices.md). GuestItemsLinkedType goes to
// the inbox alone, as SkyNotify's type says.
const (
	GuestItemsLinkedType = "core.guest-items-linked"
	AppRoleType          = "club.app-role"
	// CertificateRevokedType also goes by address to a guest.
	CertificateRevokedType      = "core.certificate-revoked"
	CompetitionEntryAddedType   = "competition.entry-added"
	CompetitionEntryRemovedType = "competition.entry-removed"
	// CompetitionResultPublishedType says that a Competition the person was
	// in has its result (docs/competitions.md "Telling the competitors"),
	// never what it is. A guest gets it by address.
	CompetitionResultPublishedType = "competition.result-published"
)

const kindRecordNotice = "record_notice"

// RecordNotice tells person of typ under key, the same on every try of it.
func (s *SkyNotify) RecordNotice(ctx context.Context, typ, key string, person uuid.UUID, vars map[string]any) error {
	if s.noBaseURL() || s.Tokens == nil {
		return ErrTemplateUnconfigured
	}
	if typ == "" || key == "" || person == uuid.Nil {
		return &SendError{Status: http.StatusBadRequest}
	}
	return s.notify(ctx, kindRecordNotice, key, Notification{
		Type: typ, Recipients: []NotificationRecipient{{Sub: person}}, Variables: vars,
	})
}

// RecordMail sends typ's e-mail by address to a guest, who has no inbox,
// under key, the same on every try of it.
func (s *SkyNotify) RecordMail(ctx context.Context, typ, key, email, fullName string, vars map[string]string) error {
	if s.noBaseURL() || s.Tokens == nil {
		return ErrTemplateUnconfigured
	}
	if typ == "" || key == "" || email == "" {
		return &SendError{Status: http.StatusBadRequest}
	}
	token, err := s.Tokens.Token(ctx)
	if err != nil || token == "" {
		return &SendError{}
	}
	status, _, code := s.postTask(ctx, kindRecordNotice, token, key, template{key: typ}.task(email, fullName, vars))
	if succeeded(status) {
		return nil
	}
	return &SendError{Status: status, Code: code}
}
