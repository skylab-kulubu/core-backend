package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"

	"github.com/google/uuid"
)

// Template keys SkyNotify seeds for core. Both are system templates there: they
// cannot be archived and their key cannot be renamed, so a mail addressed by key
// survives a template being replaced, which a mail addressed by id does not.
const (
	DefaultWelcomeTemplateKey     = "core.welcome"
	DefaultCertificateTemplateKey = "core.certificate"
)

// Values carried by the diagnostic lines. They are fixed and low cardinality:
// nothing derived from a user, a template or a response body reaches the log.
const (
	eventCallFailed   = "skynotify_call_failed"
	eventUnconfigured = "skynotify_template_unconfigured"

	kindWelcome     = "welcome"
	kindCertificate = "certificate"
	// kindAwardCertificate is an Award certificate's.
	kindAwardCertificate = "award_certificate"
	kindToken            = "token"

	reasonTemplateMissing = "template_missing"
	reasonUpstreamError   = "upstream_error"
	reasonKeyFallback     = "template_key_missing_fallback_to_id"
	reasonUnconfigured    = "template_unconfigured"
)

const (
	// maxDiagnosticBody caps what is read from a refused response: enough for an
	// error envelope, small enough that a runaway body cannot be pulled into
	// memory on a path nobody is waiting on.
	maxDiagnosticBody = 2 << 10
	// maxDiagnosticCode caps the code taken out of that envelope. Anything
	// longer is prose rather than a code, and prose can carry a recipient.
	maxDiagnosticCode = 64
)

// ErrAPIOriginUnset is an empty SKYNOTIFY_URL. There is no default: the old
// one, production's public SkyNotify, took a sandbox core's mail to a SkyNotify
// that refuses its token, and the mail was lost with no other trace
// (ADR-0016: every service names the services it calls). Core does not stop
// for it: mail is off, and every attempt says so (URLMissingLine).
var ErrAPIOriginUnset = errors.New("SKYNOTIFY_URL is not set")

// URLMissingLine is the log line for an unset SKYNOTIFY_URL, at startup and at
// every mail attempt. The release wizard looks for it and for the gauge.
const URLMissingLine = "ERROR skynotify_url_missing"

// APIOrigin is SKYNOTIFY_URL without its trailing slash, or ErrAPIOriginUnset
// when it is empty.
func APIOrigin(raw string) (string, error) {
	u := strings.TrimSpace(raw)
	if u == "" {
		return "", ErrAPIOriginUnset
	}
	return strings.TrimRight(u, "/"), nil
}

var urlMissing atomic.Bool

// MarkURLMissing records that this core was started without SKYNOTIFY_URL:
// skylab_skynotify_url_missing reads 1 from then on. It is true only the first
// time, so startup says it once however many clients are built.
func MarkURLMissing() bool { return urlMissing.CompareAndSwap(false, true) }

// URLMissingPrometheus is the skylab_skynotify_url_missing gauge, written
// only while it is 1: core runs with mail off because SKYNOTIFY_URL is unset.
// A core with an address writes nothing, so no line means 0.
func URLMissingPrometheus() string {
	if !urlMissing.Load() {
		return ""
	}
	return "# TYPE skylab_skynotify_url_missing gauge\nskylab_skynotify_url_missing 1\n"
}

// noBaseURL reports whether s cannot send for want of an address. A client
// built without SKYNOTIFY_URL (URLMissing) says so on every attempt.
func (s *SkyNotify) noBaseURL() bool {
	if s == nil {
		return true
	}
	if strings.TrimSpace(s.BaseURL) != "" {
		return false
	}
	if s.URLMissing {
		logger := s.Logger
		if logger == nil {
			logger = log.Default()
		}
		logger.Print(URLMissingLine)
	}
	return true
}

type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

type StaticToken string

func (s StaticToken) Token(context.Context) (string, error) {
	return string(s), nil
}

