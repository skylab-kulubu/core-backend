package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// EventMessageType is the optional notification and its guest mail template.
const EventMessageType = "event.message"

// EventMessage sends one recipient's already resolved preferences and template
// variables. A second preference lookup could disagree with the caller's count
// of members who declined email. Both routes use the same key on every retry.
// Return a matching 422 to the caller so it can count the original preferences.
func (s *SkyNotify) EventMessage(ctx context.Context, key string, holder TicketHolder, allowed []string, vars map[string]any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.noBaseURL() {
		return ErrTemplateUnconfigured
	}
	if s.HTTP == nil || s.HTTP.Transport == nil || s.Tokens == nil {
		return &SendError{}
	}
	if !validMessageKey(key, holder.Sub) {
		return &SendError{Status: http.StatusBadRequest}
	}
	event, _ := vars["EventId"].(string)
	ticket, ticketOK := vars["TicketUrl"].(string)
	prefs, prefsOK := vars["PreferencesUrl"].(string)
	// The eight template variables are shared with the guest route. Reject
	// extra fields rather than leaking private data into the member's inbox.
	_, paragraphsOK := vars["Paragraphs"].([]string)
	if len(vars) != 8 || !messageUUID(event) || !ticketOK || !prefsOK || !paragraphsOK {
		return &SendError{Status: http.StatusBadRequest}
	}
	for _, field := range []string{"EventName", "Title", "Message", "OrganizerName"} {
		if _, ok := vars[field].(string); !ok {
			return &SendError{Status: http.StatusBadRequest}
		}
	}
	if holder.Sub == uuid.Nil {
		if allowed != nil || strings.TrimSpace(holder.Email) == "" || strings.TrimSpace(ticket) == "" || prefs != "" {
			return &SendError{Status: http.StatusBadRequest}
		}
		return s.postEventMessage(ctx, key, "/v1/mail_tasks/single", "mail_task.idempotency_key_reused", map[string]any{
			"template_key": EventMessageType, "recipient_email": holder.Email, "body_variables": vars,
		})
	}
	if allowed == nil {
		return &SendError{} // Unknown preferences: retry without guessing.
	}
	if holder.Email != "" || ticket != "" || strings.TrimSpace(prefs) == "" {
		return &SendError{Status: http.StatusBadRequest}
	}
	for i, ch := range allowed {
		if (ch != "email" && ch != "push") || slices.Contains(allowed[:i], ch) {
			return &SendError{Status: http.StatusBadRequest}
		}
	}
	return s.postEventMessage(ctx, key, "/v1/notifications", "notification.idempotency_key_reused", Notification{
		Type:       EventMessageType,
		Recipients: []NotificationRecipient{{Sub: holder.Sub, AllowedChannels: &allowed}},
		Variables:  vars,
		Source:     &NotificationSource{Kind: "event", Ref: event},
	})
}

func validMessageKey(key string, sub uuid.UUID) bool {
	rest, ok := strings.CutPrefix(key, "core:event.message:")
	message, recipient, sep := strings.Cut(rest, ":")
	recipient, version := strings.CutSuffix(recipient, ":v1")
	return ok && sep && version && messageUUID(message) && messageUUID(recipient) &&
		(sub == uuid.Nil || recipient == sub.String())
}

func messageUUID(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id != uuid.Nil && id.String() == s
}

// Never fall back to an unkeyed guest send or follow a redirect carrying a
// private ticket link. A lost reply is retryable on either endpoint.
func (s *SkyNotify) postEventMessage(ctx context.Context, key, path, reused string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return &SendError{Status: http.StatusBadRequest}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(s.BaseURL, "/")+path, bytes.NewReader(raw))
	if err != nil {
		return &SendError{}
	}
	token, err := s.Tokens.Token(ctx)
	if err != nil || token == "" {
		return &SendError{}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Idempotency-Key", key)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{
		Transport: s.HTTP.Transport, Timeout: s.HTTP.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return &SendError{}
	}
	defer resp.Body.Close()
	if succeeded(resp.StatusCode) {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDiagnosticBody))
		return nil
	}
	refused := &SendError{Status: resp.StatusCode}
	if resp.StatusCode == http.StatusUnprocessableEntity {
		// Only the exact code on the matching endpoint proves acceptance.
		// Never infer it from free text or a truncated response.
		var problem struct {
			Code string `json:"code"`
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxDiagnosticBody+1))
		if err == nil && len(body) <= maxDiagnosticBody && json.Unmarshal(body, &problem) == nil {
			if problem.Code == reused || problem.Code == codeTypeUnknown {
				refused.Code = problem.Code
			}
		}
	}
	return refused
}
