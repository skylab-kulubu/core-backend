package mail

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
)

// With EventStatusNotification on, a member's Event status mail is a
// Notification of the template's type under the caller's Idempotency-Key,
// with EventId for the inbox link. A guest's, and every mail while it is
// off, is the template by address with the variables as they are, under the
// key too.
func TestSkyNotifyEventStatus(t *testing.T) {
	t.Parallel()
	type call struct {
		path, key string
		body      map[string]any
	}
	calls := make(chan call, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Error(err)
		}
		calls <- call{path: r.URL.Path, key: r.Header.Get("Idempotency-Key"), body: body}
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)
	sub, eventID := uuid.New(), uuid.New()
	ends := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	past := time.Now().Add(-time.Hour)
	vars := map[string]string{"EventName": "Gecekodu", "FirstName": "Ada"}
	member := EventStatusRecipient{Sub: sub, Email: "ada@example.test", FullName: "Ada Lovelace"}
	send := func(notify bool, to EventStatusRecipient, expires *time.Time) call {
		t.Helper()
		sky := &SkyNotify{BaseURL: srv.URL, EventCancelledTemplateKey: DefaultEventCancelledTemplateKey,
			EventStatusNotification: notify, Tokens: StaticToken("tok"), HTTP: srv.Client(), EventChannels: allEventChannels}
		if err := sky.EventStatus(t.Context(), EventStatusCancelled, "core:k1", to, eventID, vars, expires); err != nil {
			t.Fatal(err)
		}
		return <-calls
	}

	got := send(true, member, &ends)
	want := map[string]any{
		"type":       "core.event-cancelled",
		"recipients": []any{map[string]any{"sub": sub.String(), "email": "ada@example.test", "name": "Ada Lovelace", "allowed_channels": []any{"email", "push"}}},
		"variables":  map[string]any{"EventName": "Gecekodu", "FirstName": "Ada", "EventId": eventID.String()},
		"source":     map[string]any{"kind": "event", "ref": eventID.String()},
		"expires_at": ends.Format(time.RFC3339),
	}
	if got.path != "/v1/notifications" || got.key != "core:k1" || !reflect.DeepEqual(got.body, want) {
		t.Errorf("a member's: %+v, want %v", got, want)
	}
	for name, expires := range map[string]*time.Time{"undated": nil, "over": &past} {
		if _, has := send(true, member, expires).body["expires_at"]; has {
			t.Errorf("%s: expires_at is sent", name)
		}
	}

	guest := EventStatusRecipient{Email: "grace@example.test", FullName: "Grace Hopper"}
	for name, got := range map[string]call{
		"a guest's":               send(true, guest, &ends),
		"a member's while it off": send(false, member, &ends),
	} {
		to := guest
		if name != "a guest's" {
			to = member
		}
		want := map[string]any{
			"template_key": "core.event-cancelled", "recipient_email": to.Email, "recipient_full_name": to.FullName,
			"body_variables": map[string]any{"EventName": "Gecekodu", "FirstName": "Ada"},
		}
		if got.path != "/v1/mail_tasks/single" || got.key != "core:k1" || !reflect.DeepEqual(got.body, want) {
			t.Errorf("%s: %+v, want %v", name, got, want)
		}
	}
}
