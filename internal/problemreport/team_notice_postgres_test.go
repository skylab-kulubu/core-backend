package problemreport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// mutableLeaders are the owner team's direct leaders as the directory
// would answer now.
type mutableLeaders struct {
	mu  sync.Mutex
	ids []uuid.UUID
}

func (l *mutableLeaders) set(ids ...uuid.UUID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ids = ids
}

func (l *mutableLeaders) ProblemReportLeaderIDs(_ context.Context, app string, _ uuid.UUID) ([]uuid.UUID, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if app != "skyapp" {
		return nil, nil
	}
	return slices.Clone(l.ids), nil
}

type sentNotice struct {
	key  string
	body []byte
	n    mail.Notification
}

// noticeSky records each notice and answers status.
type noticeSky struct {
	mu     sync.Mutex
	status int
	sent   []sentNotice
}

func (s *noticeSky) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	body, _ := io.ReadAll(req.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	var n mail.Notification
	_ = json.Unmarshal(body, &n)
	if s.status == http.StatusCreated {
		s.sent = append(s.sent, sentNotice{key: req.Header.Get("Idempotency-Key"), body: body, n: n})
	}
	return &http.Response{StatusCode: s.status, Body: http.NoBody, Header: http.Header{}}, nil
}

func (s *noticeSky) take() []sentNotice {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.sent
	s.sent = nil
	return out
}

type teamNoticeRig struct {
	t       *testing.T
	pool    *pgxpool.Pool
	store   *PostgresStore
	svc     *Service
	team    uuid.UUID
	leaders *mutableLeaders
	sky     *noticeSky
	worker  *mailoutbox.Worker
}

func newTeamNoticeRig(t *testing.T, on bool) *teamNoticeRig {
	t.Helper()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	r := &teamNoticeRig{t: t, pool: pool, store: NewPostgresStore(pool), team: uuid.New(), leaders: &mutableLeaders{}, sky: &noticeSky{status: http.StatusCreated}}
	r.svc = NewService(r.store, owners{"skyapp": r.team})
	sky := &mail.SkyNotify{BaseURL: "https://notify.invalid", Tokens: mail.StaticToken("test"), HTTP: &http.Client{Transport: r.sky}}
	panel, err := TeamNoticePanelURL("https://admin.example.test")
	if err != nil {
		t.Fatal(err)
	}
	d, err := NewTeamNoticeMailer(r.store, r.leaders, sky, panel, []string{"skyapp"})
	if err != nil {
		t.Fatal(err)
	}
	r.store.NotifyTeams(on)
	r.worker = mailoutbox.NewWorker(mailoutbox.NewPostgresStore(pool), map[mailoutbox.Kind]mailoutbox.Deliverer{mailoutbox.KindProblemReported: d}, nil)
	return r
}

func (r *teamNoticeRig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.t.Context(), sql, args...); err != nil {
		r.t.Fatal(err)
	}
}

// report files one report by a new person, named and with a text the
// notices must never carry.
func (r *teamNoticeRig) report() authz.Principal {
	r.t.Helper()
	p, err := r.tryReport()
	if err != nil {
		r.t.Fatal(err)
	}
	return p
}

// tryReport is report for another goroutine than the test's.
func (r *teamNoticeRig) tryReport() (authz.Principal, error) {
	ctx := r.t.Context()
	p := authz.Principal{ID: uuid.NewString()}
	if _, err := r.pool.Exec(ctx, `INSERT INTO users(id,email,first_name,last_name) VALUES ($1,$2,'Zeynep','Gizlisoyad')`, p.ID, p.ID+"@example.test"); err != nil {
		return p, err
	}
	in := Input{App: "skyapp", Kind: "bug", Description: "Gizli açıklama metni", Context: DeviceContext{AppVersion: "1.0"}}
	_, err := r.svc.Create(ctx, p, in, "")
	return p, err
}

func (r *teamNoticeRig) pass() {
	r.t.Helper()
	if _, err := r.worker.Pass(r.t.Context(), 10); err != nil {
		r.t.Fatal(err)
	}
}

