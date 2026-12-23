package mail

import (
	"context"
	"strings"
)

// DefaultAccessRequestTemplateKey is the SkyNotify template of the access
// request mails (docs/access-requests.md).
const DefaultAccessRequestTemplateKey = "club.access-request"

const kindAccessRequest = "access_request"

// AccessRequestConfigured reports whether the access request mails have a
// template key; an empty key turns them off.
func (s *SkyNotify) AccessRequestConfigured() bool {
	return s != nil && !s.noBaseURL() && strings.TrimSpace(s.AccessRequestTemplateKey) != ""
}

// AccessRequest is what club.access-request names. The justification is
// never in it: approvers read it in the panel.
type AccessRequest struct {
	// Notice is new or reminder to an approver, denied or expired to the
	// person who asked.
	Notice string
	// RequesterName and ExpiresAt (the last day, "02.01.2006") are an
	// approver's; both may be empty.
	RequesterName, ExpiresAt string
	TeamName                 string
	// Waiting is how many requests an approver's mail is about; the names
	// and the day are those of the one whose last day comes first.
	Waiting int
	// RequestsURL may be empty; the template then has no button.
	RequestsURL string
}

// AccessRequest posts the mail by template key and reports what SkyNotify
// answered, as TeamInvitation does: every try carries the same
// idempotencyKey, so SkyNotify takes it once.
func (s *SkyNotify) AccessRequest(ctx context.Context, idempotencyKey, recipient, fullName string, in AccessRequest) error {
	if !s.AccessRequestConfigured() {
		return ErrTemplateUnconfigured
	}
	token, err := s.Tokens.Token(ctx)
	if err != nil || token == "" {
		return &SendError{}
	}
	variables := map[string]any{
		"Notice": in.Notice, "RequesterName": in.RequesterName, "TeamName": in.TeamName,
		"RequestsUrl": in.RequestsURL, "ExpiresAt": in.ExpiresAt,
	}
	// Only when the names alone would not tell all of it: a template that
	// does not know the count yet still says one of them.
	if in.Waiting > 1 {
		variables["WaitingCount"] = in.Waiting
	}
	status, _, code := s.postTask(ctx, kindAccessRequest, token, idempotencyKey, map[string]any{
		"template_key":        strings.TrimSpace(s.AccessRequestTemplateKey),
		"recipient_email":     recipient,
		"recipient_full_name": fullName,
		"body_variables":      variables,
	})
	if succeeded(status) {
		return nil
	}
	return &SendError{Status: status, Code: code}
}
