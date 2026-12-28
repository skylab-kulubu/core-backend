package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The team membership mail is on only with SkyNotify and a template key; off,
// nothing hears of membership changes and /v1/metrics says so.
func TestStartTeamMembershipMail(t *testing.T) {
	for _, test := range []struct {
		name   string
		sky    *mail.SkyNotify
		on     bool
		logged string
	}{
		{name: "on", sky: &mail.SkyNotify{
			BaseURL: "http://127.0.0.1:1", TeamMembershipTemplateKey: mail.DefaultTeamMembershipTemplateKey,
			RoleMembershipTemplateKey: mail.DefaultRoleMembershipTemplateKey, GroupMembershipTemplateKey: mail.DefaultGroupMembershipTemplateKey,
			Tokens: mail.StaticToken("t"),
		},
			on: true, logged: "team membership mail: on (template club.team-membership; role club.role-membership; group club.group-membership; privilege notice off)"},
		{name: "team only", sky: &mail.SkyNotify{BaseURL: "http://127.0.0.1:1", TeamMembershipTemplateKey: mail.DefaultTeamMembershipTemplateKey, Tokens: mail.StaticToken("t")},
			on: true, logged: "team membership mail: on (template club.team-membership; role off; group off; privilege notice off)"},
		{name: "teams off", sky: &mail.SkyNotify{BaseURL: "http://127.0.0.1:1", GroupMembershipTemplateKey: mail.DefaultGroupMembershipTemplateKey, Tokens: mail.StaticToken("t")},
			on: true, logged: "team membership mail: on (template off; role off; group club.group-membership; privilege notice off)"},
		{name: "no SkyNotify", logged: "team membership mail: off (SkyNotify is not configured"},
		{name: "empty keys", sky: &mail.SkyNotify{BaseURL: "http://127.0.0.1:1", Tokens: mail.StaticToken("t")},
			logged: "team membership mail: off (SKYNOTIFY_TEAM_MEMBERSHIP_TEMPLATE_KEY, SKYNOTIFY_ROLE_MEMBERSHIP_TEMPLATE_KEY, SKYNOTIFY_GROUP_MEMBERSHIP_TEMPLATE_KEY and SKYNOTIFY_PRIVILEGE_NOTICE_TEMPLATE_KEY are empty)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var mu sync.Mutex
			var logs strings.Builder
			logf := func(format string, a ...any) {
				mu.Lock()
				defer mu.Unlock()
				fmt.Fprintf(&logs, format+"\n", a...)
			}
			ctx, cancel := context.WithCancel(context.Background())
			notifier, _, metrics, stopped := startTeamMembershipMail(ctx, false, teammail.NewMemoryQueue(), nil, test.sky, identity.NewMemory(), user.NewMemoryStore(), nil, logf)
			cancel()
			select {
			case <-stopped:
			case <-time.After(5 * time.Second):
				t.Fatal("the worker did not stop after cancel")
			}
			mu.Lock()
			defer mu.Unlock()
			if (notifier != nil) != test.on || !strings.Contains(logs.String(), test.logged) {
				t.Fatalf("notifier %v, log:\n%s", notifier, logs.String())
			}
			want := "skylab_team_membership_mail_enabled 0"
			if test.on {
				want = "skylab_team_membership_mail_enabled 1"
			}
			if !strings.Contains(metrics.Prometheus(), want) {
				t.Fatalf("metrics:\n%s", metrics.Prometheus())
			}
		})
	}
}

func TestMembershipNotificationOn(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "off": false, " on ": true, "on": true} {
		got, err := membershipNotificationOn(func(name string) string {
			if name != "MEMBERSHIP_NOTIFICATION" {
				t.Fatalf("read %s", name)
			}
			return raw
		})
		if err != nil || got != want {
			t.Fatalf("%q: %v, %v; want %v", raw, got, err, want)
		}
	}
	if _, err := membershipNotificationOn(func(string) string { return "true" }); err == nil {
		t.Fatal("true must be refused: the value is on or off")
	}
}

