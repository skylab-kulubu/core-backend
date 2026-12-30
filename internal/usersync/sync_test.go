package usersync

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

var cutoff = time.Date(2026, 10, 18, 21, 0, 0, 0, time.UTC)

func at(t time.Time) *time.Time { return &t }

// fakeDir is Keycloak's account list.
type fakeDir struct {
	people []identity.Person
	err    error
	reads  int
}

func (d *fakeDir) UsersPage(_ context.Context, first, max int) ([]identity.Person, error) {
	d.reads++
	if d.err != nil {
		return nil, d.err
	}
	if first >= len(d.people) {
		return nil, nil
	}
	end := min(first+max, len(d.people))
	return d.people[first:end], nil
}

// fakeRows is the users table: it also serves Ensure, which opens a row with
// the next Sky number.
type fakeRows struct {
	mu       sync.Mutex
	rows     map[uuid.UUID]*row
	locked   bool
	next     int
	ensures  int
	ensureFn func(id uuid.UUID) error
	// fresh rows were written since the pass began to read Keycloak.
	fresh map[uuid.UUID]bool
	// afterTry runs as a try returns.
	afterTry func()
}

type row struct {
	State
	username string
	// tried is welcome_tried_at, tryID welcome_try_id.
	tried *time.Time
	tryID uuid.UUID
}

func newFakeRows() *fakeRows { return &fakeRows{rows: map[uuid.UUID]*row{}} }

func (r *fakeRows) Lock(context.Context) (func(), bool, error) {
	if r.locked {
		return nil, false, nil
	}
	r.locked = true
	return func() { r.locked = false }, true, nil
}

func (r *fakeRows) States(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]State, error) {
	out := map[uuid.UUID]State{}
	for _, id := range ids {
		if got, ok := r.rows[id]; ok {
			out[id] = got.State
		}
	}
	return out, nil
}

func (r *fakeRows) Now(context.Context) (time.Time, error) { return time.Now(), nil }

func (r *fakeRows) Follow(_ context.Context, id uuid.UUID, p Profile, _ time.Time) (Profile, bool, error) {
	got, ok := r.rows[id]
	if !ok || !got.Active {
		return Profile{}, false, nil
	}
	wrote := false
	follow := func(dst *string, v string) {
		if v != "" && *dst != v && (*dst == "" || !r.fresh[id]) {
			*dst = v
			wrote = true
		}
	}
	follow(&got.Email, p.Email)
	follow(&got.FirstName, p.FirstName)
	follow(&got.LastName, p.LastName)
	follow(&got.SchoolEmail, p.SchoolEmail)
	return got.profile(), wrote, nil
}

func (r *fakeRows) TryWelcome(_ context.Context, id uuid.UUID) (user.User, WelcomeTry, bool, error) {
	if r.afterTry != nil {
		defer r.afterTry()
	}
	got, ok := r.rows[id]
	if !ok || !got.Active || got.Welcomed || got.Email == "" {
		return user.User{}, WelcomeTry{}, false, nil
	}
	try := WelcomeTry{First: got.tried == nil}
	if got.tried == nil {
		got.tried, got.tryID = at(time.Now()), uuid.New()
	}
	try.At, try.ID = *got.tried, got.tryID
	return user.User{ID: id, Email: got.Email, FirstName: got.FirstName, LastName: got.LastName, SkyNumber: got.SkyNumber, Username: got.username}, try, true, nil
}

func (r *fakeRows) MarkWelcome(_ context.Context, id uuid.UUID) error {
	if got, ok := r.rows[id]; ok && !got.Welcomed {
		got.Welcomed, got.tried = true, nil
	}
	return nil
}

func (r *fakeRows) ExpireWelcomeTries(_ context.Context, before time.Time) (int, error) {
	n := 0
	for _, got := range r.rows {
		if !got.Welcomed && got.tried != nil && !got.tried.After(before) {
			got.Welcomed, got.tried = true, nil
			n++
		}
	}
	return n, nil
}

func (r *fakeRows) ForgetWelcomeTry(_ context.Context, id uuid.UUID, at time.Time) error {
	if got, ok := r.rows[id]; ok && !got.Welcomed && got.tried != nil && got.tried.Equal(at) {
		got.tried = nil
	}
	return nil
}

