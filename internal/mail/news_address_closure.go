package mail

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// NewsAddressClosure asks when News mail was last closed, from a mail's own
// link, to the account whose mail goes to primary and whose other verified
// addresses are others (POST /v1/news_sends/address-closure); zero while it is
// open. The addresses go in the body, never in a URL. A SkyNotify without the
// route refuses, as a *NewsSendError. The refusal is the caller's to log.
func (s *SkyNotify) NewsAddressClosure(ctx context.Context, primary string, others []string) (time.Time, error) {
	in := struct {
		Email       string   `json:"email"`
		OtherEmails []string `json:"other_emails"`
	}{primary, others}
	var out struct {
		ClosedAt json.RawMessage `json:"closed_at"`
	}
	if err := s.askNews(ctx, http.MethodPost, "/v1/news_sends/address-closure", "", in, &out); err != nil {
		var refused *NewsSendError
		if tokens, ok := s.Tokens.(interface{ Invalidate() }); ok && errors.As(err, &refused) && refused.Status == http.StatusUnauthorized {
			tokens.Invalidate()
		}
		return time.Time{}, err
	}
	var at *time.Time
	if out.ClosedAt == nil || json.Unmarshal(out.ClosedAt, &at) != nil {
		// Not the answer asked for: nothing is known.
		return time.Time{}, &NewsSendError{}
	}
	if at == nil {
		return time.Time{}, nil
	}
	return *at, nil
}
