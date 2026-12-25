package mail

import (
	"context"
	"net/http"

	"github.com/google/uuid"
)

const kindNewsNotice = "news_notice"

// NewsNoticeConfigured reports whether the News notices can go.
func (s *SkyNotify) NewsNoticeConfigured() bool {
	return s != nil && !s.URLMissing && !s.noBaseURL() && s.HTTP != nil && s.Tokens != nil
}

// NewsNotice tells person of typ (news.*, docs/news-workflow.md "Notices")
// under key, the same on every try of it.
func (s *SkyNotify) NewsNotice(ctx context.Context, typ, key string, person uuid.UUID, vars map[string]any) error {
	if !s.NewsNoticeConfigured() {
		return ErrTemplateUnconfigured
	}
	if typ == "" || key == "" || person == uuid.Nil {
		return &SendError{Status: http.StatusBadRequest}
	}
	return s.notify(ctx, kindNewsNotice, key, Notification{
		Type: typ, Recipients: []NotificationRecipient{{Sub: person}}, Variables: vars,
	})
}
