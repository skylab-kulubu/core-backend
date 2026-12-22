package mail

import (
	"context"
	"strings"
)

// DefaultTeamInvitationTemplateKey is the SkyNotify template of the team
// invitation (docs/team-invitations.md): the mail to an address invited to a
// Team.
const DefaultTeamInvitationTemplateKey = "club.team-invitation"

const kindTeamInvitation = "team_invitation"

// TeamInvitationConfigured reports whether the team invitation has a
// template key; an empty key turns it off.
func (s *SkyNotify) TeamInvitationConfigured() bool {
	return s != nil && !s.noBaseURL() && strings.TrimSpace(s.TeamInvitationTemplateKey) != ""
}

// TeamInvitation is what club.team-invitation names. The invited person has
// no name in it: core knows only the address someone typed.
type TeamInvitation struct {
	// InviterName may be empty; the template then leaves the line out.
	InviterName string
	TeamName    string
	// ExpiresAt is the last day, "02.01.2006".
	ExpiresAt string
	// InvitationsURL is where the invitation is accepted, DeclineURL the
	// link that declines this one, NoticeURL the privacy notice.
	InvitationsURL, DeclineURL, NoticeURL string
	// YTULogin: the address is a YTÜ one, so the mail says to use the YTÜ
	// login.
	YTULogin bool
}

// TeamInvitation posts the invitation to recipient by template key and
// reports what SkyNotify answered, as ManagementTerm does: it waits in
// core's queue until SkyNotify has taken it (internal/teaminvite), and every
// try carries the same idempotencyKey, so SkyNotify takes it once. A refusal
// is warned about in the log with the kind team_invitation and no recipient.
func (s *SkyNotify) TeamInvitation(ctx context.Context, idempotencyKey, recipient string, in TeamInvitation) error {
	if !s.TeamInvitationConfigured() {
		return ErrTemplateUnconfigured
	}
	token, err := s.Tokens.Token(ctx)
	if err != nil || token == "" {
		return &SendError{}
	}
	// The template reads YtuLogin as text: a JSON boolean would not render.
	ytu := "no"
	if in.YTULogin {
		ytu = "yes"
	}
	status, _, code := s.postTask(ctx, kindTeamInvitation, token, idempotencyKey, map[string]any{
		"template_key":        strings.TrimSpace(s.TeamInvitationTemplateKey),
		"recipient_email":     recipient,
		"recipient_full_name": "",
		"body_variables": map[string]any{
			"InviterName": in.InviterName, "TeamName": in.TeamName, "ExpiresAt": in.ExpiresAt,
			"InvitationsUrl": in.InvitationsURL, "DeclineUrl": in.DeclineURL, "NoticeUrl": in.NoticeURL,
			"YtuLogin": ytu,
		},
	})
	if succeeded(status) {
		return nil
	}
	return &SendError{Status: status, Code: code}
}