type SkyNotify struct {
	BaseURL string
	// URLMissing marks a client built without SKYNOTIFY_URL: mail is off and
	// every attempt logs URLMissingLine.
	URLMissing             bool
	TemplateID             uuid.UUID
	TemplateKey            string
	CertificateTemplateID  uuid.UUID
	CertificateTemplateKey string
	// AwardCertificateTemplateKey addresses an Award certificate's mail
	// (certificate.go, docs/award-certificates.md); empty turns it off.
	AwardCertificateTemplateKey string
	// TeamMembershipTemplateKey, RoleMembershipTemplateKey and
	// GroupMembershipTemplateKey address the membership mails
	// (team_membership.go): a team's, a Privileged Group's and any other
	// Group's. They have no id fallback: an empty key turns its kind off.
	TeamMembershipTemplateKey  string
	RoleMembershipTemplateKey  string
	GroupMembershipTemplateKey string
	// PrivilegeNoticeTemplateKey addresses the privilege notice
	// (privilege_notice.go); empty turns it off.
	PrivilegeNoticeTemplateKey string
	// EventCancelledTemplateKey and EventReinstatedTemplateKey address the
	// Event status mails (docs/event-cancel.md); empty turns
	// that mail off.
	EventCancelledTemplateKey  string
	EventReinstatedTemplateKey string
	// EventStatusNotification sends a member's Event status mail as a
	// Notification of the template's type (EVENT_STATUS_NOTIFICATION):
	// SkyNotify sends it by e-mail and to the inbox. Off, it goes by
	// address alone.
	EventStatusNotification bool
	// EventChannels reads the channels each recipient allows for this
	// kind of Event notification, once per attempt; while PhonePreferences is
	// on, for the account notifications' kinds too.
	EventChannels func(context.Context, string, []uuid.UUID) (map[uuid.UUID][]string, error)
	// PhonePreferences lets the types of phonePreferences carry push for the
	// people whose preference allows it (COMMUNICATION_PREFERENCE_PHONE). Off,
	// every request is as it was without them.
	PhonePreferences bool
	// FeedbackRequestTemplateKey and FeedbackReminderTemplateKey address
	// the feedback mails (docs/event-feedback.md); empty turns that mail
	// off.
	FeedbackRequestTemplateKey  string
	FeedbackReminderTemplateKey string
	// ManagementTermTemplateKey addresses the management term mails
	// (management_term.go, docs/management-membership-terms.md); empty
	// turns them off.
	ManagementTermTemplateKey string
	// TeamInvitationTemplateKey addresses the team invitation
	// (team_invitation.go, docs/team-invitations.md); empty turns it off.
	TeamInvitationTemplateKey string
	// AccessRequestTemplateKey addresses the access request mails
	// (access_request.go, docs/access-requests.md); empty turns them off.
	AccessRequestTemplateKey string
	// FeedbackNotification sends a member's feedback mail as a Notification
	// of the template's type (FEEDBACK_NOTIFICATION): SkyNotify
	// sends it by e-mail and to the inbox. Off, it goes by address alone.
	FeedbackNotification bool
	// TeamPageNoticeTemplateKey addresses the team page notice
	// (team_page_notice.go); empty turns it off.
	TeamPageNoticeTemplateKey string
	// CertificateAutoFinalizedTemplateKey addresses the mail that tells an
	// Event's publisher its attendance closed by itself
	// (certificate_auto_finalized.go); empty turns it off.
	CertificateAutoFinalizedTemplateKey string
	Tokens                              TokenSource
	HTTP                                *http.Client
	Logger                              *log.Logger
}

// template says which SkyNotify template a send is aimed at. Only one of the two
// fields ever travels in a request body: SkyNotify stops looking at the key as
// soon as an id is present, so sending both would silently pin the mail to the
// id and hide whichever addressing the deployment believed it was using.
type template struct {
	key string
	id  uuid.UUID
}

func (t template) configured() bool {
	return t.key != "" || t.id != uuid.Nil
}

// task renders one mail task body. The caller passes a template holding a single
// addressing, which is what keeps the two out of the same request.
func (t template) task(recipient, fullName string, vars map[string]string) map[string]any {
	body := map[string]any{
		"recipient_email":     recipient,
		"recipient_full_name": fullName,
		"body_variables":      vars,
	}
	if t.key != "" {
		body["template_key"] = t.key
		return body
	}
	body["template_id"] = t.id
	return body
}

