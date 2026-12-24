package mail

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"
)

// AccessReviewType is the Notification type (and e-mail template key) of an
// access review's mails (docs/access-reviews.md#mails). One type; its Notice
// variable says which. SkyNotify seeds it with its template.
const AccessReviewType = "club.access-review"

const kindAccessReview = "access_review"

// AccessReviewLine is one line of a mail's list: a Team, or everything of
// one kind outside the Teams. The names are the template's.
type AccessReviewLine struct {
	Name         string
	Kept         int
	Removed      int
	Pending      int
	NotApplied   int
	PendingTwice bool
}

// AccessReviewCounts are what a mail says, nobody named. Teams is 0 when an
// item among them is not a Team's.
type AccessReviewCounts struct {
	Pending    int
	Teams      int
	Kept       int
	Removed    int
	NotApplied int
	Items      []AccessReviewLine
}

// AccessReview is an access review's mail to one person.
type AccessReview struct {
	Person uuid.UUID
	Notice string
	// ClosesAt is the last day as text.
	ClosesAt string
	// URL is the panel's page; empty leaves the button out.
	URL string
	AccessReviewCounts
}

// AccessReviewConfigured reports whether the mails can go.
func (s *SkyNotify) AccessReviewConfigured() bool {
	return s != nil && !s.URLMissing && !s.noBaseURL() && s.HTTP != nil && s.Tokens != nil
}

// AccessReview sends m under key, the same on every try of it. The type is a
// required one, by e-mail alone: SkyNotify reads the address.
func (s *SkyNotify) AccessReview(ctx context.Context, key string, m AccessReview) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !s.AccessReviewConfigured() {
		return ErrTemplateUnconfigured
	}
	if m.Person == uuid.Nil || m.Notice == "" || m.ClosesAt == "" || strings.TrimSpace(key) == "" {
		return &SendError{Status: http.StatusBadRequest}
	}
	items := m.Items
	if items == nil {
		items = []AccessReviewLine{}
	}
	return s.notify(ctx, kindAccessReview, key, Notification{
		Type:       AccessReviewType,
		Recipients: []NotificationRecipient{{Sub: m.Person}},
		Variables: map[string]any{
			"Notice": m.Notice, "PendingCount": m.Pending, "TeamCount": m.Teams, "ClosesAt": m.ClosesAt, "ReviewUrl": m.URL,
			"KeptCount": m.Kept, "RemovedCount": m.Removed, "NotAppliedCount": m.NotApplied, "Items": items,
		},
	})
}
