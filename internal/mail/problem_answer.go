package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/google/uuid"
)

// ProblemAnswer holds just the fields needed by app.problem-answered.
// Only the e-mail renders Answer. The inbox links to the signed-in view.
type ProblemAnswer struct {
	Reporter, Report            uuid.UUID
	AppName, ReportDate, Answer string
}

// ProblemAnswered sends the private reply only to its reporter. Recheck
// the claim and the account immediately before the request leaves core.
func (s *SkyNotify) ProblemAnswered(ctx context.Context, key string, a ProblemAnswer, recheck func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.noBaseURL() || s.URLMissing || s.HTTP == nil || s.HTTP.Transport == nil || s.Tokens == nil {
		return ErrTemplateUnconfigured
	}
	if a.Reporter == uuid.Nil || a.Report == uuid.Nil || a.AppName == "" || a.ReportDate == "" ||
		strings.TrimSpace(a.Answer) == "" || key == "" || recheck == nil {
		return &SendError{Status: http.StatusBadRequest}
	}
	// Keep this required type's defaults in SkyNotify to email and inbox.
	// The recipient's allowed_channels alone cannot enforce that limit.
	channels := []string{"email", "inbox"}
	n := Notification{
		Type:       "app.problem-answered",
		Recipients: []NotificationRecipient{{Sub: a.Reporter, AllowedChannels: &channels}},
		Variables:  map[string]any{"AppName": a.AppName, "ReportDate": a.ReportDate, "Answer": a.Answer, "ReportId": a.Report.String()},
	}
	// This is JSON over HTTP. Escaping <, > and & as HTML could expand a
	// valid 1 MiB PATCH past SkyNotify's 4 MiB body limit.
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(n); err != nil {
		return &SendError{}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(s.BaseURL, "/")+"/v1/notifications", &body)
	if err != nil {
		return &SendError{}
	}
	token, err := s.Tokens.Token(ctx)
	if err != nil || token == "" {
		return &SendError{}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	client := http.Client{
		Transport: s.HTTP.Transport, Timeout: s.HTTP.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := recheck(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return &SendError{}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusCreated {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDiagnosticBody))
		return nil
	}
	refused := &SendError{Status: resp.StatusCode}
	if resp.StatusCode == http.StatusUnprocessableEntity {
		refused.Code = answerProblemCode(resp.Body)
	}
	return refused
}

// The outbox treats a reused key as sent. Trust only the notification
// endpoint's exact code in a complete problem, never text or a suffix.
func answerProblemCode(r io.Reader) string {
	body, err := io.ReadAll(io.LimitReader(r, maxDiagnosticBody+1))
	if err != nil || len(body) > maxDiagnosticBody || !json.Valid(body) {
		return ""
	}
	d := json.NewDecoder(bytes.NewReader(body))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return ""
	}
	var code string
	for d.More() {
		name, err := d.Token()
		if err != nil {
			return ""
		}
		if name == "code" {
			if code != "" || d.Decode(&code) != nil || (code != "notification.idempotency_key_reused" && code != codeTypeUnknown) {
				return ""
			}
		} else if d.Decode(new(json.RawMessage)) != nil {
			return ""
		}
	}
	return code
}