func (r *fakeRows) Ensure(_ context.Context, id uuid.UUID, p user.Profile) (user.User, bool, error) {
	r.ensures++
	if r.ensureFn != nil {
		if err := r.ensureFn(id); err != nil {
			return user.User{}, false, err
		}
	}
	got, ok := r.rows[id]
	created := !ok
	if !ok {
		got = &row{State: State{Email: p.Email, FirstName: p.FirstName, LastName: p.LastName, SchoolEmail: p.SchoolEmail, Active: true}, username: p.Username}
		r.rows[id] = got
	}
	if got.SkyNumber == "" {
		r.next++
		got.SkyNumber = fmt.Sprintf("SKY-%07d", r.next)
	}
	return user.User{ID: id, Email: got.Email, FirstName: got.FirstName, LastName: got.LastName, SchoolEmail: got.SchoolEmail, SkyNumber: got.SkyNumber}, created, nil
}

type fakeMailer struct {
	outcome mail.WelcomeOutcome
	sent    []user.User
	keys    []string
	// during runs inside the send, with the send's context.
	during func(ctx context.Context)
}

func (m *fakeMailer) Welcome(ctx context.Context, key string, u user.User) mail.WelcomeOutcome {
	if m.during != nil {
		m.during(ctx)
	}
	m.sent = append(m.sent, u)
	m.keys = append(m.keys, key)
	if m.outcome == "" {
		return mail.WelcomeSent
	}
	return m.outcome
}

func person(created *time.Time) identity.Person {
	id := uuid.New()
	return identity.Person{ID: id, Email: id.String()[:8] + "@example.com", FirstName: "Ada", LastName: "Lovelace",
		Username: "ada." + id.String()[:4], Enabled: true, CreatedAt: created}
}

func worker(dir *fakeDir, rows *fakeRows, mailer Mailer) *Worker {
	w := New(dir, rows, rows, mailer, Config{Enabled: true, Interval: time.Minute, WelcomeSince: cutoff}, nil)
	w.pageDelay, w.opDelay = 0, 0
	return w
}

// A person Keycloak has and core does not gets a row and a Sky number, and
// the Welcome mail when Keycloak created the account since the cutoff.
func TestPassOpensMissingRowsAndWelcomesNewAccounts(t *testing.T) {
	t.Parallel()
	recent := person(at(cutoff.Add(time.Hour)))
	old := person(at(cutoff.Add(-time.Hour)))
	undated := person(nil)
	dir := &fakeDir{people: []identity.Person{recent, old, undated}}
	rows := newFakeRows()
	mailer := &fakeMailer{}

	report, err := worker(dir, rows, mailer).Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Created != 3 || report.Seen != 3 || report.Welcome[mail.WelcomeSent] != 1 {
		t.Fatalf("report %+v", report)
	}
	for _, p := range []identity.Person{recent, old, undated} {
		if got := rows.rows[p.ID]; got == nil || got.SkyNumber == "" {
			t.Fatalf("%s: row %+v", p.Username, got)
		}
	}
	if len(mailer.sent) != 1 || mailer.sent[0].ID != recent.ID || mailer.sent[0].SkyNumber == "" || mailer.sent[0].Username != recent.Username {
		t.Fatalf("sent %+v", mailer.sent)
	}
	if !rows.rows[recent.ID].Welcomed || rows.rows[old.ID].Welcomed || rows.rows[undated.ID].Welcomed {
		t.Fatal("only the sent mail marks its row")
	}

	// A second pass changes nothing and sends nothing again.
	report, err = worker(dir, rows, mailer).Pass(context.Background())
	if err != nil || report.changed() || len(mailer.sent) != 1 {
		t.Fatalf("second pass %+v %v, sent %d", report, err, len(mailer.sent))
	}
}

