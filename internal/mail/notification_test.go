package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type captured struct {
	path, key, auth string
	body            map[string]any
}

func notificationServer(t *testing.T, status int, answer string) (*httptest.Server, *[]captured) {
	t.Helper()
	var got []captured
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("body: %v", err)
		}
		got = append(got, captured{r.URL.Path, r.Header.Get("Idempotency-Key"), r.Header.Get("Authorization"), body})
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func TestTicketCreatedForAMemberPostsANotification(t *testing.T) {
	srv, got := notificationServer(t, http.StatusCreated, `{}`)
	sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), EventChannels: allEventChannels}
	sub := uuid.New()
	end := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	err := sky.TicketCreated(context.Background(), "core:event.ticket-created:x:v1", TicketHolder{Sub: sub, Email: "unused@example.com"},
		map[string]any{"EventName": "Gece"}, NotificationSource{Kind: "ticket", Ref: "x"}, &end, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 {
		t.Fatalf("requests %d", len(*got))
	}
	c := (*got)[0]
	if c.path != "/v1/notifications" || c.key != "core:event.ticket-created:x:v1" || c.auth != "Bearer tok" {
		t.Fatalf("request %+v", c)
	}
	if c.body["type"] != TicketCreatedType {
		t.Fatalf("type %v", c.body["type"])
	}
	recipients, _ := c.body["recipients"].([]any)
	if len(recipients) != 1 {
		t.Fatalf("recipients %v", c.body["recipients"])
	}
	r := recipients[0].(map[string]any)
	// SkyNotify reads the primary e-mail from Keycloak.
	if r["sub"] != sub.String() || len(r) != 2 || !reflect.DeepEqual(r["allowed_channels"], []any{"email", "push"}) {
		t.Fatalf("recipient %v, want the subject and its channels", r)
	}
	if c.body["expires_at"] != end.Format(time.RFC3339) {
		t.Fatalf("expires_at %v, want %s", c.body["expires_at"], end.Format(time.RFC3339))
	}
	if src, _ := c.body["source"].(map[string]any); src["kind"] != "ticket" || src["ref"] != "x" {
		t.Fatalf("source %v", c.body["source"])
	}
}

func TestTicketCreatedForAGuestPostsTheTemplateByAddress(t *testing.T) {
	srv, got := notificationServer(t, http.StatusCreated, `{}`)
	sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok")}
	if err := sky.TicketCreated(context.Background(), "k", TicketHolder{Email: "can@example.com", FullName: "Can Er"},
		map[string]any{"EventName": "Gece"}, NotificationSource{Kind: "ticket", Ref: "x"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	c := (*got)[0]
	if c.path != "/v1/mail_tasks/single" || c.body["template_key"] != TicketCreatedType ||
		c.body["recipient_email"] != "can@example.com" || c.body["recipient_full_name"] != "Can Er" {
		t.Fatalf("request %+v", c)
	}
}

func TestNotifyReportsRefusalsAndLogsNoPerson(t *testing.T) {
	srv, _ := notificationServer(t, http.StatusUnprocessableEntity, `{"error":"notification.invalid"}`)
	var logs bytes.Buffer
	sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), Logger: log.New(&logs, "", 0), EventChannels: allEventChannels}
	past := time.Now().Add(-time.Hour)
	err := sky.notify(context.Background(), "ticket_created", "k", Notification{Type: TicketCreatedType, Recipients: []NotificationRecipient{{Sub: uuid.New()}}, ExpiresAt: &past})
	var refused *SendError
	if !errors.As(err, &refused) || refused.Status != http.StatusUnprocessableEntity || !refused.Permanent() {
		t.Fatalf("err %v, want a permanent 422", err)
	}
	line := logs.String()
	if !strings.Contains(line, `"kind":"ticket_created"`) || !strings.Contains(line, `"code":"notification.invalid"`) {
		t.Fatalf("log %q", line)
	}
}

