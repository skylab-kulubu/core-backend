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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// typeKey is the form of a notification type and a template key; codeKey are
// the strings of it that are SkyNotify's error codes or host names.
var (
	typeKey = regexp.MustCompile(`^[a-z]+(\.[a-z][a-z0-9-]*)+$`)
	codeKey = []string{"notification.", "mail.", "attachment."}
)

// Every type core sends follows a preference to the phone or is written down
// as one that never goes there, in one of the two maps and not in both; and
// neither map names a type nobody sends.
func TestEveryNotificationHasAPhonePreference(t *testing.T) {
	files := []string{"../news/notices.go"}
	for _, dir := range []string{".", "../ticketnotify", "../coorganizermail"} {
		names, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(names) == 0 {
			t.Fatalf("cannot find Go files in %s: %v", dir, err)
		}
		files = append(files, names...)
	}
	sent := map[string]bool{}
	for _, name := range files {
		// The map itself sends nothing.
		if strings.HasSuffix(name, "_test.go") || name == "phone_preference.go" {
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
			if !typeKey.MatchString(typ) || slices.ContainsFunc(codeKey, func(p string) bool { return strings.HasPrefix(typ, p) }) {
				return true
			}
			sent[typ] = true
			_, event := eventNotificationKinds[typ]
			_, other := phonePreferences[typ]
			if event == other {
				t.Errorf("%s: %q: decide which preference its push follows, or that it has none, in one map (events %v, others %v)", name, typ, event, other)
			}
			return true
		})
	}
	for typ, preference := range phonePreferences {
		if !sent[typ] {
			t.Errorf("%q is mapped and nobody sends it", typ)
		}
		if !slices.Contains([]string{noPush, preferenceUpdates, preferenceMembership, preferenceSecurity, preferenceTeam}, preference) {
			t.Errorf("%q follows the unknown preference %q", typ, preference)
		}
	}
	if len(sent) < 50 {
		t.Fatalf("read only %d types", len(sent))
	}
}

// phoneSends are sends whose push follows a preference, each with the
// channels it goes with while the phone's preferences are off (nil: none),
// and on for somebody who allows push.
var phoneSends = []struct {
	name, preference string
	send             func(*SkyNotify, context.Context, uuid.UUID) error
	off, on          []any
}{
	{"team membership", "membership", sendMembership(MembershipTeam, "club.own-team"), nil, []any{"email", "push"}},
	{"role membership", "membership", sendMembership(MembershipRole, "club.own-role"), nil, []any{"email", "push"}},
	{"group membership", "membership", sendMembership(MembershipGroup, "club.own-group"), nil, []any{"email", "push"}},
	{"own term's warning", "membership", sendTerm("warning", "yes"), nil, []any{"email", "push"}},
	{"somebody else's term", "", sendTerm("warning", "no"), nil, nil},
	{"expired terms", "", sendTerm("expired-list", ""), nil, nil},
	{"weekly terms", "", sendTerm("weekly-summary", ""), nil, nil},
	{"app role", "membership", sendNotify(kindRecordNotice, AppRoleType), nil, []any{"email", "push"}},
	{"certificate", "updates", sendNotify(kindCertificate, "club.own-certificate"), nil, []any{"email", "push"}},
	{"award certificate", "updates", sendNotify(kindAwardCertificate, "club.own-award"), nil, []any{"email", "push"}},
	{"certificate revoked", "updates", sendNotify(kindRecordNotice, CertificateRevokedType), nil, []any{"email", "push"}},
	{"entry added", "updates", sendNotify(kindRecordNotice, CompetitionEntryAddedType), nil, []any{"email", "push"}},
	{"entry removed", "updates", sendNotify(kindRecordNotice, CompetitionEntryRemovedType), nil, []any{"email", "push"}},
	{"security alert", "security", sendSecurity(SecurityAlertType, ""), []any{"email", "inbox"}, []any{"email", "inbox", "push"}},
	{"the old address", "", sendSecurity(PrimaryEmailChangedType, "eski@example.test"), nil, nil},
	{"privilege change", "", sendNotify(kindPrivilegeNotice, "club.app-role"), nil, nil},
	{"guest items", "", sendNotify(kindRecordNotice, GuestItemsLinkedType), nil, nil},
	{"news", "", sendNotify(kindNewsNotice, "news.approval-requested"), nil, nil},
}

func sendNotify(kind, typ string) func(*SkyNotify, context.Context, uuid.UUID) error {
	return func(s *SkyNotify, ctx context.Context, person uuid.UUID) error {
		return s.notify(ctx, kind, "k", Notification{Type: typ, Recipients: []NotificationRecipient{{Sub: person}}})
	}
}

func sendMembership(m MembershipKind, key string) func(*SkyNotify, context.Context, uuid.UUID) error {
	return sendNotify(membershipLogKind(m), key)
}

func sendTerm(notice, self string) func(*SkyNotify, context.Context, uuid.UUID) error {
	return func(s *SkyNotify, ctx context.Context, person uuid.UUID) error {
		s.ManagementTermTemplateKey = "club.own-term"
		return s.ManagementTermNotification(ctx, uuid.New(), MembershipRecipient{Sub: person}, map[string]string{"Notice": notice, "Self": self})
	}
}

func sendSecurity(typ, address string) func(*SkyNotify, context.Context, uuid.UUID) error {
	return func(s *SkyNotify, ctx context.Context, person uuid.UUID) error {
		return s.SecurityNotice(ctx, "k", SecurityNotice{Type: typ, Person: person, Email: address})
	}
}

