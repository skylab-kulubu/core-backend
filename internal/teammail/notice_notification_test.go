package teammail

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
)

type noticeCall struct {
	path, key, sub string
	body           struct {
		Type       string `json:"type"`
		Recipients []struct {
			Sub   string `json:"sub"`
			Email string `json:"email"`
			Name  string `json:"name"`
		} `json:"recipients"`
		Variables map[string]string `json:"variables"`
		Source    struct {
			Kind string `json:"kind"`
			Ref  string `json:"ref"`
		} `json:"source"`
	}
}

// notifies turns f's Notifications on, to a SkyNotify that answers the first
// calls with codes (422), then 201.
func (f *noticeFixture) notifies(t *testing.T, codes ...string) *[]noticeCall {
	t.Helper()
	var calls []noticeCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := noticeCall{path: r.URL.Path, key: r.Header.Get("Idempotency-Key")}
		if err := json.NewDecoder(r.Body).Decode(&c.body); err != nil {
			t.Error(err)
		}
		if len(c.body.Recipients) == 1 {
			c.sub = c.body.Recipients[0].Sub
		}
		calls = append(calls, c)
		if len(codes) >= len(calls) {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(w, `{"code":"`+codes[len(calls)-1]+`"}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)
	f.svc.notification = true
	f.people.recipients[f.svcAccount] = Recipient{ServiceAccount: true}
	f.svc.notice.Mail = &mail.SkyNotify{BaseURL: srv.URL, HTTP: srv.Client(), Tokens: mail.StaticToken("t"),
		Logger: log.New(io.Discard, "", 0), PrivilegeNoticeTemplateKey: mail.DefaultPrivilegeNoticeTemplateKey}
	return &calls
}

func noticeSubs(calls []noticeCall) []string {
	var out []string
	for _, c := range calls {
		out = append(out, c.sub)
	}
	slices.Sort(out)
	return out
}

func sortedIDs(ids ...uuid.UUID) []string {
	var out []string
	for _, id := range ids {
		out = append(out, id.String())
	}
	slices.Sort(out)
	return out
}

// Each recipient of a privilege notice gets a Notification of their own; the
// person changed and the one who made the change get none, whatever the
// change is.
func TestPrivilegeNoticesGoAsNotifications(t *testing.T) {
	t.Parallel()
	yk := identity.Group{ID: "g-yk", Name: "YK", Path: "/UYELER/YK"}
	for change, make := range map[string]func(f *noticeFixture){
		"member-added": func(f *noticeFixture) {
			f.svc.MembershipChanged(t.Context(), identity.MembershipChange{UserID: f.ada, Group: yk, Added: true, ActorID: f.act.String()})
		},
		"member-removed": func(f *noticeFixture) {
			f.svc.MembershipChanged(t.Context(), identity.MembershipChange{UserID: f.ada, Group: yk, ActorID: f.act.String()})
		},
		"roles-changed": func(f *noticeFixture) {
			f.svc.GroupRolesChanged(t.Context(), identity.GroupRolesChange{Group: yk, ActorID: f.act.String(),
				Added: []identity.ClientRole{{ClientID: "core", Role: "groups:manage"}}})
		},
	} {
		f := newNoticeFixture(t)
		calls := f.notifies(t)
		make(f)
		f.pass(t)
		want := sortedIDs(f.root, f.fatih, f.can)
		if change == "roles-changed" {
			want = sortedIDs(f.root, f.fatih)
		}
		if got := noticeSubs(*calls); !slices.Equal(got, want) {
			t.Fatalf("%s: told %v, want %v", change, got, want)
		}
		for _, c := range *calls {
			if c.path != "/v1/notifications" || c.body.Type != "club.privilege-change" || c.body.Source.Kind != "privilege_notice" ||
				c.key != "core:privilege_notice:"+c.body.Source.Ref+":v1" || c.body.Recipients[0].Email == "" || c.body.Recipients[0].Name == "" {
				t.Errorf("%s: %+v", change, c)
			}
			if c.body.Variables["Change"] != change || c.body.Variables["GroupName"] != "YK · Yönetim Kurulu" || len(c.body.Variables) != 11 {
				t.Errorf("%s: variables %v", change, c.body.Variables)
			}
		}
		if len(f.queue.Snapshot()) != 0 {
			t.Errorf("%s: left %+v", change, f.queue.Snapshot())
		}
	}
}

// A type SkyNotify does not know yet keeps the notice; its next try has the
// same key, and a key SkyNotify already took is a notice that went.
func TestAPrivilegeNoticeIsTriedUnderOneKey(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	f.rosters.trees["/ADMIN"], f.rosters.trees["/UYELER/YK"] = []uuid.UUID{f.root}, nil
	calls := f.notifies(t, "notification.type_unknown", "notification.idempotency_key_reused")
	f.svc.MembershipChanged(t.Context(), identity.MembershipChange{UserID: f.ada, Group: identity.Group{Path: "/UYELER/YK"}, Added: true})
	if report := f.pass(t); report.Notices.Failed != 1 || len(f.queue.Snapshot()) != 1 {
		t.Fatalf("type unknown: %+v", report.Notices)
	}
	f.clock.now = f.clock.now.Add(RetryFirst)
	if report := f.pass(t); report.Notices.Sent != 1 || report.Notices.Rejected != 0 || len(f.queue.Snapshot()) != 0 {
		t.Fatalf("key reused: %+v", report.Notices)
	}
	if len(*calls) != 2 || (*calls)[0].key != (*calls)[1].key || !strings.HasPrefix((*calls)[0].key, "core:privilege_notice:") {
		t.Fatalf("calls %+v", *calls)
	}
}

// The inbox needs no address: an administrator without one is told there; a
// service account is not.
func TestAPrivilegeNoticeWithoutAnAddress(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	f.rosters.trees["/ADMIN"], f.rosters.trees["/UYELER/YK"] = []uuid.UUID{f.root, f.svcAccount}, nil
	f.people.recipients[f.root], f.people.skip[f.root] = Recipient{FullName: "Root"}, SkipNoEmail
	calls := f.notifies(t)
	f.svc.MembershipChanged(t.Context(), identity.MembershipChange{UserID: f.ada, Group: identity.Group{Path: "/UYELER/YK"}, Added: true})
	if report := f.pass(t); report.Notices.Sent != 1 || report.Notices.Skipped != 1 {
		t.Fatalf("report %+v", report.Notices)
	}
	if len(*calls) != 1 || (*calls)[0].sub != f.root.String() || (*calls)[0].body.Recipients[0].Email != "" {
		t.Fatalf("calls %+v", *calls)
	}
}