// open is the notice reports still join: its count, and whether its row is
// due now.
func (r *teamNoticeRig) open() (count int, due bool) {
	r.t.Helper()
	err := r.pool.QueryRow(r.t.Context(), `SELECT n.report_count, m.next_attempt_at <= now()
        FROM problem_report_team_notices n JOIN mail_outbox m ON m.kind='problem_reported' AND m.ref_id=n.id AND m.done_at IS NULL
        WHERE n.sealed_at IS NULL`).Scan(&count, &due)
	if err != nil {
		r.t.Fatal(err)
	}
	return count, due
}

// The hour has passed: the waiting notice is due and the earlier ones were
// tried an hour ago.
func (r *teamNoticeRig) anHourLater() {
	r.t.Helper()
	r.exec(`UPDATE problem_report_team_notices SET sealed_at = sealed_at - interval '1 hour' WHERE sealed_at IS NOT NULL`)
	r.exec(`UPDATE mail_outbox SET next_attempt_at = now() WHERE kind='problem_reported' AND done_at IS NULL`)
}

func (r *teamNoticeRig) checkSent(got sentNotice, count int, leaders ...uuid.UUID) {
	r.t.Helper()
	var to []uuid.UUID
	for _, p := range got.n.Recipients {
		to = append(to, p.Sub)
	}
	slices.SortFunc(to, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	slices.SortFunc(leaders, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	if got.n.Type != mail.ProblemReportedType || !slices.Equal(to, leaders) || len(got.n.Variables) != 3 ||
		got.n.Variables["AppName"] != "SkyApp" || got.n.Variables["Count"] != float64(count) ||
		got.n.Variables["PanelUrl"] != panelReportsPage {
		r.t.Fatalf("wanted %d reports to %d leaders, got %s", count, len(leaders), got.body)
	}
	for _, private := range []string{"Gizli", "Zeynep", "Gizlisoyad", "@example.test", "description", "reporter"} {
		if bytes.Contains(got.body, []byte(private)) {
			r.t.Fatalf("notice carries %q", private)
		}
	}
}

func TestPostgresTeamNoticesFirstAtOnceThenHourly(t *testing.T) {
	r := newTeamNoticeRig(t, true)
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	r.leaders.set(a, b)

	reporter := r.report()
	if count, due := r.open(); count != 1 || !due {
		t.Fatal("the first report is not due at once")
	}
	r.pass()
	sent := r.sky.take()
	if len(sent) != 1 {
		t.Fatalf("sent %d", len(sent))
	}
	r.checkSent(sent[0], 1, a, b)
	if bytes.Contains(sent[0].body, []byte(reporter.ID)) {
		t.Fatal("notice names the reporter")
	}

	// Within the hour: reports wait together for the next notice.
	r.report()
	r.report()
	if count, due := r.open(); count != 2 || due {
		t.Fatalf("second notice: %d reports, due %v", count, due)
	}
	r.pass()
	if len(r.sky.take()) != 0 {
		t.Fatal("a second notice within the hour")
	}

	// Its first try fails. The count and the leaders it read then stay.
	r.anHourLater()
	r.leaders.set(a, c)
	r.sky.status = http.StatusServiceUnavailable
	r.pass()
	// A report after that try starts the next notice.
	r.report()
	if count, due := r.open(); count != 1 || due {
		t.Fatalf("a report after the try: %d, due %v", count, due)
	}
	// b stopped leading before the try, c afterwards; d became a leader.
	d := uuid.New()
	r.leaders.set(a, d)
	r.sky.status = http.StatusCreated
	r.exec(`UPDATE mail_outbox SET next_attempt_at = now() WHERE kind='problem_reported' AND attempts > 0 AND done_at IS NULL`)
	r.pass()
	sent = r.sky.take()
	if len(sent) != 1 {
		t.Fatalf("retry sent %d", len(sent))
	}
	r.checkSent(sent[0], 2, a)

	// Nobody left to tell: the notice settles as skipped, nothing is sent.
	r.anHourLater()
	r.leaders.set()
	r.pass()
	var skipped int
	if err := r.pool.QueryRow(t.Context(), `SELECT count(*) FROM mail_outbox WHERE kind='problem_reported' AND outcome='skipped'`).Scan(&skipped); err != nil || skipped != 1 || len(r.sky.take()) != 0 {
		t.Fatalf("skipped %d: %v", skipped, err)
	}
}

// Concurrent reports join one notice; two workers send it once.
func TestPostgresTeamNoticesConcurrent(t *testing.T) {
	r := newTeamNoticeRig(t, true)
	leader := uuid.New()
	r.leaders.set(leader)
	r.report()
	r.pass()
	r.sky.take()
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if _, err := r.tryReport(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if count, due := r.open(); count != 6 || due {
		t.Fatalf("one waiting notice: %d, due %v", count, due)
	}
	r.anHourLater()
	other := mailoutbox.NewWorker(mailoutbox.NewPostgresStore(r.pool), map[mailoutbox.Kind]mailoutbox.Deliverer{
		mailoutbox.KindProblemReported: r.workerDeliverer(),
	}, nil)
	for _, w := range []*mailoutbox.Worker{r.worker, other} {
		wg.Go(func() {
			if _, err := w.Pass(t.Context(), 10); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	sent := r.sky.take()
	if len(sent) != 1 {
		t.Fatalf("sent %d", len(sent))
	}
	r.checkSent(sent[0], 6, leader)
}

func (r *teamNoticeRig) workerDeliverer() mailoutbox.Deliverer {
	sky := &mail.SkyNotify{BaseURL: "https://notify.invalid", Tokens: mail.StaticToken("test"), HTTP: &http.Client{Transport: r.sky}}
	panel, err := TeamNoticePanelURL("https://admin.example.test")
	if err != nil {
		r.t.Fatal(err)
	}
	d, err := NewTeamNoticeMailer(r.store, r.leaders, sky, panel, []string{"skyapp"})
	if err != nil {
		r.t.Fatal(err)
	}
	return d
}

// Off, a report writes nothing beyond itself.
func TestPostgresTeamNoticesOff(t *testing.T) {
	r := newTeamNoticeRig(t, false)
	r.leaders.set(uuid.New())
	r.report()
	r.pass()
	var notices, rows, reports int
	if err := r.pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM problem_report_team_notices),
        (SELECT count(*) FROM mail_outbox), (SELECT count(*) FROM problem_reports)`).Scan(&notices, &rows, &reports); err != nil ||
		notices != 0 || rows != 0 || reports != 1 || len(r.sky.take()) != 0 {
		t.Fatalf("notices %d, outbox %d, reports %d: %v", notices, rows, reports, err)
	}
}

// The purge keeps a tried notice an hour for timing the next and expires
// what waited too long while notices were off.
func TestPostgresTeamNoticesPurge(t *testing.T) {
	r := newTeamNoticeRig(t, true)
	r.leaders.set(uuid.New())
	r.report()
	r.pass()
	r.sky.take()
	outbox := mailoutbox.NewPostgresStore(r.pool)
	purge := func(expired int64) {
		t.Helper()
		if n, _, err := outbox.Purge(t.Context(), mailoutbox.Retention); err != nil || n != expired {
			t.Fatalf("purge expired %d, want %d: %v", n, expired, err)
		}
	}
	count := func() (n int) {
		t.Helper()
		if err := r.pool.QueryRow(t.Context(), `SELECT count(*) FROM problem_report_team_notices`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	purge(0)
	if count() != 1 {
		t.Fatal("the next notice can no longer be timed")
	}
	r.report()
	if _, due := r.open(); due {
		t.Fatal("the next notice is due within the hour")
	}
	r.exec(`UPDATE problem_report_team_notices SET sealed_at = sealed_at - interval '61 minutes' WHERE sealed_at IS NOT NULL`)
	r.exec(`UPDATE mail_outbox SET created_at = now() - interval '49 hours' WHERE kind='problem_reported' AND done_at IS NULL`)
	purge(1)
	var expired int
	if err := r.pool.QueryRow(t.Context(), `SELECT count(*) FROM mail_outbox WHERE kind='problem_reported' AND outcome='expired'`).Scan(&expired); err != nil || expired != 1 || count() != 0 {
		t.Fatalf("expired %d, notices %d: %v", expired, count(), err)
	}
	// After that, a new report is told at once.
	r.report()
	if count, due := r.open(); count != 1 || !due {
		t.Fatal("a report after the purge waits")
	}
	// A notice whose row settled before any try takes no more reports,
	// even before the purge removes it.
	r.exec(`UPDATE mail_outbox SET done_at=now(), outcome='expired' WHERE kind='problem_reported' AND done_at IS NULL`)
	r.report()
	if count, due := r.open(); count != 1 || !due {
		t.Fatal("a report joined a notice that will never go")
	}
	r.pass()
	if sent := r.sky.take(); len(sent) != 1 || sent[0].n.Variables["Count"] != float64(1) {
		t.Fatalf("sent %d", len(sent))
	}
}

func (r *teamNoticeRig) person() authz.Principal {
	r.t.Helper()
	p := authz.Principal{ID: uuid.NewString()}
	r.exec(`INSERT INTO users(id,email,first_name,last_name) VALUES ($1,$2,'A','B')`, p.ID, p.ID+"@example.test")
	return p
}

func (r *teamNoticeRig) reportAs(p authz.Principal, key string) error {
	in := Input{App: "skyapp", Kind: "other", Description: "Bir örnek bildirim", Context: DeviceContext{AppVersion: "1.0"}}
	_, err := r.svc.Create(r.t.Context(), p, in, key)
	return err
}

// Only a report that is written counts: a retry under the same key, one
// over the daily limit and one by a person being erased add nothing.
func TestPostgresTeamNoticesCountOnlyNewReports(t *testing.T) {
	r := newTeamNoticeRig(t, true)
	p := r.person()
	for range 2 {
		if err := r.reportAs(p, "same"); err != nil {
			t.Fatal(err)
		}
	}
	if count, due := r.open(); count != 1 || !due {
		t.Fatalf("a retry counted: %d", count)
	}
	for range dailyLimit - 1 {
		if err := r.reportAs(p, ""); err != nil {
			t.Fatal(err)
		}
	}
	var limited *RateLimitError
	if err := r.reportAs(p, ""); !errors.As(err, &limited) {
		t.Fatalf("over the limit: %v", err)
	}
	gone := r.person()
	if _, err := user.NewPostgresStore(r.pool).RequestDeletion(t.Context(), uuid.MustParse(gone.ID), nil); err != nil {
		t.Fatal(err)
	}
	if err := r.reportAs(gone, ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a person being erased: %v", err)
	}
	if count, _ := r.open(); count != dailyLimit {
		t.Fatalf("counted %d of %d written reports", count, dailyLimit)
	}
	var notices, rows int
	if err := r.pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM problem_report_team_notices),
        (SELECT count(*) FROM mail_outbox WHERE kind='problem_reported')`).Scan(&notices, &rows); err != nil || notices != 1 || rows != 1 {
		t.Fatalf("notices %d, rows %d: %v", notices, rows, err)
	}
}

// A report that arrives while a first try seals the notice waits for the
// lock, then starts the next notice: the sealed count does not change.
func TestPostgresTeamNoticeSealHoldsTheLock(t *testing.T) {
	r := newTeamNoticeRig(t, true)
	r.report()
	var notice uuid.UUID
	if err := r.pool.QueryRow(t.Context(), `SELECT id FROM problem_report_team_notices`).Scan(&notice); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// The same statements sealNotice runs, held open.
	if _, err := tx.Exec(ctx, teamNoticeLock, "skyapp", r.team); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE problem_report_team_notices SET sealed_at = clock_timestamp(), recipients = '{}' WHERE id=$1`, notice); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.tryReport()
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the report did not wait for the seal: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var sealed int
	if err := r.pool.QueryRow(ctx, `SELECT report_count FROM problem_report_team_notices WHERE id=$1 AND sealed_at IS NOT NULL`, notice).Scan(&sealed); err != nil || sealed != 1 {
		t.Fatalf("sealed count %d: %v", sealed, err)
	}
	if count, due := r.open(); count != 1 || due {
		t.Fatalf("next notice: %d, due %v", count, due)
	}
}