// Wired as main wires it with MEMBERSHIP_NOTIFICATION on, a membership route's
// change reaches SkyNotify as one Notification, and a person's own change of a
// Privileged Group alone is told; the privilege notice goes the same way.
func TestMembershipNotificationThroughTheService(t *testing.T) {
	type call struct {
		path, key string
		body      map[string]any
	}
	var mu sync.Mutex
	var calls []call
	skynotify := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		mu.Lock()
		calls = append(calls, call{r.URL.Path, r.Header.Get("Idempotency-Key"), body})
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(skynotify.Close)
	dir := identity.NewMemory()
	dir.PutGroup(identity.Group{ID: "g-weblab", Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB"})
	dir.PutGroup(identity.Group{ID: "g-yk", Name: "YK", Path: "/UYELER/YK"})
	ada, actor, board := uuid.New(), uuid.New(), uuid.New()
	dir.PutUser(identity.Person{ID: board, Email: "board@example.test", FirstName: "Mary", LastName: "Shelley", Enabled: true})
	if err := dir.AddMember(t.Context(), "g-yk", board); err != nil {
		t.Fatal(err)
	}
	dir.PutUser(identity.Person{ID: ada, Email: "ada@example.test", FirstName: "Ada", LastName: "Lovelace", Enabled: true})
	dir.PutUser(identity.Person{ID: actor, Email: "grace@example.test", FirstName: "Grace", LastName: "Hopper", Enabled: true})
	sky := &mail.SkyNotify{BaseURL: skynotify.URL, Tokens: mail.StaticToken("t"), HTTP: skynotify.Client()}
	membershipTemplateKeys(sky, func(string) (string, bool) { return "", false })
	queue := teammail.NewMemoryQueue()
	var logs strings.Builder
	workers, stop := context.WithCancel(t.Context())
	notifier, _, _, stopped := startTeamMembershipMail(workers, true, queue, teammail.NewMemoryNoticeQueue(), sky, dir, user.NewMemoryStore(), []string{"/UYELER/YK"},
		func(format string, a ...any) { fmt.Fprintf(&logs, format+"\n", a...) })
	stop()
	<-stopped
	if !strings.Contains(logs.String(), "privilege notice club.privilege-change); each goes as a Notification (inbox and e-mail)") {
		t.Fatalf("log %q", logs.String())
	}
	svc := identity.NewServiceWithOptions(dir, user.NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()), identity.Options{Membership: notifier})
	p := authz.Principal{ID: actor.String(), Groups: []string{"/UYELER/YK"}}
	for _, add := range []struct {
		group string
		who   uuid.UUID
	}{{"g-weblab", ada}, {"g-weblab", actor}, {"g-yk", actor}} {
		if err := svc.AddMember(t.Context(), p, add.group, add.who); err != nil {
			t.Fatal(err)
		}
	}
	ids := map[string]string{}
	for _, c := range queue.Snapshot() {
		ids[c.GroupPath+" "+c.SubjectID.String()] = c.ID.String()
	}
	if _, err := notifier.(*teammail.Service).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	var told []string
	for _, c := range calls {
		if c.path != "/v1/notifications" {
			t.Errorf("by address: %v", c.body["template_key"])
			continue
		}
		to := c.body["recipients"].([]any)[0].(map[string]any)
		if c.body["type"] == "club.privilege-change" {
			told = append(told, "club.privilege-change "+to["sub"].(string))
			continue
		}
		told = append(told, c.body["type"].(string)+" "+c.key+" "+to["sub"].(string))
	}
	want := []string{
		"club.team-membership core:membership:" + ids["/UYELER/ARGE/WEBLAB "+ada.String()] + ":v1 " + ada.String(),
		"club.role-membership core:membership:" + ids["/UYELER/YK "+actor.String()] + ":v1 " + actor.String(),
		"club.privilege-change " + board.String(),
	}
	slices.Sort(told)
	slices.Sort(want)
	if !slices.Equal(told, want) || len(queue.Snapshot()) != 0 {
		t.Fatalf("told %v, want %v; left %+v", told, want, queue.Snapshot())
	}
}

func TestTeamMembershipTemplateKeyFromEnv(t *testing.T) {
	lookup := func(values map[string]string) func(string) (string, bool) {
		return func(name string) (string, bool) {
			v, ok := values[name]
			return v, ok
		}
	}
	if got := templateKey(lookup(nil), "SKYNOTIFY_TEAM_MEMBERSHIP_TEMPLATE_KEY", mail.DefaultTeamMembershipTemplateKey); got != "club.team-membership" {
		t.Fatalf("unset = %q", got)
	}
	if got := templateKey(lookup(map[string]string{"SKYNOTIFY_TEAM_MEMBERSHIP_TEMPLATE_KEY": ""}), "SKYNOTIFY_TEAM_MEMBERSHIP_TEMPLATE_KEY", mail.DefaultTeamMembershipTemplateKey); got != "" {
		t.Fatalf("empty = %q", got)
	}
}

// The role and group mails follow the team mail's variables: unset takes
// the seeded key, empty turns the kind off.
func TestMembershipTemplateKeysFromEnv(t *testing.T) {
	env := func(values map[string]string) func(string) (string, bool) {
		return func(name string) (string, bool) {
			v, ok := values[name]
			return v, ok
		}
	}
	sky := &mail.SkyNotify{}
	membershipTemplateKeys(sky, env(nil))
	if sky.TeamMembershipTemplateKey != "club.team-membership" || sky.RoleMembershipTemplateKey != "club.role-membership" || sky.GroupMembershipTemplateKey != "club.group-membership" {
		t.Fatalf("unset = %+v", sky)
	}
	sky = &mail.SkyNotify{}
	membershipTemplateKeys(sky, env(map[string]string{"SKYNOTIFY_ROLE_MEMBERSHIP_TEMPLATE_KEY": "", "SKYNOTIFY_GROUP_MEMBERSHIP_TEMPLATE_KEY": " club.custom "}))
	if sky.TeamMembershipTemplateKey != "club.team-membership" || sky.RoleMembershipTemplateKey != "" || sky.GroupMembershipTemplateKey != "club.custom" {
		t.Fatalf("set = %+v", sky)
	}
}

// The membership routes' service, wired as main wires it, queues a mail for
// every Group: the Privileged Groups and the areas too,
// each with its kind; an add and a removal before the mail went cancel out.
func TestMembershipMailQueuesEveryGroupThroughTheService(t *testing.T) {
	dir := identity.NewMemory()
	for _, g := range []identity.Group{
		{ID: "g-uyeler", Name: "UYELER", Path: "/UYELER"},
		{ID: "g-arge", Name: "ARGE", Path: "/UYELER/ARGE"},
		{ID: "g-weblab", Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB"},
		{ID: "g-yk", Name: "YK", Path: "/UYELER/YK"},
		{ID: "g-dk", Name: "DK", Path: "/UYELER/DK"},
	} {
		dir.PutGroup(g)
	}
	person := uuid.New()
	dir.PutUser(identity.Person{ID: person, Email: "ada@example.test", FirstName: "Ada", Enabled: true})
	sky := &mail.SkyNotify{BaseURL: "http://127.0.0.1:1", Tokens: mail.StaticToken("t")}
	membershipTemplateKeys(sky, func(string) (string, bool) { return "", false })
	queue := teammail.NewMemoryQueue()
	ctx, cancel := context.WithCancel(context.Background())
	notifier, _, _, stopped := startTeamMembershipMail(ctx, false, queue, nil, sky, dir, user.NewMemoryStore(), []string{"/ADMIN", "/UYELER/YK", "/UYELER/DK"}, func(string, ...any) {})
	// The worker stops first, so the queue keeps what the routes wrote.
	cancel()
	<-stopped
	svc := identity.NewServiceWithOptions(dir, user.NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()), identity.Options{Membership: notifier})
	privileged := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/YK"}}

	for _, group := range []string{"g-dk", "g-arge", "g-weblab", "g-yk"} {
		if err := svc.AddMember(ctx, privileged, group, person); err != nil {
			t.Fatalf("add %s: %v", group, err)
		}
	}
	if err := svc.RemoveMember(ctx, privileged, "g-yk", person); err != nil {
		t.Fatal(err)
	}
	got := map[string]teammail.Kind{}
	for _, c := range queue.Snapshot() {
		got[c.GroupPath] = c.Kind
	}
	want := map[string]teammail.Kind{"/UYELER/DK": teammail.KindRole, "/UYELER/ARGE": teammail.KindGroup, "/UYELER/ARGE/WEBLAB": teammail.KindTeam}
	if len(got) != len(want) {
		t.Fatalf("queued %v", got)
	}
	for path, kind := range want {
		if got[path] != kind {
			t.Fatalf("queued %v, want %v", got, want)
		}
	}
}
