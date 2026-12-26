package certificate_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/mail"
)

const (
	byAddress      = "/v1/mail_tasks/single"
	asNotification = "/v1/notifications"
)

// post is one request a fake SkyNotify got.
type post struct {
	path, key, serial, sub string
	files                  int
}

// fakeSkyNotify is core's real client on a fake SkyNotify. on stands for
// CERTIFICATE_NOTIFICATION, so a test can turn it while mails wait.
type fakeSkyNotify struct {
	*mail.SkyNotify
	on     atomic.Bool
	mu     sync.Mutex
	posts  []post
	status int
	code   string
}

func (f *fakeSkyNotify) CertificateNotifiable() bool {
	return f.on.Load() && f.SkyNotify.CertificateNotifiable()
}

// answer sets what it says next; status 0 takes the request and loses the
// answer.
func (f *fakeSkyNotify) answer(status int, code string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.code = status, code
}

// take returns the requests since the last take.
func (f *fakeSkyNotify) take() []post {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.posts
	f.posts = nil
	return out
}

func newFakeSkyNotify(t *testing.T) *fakeSkyNotify {
	t.Helper()
	f := &fakeSkyNotify{status: http.StatusCreated}
	f.on.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Variables   map[string]any `json:"variables"`
			Task        map[string]any `json:"body_variables"`
			Recipients  []struct{ Sub string }
			Attachments []json.RawMessage `json:"attachments"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		got := post{path: r.URL.Path, key: r.Header.Get("Idempotency-Key"), files: len(body.Attachments)}
		if got.path == asNotification {
			got.serial, _ = body.Variables["Serial"].(string)
			got.sub = body.Recipients[0].Sub
		} else {
			got.serial, _ = body.Task["Serial"].(string)
		}
		f.mu.Lock()
		f.posts = append(f.posts, got)
		status, code := f.status, f.code
		f.mu.Unlock()
		if status == 0 {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": code})
	}))
	t.Cleanup(srv.Close)
	f.SkyNotify = &mail.SkyNotify{BaseURL: srv.URL, CertificateTemplateKey: mail.DefaultCertificateTemplateKey, Tokens: mail.StaticToken("t"), HTTP: srv.Client()}
	return f
}

// wantPosts sends what is due and checks that each of n mails went once on
// path.
func (f mailFixture) wantPosts(t *testing.T, sky *fakeSkyNotify, what, path string, n int) []post {
	t.Helper()
	f.store.MakeMailsDue()
	f.process(t)
	got := sky.take()
	if len(got) != n {
		t.Fatalf("%s: %d requests, want %d: %+v", what, len(got), n, got)
	}
	for _, p := range got {
		if p.path != path || p.serial == "" || (p.sub != "") != (path == asNotification) {
			t.Fatalf("%s: %+v, want %s", what, p, path)
		}
	}
	return got
}

func (f mailFixture) wantStatus(t *testing.T, what, status, code string) {
	t.Helper()
	for serial, state := range f.states(t) {
		if state.Status != status || state.ErrorCode != code {
			t.Fatalf("%s: %s %+v, want %s %q", what, serial, state, status, code)
		}
	}
}

// On, an account's certificate goes as a Notification to its owner, with
// its PDF or without; off, by address as before.
func TestCertificateNotification(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		opts  certificate.Options
		path  string
		files int
	}{
		{"off", certificate.Options{MailPDF: true}, byAddress, 1},
		{"on", certificate.Options{MailNotification: true}, asNotification, 0},
		{"on with the PDF", certificate.Options{MailNotification: true, MailPDF: true}, asNotification, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sky := newFakeSkyNotify(t)
			f := mailSetupWith(t, sky, &recRender{}, tc.opts)
			owners := map[string]string{}
			for _, c := range f.certs {
				owners[c.Serial] = c.OwnerID.String()
			}
			for _, p := range f.wantPosts(t, sky, tc.name, tc.path, 2) {
				if p.files != tc.files || (tc.path == asNotification && p.sub != owners[p.serial]) {
					t.Fatalf("%+v", p)
				}
			}
			f.wantStatus(t, tc.name, certificate.MailSent, "")
		})
	}
}

// A certificate with no owner is a guest's: by address, on or off.
func TestCertificateNotificationGuestStaysAMail(t *testing.T) {
	t.Parallel()
	sky := newFakeSkyNotify(t)
	f := mailSetupWith(t, sky, &recRender{}, certificate.Options{MailNotification: true})
	f.wantPosts(t, sky, "members", asNotification, 2)
	guest, err := f.store.Create(t.Context(), certificate.Certificate{EventID: f.event.ID, TicketID: uuid.New(), Serial: "GUEST", RecipientName: "Ayşe Yılmaz", RecipientEmail: "ayse@example.com"}, []byte("%PDF"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.EnqueueMail(t.Context(), certificate.Mail{ID: uuid.New(), CertificateID: guest.ID, EventID: f.event.ID, Reason: certificate.MailReasonIssued}); err != nil {
		t.Fatal(err)
	}
	f.wantPosts(t, sky, "guest", byAddress, 1)
}

// While SkyNotify does not know the type, or its text, the mail waits. It
// then goes the way the switch says: nothing was taken under its key.
func TestCertificateNotificationWaitsForTheType(t *testing.T) {
	t.Parallel()
	for _, refusal := range []struct {
		status     int
		code, kept string
	}{
		{http.StatusUnprocessableEntity, "notification.type_unknown", "skynotify_422"},
		{http.StatusConflict, "notification.inbox_variant_missing", "skynotify_409"},
	} {
		for _, turnedOff := range []bool{false, true} {
			sky := newFakeSkyNotify(t)
			f := mailSetupWith(t, sky, &recRender{}, certificate.Options{MailNotification: true})
			sky.answer(refusal.status, refusal.code)
			first := f.wantPosts(t, sky, "refused", asNotification, 2)
			f.wantStatus(t, "refused", certificate.MailQueued, refusal.kept)
			sky.answer(http.StatusCreated, "")
			sky.on.Store(!turnedOff)
			path := asNotification
			if turnedOff {
				path = byAddress
			}
			again := f.wantPosts(t, sky, "later", path, 2)
			if keysOf(first) != keysOf(again) {
				t.Fatalf("keys %v, then %v", first, again)
			}
			f.wantStatus(t, "later", certificate.MailSent, "")
		}
	}
}

func keysOf(posts []post) [2]string {
	a, b := posts[0].key, posts[1].key
	return [2]string{min(a, b), max(a, b)}
}

// A mail whose try may have been taken keeps its way when the switch turns,
// either way, and its key: SkyNotify answers it with the first try's answer
// and mails nothing twice.
func TestCertificateNotificationKeepsAMailsWay(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		sky := newFakeSkyNotify(t)
		sky.on.Store(on)
		f := mailSetupWith(t, sky, &recRender{}, certificate.Options{MailNotification: true})
		path := byAddress
		if on {
			path = asNotification
		}
		sky.answer(0, "")
		first := f.wantPosts(t, sky, "answer lost", path, 2)
		f.wantStatus(t, "answer lost", certificate.MailQueued, "skynotify_unreachable")
		sky.answer(http.StatusCreated, "")
		sky.on.Store(!on)
		if again := f.wantPosts(t, sky, "after the switch", path, 2); keysOf(first) != keysOf(again) {
			t.Fatalf("keys %v, then %v", first, again)
		}
		f.wantStatus(t, "after the switch", certificate.MailSent, "")
	}
}

// SkyNotify took the mail with an earlier body: it went.
func TestCertificateNotificationKeyReusedIsSent(t *testing.T) {
	t.Parallel()
	sky := newFakeSkyNotify(t)
	f := mailSetupWith(t, sky, &recRender{}, certificate.Options{MailNotification: true})
	sky.answer(http.StatusUnprocessableEntity, "notification.idempotency_key_reused")
	f.wantPosts(t, sky, "reused", asNotification, 2)
	f.wantStatus(t, "reused", certificate.MailSent, "")
}

// A revoked certificate's waiting mail is cancelled: neither mail nor inbox.
func TestCertificateNotificationRevokedMeanwhile(t *testing.T) {
	t.Parallel()
	sky := newFakeSkyNotify(t)
	f := mailSetupWith(t, sky, &recRender{}, certificate.Options{MailNotification: true})
	if err := f.svc.Revoke(t.Context(), f.leader, f.certs[0].Serial); err != nil {
		t.Fatal(err)
	}
	if got := f.wantPosts(t, sky, "revoked", asNotification, 1); got[0].serial == f.certs[0].Serial {
		t.Fatalf("a revoked certificate was told: %+v", got)
	}
}

// "Yeniden gönder" for one person arrives again, in the inbox too, under a
// new key. An Event-wide resend mails everyone and writes no second item for
// whoever has one.
func TestCertificateNotificationResend(t *testing.T) {
	t.Parallel()
	sky := newFakeSkyNotify(t)
	f := mailSetupWith(t, sky, &recRender{}, certificate.Options{MailNotification: true})
	issued := f.wantPosts(t, sky, "issued", asNotification, 2)

	if _, err := f.svc.ResendMail(t.Context(), f.leader, f.certs[0].Serial, ""); err != nil {
		t.Fatal(err)
	}
	one := f.wantPosts(t, sky, "one", asNotification, 1)
	if one[0].serial != f.certs[0].Serial || one[0].key == issued[0].key || one[0].key == issued[1].key {
		t.Fatalf("resent %+v after %+v", one, issued)
	}

	if _, err := f.svc.ResendEventMails(t.Context(), f.leader, f.event.ID, certificate.ResendAll); err != nil {
		t.Fatal(err)
	}
	sky.answer(http.StatusBadRequest, "validation.error")
	f.wantPosts(t, sky, "all", byAddress, 2)
	sky.answer(http.StatusCreated, "")
	if _, err := f.svc.ResendEventMails(t.Context(), f.leader, f.event.ID, certificate.ResendFailed); err != nil {
		t.Fatal(err)
	}
	f.wantPosts(t, sky, "failed", byAddress, 2)
}

// Certificates mailed before the switch have nothing in the inbox: an
// Event-wide resend tells them there.
func TestCertificateNotificationResendAllAfterTheSwitch(t *testing.T) {
	t.Parallel()
	sky := newFakeSkyNotify(t)
	sky.on.Store(false)
	f := mailSetupWith(t, sky, &recRender{}, certificate.Options{MailNotification: true})
	f.wantPosts(t, sky, "before", byAddress, 2)
	sky.on.Store(true)
	if _, err := f.svc.ResendEventMails(t.Context(), f.leader, f.event.ID, certificate.ResendAll); err != nil {
		t.Fatal(err)
	}
	f.wantPosts(t, sky, "all", asNotification, 2)
}
