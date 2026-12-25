package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	kindNewsSend = "news_send"
	kindNewsTest = "news_test"
	// newsTemplate is the template SkyNotify writes a News e-mail with.
	newsTemplate = "club.news"
	// maxNewsAnswer bounds what is read of an answer.
	maxNewsAnswer = 64 << 10
)

// NewsSend asks SkyNotify to e-mail an approved News (POST
// /v1/news_sends/approved). It reads the record from inscribed itself and
// asks core who the audience is.
type NewsSend struct {
	Slug     string           `json:"slug"`
	Audience NewsSendAudience `json:"audience"`
	// Format is full or summary.
	Format    string `json:"format"`
	Subject   string `json:"subject"`
	Preheader string `json:"preheader"`
	// CommercialContentAbsent is the author's statement, required.
	CommercialContentAbsent bool `json:"commercial_content_absent"`
	// ExpectedVersion is the record's version in inscribed: an older one is
	// not mailed.
	ExpectedVersion int64  `json:"expected_version"`
	ApprovedIn      string `json:"approved_in"`
	// ApprovedBy and RequestedBy are Keycloak subjects; RequestedBy is null once
	// the account is gone.
	ApprovedBy   uuid.UUID  `json:"approved_by"`
	RequestedBy  *uuid.UUID `json:"requested_by"`
	SelfApproved bool       `json:"self_approved"`
}

// NewsSendAudience is everyone registered (type members), some Teams by their
// Group paths (type teams), or a membership year's members (type
// year_members).
type NewsSendAudience struct {
	Type     string     `json:"type"`
	Teams    []string   `json:"teams,omitempty"`
	SeasonID *uuid.UUID `json:"season_id,omitempty"`
}

// NewsSent is SkyNotify's answer to a NewsSend.
type NewsSent struct {
	ID uuid.UUID `json:"id"`
	// Format is what really went: a summary goes in full while the sites have
	// no page to read on.
	Format string `json:"format"`
	Queued int    `json:"queued"`
	Failed int    `json:"failed"`
	Counts struct {
		Members         int `json:"members"`
		Followers       int `json:"followers"`
		Total           int `json:"total"`
		AlreadyReceived int `json:"already_received"`
	} `json:"counts"`
}

// NewsSendStatus is how a News send stands (GET /v1/news_sends/{id}).
type NewsSendStatus struct {
	// Status is failed, sending, sent, scheduled, fire_failed or cancelled.
	Status string `json:"status"`
	// ScheduledAt is when a scheduled one goes out, FireError why a fire_failed
	// one could not. Null at any other status, and an older SkyNotify says
	// neither.
	ScheduledAt *time.Time `json:"scheduled_at"`
	FireError   *string    `json:"fire_error"`
	// Stopped is paused, cancelled_partway or cancelled_before_time, Remaining
	// how many wait or were left without the mail by it. Null for a send nobody
	// stopped, and an older SkyNotify says neither.
	Stopped    *string `json:"stopped"`
	Remaining  *int64  `json:"remaining"`
	Recipients struct {
		Pending    int64 `json:"pending"`
		Processing int64 `json:"processing"`
		Sent       int64 `json:"sent"`
		Failed     int64 `json:"failed"`
		// Undelivered is null while it is not known.
		Undelivered *int64 `json:"undelivered"`
	} `json:"recipient_counts"`
}

// NewsSendError is SkyNotify's refusal, or no answer (Status 0).
type NewsSendError struct {
	SendError
	// TaskID is the send the refusal names (news_send.already_sent), if any.
	TaskID *uuid.UUID
}

// Unwrap answers the plain SendError.
func (e *NewsSendError) Unwrap() error { return &e.SendError }

// NewsSendConfigured reports whether News e-mails can go.
func (s *SkyNotify) NewsSendConfigured() bool { return s.NewsNoticeConfigured() }

// SendNews hands an approved News to SkyNotify under key, the same on every
// try of it. A refusal is a *NewsSendError.
func (s *SkyNotify) SendNews(ctx context.Context, key string, send NewsSend) (NewsSent, error) {
	var out NewsSent
	err := s.news(ctx, http.MethodPost, "/v1/news_sends/approved", key, send, &out)
	if err == nil && out.ID == uuid.Nil {
		return out, &NewsSendError{}
	}
	return out, err
}

// NewsSendStatus reads how core's own send id stands.
func (s *SkyNotify) NewsSendStatus(ctx context.Context, id uuid.UUID) (NewsSendStatus, error) {
	var out NewsSendStatus
	err := s.news(ctx, http.MethodGet, "/v1/news_sends/"+id.String(), "", nil, &out)
	return out, err
}

// SendNewsTest mails vars in the News template to one address.
func (s *SkyNotify) SendNewsTest(ctx context.Context, key, email, name string, vars map[string]any) error {
	if !s.NewsSendConfigured() {
		return ErrTemplateUnconfigured
	}
	token, err := s.Tokens.Token(ctx)
	if err != nil || token == "" {
		return &SendError{}
	}
	status, _, code := s.postTask(ctx, kindNewsTest, token, key, map[string]any{
		"template_key": newsTemplate, "recipient_email": email, "recipient_full_name": name, "body_variables": vars,
	})
	if !succeeded(status) {
		return &SendError{Status: status, Code: code}
	}
	return nil
}

func (s *SkyNotify) news(ctx context.Context, method, path, key string, in, out any) error {
	err := s.askNews(ctx, method, path, key, in, out)
	var refused *NewsSendError
	if errors.As(err, &refused) && refused.Status != 0 {
		warn(s.Logger, eventCallFailed, kindNewsSend, refused.Status, sendReason(refused.Status), refused.Code)
	}
	return err
}

// askNews is news without its log line, for a question asked over and over.
func (s *SkyNotify) askNews(ctx context.Context, method, path, key string, in, out any) error {
	if !s.NewsSendConfigured() {
		return ErrTemplateUnconfigured
	}
	token, err := s.Tokens.Token(ctx)
	if err != nil || token == "" {
		return &NewsSendError{}
	}
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(s.BaseURL, "/")+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return &NewsSendError{}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxNewsAnswer))
	if succeeded(resp.StatusCode) {
		if err != nil || json.Unmarshal(raw, out) != nil {
			// It took the request, and what it said is lost: asked again under the
			// same key, it says it again.
			return &NewsSendError{}
		}
		return nil
	}
	refused := &NewsSendError{SendError: SendError{Status: resp.StatusCode, Code: answerCode(raw)}}
	var params struct {
		Params struct {
			TaskID *uuid.UUID `json:"task_id"`
		} `json:"params"`
	}
	if json.Unmarshal(raw, &params) == nil {
		refused.TaskID = params.Params.TaskID
	}
	return refused
}
