package mail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// TicketCreatedType is the Notification type (and the e-mail template key) a
// new Ticket is told by (iletişim-servisi 06, docs/ticket-created-notification.md).
const TicketCreatedType = "event.ticket-created"

// WaitlistJoinedType and WaitlistPromotedType are the Notification types
// (and e-mail template keys) of the waiting list (docs/event-capacity.md):
// "Bekleme listesindesin" and "Yer açıldı, biletin hazır". SkyNotify seeds
// them (skynotify-frontend); core sends them
// only while TICKET_STATUS_MAIL is on.
const (
	WaitlistJoinedType   = "event.waitlist-joined"
	WaitlistPromotedType = "event.waitlist-promoted"
)

// TicketCancelledType is the Notification type (and e-mail template key) a
// Ticket's cancellation is told by (docs/ticket-status-mail.md): its holder
// cancelled it, or an operator did and chose to tell. SkyNotify seeds it
// (skynotify-frontend #179); core sends it only while TICKET_STATUS_MAIL is
// on.
const TicketCancelledType = "event.ticket-cancelled"

// EventUpdatedType is the Notification type (and the e-mail template key) a
// published Event's new time or place is told by (iletişim-servisi 06,
// docs/event-updated-notification.md).
const EventUpdatedType = "event.updated"

// EventChangedType is the Notification type (and the e-mail template key) a
// published Event's other details (name, description, attendee note,
// capacity, links) are told by when its editor says so
// (docs/event-updated-notification.md#other-details). SkyNotify seeds it;
// core sends it only while EVENT_CHANGED_NOTIFICATION is on.
const EventChangedType = "event.changed"

// EventReminderType is the Notification type (and the e-mail template key)
// of the reminder the day before an Event (docs/event-reminder.md): the
// default of SKYNOTIFY_EVENT_REMINDER_TEMPLATE_KEY, and the type the
// Idempotency-Key names whatever key is set.
const EventReminderType = "event.reminder"

// The door's mails (docs/attendance-mail.md): the Notification types (and
// e-mail template keys) of "hoş geldin" on the day's first entry and of
// "katılımın alındı" on a Session Check-in and of the day's summary, the
// defaults of SKYNOTIFY_ATTENDANCE_WELCOME_TEMPLATE_KEY,
// SKYNOTIFY_ATTENDANCE_RECORDED_TEMPLATE_KEY and
// SKYNOTIFY_ATTENDANCE_SUMMARY_TEMPLATE_KEY.
const (
	AttendanceWelcomeType  = "event.attendance-welcome"
	AttendanceRecordedType = "event.attendance-recorded"
	AttendanceSummaryType  = "event.attendance-day-summary"
)

// DoorStaffAddedType is the Notification type (and the e-mail template key)
// a person added to an Event's door staff is told by
// (docs/door-staff-mail.md). SkyNotify seeds it with its template; core sends
// it only while DOOR_STAFF_MAIL is on.
const DoorStaffAddedType = "event.door-staff-added"

// CoOrganizerAddedType and CoOrganizerRemovedType are the Notification
// types (and e-mail template keys) a team's Leaders or a person added to,
// or removed from, an Event's Co-organizers are told by
// (docs/co-organizers.md#mails). SkyNotify seeds them with their templates;
// core sends them only while CO_ORGANIZER_MAIL is on.
const (
	CoOrganizerAddedType   = "core.event-co-organizer-added"
	CoOrganizerRemovedType = "core.event-co-organizer-removed"
)

const (
	kindTicketCreated = "ticket_created"
	kindEventUpdated  = "event_updated"
	kindEventChanged  = "event_changed"
	kindTicketStatus  = "ticket_status"
	kindEventReminder = "event_reminder"
	kindAttendance    = "attendance_mail"
	kindDoorStaff     = "door_staff_added"
	kindCoOrganizer   = "co_organizer"
)