func TestNotifyLeavesAPastExpiryOut(t *testing.T) {
	srv, got := notificationServer(t, http.StatusCreated, `{}`)
	sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), EventChannels: allEventChannels}
	past := time.Now().Add(-time.Hour)
	if err := sky.notify(context.Background(), "ticket_created", "k", Notification{Type: TicketCreatedType, Recipients: []NotificationRecipient{{Sub: uuid.New()}}, ExpiresAt: &past}); err != nil {
		t.Fatal(err)
	}
	if _, ok := (*got)[0].body["expires_at"]; ok {
		t.Fatal("a past expiry must not be sent: SkyNotify refuses it")
	}
}

func TestNotifyWithoutSkyNotifyIsUnconfigured(t *testing.T) {
	var sky *SkyNotify
	if err := sky.notify(context.Background(), "k", "k", Notification{}); !errors.Is(err, ErrTemplateUnconfigured) {
		t.Fatalf("err %v", err)
	}
}

// guestSends are the mails a guest gets by address: each must go under the
// caller's Idempotency-Key.
func guestSends(sky *SkyNotify, key string) map[string]error {
	ctx := context.Background()
	guest := TicketHolder{Email: "can@example.com", FullName: "Can Er"}
	source := NotificationSource{Kind: "event", Ref: "e"}
	sky.EventCancelledTemplateKey, sky.FeedbackRequestTemplateKey = DefaultEventCancelledTemplateKey, DefaultFeedbackRequestTemplateKey
	return map[string]error{
		"ticket":       sky.TicketCreated(ctx, key, guest, nil, source, nil, nil),
		"status":       sky.TicketStatus(ctx, TicketCancelledType, key, guest, nil, source, nil, nil),
		"updated":      sky.EventUpdated(ctx, key, guest, nil, source, nil),
		"changed":      sky.EventChanged(ctx, key, guest, nil, source, nil),
		"reminder":     sky.EventReminder(ctx, EventReminderType, key, guest, nil, source, nil),
		"attendance":   sky.AttendanceMail(ctx, AttendanceWelcomeType, key, guest, nil, source, nil),
		"cancellation": sky.EventStatus(ctx, EventStatusCancelled, key, EventStatusRecipient{Email: guest.Email}, uuid.New(), nil, nil),
		"feedback":     sky.Feedback(ctx, FeedbackRequest, key, FeedbackRecipient{Email: guest.Email}, uuid.New(), "Gece", nil, nil),
	}
}

func TestGuestMailsGoUnderTheIdempotencyKey(t *testing.T) {
	srv, got := notificationServer(t, http.StatusCreated, `{}`)
	for name, err := range guestSends(&SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok")}, "core:k1") {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(*got) != 8 {
		t.Fatalf("requests %d", len(*got))
	}
	for _, c := range *got {
		if c.path != "/v1/mail_tasks/single" || c.key != "core:k1" {
			t.Errorf("request %+v", c)
		}
	}
}

// The request reaches SkyNotify, which closes the connection without an
// answer: it may have taken the mail. Under the same key the next try is
// safe, so the caller is told to try again.
func TestGuestMailWithoutAnAnswerMayBeTriedAgain(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(srv.Close)
	for name, err := range guestSends(&SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), Logger: log.New(io.Discard, "", 0)}, "core:k1") {
		var failed *SendError
		if errors.Is(err, ErrMaybeDelivered) || !errors.As(err, &failed) || failed.Status != 0 || failed.Permanent() {
			t.Errorf("%s: err %v, want a SendError that may be tried again", name, err)
		}
	}
}

// The key under another body says the first try went, only its answer was
// lost: sent. Any other 422 stays a refusal.
func TestGuestMailUnderAKeyThatWentIsSent(t *testing.T) {
	for answer, sent := range map[string]bool{
		`{"code":"mail_task.idempotency_key_reused"}`: true,
		`{"code":"mail_task.recipient_invalid"}`:      false,
	} {
		srv, _ := notificationServer(t, http.StatusUnprocessableEntity, answer)
		for name, err := range guestSends(&SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), Logger: log.New(io.Discard, "", 0)}, "core:k1") {
			var refused *SendError
			if sent && err != nil || !sent && (!errors.As(err, &refused) || !refused.Permanent()) {
				t.Errorf("%s: %s: err %v", answer, name, err)
			}
		}
	}
}