// However the row was opened (a first request, the admin list), an owed
// mail goes once the row is unmarked; a marked row gets none.
func TestPassWelcomesUnmarkedRowsOnce(t *testing.T) {
	t.Parallel()
	opened := person(at(cutoff.Add(time.Minute)))
	welcomed := person(at(cutoff.Add(time.Minute)))
	rows := newFakeRows()
	rows.rows[opened.ID] = &row{State: State{Email: opened.Email, FirstName: "Ada", LastName: "Lovelace", SkyNumber: "SKY-0000100", Active: true}}
	rows.rows[welcomed.ID] = &row{State: State{Email: welcomed.Email, FirstName: "Ada", LastName: "Lovelace", SkyNumber: "SKY-0000101", Active: true, Welcomed: true}}
	mailer := &fakeMailer{}

	if _, err := worker(&fakeDir{people: []identity.Person{opened, welcomed}}, rows, mailer).Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(mailer.sent) != 1 || mailer.sent[0].ID != opened.ID || rows.ensures != 0 {
		t.Fatalf("sent %+v, ensures %d", mailer.sent, rows.ensures)
	}
}

// A row a first request opened without an e-mail (Account Center's token
// carries none) gets the address and names from Keycloak, and then its
// Welcome mail.
func TestPassFillsBlanksThenWelcomes(t *testing.T) {
	t.Parallel()
	p := person(at(cutoff.Add(time.Hour)))
	rows := newFakeRows()
	rows.rows[p.ID] = &row{State: State{SkyNumber: "SKY-0000007", Active: true}}
	mailer := &fakeMailer{}

	report, err := worker(&fakeDir{people: []identity.Person{p}}, rows, mailer).Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := rows.rows[p.ID]
	if report.Filled != 1 || got.Email != p.Email || got.FirstName != "Ada" || got.LastName != "Lovelace" {
		t.Fatalf("report %+v row %+v", report, got.State)
	}
	if len(mailer.sent) != 1 || mailer.sent[0].Email != p.Email {
		t.Fatalf("sent %+v", mailer.sent)
	}
}

// A row without a Sky number gets one; the rest of the row stays.
func TestPassAssignsMissingSkyNumber(t *testing.T) {
	t.Parallel()
	p := person(at(cutoff.Add(-time.Hour)))
	rows := newFakeRows()
	rows.rows[p.ID] = &row{State: State{Email: p.Email, FirstName: "Ada", LastName: "Lovelace", Active: true, Welcomed: true}}

	report, err := worker(&fakeDir{people: []identity.Person{p}}, rows, &fakeMailer{}).Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Assigned != 1 || report.Created != 0 || rows.rows[p.ID].SkyNumber == "" || !rows.rows[p.ID].Welcomed {
		t.Fatalf("report %+v row %+v", report, rows.rows[p.ID].State)
	}
}

// Disabled accounts, service accounts and rows that are not active are left
// alone.
func TestPassLeavesOthersAlone(t *testing.T) {
	t.Parallel()
	disabled := person(at(cutoff.Add(time.Hour)))
	disabled.Enabled = false
	service := person(at(cutoff.Add(time.Hour)))
	service.ServiceAccount = true
	serviceName := person(at(cutoff.Add(time.Hour)))
	serviceName.Username = "service-account-forms"
	pending := person(at(cutoff.Add(time.Hour)))
	rows := newFakeRows()
	rows.rows[pending.ID] = &row{State: State{Active: false}}
	mailer := &fakeMailer{}

	report, err := worker(&fakeDir{people: []identity.Person{disabled, service, serviceName, pending}}, rows, mailer).Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rows.ensures != 0 || len(mailer.sent) != 0 || report.changed() || report.Seen != 2 {
		t.Fatalf("report %+v ensures %d sent %d", report, rows.ensures, len(mailer.sent))
	}
}

