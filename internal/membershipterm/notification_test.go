package membershipterm

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
)

// keepingQueue puts a retried mail back and knows the terms of a list.
type keepingQueue struct {
	mailQueue
	terms   map[uuid.UUID]Term
	retried int
}

func (q *keepingQueue) Get(_ context.Context, id uuid.UUID) (Term, error) {
	t, ok := q.terms[id]
	if !ok {
		return Term{}, ErrNotFound
	}
	return t, nil
}

func (q *keepingQueue) Retry(_ context.Context, m Mail, _ time.Time) error {
	q.retried++
	m.Attempts++
	q.waiting = append(q.waiting, m)
	return nil
}

// notificationPeople are the recipients by id; anyone else is Ada.
type notificationPeople struct {
	recipient teammail.Recipient
	skip      teammail.SkipReason
}

func (p notificationPeople) Recipient(context.Context, uuid.UUID) (teammail.Recipient, teammail.SkipReason, error) {
	return p.recipient, p.skip, nil
}
func (notificationPeople) DisplayName(context.Context, uuid.UUID) string { return "Grace Hopper" }

type notificationCall struct {
	path, key string
	body      map[string]any
}

// notifying is a service whose mails go to a SkyNotify that answers with
// answers in turn, then 201.
func notifying(t *testing.T, queue *keepingQueue, people teammail.People, on bool, answers ...string) (*Service, *[]notificationCall) {
	t.Helper()
	var calls []notificationCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := notificationCall{path: r.URL.Path, key: r.Header.Get("Idempotency-Key")}
		_ = json.NewDecoder(r.Body).Decode(&c.body)
		calls = append(calls, c)
		if len(answers) >= len(calls) {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(w, `{"code":"`+answers[len(calls)-1]+`"}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)
	dir := identity.NewMemory()
	dir.PutGroup(identity.Group{ID: "yk", Name: "YK", Path: "/UYELER/YK", Attributes: map[string]string{"display_name_tr": "Yönetim Kurulu"}})
	dir.PutGroup(identity.Group{ID: "weblab", Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB", Attributes: map[string]string{"display_name_tr": "Web Geliştirme"}})
	dir.PutGroup(identity.Group{ID: "weblab-l", Name: "LIDERLER", Path: "/UYELER/ARGE/WEBLAB/LIDERLER"})
	now := time.Date(2027, 5, 17, 9, 0, 0, 0, time.UTC)
	return &Service{config: Config{
		Store: queue, People: people, Directory: dir, Rules: DefaultRules(), Notification: on,
		Mail: &mail.SkyNotify{BaseURL: srv.URL, HTTP: srv.Client(), Tokens: mail.StaticToken("t"), Logger: log.New(io.Discard, "", 0),
			ManagementTermTemplateKey: mail.DefaultManagementTermTemplateKey},
	}, now: func() time.Time { return now }, outcomes: map[string]int64{}}, &calls
}

var ada = notificationPeople{recipient: teammail.Recipient{Email: "ada@example.test", FullName: "Ada Lovelace"}}

// Every notice goes as one Notification to one person, keyed by its row, with
// every variable, and names a Leader group by its Team, never by its path.
func TestEachNoticeGoesAsANotification(t *testing.T) {
	t.Parallel()
	recipient, other := uuid.New(), uuid.New()
	ends := time.Date(2027, 5, 31, 20, 59, 59, 0, time.UTC)
	term := Term{ID: uuid.New(), UserID: other, GroupPath: "/UYELER/ARGE/WEBLAB/LIDERLER", EndsAt: &ends}
	none := map[string]any{"DaysLeft": "", "Self": "no", "SubjectName": "", "GroupName": "", "GroupId": "", "TeamName": "", "Role": "", "EndsAt": "", "Count": "", "Items": ""}
	for name, tc := range map[string]struct {
		mail Mail
		want map[string]any
	}{
		"the holder of YK": {
			Mail{Notice: NoticeWarning14d, SubjectID: &recipient, GroupPath: "/UYELER/YK", EndsAt: &ends},
			map[string]any{"Notice": "warning", "DaysLeft": "14", "Self": "yes", "SubjectName": "Ada Lovelace", "GroupName": "YK · Yönetim Kurulu", "GroupId": "yk", "Role": "board", "EndsAt": "31.05.2027"},
		},
		"a Leader's, to someone over them": {
			Mail{Notice: NoticeWarning1d, SubjectID: &other, GroupPath: "/UYELER/ARGE/WEBLAB/LIDERLER", EndsAt: &ends},
			map[string]any{"Notice": "warning", "DaysLeft": "1", "SubjectName": "Grace Hopper", "GroupName": "WEBLAB · Web Geliştirme (lider)", "TeamName": "WEBLAB · Web Geliştirme", "GroupId": "weblab-l", "Role": "team-leaders", "EndsAt": "31.05.2027"},
		},
		"the expired list": {
			Mail{Notice: NoticeExpiredList, TermIDs: []uuid.UUID{term.ID}},
			map[string]any{"Notice": "expired-list", "Count": "1", "Items": "Grace Hopper · WEBLAB · Web Geliştirme (lider) · 31.05.2027"},
		},
		"the weekly summary": {
			Mail{Notice: NoticeWeeklySummary, Summary: []GroupCount{{GroupID: "yk", Path: "/UYELER/YK", Count: 2}}},
			map[string]any{"Notice": "weekly-summary", "Count": "2", "Items": "YK · Yönetim Kurulu: 2"},
		},
	} {
		m := tc.mail
		m.ID, m.RecipientID = uuid.New(), recipient
		queue := &keepingQueue{mailQueue: mailQueue{waiting: []Mail{m}}, terms: map[uuid.UUID]Term{term.ID: term}}
		svc, calls := notifying(t, queue, ada, true)
		if _, err := svc.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(*calls) != 1 || svc.outcomes["sent"] != 1 {
			t.Fatalf("%s: calls %v outcomes %v", name, *calls, svc.outcomes)
		}
		vars := map[string]any{}
		for k, v := range none {
			vars[k] = v
		}
		for k, v := range tc.want {
			vars[k] = v
		}
		want := map[string]any{
			"type":       "club.management-term",
			"recipients": []any{map[string]any{"sub": recipient.String(), "email": "ada@example.test", "name": "Ada Lovelace"}},
			"variables":  vars,
			"source":     map[string]any{"kind": "management_term", "ref": m.ID.String()},
		}
		got, _ := json.Marshal((*calls)[0].body)
		wanted, _ := json.Marshal(want)
		if (*calls)[0].path != "/v1/notifications" || (*calls)[0].key != "core:management_term:"+m.ID.String()+":v1" || string(got) != string(wanted) {
			t.Errorf("%s: %s %s\n%s, want\n%s", name, (*calls)[0].path, (*calls)[0].key, got, wanted)
		}
	}
}

// A mail waits while SkyNotify does not know the type, goes again under the
// same key, and one SkyNotify took under other words is sent.
func TestATermNotificationIsTriedUnderOneKey(t *testing.T) {
	t.Parallel()
	queue := &keepingQueue{mailQueue: mailQueue{waiting: []Mail{{ID: uuid.New(), RecipientID: uuid.New(), Notice: NoticeWarning14d, GroupPath: "/UYELER/YK"}}}}
	svc, calls := notifying(t, queue, ada, true, "notification.type_unknown", "notification.idempotency_key_reused")
	if _, err := svc.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 || (*calls)[0].key == "" || (*calls)[0].key != (*calls)[1].key {
		t.Fatalf("calls %+v", *calls)
	}
	if queue.retried != 1 || svc.outcomes["failed"] != 1 || svc.outcomes["sent"] != 1 || svc.outcomes["rejected"] != 0 {
		t.Fatalf("retried %d outcomes %v", queue.retried, svc.outcomes)
	}
}

// The inbox needs no address; a service account has nobody to read it, and by
// address someone without one is skipped as before.
func TestATermNotificationWithoutAnAddress(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		recipient teammail.Recipient
		on        bool
		sent      int
	}{
		"a person":             {teammail.Recipient{FullName: "Ada Lovelace"}, true, 1},
		"a person, switch off": {teammail.Recipient{FullName: "Ada Lovelace"}, false, 0},
		"a service account":    {teammail.Recipient{ServiceAccount: true}, true, 0},
	} {
		queue := &keepingQueue{mailQueue: mailQueue{waiting: []Mail{{ID: uuid.New(), RecipientID: uuid.New(), Notice: NoticeWarning14d, GroupPath: "/UYELER/YK"}}}}
		svc, calls := notifying(t, queue, notificationPeople{tc.recipient, teammail.SkipNoEmail}, tc.on)
		if _, err := svc.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(*calls) != tc.sent || svc.outcomes["skipped_no_email"] != int64(1-tc.sent) {
			t.Errorf("%s: calls %+v outcomes %v", name, *calls, svc.outcomes)
		}
	}
}

// The switch alone decides the way a mail goes: off, by address and nothing to
// the inbox.
func TestATermMailGoesOneWay(t *testing.T) {
	t.Parallel()
	for on, want := range map[bool]string{false: "/v1/mail_tasks/single", true: "/v1/notifications"} {
		queue := &keepingQueue{mailQueue: mailQueue{waiting: []Mail{{ID: uuid.New(), RecipientID: uuid.New(), Notice: NoticeWarning14d, GroupPath: "/UYELER/YK"}}}}
		svc, calls := notifying(t, queue, ada, on)
		if _, err := svc.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(*calls) != 1 || (*calls)[0].path != want {
			t.Errorf("switch %t: %+v, want one %s", on, *calls, want)
		}
	}
}
