package mail

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
)

type messageTrip func(*http.Request) (*http.Response, error)

func (trip messageTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	return trip(r)
}

func messageClient(trip messageTrip) *SkyNotify {
	return &SkyNotify{
		BaseURL: "https://notify.invalid/", Tokens: StaticToken("synthetic"),
		HTTP: &http.Client{Transport: trip},
	}
}

func messageReply(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status, Header: http.Header{"Location": {"https://redirect.invalid/"}},
		Body: io.NopCloser(strings.NewReader(body)),
	}
}

func messageInputs(guest bool) (string, TicketHolder, []string, map[string]any) {
	sub, ticket := uuid.New(), uuid.New()
	holder := TicketHolder{Sub: sub}
	channels := []string{"email", "push"}
	vars := map[string]any{
		"EventId": uuid.NewString(), "EventName": "Örnek", "OrganizerName": "Ekip",
		"Title": "Salon değişti", "Message": "Salon\n\n🎉", "Paragraphs": []string{"Salon", "", "🎉"},
		"TicketUrl": "", "PreferencesUrl": "https://account.invalid/preferences",
	}
	if guest {
		holder, channels, sub = TicketHolder{Email: "guest@example.invalid"}, nil, ticket
		vars["TicketUrl"], vars["PreferencesUrl"] = "https://ticket.invalid/private", ""
	}
	return "core:event.message:" + uuid.NewString() + ":" + sub.String() + ":v1", holder, channels, vars
}

func TestEventMessageRequestAndReplay(t *testing.T) {
	for _, tc := range []struct {
		name     string
		channels []string
	}{
		{"guest", nil},
		{"inbox only", []string{}},
		{"inbox and push", []string{"push"}},
		{"inbox and email", []string{"email"}},
		{"all", []string{"email", "push"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			guest := tc.channels == nil
			key, holder, _, vars := messageInputs(guest)
			path := "/v1/notifications"
			want := map[string]any{
				"type": "event.message", "variables": vars,
				"source":     map[string]string{"kind": "event", "ref": vars["EventId"].(string)},
				"recipients": []any{map[string]any{"sub": holder.Sub, "allowed_channels": tc.channels}},
			}
			if guest {
				path = "/v1/mail_tasks/single"
				want = map[string]any{"template_key": "event.message", "recipient_email": holder.Email, "body_variables": vars}
			}
			encoded, err := json.Marshal(want)
			var expected any
			if err != nil || json.Unmarshal(encoded, &expected) != nil {
				t.Fatal("bad fixture")
			}
			var first []byte
			calls := 0
			s := messageClient(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != "POST" || r.URL.String() != "https://notify.invalid"+path ||
					r.Header.Get("Idempotency-Key") != key || r.Header.Get("Authorization") != "Bearer synthetic" ||
					r.Header.Get("Content-Type") != "application/json" {
					t.Fatal("wrong route or headers")
				}
				body, err := io.ReadAll(r.Body)
				var got any
				if err != nil || json.Unmarshal(body, &got) != nil || !reflect.DeepEqual(got, expected) {
					t.Fatal("wrong recipient, channels or variables")
				}
				if calls == 1 {
					first = body
					return nil, errors.New("private transport detail")
				}
				if !bytes.Equal(first, body) {
					t.Fatal("request changed on retry")
				}
				replay := messageReply(201, "{}")
				replay.Header.Set("Idempotent-Replayed", "true")
				return replay, nil
			})
			send := func() error { return s.EventMessage(t.Context(), key, holder, tc.channels, vars) }
			var failed *SendError
			if err := send(); !errors.As(err, &failed) || failed.Permanent() || failed.Status != 0 || calls != 1 {
				t.Fatal("lost response must allow a keyed retry")
			}
			if err := send(); err != nil || calls != 2 {
				t.Fatal("replay not accepted")
			}
		})
	}
}

func TestEventMessageOutcomes(t *testing.T) {
	const (
		notification = `{"code":"notification.idempotency_key_reused"}`
		single       = `{"code":"mail_task.idempotency_key_reused"}`
	)
	for _, tc := range []struct {
		guest  bool
		status int
		body   string
		want   string
	}{
		{false, 201, "", "ok"},
		{false, 422, notification, "notification.idempotency_key_reused"},
		{true, 422, single, "mail_task.idempotency_key_reused"},
		{false, 422, single, "permanent"},
		{true, 422, notification, "permanent"},
		{false, 422, `{"code":"other.idempotency_key_reused"}`, "permanent"},
		{false, 422, `{"message":"notification.idempotency_key_reused"}`, "permanent"},
		{false, 422, notification + strings.Repeat(" ", maxDiagnosticBody), "permanent"},
		{false, 422, `{"code":"notification.type_unknown"}`, "retry"},
		{false, 422, "not json", "permanent"},
		{true, 400, single, "permanent"},
		{false, 401, "", "retry"},
		{true, 403, "", "retry"},
		{true, 404, "", "retry"},
		{false, 409, "", "retry"},
		{false, 429, "", "retry"},
		{true, 500, single, "retry"},
		{false, 503, notification, "retry"},
		{true, 307, "", "retry"},
	} {
		key, holder, allowed, vars := messageInputs(tc.guest)
		calls := 0
		s := messageClient(func(*http.Request) (*http.Response, error) {
			calls++
			return messageReply(tc.status, tc.body), nil
		})
		err := s.EventMessage(t.Context(), key, holder, allowed, vars)
		var refused *SendError
		got := "ok"
		if err != nil {
			if !errors.As(err, &refused) || refused.Status != tc.status {
				t.Fatalf("expected SendError with HTTP %d", tc.status)
			}
			switch {
			case refused.KeyReused():
				got = refused.Code
			case refused.Permanent():
				got = "permanent"
			default:
				got = "retry"
			}
		}
		if calls != 1 || got != tc.want {
			t.Errorf("status %d, guest %t: want %s", tc.status, tc.guest, tc.want)
		}
	}
}

func TestEventMessageRejectsMixedRecipients(t *testing.T) {
	s := messageClient(func(*http.Request) (*http.Response, error) {
		t.Fatal("unexpected request")
		return nil, nil
	})
	memberKey, member, allowed, mv := messageInputs(false)
	guestKey, guest, _, gv := messageInputs(true)
	extra := maps.Clone(mv)
	extra["private"] = gv["TicketUrl"]
	for _, tc := range []struct {
		key string
		who TicketHolder
		ch  []string
		v   map[string]any
	}{
		{"", guest, nil, gv},
		{"unrelated", member, allowed, mv},
		{guestKey, member, allowed, mv},
		{memberKey, member, nil, mv},
		{memberKey, member, []string{"inbox"}, mv},
		{memberKey, member, []string{"email", "email"}, mv},
		{memberKey, member, allowed, extra},
		{guestKey, guest, []string{}, gv},
		{guestKey, TicketHolder{}, nil, gv},
		{guestKey, guest, nil, mv},
		{memberKey, member, allowed, gv},
		{memberKey, TicketHolder{Sub: member.Sub, Email: guest.Email}, allowed, mv},
	} {
		if err := s.EventMessage(t.Context(), tc.key, tc.who, tc.ch, tc.v); err == nil {
			t.Fatal("accepted inconsistent delivery")
		}
	}
	s.HTTP.Transport = nil
	if err := s.EventMessage(t.Context(), memberKey, member, allowed, mv); err == nil {
		t.Fatal("missing transport must not use a default client")
	}
}