// A mail that surely did not go and may go later (deferred, not sent) takes
// its mark back for the next pass. One that may have gone keeps it, so nobody
// gets it twice, and so does one SkyNotify refused for good: it was tried, and
// The row is marked once SkyNotify took the mail or refused it for good.
// After a try that may have gone (no answer) the row stays unmarked with its
// first try noted: the next pass sends again under the same key. A first try
// that surely left nothing at SkyNotify takes its note back.
func TestPassMarksOnlyWhatSkyNotifyAnswered(t *testing.T) {
	refusedBefore := outbox.GivenUp(outbox.UserWelcomes, outbox.Refused)
	for outcome, want := range map[mail.WelcomeOutcome]struct{ marked, tried bool }{
		mail.WelcomeSent:     {marked: true},
		mail.WelcomeRefused:  {marked: true},
		mail.WelcomeUnknown:  {tried: true},
		mail.WelcomeDeferred: {},
		mail.WelcomeNotSent:  {},
	} {
		p := person(at(cutoff.Add(time.Hour)))
		rows := newFakeRows()
		report, err := worker(&fakeDir{people: []identity.Person{p}}, rows, &fakeMailer{outcome: outcome}).Pass(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		got := rows.rows[p.ID]
		if got.Welcomed != want.marked || (got.tried != nil) != want.tried || report.Welcome[outcome] != 1 {
			t.Fatalf("%s: welcomed %v, tried %v, report %+v", outcome, got.Welcomed, got.tried, report)
		}
	}
	// A refusal for good is a give-up the watchdog sees
	// (skylab_outbox_given_up_total{outbox="users",reason="refused"}).
	if n := outbox.GivenUp(outbox.UserWelcomes, outbox.Refused) - refusedBefore; n != 1 {
		t.Fatalf("refused give-ups %d", n)
	}
}

// A mail that may have gone is sent again at the next pass (under the same
// key, so SkyNotify answers its first answer), and the row is marked then.
// The first try's time stays across the passes.
func TestPassSendsAgainAfterNoAnswer(t *testing.T) {
	t.Parallel()
	p := person(at(cutoff.Add(time.Hour)))
	rows := newFakeRows()
	mailer := &fakeMailer{outcome: mail.WelcomeUnknown}
	if _, err := worker(&fakeDir{people: []identity.Person{p}}, rows, mailer).Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := *rows.rows[p.ID].tried
	mailer.outcome = mail.WelcomeDeferred
	if _, err := worker(&fakeDir{people: []identity.Person{p}}, rows, mailer).Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := rows.rows[p.ID]; got.Welcomed || got.tried == nil || !got.tried.Equal(first) {
		t.Fatalf("after a refusal for now that follows no answer: %+v", got)
	}
	mailer.outcome = mail.WelcomeSent
	report, err := worker(&fakeDir{people: []identity.Person{p}}, rows, mailer).Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(mailer.sent) != 3 || mailer.sent[0].ID != p.ID || mailer.sent[2].ID != p.ID || !rows.rows[p.ID].Welcomed || rows.rows[p.ID].tried != nil || report.Welcome[mail.WelcomeSent] != 1 {
		t.Fatalf("sent %d, row %+v, report %+v", len(mailer.sent), rows.rows[p.ID], report)
	}
	// One key for the three tries, the first try's, naming nobody.
	if mailer.keys[0] != mailer.keys[1] || mailer.keys[1] != mailer.keys[2] || !strings.HasPrefix(mailer.keys[0], "core:welcome:") || strings.Contains(mailer.keys[0], p.ID.String()) {
		t.Fatalf("keys %q", mailer.keys)
	}
}

// A first try that may have reached SkyNotify and is older than the key's
// time there is not tried again: another try could mail twice. The row is
// marked without a send and counted as expired.
func TestPassGivesUpAfterTheKeyLimit(t *testing.T) {
	expiredBefore := outbox.GivenUp(outbox.UserWelcomes, outbox.Expired)
	p := person(at(cutoff.Add(time.Hour)))
	rows := newFakeRows()
	rows.rows[p.ID] = &row{State: State{Email: p.Email, FirstName: "Ada", LastName: "Lovelace", SkyNumber: "SKY-0000101", Active: true}}
	var lines []string
	w := worker(&fakeDir{people: []identity.Person{p}}, rows, &fakeMailer{})
	w.logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	now := time.Now()
	w.now = func() time.Time { return now }

	// Inside the limit: sent.
	rows.rows[p.ID].tried = at(now.Add(-mail.WelcomeKeyLimit + time.Minute))
	report, err := w.Pass(context.Background())
	if err != nil || report.Welcome[mail.WelcomeSent] != 1 || !rows.rows[p.ID].Welcomed {
		t.Fatalf("inside the limit: %+v %v", report, err)
	}

	// At the limit: marked, not sent.
	rows.rows[p.ID].Welcomed = false
	rows.rows[p.ID].tried = at(now.Add(-mail.WelcomeKeyLimit))
	mailer := &fakeMailer{}
	w.mailer = mailer
	w.pass(context.Background())
	if len(mailer.sent) != 0 || !rows.rows[p.ID].Welcomed || rows.rows[p.ID].tried != nil {
		t.Fatalf("at the limit: sent %d, row %+v", len(mailer.sent), rows.rows[p.ID])
	}
	if !strings.Contains(strings.Join(lines, "\n"), `"welcome_expired":1`) || !strings.Contains(w.Prometheus(), `skylab_user_sync_welcome_total{outcome="expired"} 1`) {
		t.Fatalf("lines %v\n%s", lines, w.Prometheus())
	}
	if n := outbox.GivenUp(outbox.UserWelcomes, outbox.Expired) - expiredBefore; n != 1 {
		t.Fatalf("expired give-ups %d", n)
	}
}

// Without a mailer the rows and Sky numbers are kept and nothing is marked.
func TestPassWithoutMailer(t *testing.T) {
	t.Parallel()
	p := person(at(cutoff.Add(time.Hour)))
	rows := newFakeRows()
	if _, err := worker(&fakeDir{people: []identity.Person{p}}, rows, nil).Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rows.rows[p.ID].SkyNumber == "" || rows.rows[p.ID].Welcomed {
		t.Fatalf("row %+v", rows.rows[p.ID].State)
	}
}

// Another core's pass holds the lock: this one does nothing. A page that
// cannot be read stops the pass with the stage only.
func TestPassLockAndKeycloakFailure(t *testing.T) {
	t.Parallel()
	rows := newFakeRows()
	rows.locked = true
	dir := &fakeDir{people: []identity.Person{person(nil)}}
	report, err := worker(dir, rows, nil).Pass(context.Background())
	if err != nil || !report.Locked || dir.reads != 0 {
		t.Fatalf("locked: %+v %v reads %d", report, err, dir.reads)
	}

	rows.locked = false
	dir.err = errors.New("keycloak 503")
	_, err = worker(dir, rows, nil).Pass(context.Background())
	if stageOf(err) != "keycloak" {
		t.Fatalf("err %v", err)
	}
	if rows.locked {
		t.Fatal("a failed pass must give the lock back")
	}
}

// One person failing is counted and the pass goes on; a blocked account is
// no failure.
func TestPassGoesOnPastOnePerson(t *testing.T) {
	t.Parallel()
	failing, blocked, fine := person(nil), person(nil), person(nil)
	rows := newFakeRows()
	rows.ensureFn = func(id uuid.UUID) error {
		switch id {
		case failing.ID:
			return errors.New("database down")
		case blocked.ID:
			return user.ErrAccountBlocked
		}
		return nil
	}
	report, err := worker(&fakeDir{people: []identity.Person{failing, blocked, fine}}, rows, nil).Pass(context.Background())
	if err != nil || report.Errors != 1 || report.Created != 1 || rows.rows[fine.ID] == nil {
		t.Fatalf("report %+v %v", report, err)
	}
}

// One pass opens at most maxEnsuresPerPass rows and sends at most
// maxWelcomesPerPass mails, over several pages; the next pass does the rest.
func TestPassIsBounded(t *testing.T) {
	t.Parallel()
	var people []identity.Person
	for range maxEnsuresPerPass + 30 {
		people = append(people, person(at(cutoff.Add(time.Hour))))
	}
	dir := &fakeDir{people: people}
	rows := newFakeRows()
	mailer := &fakeMailer{}
	report, err := worker(dir, rows, mailer).Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Created != maxEnsuresPerPass || len(mailer.sent) != maxWelcomesPerPass || dir.reads != 2 {
		t.Fatalf("report %+v sent %d reads %d", report, len(mailer.sent), dir.reads)
	}
	for range 10 {
		if _, err := worker(dir, rows, mailer).Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(rows.rows) != len(people) || len(mailer.sent) != len(people) {
		t.Fatalf("rows %d sent %d, want %d", len(rows.rows), len(mailer.sent), len(people))
	}
}

// The log lines and metrics carry counts and stages, never a person.
func TestLogsAndMetricsNameNobody(t *testing.T) {
	t.Parallel()
	p := person(at(cutoff.Add(time.Hour)))
	var lines []string
	w := New(&fakeDir{people: []identity.Person{p}}, newFakeRows(), nil, &fakeMailer{}, Config{Enabled: true, Interval: time.Minute, WelcomeSince: cutoff},
		func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) })
	rows := newFakeRows()
	w.accounts, w.rows = rows, rows
	w.pageDelay, w.opDelay = 0, 0
	w.pass(context.Background())
	w.dir = &fakeDir{err: fmt.Errorf("read %s: refused", p.Email)}
	w.pass(context.Background())
	text := strings.Join(lines, "\n") + w.Prometheus()
	for _, personal := range []string{p.Email, p.ID.String(), p.Username, "Ada", "SKY-"} {
		if strings.Contains(text, personal) {
			t.Fatalf("%q names %q", text, personal)
		}
	}
	for _, want := range []string{`"event":"user_sync_pass"`, `"welcome_sent":1`, `"welcome_deferred":0`, `"stage":"keycloak"`,
		`skylab_user_sync_passes_total{result="ok"} 1`, `skylab_user_sync_passes_total{result="failed"} 1`,
		`skylab_user_sync_accounts_total{change="created"} 1`, `skylab_user_sync_welcome_total{outcome="sent"} 1`} {
		if !strings.Contains(text, want) {
			t.Fatalf("%q lacks %s", text, want)
		}
	}
	var none *Worker
	none.Wake()
	if !strings.Contains(none.Prometheus(), "skylab_user_sync_enabled 0") {
		t.Fatal("a nil worker reports the sync off")
	}
}