// An empty kind leaves allowed_channels out. Those types never send push.
var eventNotificationKinds = map[string]string{
	TicketCreatedType:                  "updates",
	TicketCancelledType:                "updates",
	WaitlistPromotedType:               "updates",
	EventUpdatedType:                   "updates",
	EventChangedType:                   "updates",
	DefaultEventCancelledTemplateKey:   "updates",
	DefaultEventReinstatedTemplateKey:  "updates",
	DoorStaffAddedType:                 "updates",
	CoOrganizerAddedType:               "updates",
	CoOrganizerRemovedType:             "updates",
	CompetitionResultPublishedType:     "updates",
	EventReminderType:                  "reminders",
	DefaultFeedbackRequestTemplateKey:  "reminders",
	DefaultFeedbackReminderTemplateKey: "reminders",
	EventMessageType:                   "messages",
	WaitlistJoinedType:                 "",
	"event.registration-full":          "",
	AttendanceWelcomeType:              "",
	AttendanceRecordedType:             "",
	AttendanceSummaryType:              "",
}

// An override changes the template key. The original type still decides
// which preference applies.
func eventPreferenceKind(kind, typ string) string {
	switch kind {
	case kindEventReminder:
		typ = EventReminderType
	case "feedback_" + string(FeedbackRequest):
		typ = DefaultFeedbackRequestTemplateKey
	case "feedback_" + string(FeedbackReminder):
		typ = DefaultFeedbackReminderTemplateKey
	case "event_" + string(EventStatusCancelled):
		typ = DefaultEventCancelledTemplateKey
	case "event_" + string(EventStatusReinstated):
		typ = DefaultEventReinstatedTemplateKey
	case kindAttendance:
		return ""
	}
	return eventNotificationKinds[typ]
}

// Notification is one POST /v1/notifications (SkyNotify docs/notifications.md):
// what happened and to whom; SkyNotify picks the channels and the text.
type Notification struct {
	Type       string                  `json:"type"`
	Recipients []NotificationRecipient `json:"recipients"`
	// Variables are the same for every recipient; a feedback mail's Items is
	// a list, the rest are text.
	Variables map[string]any      `json:"variables,omitempty"`
	Source    *NotificationSource `json:"source,omitempty"`
	// ExpiresAt is when what the notification is about ends: its inbox
	// items go then. Nil, or not in the future, leaves it out.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// Attachments go with the e-mail of a Notification to one person
	// (SkyNotify README "Posta eki"); none leaves the field out, so a body
	// without one is what it was before.
	Attachments []Attachment `json:"attachments,omitempty"`
}

// Attachment is one Mail attachment (ADR 0082; SkyNotify README "Posta
// eki"): a PDF or PNG with a service's mail to one person, at most
// MaxAttachmentBytes decoded in all. SkyNotify refuses anything else with
// 400 attachment.*.
type Attachment struct {
	// Filename is what the recipient sees: never the person's name.
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	// ContentBase64 is the file, standard base64 with padding.
	ContentBase64 string `json:"content_base64"`
}

// MaxAttachmentBytes is SkyNotify's bound on a mail's attachments, decoded
// and together: 2 MB (skynotify-backend #155; 512 KB before it, which most
// certificate PDFs with a background image ran over).
const MaxAttachmentBytes = 2 << 20

// PDFAttachment is data as a PDF attachment named filename.
func PDFAttachment(filename string, data []byte) Attachment {
	return Attachment{Filename: filename, ContentType: "application/pdf", ContentBase64: base64.StdEncoding.EncodeToString(data)}
}

// NotificationRecipient is one person, by Keycloak subject, or by address
// alone somebody without an account (ClubMembershipRenewal). AllowedChannels
// is what their preferences allow. A nil pointer leaves it out, a pointer
// to an empty list sends []. Even a required type needs explicit permission
// for push. Its e-mail still goes whatever the list says.
type NotificationRecipient struct {
	Sub uuid.UUID `json:"sub,omitzero"`
	// Email and Name, when given, are the address and name core read for the
	// person (SkyNotify then does not look them up in Keycloak).
	Email           string    `json:"email,omitempty"`
	Name            string    `json:"name,omitempty"`
	AllowedChannels *[]string `json:"allowed_channels,omitempty"`
	// Of an announcement to an account: core's link that turns it off, the
	// account's verified addresses (SkyNotify sends nothing when one of them
	// turned the announcements off before the account was there) and when the
	// person last turned them on themselves.
	UnsubscribeURL   string    `json:"unsubscribe_url,omitempty"`
	AccountAddresses []string  `json:"account_addresses,omitempty"`
	TurnedOnAt       time.Time `json:"turned_on_at,omitzero"`
}