// Off, no preference is read and each request carries what it carried; on,
// push is added for whoever allows it and nothing else changes.
func TestPhonePreferencesOfASend(t *testing.T) {
	for _, c := range phoneSends {
		t.Run(c.name, func(t *testing.T) {
			person := uuid.New()
			request := func(on bool, allowed ...string) map[string]any {
				srv, got := notificationServer(t, http.StatusCreated, "{}")
				sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), PhonePreferences: on}
				sky.EventChannels = func(_ context.Context, preference string, people []uuid.UUID) (map[uuid.UUID][]string, error) {
					if !on || preference != c.preference || preference == "" || !slices.Equal(people, []uuid.UUID{person}) {
						t.Errorf("on %v: read %q of %v, want %q", on, preference, people, c.preference)
					}
					return map[uuid.UUID][]string{person: allowed}, nil
				}
				if err := c.send(sky, t.Context(), person); err != nil || len(*got) != 1 {
					t.Fatalf("on %v: %v, %d requests", on, err, len(*got))
				}
				body := (*got)[0].body
				// The queued row's id differs from send to send.
				delete(body, "source")
				return body
			}
			channels := func(body map[string]any) []any {
				recipient := body["recipients"].([]any)[0].(map[string]any)
				list, _ := recipient["allowed_channels"].([]any)
				delete(recipient, "allowed_channels")
				return list
			}
			off, on, refused := request(false), request(true, "email", "push"), request(true, "email")
			if got := channels(off); !reflect.DeepEqual(got, c.off) {
				t.Errorf("off: channels %v, want %v", got, c.off)
			}
			if got := channels(on); !reflect.DeepEqual(got, c.on) {
				t.Errorf("on: channels %v, want %v", got, c.on)
			}
			if got := channels(refused); slices.Contains(got, any("push")) {
				t.Errorf("push turned off: channels %v", got)
			}
			if !reflect.DeepEqual(off, on) || !reflect.DeepEqual(off, refused) {
				t.Errorf("the rest differs: %v, %v and %v", off, on, refused)
			}
		})
	}
}

// While the preference cannot be read the notice waits, as an Event's does;
// one SkyNotify already took under other channels counts as sent.
func TestPhonePreferenceUnreadAndKeyReused(t *testing.T) {
	srv, got := notificationServer(t, http.StatusUnprocessableEntity, `{"code":"notification.idempotency_key_reused"}`)
	person := uuid.New()
	sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), PhonePreferences: true}
	send := sendNotify(kindRecordNotice, AppRoleType)
	for name, read := range map[string]func(context.Context, string, []uuid.UUID) (map[uuid.UUID][]string, error){
		"unset": nil,
		"failed": func(context.Context, string, []uuid.UUID) (map[uuid.UUID][]string, error) {
			return nil, errors.New("down")
		},
		"without": func(context.Context, string, []uuid.UUID) (map[uuid.UUID][]string, error) { return nil, nil },
	} {
		sky.EventChannels = read
		var refused *SendError
		if err := send(sky, t.Context(), person); !errors.As(err, &refused) || refused.Permanent() || len(*got) != 0 {
			t.Errorf("%s: %v, %d requests", name, err, len(*got))
		}
	}
	sky.EventChannels = allEventChannels
	if err := send(sky, t.Context(), person); err != nil || len(*got) != 1 {
		t.Errorf("key reused: %v, %d requests", err, len(*got))
	}
}

// Somebody without an account has no preference: nothing is read.
func TestPhonePreferenceOfAnAddress(t *testing.T) {
	srv, got := notificationServer(t, http.StatusCreated, "{}")
	sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), PhonePreferences: true}
	err := sky.notify(t.Context(), kindCertificate, "k", Notification{Type: "core.certificate", Recipients: []NotificationRecipient{{Email: "misafir@example.test"}}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []any{map[string]any{"email": "misafir@example.test"}}; !reflect.DeepEqual((*got)[0].body["recipients"], want) {
		t.Fatalf("recipients %v", (*got)[0].body["recipients"])
	}
}

// Of a Team's work only the tasks carry the push its people allow; the rest
// go as they did.
func TestTeamPushIsTheTasksAlone(t *testing.T) {
	allowed := []string{"email", "push"}
	for typ, preference := range phonePreferences {
		if !strings.HasPrefix(typ, "team.") {
			continue
		}
		want := []string{"email"}
		if strings.HasPrefix(typ, "team.task.") {
			want = allowed
		}
		if got := teamChannels(typ, allowed); !slices.Equal(got, want) || (preference == preferenceTeam) != strings.HasPrefix(typ, "team.task.") {
			t.Errorf("%s: channels %v, preference %q", typ, got, preference)
		}
	}
	if got := teamChannels(TeamPollOpenedType, nil); got == nil || len(got) != 0 {
		t.Errorf("no channel is %v, want an empty list", got)
	}
	if !slices.Equal(allowed, []string{"email", "push"}) {
		t.Errorf("the caller's list changed: %v", allowed)
	}
	person, task := uuid.New(), uuid.New()
	srv, got := notificationServer(t, http.StatusCreated, "{}")
	sky := &SkyNotify{BaseURL: srv.URL, HTTP: http.DefaultClient, Tokens: StaticToken("tok"), PhonePreferences: true}
	if err := sky.TeamTask(t.Context(), TeamTaskAssignedType, "k", TeamTask{Person: person, Channels: allowed, TeamID: "g", TeamName: "WEBLAB", TaskID: task, TaskTitle: "Afiş"}); err != nil {
		t.Fatal(err)
	}
	if want := []any{map[string]any{"sub": person.String(), "allowed_channels": []any{"email", "push"}}}; !reflect.DeepEqual((*got)[0].body["recipients"], want) {
		t.Fatalf("recipients %v", (*got)[0].body["recipients"])
	}
}