// Run passes at once and again on a wake, no sooner than the gap.
func TestRunPassesOnStartAndWake(t *testing.T) {
	t.Parallel()
	dir := &fakeDir{}
	rows := newFakeRows()
	w := worker(dir, rows, nil)
	w.config.Interval = time.Hour
	w.wakeGap = 0
	passes := make(chan struct{}, 4)
	w.logf = func(string, ...any) {}
	counting := &countingDir{fakeDir: dir, passes: passes}
	w.dir = counting
	ctx, cancel := context.WithCancel(context.Background())
	done := w.Run(ctx)
	waitPass := func() {
		select {
		case <-passes:
		case <-time.After(5 * time.Second):
			t.Fatal("no pass")
		}
	}
	waitPass()
	w.Wake()
	waitPass()
	cancel()
	<-done
}

type countingDir struct {
	*fakeDir
	passes chan struct{}
}

func (d *countingDir) UsersPage(ctx context.Context, first, max int) ([]identity.Person, error) {
	d.passes <- struct{}{}
	return d.fakeDir.UsersPage(ctx, first, max)
}

// A pass stopped between the try's note and the post takes the note back:
// no mail went. A pass stopped while the post is in flight does not cut it,
// and marks the row after it.
func TestPassStoppedAroundTheSend(t *testing.T) {
	t.Parallel()
	p := person(at(cutoff.Add(time.Hour)))
	rows := newFakeRows()
	mailer := &fakeMailer{}
	ctx, cancel := context.WithCancel(context.Background())
	rows.afterTry = cancel
	if _, err := worker(&fakeDir{people: []identity.Person{p}}, rows, mailer).Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(mailer.sent) != 0 || rows.rows[p.ID].Welcomed || rows.rows[p.ID].tried != nil {
		t.Fatalf("stopped before the post: sent %d, row %+v", len(mailer.sent), rows.rows[p.ID])
	}

	rows.afterTry = nil
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	var sendErr error
	mailer.during = func(sendCtx context.Context) {
		cancel()
		sendErr = sendCtx.Err()
	}
	if _, err := worker(&fakeDir{people: []identity.Person{p}}, rows, mailer).Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if sendErr != nil || len(mailer.sent) != 1 || !rows.rows[p.ID].Welcomed {
		t.Fatalf("stopped during the post: send ctx %v, sent %d, welcomed %v", sendErr, len(mailer.sent), rows.rows[p.ID].Welcomed)
	}
}

