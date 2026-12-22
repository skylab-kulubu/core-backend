package teammail

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
)

// newNotificationFixture is newFixture with MEMBERSHIP_NOTIFICATION on.
func newNotificationFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.svc = f.core(t, true)
	return f
}

// core is another core on f's queue, with the switch as notification says.
func (f *fixture) core(t *testing.T, notification bool) *Service {
	t.Helper()
	svc, err := NewService(Config{
		Queue: f.queue, People: f.people, Mail: f.mail, Groups: f.svc.groups, Now: f.clock.Now,
		Logger: log.New(&bytes.Buffer{}, "", 0), Notification: notification,
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func (f *fixture) pass(t *testing.T) Report {
	t.Helper()
	report, err := f.svc.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestNotificationNamesThePersonAndTheChange(t *testing.T) {
	t.Parallel()
	f := newNotificationFixture(t)
	f.change(t, "/UYELER/ORGANIZASYON/ARTLAB", true, f.fatih.String())
	id := f.queue.Snapshot()[0].ID
	if report := f.pass(t); report.Sent != 1 || len(f.queue.Snapshot()) != 0 {
		t.Fatalf("report %+v", report)
	}
	m := f.mail.sent[0]
	if m.change != id || m.sub != f.ada || m.recipient != "ada@example.test" || m.fullName != "Ada Lovelace" ||
		m.vars["TeamName"] != "ARTLAB · Tasarım & Sanat" || m.vars["LeaderName"] != "Fatih Naz" || len(m.vars) != 5 {
		t.Fatalf("sent %+v", m)
	}
}

// Every try of a change names the same change, whichever core makes it. One
// SkyNotify already took under other words (its answer was lost, a name
// changed) is sent: the person has it.
func TestNotificationRetriesTheSameChange(t *testing.T) {
	t.Parallel()
	f := newNotificationFixture(t)
	f.change(t, "/UYELER/ARGE/WEBLAB", true, "")
	id := f.queue.Snapshot()[0].ID
	f.mail.err = &mail.SendError{}
	if report := f.pass(t); report.Failed != 1 {
		t.Fatalf("no answer: %+v", report)
	}
	f.clock.now = f.clock.now.Add(RetryFirst)
	f.svc = f.core(t, true)
	f.mail.err = &mail.SendError{Status: http.StatusUnprocessableEntity, Code: "notification.idempotency_key_reused"}
	if report := f.pass(t); report.Sent != 1 || report.Rejected != 0 || len(f.queue.Snapshot()) != 0 {
		t.Fatalf("key reused: %+v left %+v", report, f.queue.Snapshot())
	}
	if len(f.mail.tried) != 2 || f.mail.tried[0] != id || f.mail.tried[1] != id {
		t.Fatalf("tried %v, want %s twice", f.mail.tried, id)
	}
}

// SkyNotify took the change and its answer was lost; before the next try the
// Team moves under a Privileged root, so the type is another. The key is still
// the change's: SkyNotify answers that it was used, nothing goes a second time
// and the change is done with as sent.
func TestNotificationOfAGroupWhoseKindChangedIsNotSentTwice(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	taken := map[string]string{} // body by Idempotency-Key
	var types, keys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(raw, &body)
		key := r.Header.Get("Idempotency-Key")
		mu.Lock()
		defer mu.Unlock()
		types, keys = append(types, body.Type), append(keys, key)
		first, used := taken[key]
		switch {
		case !used:
			taken[key] = string(raw)
			if len(taken) == 1 {
				panic(http.ErrAbortHandler) // taken, and no answer
			}
		case first != string(raw):
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(w, `{"code":"notification.idempotency_key_reused"}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)
	f := newFixture(t)
	const group = "8a7f6a8e-3f0b-4c63-9f11-5a3b2c9d1e00"
	groups := fakeGroups{group: {ID: group, Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB"}}
	svc, err := NewService(Config{
		Queue: f.queue, People: f.people, Groups: groups, Now: f.clock.Now, Logger: log.New(io.Discard, "", 0), Notification: true,
		Mail: &mail.SkyNotify{
			BaseURL: srv.URL, HTTP: srv.Client(), Tokens: mail.StaticToken("tok"), Logger: log.New(io.Discard, "", 0),
			TeamMembershipTemplateKey: mail.DefaultTeamMembershipTemplateKey, RoleMembershipTemplateKey: mail.DefaultRoleMembershipTemplateKey,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.svc = svc
	f.svc.MembershipChanged(context.Background(), identity.MembershipChange{UserID: f.ada, Group: groups[group], Added: true})
	id := f.queue.Snapshot()[0].ID
	if report := f.pass(t); report.Failed != 1 || len(f.queue.Snapshot()) != 1 {
		t.Fatalf("answer lost: %+v", report)
	}

	groups[group] = identity.Group{ID: group, Name: "WEBLAB", Path: "/UYELER/YK/WEBLAB"}
	f.clock.now = f.clock.now.Add(RetryFirst)
	if report := f.pass(t); report.Sent != 1 || report.Rejected != 0 || len(f.queue.Snapshot()) != 0 {
		t.Fatalf("moved: %+v left %+v", report, f.queue.Snapshot())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(types) != 2 || types[0] != mail.DefaultTeamMembershipTemplateKey || types[1] != mail.DefaultRoleMembershipTemplateKey {
		t.Fatalf("types %v", types)
	}
	if want := "core:membership:" + id.String() + ":v1"; keys[0] != want || keys[1] != want || len(taken) != 1 {
		t.Fatalf("keys %v, want %s twice; %d taken", keys, want, len(taken))
	}
}

func TestNotificationWaitsForItsType(t *testing.T) {
	t.Parallel()
	f := newNotificationFixture(t)
	f.change(t, "/UYELER/ARGE", true, "")
	f.mail.err = &mail.SendError{Status: http.StatusUnprocessableEntity, Code: "notification.type_unknown"}
	if report := f.pass(t); report.Failed != 1 || len(f.queue.Snapshot()) != 1 {
		t.Fatalf("type unknown: %+v", report)
	}
	f.clock.now = f.clock.now.Add(RetryFirst)
	f.mail.err = nil
	if report := f.pass(t); report.Sent != 1 || len(f.mail.sent) != 1 || len(f.queue.Snapshot()) != 0 {
		t.Fatalf("seeded: %+v", report)
	}
}

// Changes waiting when the switch turns go once each, the new way.
func TestNotificationTurnedOnWhileChangesWait(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.change(t, "/UYELER/ARGE/WEBLAB", true, "")
	f.change(t, "/UYELER/YK", true, "")
	f.svc = f.core(t, true)
	if report := f.pass(t); report.Sent != 2 || len(f.mail.sent) != 2 || len(f.queue.Snapshot()) != 0 {
		t.Fatalf("report %+v sent %+v", report, f.mail.sent)
	}
	for _, m := range f.mail.sent {
		if m.sub != f.ada {
			t.Fatalf("by address: %+v", m)
		}
	}
	if report := f.pass(t); report.any() {
		t.Fatalf("again: %+v", report)
	}
}

// The inbox needs no address: a person without one is told there. A service
// account, and whoever is inactive, still is not.
func TestNotificationWithoutAnAddress(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		recipient Recipient
		skip      SkipReason
		on        bool
		sent      int
	}{
		{"a person", Recipient{FullName: "Ada Lovelace"}, SkipNoEmail, true, 1},
		{"a person, switch off", Recipient{FullName: "Ada Lovelace"}, SkipNoEmail, false, 0},
		{"a service account", Recipient{ServiceAccount: true}, SkipNoEmail, true, 0},
		{"inactive", Recipient{}, SkipInactive, true, 0},
	} {
		f := newFixture(t)
		f.svc = f.core(t, tc.on)
		f.people.recipients[f.ada], f.people.skip[f.ada] = tc.recipient, tc.skip
		f.change(t, "/UYELER/ARGE/WEBLAB", true, f.fatih.String())
		report := f.pass(t)
		if report.Sent != tc.sent || report.Skipped != 1-tc.sent || len(f.queue.Snapshot()) != 0 {
			t.Errorf("%s: %+v", tc.name, report)
		}
		if tc.sent == 1 && (f.mail.sent[0].recipient != "" || f.mail.sent[0].fullName != "Ada Lovelace") {
			t.Errorf("%s: sent %+v", tc.name, f.mail.sent[0])
		}
	}
}

// A person's own change is not told to them, but for a Privileged Group's.
func TestNotificationLeavesOutAPersonsOwnChange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		path   string
		on     bool
		silent bool
	}{
		{"/UYELER/ARGE/WEBLAB", true, true},
		{"/UYELER/ARGE/WEBLAB/LIDERLER", true, true},
		{"/UYELER/ARGE", true, true},
		{"/UYELER/YK", true, false},
		{"/UYELER/DK/UYE", true, false},
		{"/ADMIN", true, false},
		{"/UYELER/ARGE/WEBLAB", false, false},
	} {
		for _, added := range []bool{true, false} {
			f := newFixture(t)
			f.svc = f.core(t, tc.on)
			f.change(t, tc.path, added, f.ada.String())
			report := f.pass(t)
			if (len(f.mail.sent) == 0) != tc.silent || (report.Skipped == 1) != tc.silent || len(f.queue.Snapshot()) != 0 {
				t.Errorf("%s on=%t added=%t: %+v", tc.path, tc.on, added, report)
			}
			if tc.silent && !strings.Contains(f.svc.Prometheus(), `skylab_team_membership_mail_total{outcome="skipped_self"} 1`) {
				t.Errorf("%s: metrics\n%s", tc.path, f.svc.Prometheus())
			}
		}
	}
	// A change without an actor (core's own job) is nobody's own.
	f := newNotificationFixture(t)
	f.change(t, "/UYELER/ARGE/WEBLAB", false, "")
	if report := f.pass(t); report.Sent != 1 {
		t.Fatalf("no actor: %+v", report)
	}
}

// A person who leaves by themselves while "you were added" waits, tried once
// already, is not told they were added; removed by someone after joining by
// themselves, they are told.
func TestNotificationOwnChangeStillSupersedes(t *testing.T) {
	t.Parallel()
	f := newNotificationFixture(t)
	f.change(t, "/UYELER/ARGE/WEBLAB", true, f.fatih.String())
	f.mail.err = &mail.SendError{Status: http.StatusServiceUnavailable}
	f.pass(t)
	f.mail.err = nil
	f.clock.now = f.clock.now.Add(RetryFirst)
	f.change(t, "/UYELER/ARGE/WEBLAB", false, f.ada.String())
	if report := f.pass(t); report.Sent != 0 || report.Skipped != 1 || len(f.queue.Snapshot()) != 0 {
		t.Fatalf("left by themselves: %+v left %+v", report, f.queue.Snapshot())
	}

	g := newNotificationFixture(t)
	g.change(t, "/UYELER/ARGE/WEBLAB", true, g.ada.String())
	g.pass(t)
	g.change(t, "/UYELER/ARGE/WEBLAB", false, g.fatih.String())
	if report := g.pass(t); report.Sent != 1 || g.mail.sent[0].vars["Action"] != "removed" {
		t.Fatalf("removed by another: %+v %+v", report, g.mail.sent)
	}
}

// Added and removed before anything went is nothing to tell; many people
// added to one Group are each told once, and nobody else is.
func TestNotificationsOfManyChanges(t *testing.T) {
	t.Parallel()
	f := newNotificationFixture(t)
	f.change(t, "/UYELER/ARGE/WEBLAB", true, f.fatih.String())
	f.change(t, "/UYELER/ARGE/WEBLAB", false, f.fatih.String())
	if report := f.pass(t); report.any() || len(f.mail.tried) != 0 {
		t.Fatalf("cancelled out: %+v", report)
	}
	people := map[uuid.UUID]int{}
	for range 20 {
		id := uuid.New()
		people[id] = 0
		f.people.recipients[id] = Recipient{Email: "x@example.test"}
		for range 2 {
			f.svc.MembershipChanged(context.Background(), identity.MembershipChange{
				UserID: id, Group: identity.Group{Path: "/UYELER/ARGE/WEBLAB"}, Added: true, ActorID: f.fatih.String(),
			})
		}
	}
	f.pass(t)
	if len(f.mail.sent) != len(people) {
		t.Fatalf("%d sent to %d people", len(f.mail.sent), len(people))
	}
	for _, m := range f.mail.sent {
		if n, ok := people[m.sub]; !ok || n != 0 {
			t.Fatalf("%s told %d times (added %t)", m.sub, n+1, ok)
		}
		people[m.sub]++
	}
}