func (s *SkyNotify) welcomeTemplate() template {
	if s == nil {
		return template{}
	}
	return template{key: strings.TrimSpace(s.TemplateKey), id: s.TemplateID}
}

func (s *SkyNotify) certificateTemplate() template {
	if s == nil {
		return template{}
	}
	return template{key: strings.TrimSpace(s.CertificateTemplateKey), id: s.CertificateTemplateID}
}

// Configured reports whether at least one mail kind can be addressed. A SkyNotify
// that cannot address anything is not wired in as the mailer.
func (s *SkyNotify) Configured() bool {
	return s.welcomeTemplate().configured() || s.certificateTemplate().configured()
}

// WarnUnconfiguredTemplates writes one line per mail kind that has neither a
// template key nor a template id. Startup is the only place that can say this
// once: the send path returns silently, as it always has, and would otherwise
// repeat the same line for every user who signs up.
func (s *SkyNotify) WarnUnconfiguredTemplates() {
	if s == nil {
		return
	}
	for _, unconfigured := range []struct {
		kind string
		tpl  template
	}{
		{kind: kindWelcome, tpl: s.welcomeTemplate()},
		{kind: kindCertificate, tpl: s.certificateTemplate()},
	} {
		if !unconfigured.tpl.configured() {
			warn(s.Logger, eventUnconfigured, unconfigured.kind, 0, reasonUnconfigured, "")
		}
	}
}

// send posts one mail task and tells its caller nothing: a mail SkyNotify refuses
// must not fail the request that triggered it. The refusal goes to the log
// instead of being dropped, which is the whole point of this path.
func (s *SkyNotify) send(ctx context.Context, kind string, tpl template, recipient, fullName string, vars map[string]string) {
	if s.noBaseURL() || !tpl.configured() {
		return
	}
	token, err := s.Tokens.Token(ctx)
	if err != nil || token == "" {
		return
	}
	if tpl.key != "" {
		status := s.post(ctx, kind, token, template{key: tpl.key}.task(recipient, fullName, vars))
		// A key SkyNotify does not know is the one refusal the id can still
		// answer, because the key may not be seeded yet. Every other status has
		// already been warned about and is not worth a second request.
		if status != http.StatusNotFound || tpl.id == uuid.Nil {
			return
		}
		warn(s.Logger, eventCallFailed, kind, status, reasonKeyFallback, "")
	}
	if tpl.id == uuid.Nil {
		return
	}
	s.post(ctx, kind, token, template{id: tpl.id}.task(recipient, fullName, vars))
}

// post sends one mail task and returns the status SkyNotify answered with, or 0
// when no answer came. A refusal is warned about here so that every send
// shares one rule.
func (s *SkyNotify) post(ctx context.Context, kind, token string, task map[string]any) int {
	status, _ := s.postReached(ctx, kind, token, task)
	return status
}

// postReached is post that also says whether the request may have reached
// SkyNotify: false only when it surely did not (it could not be built, or the
// connection was never made), so the caller knows no mail task was written.
// A request that went out and got no answer may have been taken.
func (s *SkyNotify) postReached(ctx context.Context, kind, token string, task map[string]any) (int, bool) {
	status, reached, _ := s.postTask(ctx, kind, token, "", task)
	return status, reached
}

// postTask is postReached under an Idempotency-Key (none when empty), that
// also returns the code of SkyNotify's error body.
func (s *SkyNotify) postTask(ctx context.Context, kind, token, idempotencyKey string, task map[string]any) (int, bool, string) {
	body, err := json.Marshal(task)
	if err != nil {
		return 0, false, ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(s.BaseURL, "/")+"/v1/mail_tasks/single", bytes.NewReader(body))
	if err != nil {
		return 0, false, ""
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	client := s.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, !neverConnected(err), ""
	}
	defer resp.Body.Close()
	if succeeded(resp.StatusCode) {
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode, true, ""
	}
	answer := diagnosticBody(resp.Body)
	warn(s.Logger, eventCallFailed, kind, resp.StatusCode, sendReason(resp.StatusCode), diagnosticCode(answer))
	return resp.StatusCode, true, answerCode(answer)
}