// Sky numbers follow the order Keycloak created the accounts in, not the
// order it lists them (by username); an account without a creation time is
// the oldest.
func TestPassAssignsSkyNumbersInSignUpOrder(t *testing.T) {
	t.Parallel()
	third := person(at(cutoff.Add(3 * time.Hour)))
	first := person(at(cutoff.Add(time.Hour)))
	undated := person(nil)
	second := person(at(cutoff.Add(2 * time.Hour)))
	rows := newFakeRows()
	if _, err := worker(&fakeDir{people: []identity.Person{third, first, undated, second}}, rows, nil).Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i, p := range []identity.Person{undated, first, second, third} {
		if want := fmt.Sprintf("SKY-%07d", i+1); rows.rows[p.ID].SkyNumber != want {
			t.Fatalf("person %d: %s, want %s", i, rows.rows[p.ID].SkyNumber, want)
		}
	}
}

// A page that cannot be read stops the pass before anything is written.
func TestPassWritesNothingWhenAPageFails(t *testing.T) {
	t.Parallel()
	var people []identity.Person
	for range pageSize + 5 {
		people = append(people, person(nil))
	}
	rows := newFakeRows()
	dir := &secondPageFails{fakeDir: &fakeDir{people: people}}
	if _, err := worker(nil, rows, nil).withDir(dir).Pass(context.Background()); stageOf(err) != "keycloak" {
		t.Fatalf("err %v", err)
	}
	if rows.ensures != 0 {
		t.Fatalf("%d rows opened before the failed page", rows.ensures)
	}
}

