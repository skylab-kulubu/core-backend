package eventmessage

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/mail"
)

type deliveryTransport func(*http.Request) (*http.Response, error)

func (f deliveryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	return f(req)
}

func TestMailSenderDeliveryDeadline(t *testing.T) {
	info := TemplateData{
		EventID: uuid.New(), EventName: "Atölye", OrganizerName: "Ekip",
		TicketURL: "https://ticket.invalid/private", PreferencesURL: "https://account.invalid/preferences",
	}
	for _, guest := range []bool{false, true} {
		vars, err := validDraft().Variables(info, guest)
		if err != nil {
			t.Fatal(err)
		}
		d := Delivery{Variables: vars, ExpiresAt: time.Now().Add(time.Minute)}
		if guest {
			d.Email = "guest@example.invalid"
		} else {
			d.Sub, d.AllowedChannels = uuid.New(), []string{}
		}
		d.Key = DeliveryKey(uuid.New(), d.Sub, uuid.New())
		calls := 0
		transport := deliveryTransport(func(req *http.Request) (*http.Response, error) {
			calls++
			deadline, ok := req.Context().Deadline()
			if !ok || !deadline.Equal(d.ExpiresAt) || req.Header.Get("Idempotency-Key") != d.Key {
				t.Fatal("lost delivery deadline or key")
			}
			var body map[string]json.RawMessage
			if json.NewDecoder(req.Body).Decode(&body) != nil || body["expires_at"] != nil {
				t.Fatal("delivery deadline must not shorten inbox retention")
			}
			if guest && body["body_variables"] == nil || !guest && body["variables"] == nil {
				t.Fatal("wrong template variables")
			}
			return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody}, nil
		})
		send := MailSender(&mail.SkyNotify{
			BaseURL: "https://notify.invalid", Tokens: mail.StaticToken("synthetic"),
			HTTP: &http.Client{Transport: transport},
		})
		if err := send(t.Context(), d); err != nil || calls != 1 {
			t.Fatal("missing delivery")
		}
		d.ExpiresAt = time.Now().Add(-time.Second)
		if err := send(t.Context(), d); err != context.DeadlineExceeded || calls != 1 {
			t.Fatal("expired delivery left core")
		}
	}
}