// neverConnected reports a request that failed before a connection to SkyNotify
// existed (the name did not resolve, the connection was refused), so nothing
// of it reached SkyNotify.
func neverConnected(err error) bool {
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return true
	}
	var dns *net.DNSError
	return errors.As(err, &dns)
}

// succeeded holds the only definition of a delivered call: SkyNotify answers 201
// to a single send, 200 or 204 to the list calls, and anything outside 2xx means
// no mail task row was written.
func succeeded(status int) bool {
	return status >= 200 && status <= 299
}

// sendReason classifies a refused send no further than the status allows. A 404
// is the archived or unknown template the owner has to fix; everything else is
// only known to have come back wrong, and the raw status travels with it.
func sendReason(status int) string {
	if status == http.StatusNotFound {
		return reasonTemplateMissing
	}
	return reasonUpstreamError
}

// warn writes the one line every SkyNotify diagnostic shares. It carries fixed
// values plus the remote status: never the recipient, the template, the token or
// the response body, so the log stays safe to keep and to forward.
func warn(logger *log.Logger, event, kind string, status int, reason, code string) {
	if logger == nil {
		logger = log.Default()
	}
	payload, err := json.Marshal(struct {
		Event  string `json:"event"`
		Level  string `json:"level"`
		Kind   string `json:"kind"`
		Status int    `json:"status,omitempty"`
		Reason string `json:"reason"`
		Code   string `json:"code,omitempty"`
	}{
		Event:  event,
		Level:  "warn",
		Kind:   kind,
		Status: status,
		Reason: reason,
		Code:   code,
	})
	if err == nil {
		logger.Print(string(payload))
	}
}

// diagnosticBody reads the front of a refused response and leaves the rest to
// Close. Nobody is waiting on this path, so a large body is not worth draining.
func diagnosticBody(body io.Reader) []byte {
	raw, err := io.ReadAll(io.LimitReader(body, maxDiagnosticBody))
	if err != nil {
		return nil
	}
	return raw
}

// diagnosticCode pulls a short code out of a small JSON error envelope. A body
// that is oversized, truncated, not JSON or not code-shaped yields nothing,
// which is the safe answer: the line still carries the status.
func diagnosticCode(body []byte) string {
	if len(body) == 0 || len(body) > maxDiagnosticBody {
		return ""
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		return ""
	}
	for _, name := range []string{"error", "message"} {
		var value string
		if json.Unmarshal(fields[name], &value) == nil && codeShaped(value) {
			return value
		}
	}
	return ""
}

// codeShaped reports whether value is a bare code. Prose, mail addresses and
// identifiers are rejected, so a remote body cannot smuggle a recipient or a
// template id into the log through the field core is willing to print.
func codeShaped(value string) bool {
	if value == "" || len(value) > maxDiagnosticCode {
		return false
	}
	if _, err := uuid.Parse(value); err == nil {
		return false
	}
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '_', r == '-', r == '.':
		default:
			return false
		}
	}
	return true
}

type ClientCredentials struct {
	TokenURL     string
	ClientID     string
	ClientSecret string
	HTTP         *http.Client
	Logger       *log.Logger
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
}

func (c ClientCredentials) Token(ctx context.Context) (string, error) {
	form := url.Values{}
	form.Set("grant_type", "client_credentials")
	form.Set("client_id", c.ClientID)
	form.Set("client_secret", c.ClientSecret)
	form.Set("scope", "openid")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	// The senders drop this error to stay fire-and-forget, so a refused token is
	// the second way a mail can disappear without a trace. It is warned about
	// here, where the status still exists.
	if !succeeded(resp.StatusCode) {
		warn(c.Logger, eventCallFailed, kindToken, resp.StatusCode, reasonUpstreamError, diagnosticCode(diagnosticBody(resp.Body)))
		return "", fmt.Errorf("token status %d", resp.StatusCode)
	}
	var out tokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	return out.AccessToken, nil
}