type secondPageFails struct{ *fakeDir }

func (d *secondPageFails) UsersPage(ctx context.Context, first, max int) ([]identity.Person, error) {
	if first > 0 {
		return nil, errors.New("keycloak 503")
	}
	return d.fakeDir.UsersPage(ctx, first, max)
}

func (w *Worker) withDir(dir Directory) *Worker {
	w.dir = dir
	return w
}

// A try as old as the key's limit ends as expired even when its person is
// out of the pass's reach: disabled in Keycloak, gone from it, or a row no
// longer active. Every pass sweeps them before it reads Keycloak, so none
// waits for ever (the watchdog's oldest pending age, never a give-up).
func TestPassExpiresOldTriesOutOfReach(t *testing.T) {
	expiredBefore := outbox.GivenUp(outbox.UserWelcomes, outbox.Expired)
	now := time.Now()
	disabled := person(at(cutoff.Add(time.Hour)))
	disabled.Enabled = false
	gone := uuid.New()
	closing := person(at(cutoff.Add(time.Hour)))
	fresh := uuid.New()
	rows := newFakeRows()
	old := at(now.Add(-mail.WelcomeKeyLimit - time.Minute))
	rows.rows[disabled.ID] = &row{State: State{Email: disabled.Email, SkyNumber: "SKY-1", Active: true}, tried: old}
	rows.rows[gone] = &row{State: State{Email: "gone@example.com", SkyNumber: "SKY-2", Active: true}, tried: old}
	rows.rows[closing.ID] = &row{State: State{Email: closing.Email, SkyNumber: "SKY-3", Active: false}, tried: old}
	rows.rows[fresh] = &row{State: State{Email: "fresh@example.com", SkyNumber: "SKY-4", Active: true}, tried: at(now.Add(-time.Hour))}
	mailer := &fakeMailer{}
	w := worker(&fakeDir{people: []identity.Person{disabled, closing}}, rows, mailer)
	w.now = func() time.Time { return now }
	report, err := w.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for name, id := range map[string]uuid.UUID{"disabled": disabled.ID, "gone": gone, "closing": closing.ID} {
		if got := rows.rows[id]; !got.Welcomed || got.tried != nil {
			t.Fatalf("%s: %+v", name, got)
		}
	}
	if got := rows.rows[fresh]; got.Welcomed || got.tried == nil {
		t.Fatalf("a try inside the limit was ended: %+v", got)
	}
	if len(mailer.sent) != 0 || report.Welcome[mail.WelcomeExpired] != 3 {
		t.Fatalf("sent %d, report %+v", len(mailer.sent), report)
	}
	if n := outbox.GivenUp(outbox.UserWelcomes, outbox.Expired) - expiredBefore; n != 3 {
		t.Fatalf("expired give-ups %d", n)
	}
}
