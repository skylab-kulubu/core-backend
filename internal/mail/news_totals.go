package mail

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// NewsSendTotals is what came of every send of a News, from core and from
// SkyNotify's own screen (GET /v1/news_sends?slug=): each address counted
// once. Null is not known, zero is none.
type NewsSendTotals struct {
	Sends      int64 `json:"sends"`
	Recipients int64 `json:"recipients"`
	Sent       int64 `json:"sent"`
	// Undelivered is null while the bounces are not read.
	Undelivered *int64 `json:"undelivered"`
	// Tracked are the recipients whose opens and clicks are counted; Openers
	// and Clickers those of them who did. Null when no send was tracked, and
	// for good once the first tracked mail is 90 days old. Clickers may be null
	// alone.
	Tracked  *int64 `json:"tracked"`
	Openers  *int64 `json:"openers"`
	Clickers *int64 `json:"clickers"`
	// Settled: no recipient waits and no send is scheduled.
	Settled bool `json:"settled"`
	// TrackingOpenUntil is when the three counts above become null; null when
	// they are.
	TrackingOpenUntil *time.Time `json:"tracking_open_until"`
}

// NewsSendTotals reads what came of the News published as slug. One never
// sent answers no sends; a SkyNotify without the route refuses (405), as a
// *NewsSendError. The refusal is the caller's to log.
func (s *SkyNotify) NewsSendTotals(ctx context.Context, slug string) (NewsSendTotals, error) {
	var out struct {
		NewsSendTotals
		Sends *int64 `json:"sends"`
	}
	if err := s.askNews(ctx, http.MethodGet, "/v1/news_sends?slug="+url.QueryEscape(slug), "", nil, &out); err != nil {
		return NewsSendTotals{}, err
	}
	if out.Sends == nil {
		// Not the answer asked for: nothing is known.
		return NewsSendTotals{}, &NewsSendError{}
	}
	out.NewsSendTotals.Sends = *out.Sends
	return out.NewsSendTotals, nil
}
