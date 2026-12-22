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