// ErrMaybeDelivered is a send that went out and got no answer: SkyNotify may
// have taken it. Only a mail sent without an Idempotency-Key answers it (the
// erased account's last mail, the team page notice): a second try could mail
// the person twice. A keyed one is tried again under its key instead.
var ErrMaybeDelivered = errors.New("mail: SkyNotify may have taken the mail; no answer came")

// NotificationSource is where the notification came from.
type NotificationSource struct {
	Kind string `json:"kind"`
	Ref  string `json:"ref"`
}

// NotificationKeyReused reports that SkyNotify already took a different
// body under this notification's key, e.g. before a preference changed.
func (e *SendError) NotificationKeyReused() bool {
	return e.Status == http.StatusUnprocessableEntity && e.Code == "notification.idempotency_key_reused"
}

// notify posts n under idempotencyKey (the same on every try of the same
// notification). It reports what SkyNotify answered, as Membership does: the
// notification waits in core's queue until SkyNotify has taken it. A refusal is
// warned about in the log with kind and no recipient.
func (s *SkyNotify) notify(ctx context.Context, kind, idempotencyKey string, n Notification) error {
	if s.noBaseURL() {
		return ErrTemplateUnconfigured
	}
	preference := eventPreferenceKind(kind, n.Type)
	ofEvent := preference != ""
	if !ofEvent && s.PhonePreferences {
		preference = phonePreference(kind, n)
	}
	if preference != "" {
		if s.EventChannels == nil {
			return &SendError{}
		}
		people := make([]uuid.UUID, len(n.Recipients))
		for i, r := range n.Recipients {
			people[i] = r.Sub
		}
		allowed, err := s.EventChannels(ctx, preference, people)
		if err != nil {
			return &SendError{}
		}
		n.Recipients = slices.Clone(n.Recipients)
		for i, sub := range people {
			channels := allowed[sub]
			if channels == nil {
				return &SendError{}
			}
			if set := n.Recipients[i].AllowedChannels; set != nil && !ofEvent {
				channels = withPush(*set, channels)
			}
			n.Recipients[i].AllowedChannels = &channels
		}
	}
	if n.ExpiresAt != nil && !n.ExpiresAt.After(time.Now()) {
		n.ExpiresAt = nil
	}
	token, err := s.Tokens.Token(ctx)
	if err != nil || token == "" {
		return &SendError{}
	}
	body, err := json.Marshal(n)
	if err != nil {
		return &SendError{}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(s.BaseURL, "/")+"/v1/notifications", bytes.NewReader(body))
	if err != nil {
		return &SendError{}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", idempotencyKey)
	client := s.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return &SendError{}
	}
	defer resp.Body.Close()
	if succeeded(resp.StatusCode) {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	answer := diagnosticBody(resp.Body)
	refused := &SendError{Status: resp.StatusCode, Code: answerCode(answer)}
	if preference != "" && refused.NotificationKeyReused() {
		return nil
	}
	warn(s.Logger, eventCallFailed, kind, resp.StatusCode, sendReason(resp.StatusCode), diagnosticCode(answer))
	return refused
}

// answerCode is the code of SkyNotify's error body ({"code": …}, its
// AppError), else what diagnosticCode reads; empty when nothing code-shaped
// is there.
func answerCode(body []byte) string {
	if len(body) == 0 || len(body) > maxDiagnosticBody {
		return ""
	}
	var fields struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(body, &fields) == nil && codeShaped(fields.Code) {
		return fields.Code
	}
	return diagnosticCode(body)
}

// TicketCreated tells a new Ticket's holder: a registered holder by a
// Notification to their subject (inbox and e-mail, as SkyNotify's type says),
// a guest, who has no subject SkyNotify could take, by the type's e-mail
// template alone (/v1/mail_tasks/single); both idempotent under
// idempotencyKey.
// attachments (the Ticket's PDF, docs/ticket-created-notification.md) go
// with the e-mail either way; none sends the body of before.
// The variables are not all text: TicketNoteParts is a list
// (docs/ticket-note.md).
func (s *SkyNotify) TicketCreated(ctx context.Context, idempotencyKey string, holder TicketHolder, vars map[string]any, source NotificationSource, expiresAt *time.Time, attachments []Attachment) error {
	return s.tellHolderVariables(ctx, kindTicketCreated, TicketCreatedType, idempotencyKey, holder, vars, source, expiresAt, attachments)
}

// TicketStatus tells a Ticket's holder of its place on the waiting list
// (typ WaitlistJoinedType or WaitlistPromotedType) or of its cancellation
// (TicketCancelledType), the way TicketCreated tells of a new Ticket.
func (s *SkyNotify) TicketStatus(ctx context.Context, typ, idempotencyKey string, holder TicketHolder, vars map[string]any, source NotificationSource, expiresAt *time.Time, attachments []Attachment) error {
	return s.tellHolderVariables(ctx, kindTicketStatus, typ, idempotencyKey, holder, vars, source, expiresAt, attachments)
}

// EventUpdated tells a Ticket holder that the Event's time or place changed,
// the way TicketCreated tells of a new Ticket: a registered holder by a
// Notification to their subject, a guest by the type's e-mail template.
func (s *SkyNotify) EventUpdated(ctx context.Context, idempotencyKey string, holder TicketHolder, vars map[string]string, source NotificationSource, expiresAt *time.Time) error {
	return s.tellHolder(ctx, kindEventUpdated, EventUpdatedType, idempotencyKey, holder, vars, source, expiresAt, nil)
}

// EventChanged tells a Ticket holder that the Event's other details
// changed, the way EventUpdated tells of a new time or place.
func (s *SkyNotify) EventChanged(ctx context.Context, idempotencyKey string, holder TicketHolder, vars map[string]string, source NotificationSource, expiresAt *time.Time) error {
	return s.tellHolder(ctx, kindEventChanged, EventChangedType, idempotencyKey, holder, vars, source, expiresAt, nil)
}

// EventReminder tells a Ticket holder that the Event is tomorrow, under the
// template key typ (SKYNOTIFY_EVENT_REMINDER_TEMPLATE_KEY), the way
// EventUpdated tells of a new time or place.
func (s *SkyNotify) EventReminder(ctx context.Context, typ, idempotencyKey string, holder TicketHolder, vars map[string]any, source NotificationSource, expiresAt *time.Time) error {
	return s.tellHolderVariables(ctx, kindEventReminder, typ, idempotencyKey, holder, vars, source, expiresAt, nil)
}

// DoorStaffAdded tells a person added to an Event's door staff, by a
// Notification to their subject (inbox and e-mail, as SkyNotify's type says),
// idempotent under idempotencyKey. Door staff are members: there is no
// guest form.
func (s *SkyNotify) DoorStaffAdded(ctx context.Context, idempotencyKey string, sub uuid.UUID, vars map[string]string, source NotificationSource, expiresAt *time.Time) error {
	variables := make(map[string]any, len(vars))
	for name, value := range vars {
		variables[name] = value
	}
	return s.notify(ctx, kindDoorStaff, idempotencyKey, Notification{
		Type:       DoorStaffAddedType,
		Recipients: []NotificationRecipient{{Sub: sub}},
		Variables:  variables,
		Source:     &source,
		ExpiresAt:  expiresAt,
	})
}

// CoOrganizer tells the people of a Co-organizer change (typ
// CoOrganizerAddedType or CoOrganizerRemovedType): a person, or a team's
// Leaders, by one Notification to their subjects (inbox and e-mail, as
// SkyNotify's type says), idempotent under idempotencyKey.
func (s *SkyNotify) CoOrganizer(ctx context.Context, typ, idempotencyKey string, subs []uuid.UUID, vars map[string]string, source NotificationSource) error {
	variables := make(map[string]any, len(vars))
	for name, value := range vars {
		variables[name] = value
	}
	recipients := make([]NotificationRecipient, 0, len(subs))
	for _, sub := range subs {
		recipients = append(recipients, NotificationRecipient{Sub: sub})
	}
	return s.notify(ctx, kindCoOrganizer, idempotencyKey, Notification{
		Type:       typ,
		Recipients: recipients,
		Variables:  variables,
		Source:     &source,
	})
}

// tellHolder posts typ to a Ticket holder: a Notification to a registered
// holder's subject, the type's template by address to a guest, both under
// idempotencyKey, so a send that got no answer may be tried again.
func (s *SkyNotify) tellHolder(ctx context.Context, kind, typ, idempotencyKey string, holder TicketHolder, vars map[string]string, source NotificationSource, expiresAt *time.Time, attachments []Attachment) error {
	variables := make(map[string]any, len(vars))
	for name, value := range vars {
		variables[name] = value
	}
	return s.tellHolderVariables(ctx, kind, typ, idempotencyKey, holder, variables, source, expiresAt, attachments)
}

// AttendanceMail tells a Ticket holder of their scan at the door under the
// template key typ (AttendanceWelcomeType's, AttendanceRecordedType's
// or AttendanceSummaryType's key; docs/attendance-mail.md), the way EventReminder tells of tomorrow.
// Its variables are not all text: the programme and the Sessions are lists,
// the counts numbers.
func (s *SkyNotify) AttendanceMail(ctx context.Context, typ, idempotencyKey string, holder TicketHolder, vars map[string]any, source NotificationSource, expiresAt *time.Time) error {
	return s.tellHolderVariables(ctx, kindAttendance, typ, idempotencyKey, holder, vars, source, expiresAt, nil)
}

// tellHolderVariables is tellHolder with variables of any JSON shape.
func (s *SkyNotify) tellHolderVariables(ctx context.Context, kind, typ, idempotencyKey string, holder TicketHolder, variables map[string]any, source NotificationSource, expiresAt *time.Time, attachments []Attachment) error {
	if variables == nil {
		variables = map[string]any{}
	}
	if holder.Sub != uuid.Nil {
		return s.notify(ctx, kind, idempotencyKey, Notification{
			Type:        typ,
			Recipients:  []NotificationRecipient{{Sub: holder.Sub}},
			Variables:   variables,
			Source:      &source,
			ExpiresAt:   expiresAt,
			Attachments: attachments,
		})
	}
	if s.noBaseURL() {
		return ErrTemplateUnconfigured
	}
	task := map[string]any{
		"template_key":        typ,
		"recipient_email":     holder.Email,
		"recipient_full_name": holder.FullName,
		"body_variables":      variables,
	}
	if len(attachments) > 0 {
		task["attachments"] = attachments
	}
	return s.postByAddress(ctx, kind, idempotencyKey, task)
}

// postByAddress posts task to /v1/mail_tasks/single under idempotencyKey,
// for a person SkyNotify is given by address (a guest). SkyNotify keeps the
// key for 72 hours, so a try that got no answer (a SendError without a
// status) is safe to repeat: a mail it took is answered again and not sent
// twice. The key under another body, 422 mail_task.idempotency_key_reused,
// says the first try went (the Event changed since): nil, sent.
func (s *SkyNotify) postByAddress(ctx context.Context, kind, idempotencyKey string, task map[string]any) error {
	token, err := s.Tokens.Token(ctx)
	if err != nil || token == "" {
		return &SendError{}
	}
	status, _, code := s.postTask(ctx, kind, token, idempotencyKey, task)
	if succeeded(status) {
		return nil
	}
	refused := &SendError{Status: status, Code: code}
	if idempotencyKey != "" && status == http.StatusUnprocessableEntity && refused.KeyReused() {
		return nil
	}
	return refused
}

// TicketHolder is whom a Ticket mail goes to: a registered holder's subject,
// or a guest's address and name.
type TicketHolder struct {
	Sub      uuid.UUID
	Email    string
	FullName string
}
