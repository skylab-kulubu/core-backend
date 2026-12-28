package mail

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func allEventChannels(_ context.Context, _ string, people []uuid.UUID) (map[uuid.UUID][]string, error) {
	out := make(map[uuid.UUID][]string, len(people))
	for _, id := range people {
		out[id] = []string{"email", "push"}
	}
	return out, nil
}

// This package owns the notification types. Two queues can also choose
// the type directly (TicketStatus and CoOrganizer). Check all three for
// new keys without a preference decision, including an explicit no push.
func TestEveryEventNotificationHasAPreference(t *testing.T) {
	var files []string
	for _, dir := range []string{".", "../ticketnotify", "../coorganizermail"} {
		names, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(names) == 0 {
			t.Fatalf("cannot find Go files in %s: %v", dir, err)
		}
		files = append(files, names...)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			typ, _ := strconv.Unquote(lit.Value)
			if strings.HasPrefix(typ, "event.") || strings.HasPrefix(typ, "core.event-") || strings.HasPrefix(typ, "core.feedback-") {
				if _, ok := eventNotificationKinds[typ]; !ok {
					t.Errorf("%s: decide which preference applies to %q", name, typ)
				}
			}
			return true
		})
	}
}

func TestEventNotificationChannels(t *testing.T) {
	for want, types := range map[string][]string{
		"updates": {
			"event.ticket-created", "event.ticket-cancelled", "event.waitlist-promoted",
			"event.updated", "event.changed", "core.event-cancelled", "core.event-reinstated",
			"event.door-staff-added", "core.event-co-organizer-added", "core.event-co-organizer-removed",
			"competition.result-published",
		},
		"reminders": {"event.reminder", "core.feedback-request", "core.feedback-reminder"},
		"messages":  {"event.message"},
		"":          {"event.waitlist-joined", "event.registration-full", "event.attendance-welcome", "event.attendance-recorded", "event.attendance-day-summary"},
	} {
		for _, typ := range types {
			t.Run(typ, func(t *testing.T) {
				srv, got := notificationServer(t, http.StatusCreated, "{}")
				sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok")}
				sub := uuid.New()
				sky.EventChannels = func(_ context.Context, kind string, people []uuid.UUID) (map[uuid.UUID][]string, error) {
					if want == "" || kind != want || !slices.Equal(people, []uuid.UUID{sub}) {
						t.Fatalf("read %q %v, want %q for the recipient", kind, people, want)
					}
					if want == "messages" {
						return map[uuid.UUID][]string{sub: {}}, nil
					}
					return map[uuid.UUID][]string{sub: {"email"}}, nil
				}
				if err := sky.notify(t.Context(), "k", "k", Notification{Type: typ, Recipients: []NotificationRecipient{{Sub: sub}}}); err != nil {
					t.Fatal(err)
				}
				recipient := (*got)[0].body["recipients"].([]any)[0].(map[string]any)
				channels, present := recipient["allowed_channels"]
				if want == "" {
					if present {
						t.Errorf("unexpected channels %v", channels)
					}
					return
				}
				expected := []any{"email"}
				if want == "messages" {
					expected = []any{}
				}
				if !reflect.DeepEqual(channels, expected) {
					t.Errorf("channels %v, want %v", channels, expected)
				}
			})
		}
	}
}

func TestCoOrganizerReadsEveryoneTogetherAndRetriesOnMissingPreferences(t *testing.T) {
	srv, got := notificationServer(t, http.StatusCreated, "{}")
	sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok")}
	leaders := []uuid.UUID{uuid.New(), uuid.New()}
	send := func() error {
		return sky.CoOrganizer(t.Context(), CoOrganizerAddedType, "k", leaders, nil, NotificationSource{})
	}
	for _, mode := range []string{"unconfigured", "failure", "incomplete", "ready"} {
		reads := 0
		if mode != "unconfigured" {
			sky.EventChannels = func(_ context.Context, kind string, people []uuid.UUID) (map[uuid.UUID][]string, error) {
				reads++
				if kind != "updates" || !slices.Equal(people, leaders) {
					t.Fatalf("read %q %v", kind, people)
				}
				if mode == "failure" {
					return nil, errors.New("unavailable")
				}
				result := map[uuid.UUID][]string{leaders[0]: {"email"}}
				if mode == "ready" {
					result[leaders[1]] = []string{"email", "push"}
				}
				return result, nil
			}
		}
		err := send()
		if mode == "ready" {
			if err != nil || reads != 1 || len(*got) != 1 {
				t.Fatalf("err %v, reads %d, sends %d", err, reads, len(*got))
			}
			break
		}
		var refused *SendError
		if err == nil || errors.As(err, &refused) && refused.Permanent() || len(*got) != 0 {
			t.Fatalf("%s: %v, %d sends", mode, err, len(*got))
		}
	}
	recipients := (*got)[0].body["recipients"]
	want := []any{
		map[string]any{"sub": leaders[0].String(), "allowed_channels": []any{"email"}},
		map[string]any{"sub": leaders[1].String(), "allowed_channels": []any{"email", "push"}},
	}
	if !reflect.DeepEqual(recipients, want) {
		t.Fatalf("got %v, want %v", recipients, want)
	}
}

func TestEventPreferenceFollowsTheNotificationWhenItsTemplateIsOverridden(t *testing.T) {
	srv, got := notificationServer(t, http.StatusCreated, "{}")
	sky := &SkyNotify{
		BaseURL: srv.URL, Tokens: StaticToken("tok"),
		FeedbackNotification: true, FeedbackRequestTemplateKey: "club.feedback",
		EventStatusNotification: true, EventReinstatedTemplateKey: "club.reinstated",
	}
	var kinds []string
	sky.EventChannels = func(ctx context.Context, kind string, people []uuid.UUID) (map[uuid.UUID][]string, error) {
		kinds = append(kinds, kind)
		return allEventChannels(ctx, kind, people)
	}
	sub := uuid.New()
	if err := sky.EventReminder(t.Context(), "club.tomorrow", "k", TicketHolder{Sub: sub}, nil, NotificationSource{}, nil); err != nil {
		t.Fatal(err)
	}
	if err := sky.Feedback(t.Context(), FeedbackRequest, "k", FeedbackRecipient{Sub: sub}, uuid.New(), "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := sky.EventStatus(t.Context(), EventStatusReinstated, "k", EventStatusRecipient{Sub: sub}, uuid.New(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := sky.AttendanceMail(t.Context(), "club.door", "k", TicketHolder{Sub: sub}, nil, NotificationSource{}, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(kinds, []string{"reminders", "reminders", "updates"}) {
		t.Fatalf("read %v", kinds)
	}
	for i, typ := range []string{"club.tomorrow", "club.feedback", "club.reinstated", "club.door"} {
		body := (*got)[i].body
		_, has := body["recipients"].([]any)[0].(map[string]any)["allowed_channels"]
		if body["type"] != typ || has != (i != 3) {
			t.Errorf("%s: %v", typ, body)
		}
	}
}