func TestNotifySendsAnEmptyChannelListAndLeavesANilOneOut(t *testing.T) {
	srv, got := notificationServer(t, http.StatusCreated, `{}`)
	sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok")}
	none := []string{}
	if err := sky.notify(context.Background(), "k", "k", Notification{Type: "club.news", Recipients: []NotificationRecipient{
		{Sub: uuid.New(), AllowedChannels: &none},
		{Sub: uuid.New()},
	}}); err != nil {
		t.Fatal(err)
	}
	recipients := (*got)[0].body["recipients"].([]any)
	first, second := recipients[0].(map[string]any), recipients[1].(map[string]any)
	if channels, ok := first["allowed_channels"].([]any); !ok || len(channels) != 0 {
		t.Fatalf("first %v: an empty list must travel as []", first)
	}
	if _, ok := second["allowed_channels"]; ok {
		t.Fatalf("second %v: a nil list must be left out", second)
	}
}

func TestEventUpdatedPostsItsTypeToAMemberAndItsTemplateToAGuest(t *testing.T) {
	srv, got := notificationServer(t, http.StatusCreated, `{}`)
	sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), EventChannels: allEventChannels}
	sub := uuid.New()
	vars := map[string]string{"EventName": "Gece", "NewVenue": "Kongre Merkezi"}
	source := NotificationSource{Kind: "event", Ref: "e"}
	if err := sky.EventUpdated(context.Background(), "core:event.updated:e:n:v1", TicketHolder{Sub: sub}, vars, source, nil); err != nil {
		t.Fatal(err)
	}
	if err := sky.EventUpdated(context.Background(), "core:guest", TicketHolder{Email: "can@example.com", FullName: "Can Er"}, vars, source, nil); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 2 {
		t.Fatalf("requests %d", len(*got))
	}
	member, guest := (*got)[0], (*got)[1]
	if member.path != "/v1/notifications" || member.key != "core:event.updated:e:n:v1" || member.body["type"] != EventUpdatedType {
		t.Fatalf("member request %+v", member)
	}
	if v, _ := member.body["variables"].(map[string]any); v["NewVenue"] != "Kongre Merkezi" {
		t.Fatalf("variables %v", member.body["variables"])
	}
	if guest.path != "/v1/mail_tasks/single" || guest.body["template_key"] != EventUpdatedType ||
		guest.body["recipient_email"] != "can@example.com" || guest.key != "core:guest" {
		t.Fatalf("guest request %+v", guest)
	}
}

func TestEventReminderPostsTheGivenTypeToAMemberAndItsTemplateToAGuest(t *testing.T) {
	srv, got := notificationServer(t, http.StatusCreated, `{}`)
	sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), EventChannels: allEventChannels}
	sub := uuid.New()
	vars := map[string]any{"EventName": "Gece", "StartsAt": "25.11.2026 10:00"}
	source := NotificationSource{Kind: "event", Ref: "e"}
	if err := sky.EventReminder(context.Background(), EventReminderType, "core:event.reminder:e:1:t", TicketHolder{Sub: sub}, vars, source, nil); err != nil {
		t.Fatal(err)
	}
	if err := sky.EventReminder(context.Background(), "club.reminder", "core:guest", TicketHolder{Email: "can@example.com", FullName: "Can Er"}, vars, source, nil); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 2 {
		t.Fatalf("requests %d", len(*got))
	}
	member, guest := (*got)[0], (*got)[1]
	if member.path != "/v1/notifications" || member.key != "core:event.reminder:e:1:t" || member.body["type"] != EventReminderType {
		t.Fatalf("member request %+v", member)
	}
	if guest.path != "/v1/mail_tasks/single" || guest.body["template_key"] != "club.reminder" ||
		guest.body["recipient_email"] != "can@example.com" || guest.key != "core:guest" {
		t.Fatalf("guest request %+v", guest)
	}
}

// A type not seeded yet is SkyNotify's 422 notification.type_unknown: the
// Notification waits in core's queue and passes once the seed has run.
// Another 422 is SkyNotify refusing the body itself.
func TestNotifyTakesAnUnknownTypeAsOneToTryAgain(t *testing.T) {
	for answer, permanent := range map[string]bool{
		`{"code":"notification.type_unknown","message":"There is no notification type of this key in use (GET /notification_types)."}`: false,
		`{"error":"notification.type_unknown"}`:   false,
		`{"code":"other.idempotency_key_reused"}`: true,
		`{"code":"ada@example.test"}`:             true,
	} {
		srv, _ := notificationServer(t, http.StatusUnprocessableEntity, answer)
		sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), Logger: log.New(io.Discard, "", 0), EventChannels: allEventChannels}
		err := sky.notify(context.Background(), "event_updated", "k", Notification{Type: EventUpdatedType, Recipients: []NotificationRecipient{{Sub: uuid.New()}}})
		var refused *SendError
		if !errors.As(err, &refused) || refused.Status != http.StatusUnprocessableEntity || refused.Permanent() != permanent {
			t.Fatalf("%s: err %v, want permanent=%v", answer, err, permanent)
		}
	}
}

// The Ticket's PDF goes as SkyNotify's Mail attachment (README "Posta eki"):
// filename, content_type and standard base64, with the Notification of a
// member and with a guest's /single alike, under the same key.
func TestTicketCreatedCarriesThePDF(t *testing.T) {
	pdf := []byte("%PDF-1.7 bilet")
	att := []Attachment{PDFAttachment("bilet-kodlama-gecesi.pdf", pdf)}
	want := map[string]any{"filename": "bilet-kodlama-gecesi.pdf", "content_type": "application/pdf", "content_base64": "JVBERi0xLjcgYmlsZXQ="}
	for name, holder := range map[string]TicketHolder{"member": {Sub: uuid.New()}, "guest": {Email: "can@example.com", FullName: "Can Er"}} {
		t.Run(name, func(t *testing.T) {
			srv, got := notificationServer(t, http.StatusCreated, `{}`)
			sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), EventChannels: allEventChannels}
			if err := sky.TicketCreated(context.Background(), "core:event.ticket-created:x:v1", holder, map[string]any{"EventName": "Gece"}, NotificationSource{Kind: "ticket", Ref: "x"}, nil, att); err != nil {
				t.Fatal(err)
			}
			files, _ := (*got)[0].body["attachments"].([]any)
			if len(files) != 1 {
				t.Fatalf("attachments %v, want one", (*got)[0].body["attachments"])
			}
			file := files[0].(map[string]any)
			if len(file) != len(want) {
				t.Fatalf("attachment %v, want %v", file, want)
			}
			for k, v := range want {
				if file[k] != v {
					t.Fatalf("attachment[%s] = %v, want %v", k, file[k], v)
				}
			}
		})
	}
}

// Without a file the body is the one of before: no attachments field, so a
// key already used keeps its request digest.
func TestTicketCreatedWithoutAFileSendsNoAttachmentsField(t *testing.T) {
	for name, holder := range map[string]TicketHolder{"member": {Sub: uuid.New()}, "guest": {Email: "can@example.com"}} {
		srv, got := notificationServer(t, http.StatusCreated, `{}`)
		sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), EventChannels: allEventChannels}
		if err := sky.TicketCreated(context.Background(), "k", holder, nil, NotificationSource{Kind: "ticket", Ref: "x"}, nil, nil); err != nil {
			t.Fatal(err)
		}
		if _, ok := (*got)[0].body["attachments"]; ok {
			t.Fatalf("%s: attachments sent without a file", name)
		}
	}
}
