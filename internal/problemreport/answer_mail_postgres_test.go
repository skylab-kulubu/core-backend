package problemreport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type answerToken func()

func (before answerToken) Token(context.Context) (string, error) {
	before()
	return "synthetic", nil
}

// answerInbox stands in for SkyNotify, which keeps one body a key: the same
// body again gets the first answer and mails nobody, another body is refused.
type answerInbox struct {
	t        *testing.T
	reporter uuid.UUID
	// onWire runs while the request is on its way, before it is taken.
	onWire func(text string)
	// lose drops the answer to a request that was taken.
	lose func(text string) bool
	// refuse answers 400 with the request's own body in the message.
	refuse bool

	mu     sync.Mutex
	bodies map[string]string
	taken  []string
}

func (s *answerInbox) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	body, err := io.ReadAll(req.Body)
	var n mail.Notification
	if err != nil || json.Unmarshal(body, &n) != nil || len(n.Recipients) != 1 || n.Recipients[0].Sub != s.reporter {
		s.t.Error("wrong recipient or body")
	}
	text, _ := n.Variables["Answer"].(string)
	if s.onWire != nil {
		s.onWire(text)
	}
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	if s.refuse {
		echo, _ := json.Marshal(map[string]string{"code": "notification.invalid", "message": string(body)})
		return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(bytes.NewReader(echo))}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := req.Header.Get("Idempotency-Key")
	first, known := s.bodies[key]
	switch {
	case !known:
		if s.bodies == nil {
			s.bodies = map[string]string{}
		}
		s.bodies[key] = string(body)
		s.taken = append(s.taken, text)
	case first != string(body):
		s.t.Error("one key carried two texts")
		return &http.Response{StatusCode: http.StatusUnprocessableEntity,
			Body: io.NopCloser(strings.NewReader(`{"code":"notification.idempotency_key_reused"}`))}, nil
	}
	if s.lose != nil && s.lose(text) {
		return nil, errors.New("connection reset")
	}
	return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody}, nil
}

func (s *answerInbox) got() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.taken)
}

// answerDesk is one report on a real database: a Team member who answers it,
// SkyNotify, and as many mail workers as a test starts.
type answerDesk struct {
	t        *testing.T
	pool     *pgxpool.Pool
	store    *PostgresStore
	sky      *mail.SkyNotify
	inbox    *answerInbox
	ref      reportRef
	report   uuid.UUID
	actor    uuid.UUID
	revision time.Time

	mu   sync.Mutex
	logs []string
}

func newAnswerDesk(t *testing.T, pool *pgxpool.Pool) *answerDesk {
	t.Helper()
	d := &answerDesk{t: t, pool: pool, store: NewPostgresStore(pool), report: uuid.New(), actor: uuid.New(),
		ref: reportRef{app: "skyapp", team: uuid.New(), reporter: uuid.New()}}
	for _, person := range []uuid.UUID{d.actor, d.ref.reporter} {
		d.exec(`INSERT INTO users(id,email,first_name,last_name) VALUES ($1,$2,'A','B')`, person, person.String()+"@example.test")
	}
	if err := pool.QueryRow(t.Context(), `INSERT INTO problem_reports(id,reporter_id,team_group_id,app,kind,description,created_at)
        VALUES ($1,$2,$3,'skyapp','bug','Private description','2026-12-17 21:15:00+00') RETURNING updated_at`,
		d.report, d.ref.reporter, d.ref.team).Scan(&d.revision); err != nil {
		t.Fatal(err)
	}
	d.inbox = &answerInbox{t: t, reporter: d.ref.reporter}
	d.sky = &mail.SkyNotify{BaseURL: "https://notify.invalid", Tokens: mail.StaticToken("test"), HTTP: &http.Client{Transport: d.inbox}}
	// Rows of the tests before this one belong to no worker started here.
	d.exec(`DELETE FROM mail_outbox WHERE ref_id <> $1`, d.report)
	return d
}

func (d *answerDesk) exec(sql string, args ...any) {
	d.t.Helper()
	if _, err := d.pool.Exec(context.Background(), sql, args...); err != nil {
		d.t.Fatal(err)
	}
}

// save is a PATCH once the caller is authorized.
func (d *answerDesk) save(answer, status string) {
	d.t.Helper()
	detail, err := d.store.teamUpdate(context.Background(), teamUpdate{
		id: d.report, actor: d.actor, ref: d.ref, expected: d.revision, answer: answer, status: status})
	if err != nil {
		d.t.Fatal(err)
	}
	d.revision = detail.UpdatedAt
}

func (d *answerDesk) worker() *mailoutbox.Worker {
	d.t.Helper()
	m, err := NewAnswerMailer(NewPostgresStore(d.pool), d.sky, []string{"skyapp"})
	if err != nil || m == nil {
		d.t.Fatalf("mailer: %v", err)
	}
	return mailoutbox.NewWorker(mailoutbox.NewPostgresStore(d.pool),
		map[mailoutbox.Kind]mailoutbox.Deliverer{mailoutbox.KindProblemAnswered: m}, func(format string, args ...any) {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.logs = append(d.logs, fmt.Sprintf(format, args...))
		})
}

// pass runs one worker pass and wants it to claim n rows.
func (d *answerDesk) pass(n int) {
	d.t.Helper()
	if got, err := d.worker().Pass(context.Background(), mailoutbox.Batch); err != nil || got != n {
		d.t.Fatalf("claimed %d rows, want %d: %v", got, n, err)
	}
}

func (d *answerDesk) taken(want ...string) {
	d.t.Helper()
	if got := d.inbox.got(); !slices.Equal(got, want) {
		d.t.Fatalf("SkyNotify took %q, want %q", got, want)
	}
}

// rows wants the report's outbox rows, oldest first, as outcome or
// outcome/code, "waiting" for one still owed.
func (d *answerDesk) rows(want ...string) {
	d.t.Helper()
	found, err := d.pool.Query(context.Background(), `SELECT concat_ws('/', COALESCE(outcome,'waiting'), error_code)
        FROM mail_outbox WHERE kind='problem_answered' AND ref_id=$1 ORDER BY created_at`, d.report)
	if err != nil {
		d.t.Fatal(err)
	}
	got, err := pgx.CollectRows(found, pgx.RowTo[string])
	if err != nil || !slices.Equal(got, want) {
		d.t.Fatalf("rows %q, want %q: %v", got, want, err)
	}
}

func (d *answerDesk) dueNow() {
	d.t.Helper()
	d.exec(`UPDATE mail_outbox SET next_attempt_at=now() WHERE ref_id=$1 AND done_at IS NULL`, d.report)
}

func (d *answerDesk) expireLease() {
	d.t.Helper()
	d.exec(`UPDATE mail_outbox SET claimed_until=now()-interval '1 second' WHERE ref_id=$1 AND claimed_until IS NOT NULL`, d.report)
}

const superseded = "skipped/superseded"

func TestPostgresAnswerNotice(t *testing.T) {
	pool := testpostgres.Start(t)
	if err := migrate.Apply(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	run := func(name string, f func(*testing.T, *answerDesk)) {
		t.Run(name, func(t *testing.T) { f(t, newAnswerDesk(t, pool)) })
	}

	run("corrected before it went", func(t *testing.T, d *answerDesk) {
		d.save("İlk yanıt", "")
		d.save("Düzeltme", "")
		d.save("Son yanıt", "closed")
		d.rows(superseded, superseded, "waiting")
		d.pass(1)
		d.taken("Son yanıt")
		d.rows(superseded, superseded, "sent")
		d.pass(0)
	})

	run("corrected after it went", func(t *testing.T, d *answerDesk) {
		d.save("İlk yanıt", "")
		d.pass(1)
		d.save("Düzeltme", "")
		d.pass(1)
		d.taken("İlk yanıt", "Düzeltme")
		d.rows("sent", "sent")
	})

	run("same text, closed and reopened", func(t *testing.T, d *answerDesk) {
		d.save("Yanıt", "closed")
		d.save("", "open")
		d.save(" Yanıt\n", "")
		d.rows("waiting")
		d.pass(1)
		d.save("Yanıt", "closed")
		d.save("Yanıt", "open")
		d.rows("sent")
		d.pass(0)
		d.taken("Yanıt")
	})

	// Core keeps neither a sent text nor a digest of it, so it cannot know
	// that the reporter already has this one.
	run("back to a text that went", func(t *testing.T, d *answerDesk) {
		d.save("İlk yanıt", "")
		d.pass(1)
		d.save("Düzeltme", "")
		d.save("İlk yanıt", "")
		d.pass(1)
		d.taken("İlk yanıt", "İlk yanıt")
		d.rows("sent", superseded, "sent")
	})

	run("back to a text that never went", func(t *testing.T, d *answerDesk) {
		d.save("İlk yanıt", "")
		d.save("Düzeltme", "")
		d.save("İlk yanıt", "")
		d.pass(1)
		d.pass(0)
		d.taken("İlk yanıt")
		d.rows(superseded, superseded, "sent")
	})

	// The first answer is read, then the Team corrects it while the worker
	// asks for a token: the old text must not leave.
	run("corrected between reading and sending", func(t *testing.T, d *answerDesk) {
		d.save("İlk yanıt", "")
		var once sync.Once
		d.sky.Tokens = answerToken(func() { once.Do(func() { d.save("Düzeltme", "") }) })
		d.pass(1)
		d.taken()
		d.rows(superseded, "waiting")
		d.pass(1)
		d.taken("Düzeltme")
		d.rows(superseded, "sent")
	})

	// The first answer is on the wire when the correction commits. It cannot
	// be called back; the correction waits for that send to end, whichever
	// worker looks for it, and arrives last.
	run("corrected on the wire", func(t *testing.T, d *answerDesk) {
		d.save("İlk yanıt", "")
		sending, release := make(chan struct{}), make(chan struct{})
		d.inbox.onWire = func(text string) {
			if text == "İlk yanıt" {
				close(sending)
				<-release
			}
		}
		done := make(chan struct{})
		first := d.worker()
		go func() {
			defer close(done)
			if n, err := first.Pass(context.Background(), mailoutbox.Batch); err != nil || n != 1 {
				t.Errorf("first worker: %d %v", n, err)
			}
		}()
		<-sending
		d.save("Düzeltme", "")
		d.rows(superseded, "waiting")
		d.pass(0)
		d.taken()
		close(release)
		<-done
		d.rows("sent", "waiting")
		d.pass(1)
		d.taken("İlk yanıt", "Düzeltme")
		d.rows("sent", "sent")
	})

	// A correction commits while SkyNotify is refusing the old answer. The
	// correction still goes, so nothing was given up.
	run("refused after a correction", func(t *testing.T, d *answerDesk) {
		before := outbox.GivenUp(outbox.MailOutbox, outbox.Refused)
		d.save("İlk yanıt", "")
		d.inbox.refuse = true
		d.inbox.onWire = func(text string) {
			if text == "İlk yanıt" {
				d.save("Düzeltme", "")
			}
		}
		d.pass(1)
		d.rows(superseded, "waiting")
		d.inbox.refuse = false
		d.pass(1)
		d.taken("Düzeltme")
		d.rows(superseded, "sent")
		if got := outbox.GivenUp(outbox.MailOutbox, outbox.Refused); got != before {
			t.Fatalf("%d counted as given up", got-before)
		}
	})

	// SkyNotify's reply was lost: it may have taken the first answer or still
	// be working on it. The correction waits for the lease and goes under a
	// key of its own.
	run("corrected after a lost reply", func(t *testing.T, d *answerDesk) {
		d.save("İlk yanıt", "")
		d.inbox.lose = func(text string) bool { return text == "İlk yanıt" }
		d.pass(1)
		d.rows("waiting/skynotify_unreachable")
		d.save("Düzeltme", "")
		d.pass(0)
		d.expireLease()
		d.pass(1)
		d.taken("İlk yanıt", "Düzeltme")
		d.rows(superseded, "sent")
	})

	run("lost reply without a correction", func(t *testing.T, d *answerDesk) {
		d.save("Yanıt", "")
		lost := true
		d.inbox.lose = func(string) bool { was := lost; lost = false; return was }
		d.pass(1)
		d.pass(0)
		d.save("", "closed")
		d.dueNow()
		d.pass(1)
		d.taken("Yanıt")
		d.rows("sent")
	})

	// A worker dies between SkyNotify's reply and its own note of it.
	crash := func(t *testing.T, d *answerDesk) {
		t.Helper()
		rows, err := mailoutbox.NewPostgresStore(pool).Claim(t.Context(), []mailoutbox.Kind{mailoutbox.KindProblemAnswered}, 1, time.Minute)
		if err != nil || len(rows) != 1 {
			t.Fatalf("claim: %d %v", len(rows), err)
		}
		m, err := NewAnswerMailer(d.store, d.sky, []string{"skyapp"})
		if err != nil {
			t.Fatal(err)
		}
		if err := m.DeliverMail(t.Context(), rows[0].Ref, mailoutbox.IdempotencyKey(rows[0].Kind, rows[0].ID)); err != nil {
			t.Fatal(err)
		}
	}
	run("crash after SkyNotify took it", func(t *testing.T, d *answerDesk) {
		d.save("Yanıt", "")
		crash(t, d)
		d.pass(0)
		d.expireLease()
		d.pass(1)
		d.taken("Yanıt")
		d.rows("sent")
	})
	run("corrected after a crash", func(t *testing.T, d *answerDesk) {
		d.save("İlk yanıt", "")
		crash(t, d)
		d.save("Düzeltme", "")
		d.pass(0)
		d.expireLease()
		d.pass(1)
		d.taken("İlk yanıt", "Düzeltme")
		d.rows(superseded, "sent")
	})

	for name, end := range map[string]func(*answerDesk){
		"report deleted":     func(d *answerDesk) { d.exec(`DELETE FROM problem_reports WHERE id=$1`, d.report) },
		"answer cleared":     func(d *answerDesk) { d.exec(`UPDATE problem_reports SET answer=NULL WHERE id=$1`, d.report) },
		"deletion requested": func(d *answerDesk) { d.requestDeletion() },
		"account erased": func(d *answerDesk) {
			d.requestDeletion()
			if err := user.NewPostgresStore(d.pool).AnonymizeAccount(context.Background(), d.ref.reporter, time.Now(), nil); err != nil {
				d.t.Fatal(err)
			}
		},
	} {
		run(name+" before it went", func(t *testing.T, d *answerDesk) {
			d.save("Yanıt", "")
			end(d)
			d.pass(1)
			d.taken()
			d.rows("skipped")
		})
		run(name+" while it was being sent", func(t *testing.T, d *answerDesk) {
			d.save("Yanıt", "")
			d.sky.Tokens = answerToken(func() { end(d) })
			d.pass(1)
			d.taken()
			d.rows("skipped")
		})
	}

	// Each answer has 48 hours of its own from the save that wrote it. No
	// save moves the limit of a row already waiting.
	run("time limit", func(t *testing.T, d *answerDesk) {
		created := func() (at time.Time) {
			t.Helper()
			if err := pool.QueryRow(t.Context(), `SELECT created_at FROM mail_outbox WHERE ref_id=$1 AND done_at IS NULL`, d.report).Scan(&at); err != nil {
				t.Fatal(err)
			}
			return at
		}
		d.save("İlk yanıt", "")
		d.exec(`UPDATE mail_outbox SET created_at=now()-interval '47 hours' WHERE ref_id=$1`, d.report)
		before := created()
		d.save("", "closed")
		d.save("İlk yanıt", "open")
		if !created().Equal(before) {
			t.Fatal("a save without a new text moved the limit")
		}
		d.save("Düzeltme", "")
		if time.Since(created()) > time.Hour {
			t.Fatal("a new text inherited the old one's limit")
		}
		d.sky.Tokens = answerToken(func() {
			d.exec(`UPDATE mail_outbox SET created_at=now()-interval '48 hours' WHERE ref_id=$1 AND done_at IS NULL`, d.report)
		})
		d.pass(1)
		d.taken()
		d.rows("skipped", superseded)
	})

	run("lease lost while asking for a token", func(t *testing.T, d *answerDesk) {
		d.save("Yanıt", "")
		d.sky.Tokens = answerToken(d.expireLease)
		d.pass(1)
		d.taken()
		d.rows("waiting")
		d.sky.Tokens = mail.StaticToken("test")
		d.pass(1)
		d.taken("Yanıt")
		d.rows("sent")
	})

	// The text is in the report and nowhere else at every step: no table, log
	// line or metric has it, not even when SkyNotify's refusal echoes it. The
	// panel's request is internal/httpx's
	// TestProblemReportAnswerStaysInTheReport.
	run("no copy of the text", func(t *testing.T, d *answerDesk) {
		const secret = "yalnız-kayıtta-duran-metin"
		var calls strings.Builder
		d.sky.Logger = log.New(&calls, "", 0)
		gauges := outbox.NewGauges(pool, outbox.Delays{})
		only := func() {
			t.Helper()
			if tables := testpostgres.TablesHolding(t, pool, secret); !slices.Equal(tables, []string{"problem_reports"}) {
				t.Errorf("tables with the text: %v", tables)
			}
			if err := gauges.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			metrics := gauges.Prometheus()
			if !strings.Contains(metrics, `skylab_outbox_pending{outbox="mail_outbox"}`) || strings.Contains(metrics, secret) {
				t.Error("the outbox metrics lack the queue or hold the text")
			}
		}
		d.save(secret, "")
		only()
		d.inbox.lose = func(string) bool { return true }
		d.pass(1)
		only()
		d.exec(`UPDATE mail_outbox SET next_attempt_at=now(), first_tried_at=now()-interval '25 hours' WHERE ref_id=$1`, d.report)
		d.pass(1)
		only()
		d.rows("expired/skynotify_unreachable")

		d.inbox.refuse = true
		d.save(secret+" düzeltildi", "")
		d.expireLease()
		d.pass(1)
		only()
		d.rows("expired/skynotify_unreachable", "refused/skynotify_400")
		// The worker writes one line for giving up and one for the refusal;
		// the send itself logs nothing.
		if len(d.logs) != 2 || strings.Contains(strings.Join(d.logs, "\n"), secret) || calls.Len() != 0 {
			t.Fatalf("%d worker lines, %d bytes logged by the send, or the text in them", len(d.logs), calls.Len())
		}
	})
}

// Two workers send while the Team keeps correcting the answer, replies get
// lost and every row is retried at once. Whatever interleaving comes out,
// each text goes at most once, in the order it was saved, and the last one
// goes last.
func TestPostgresAnswerEditsWhileSending(t *testing.T) {
	pool := testpostgres.Start(t)
	if err := migrate.Apply(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	const saves = 40
	d := newAnswerDesk(t, pool)
	d.inbox.onWire = func(string) { time.Sleep(rand.N(4 * time.Millisecond)) }
	d.inbox.lose = func(string) bool { return rand.N(3) == 0 }
	d.sky.Tokens = answerToken(func() { time.Sleep(rand.N(2 * time.Millisecond)) })
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var workers sync.WaitGroup
	for range 2 {
		w := d.worker()
		workers.Go(func() {
			for ctx.Err() == nil {
				if _, err := w.Pass(context.Background(), mailoutbox.Batch); err != nil {
					t.Errorf("pass: %v", err)
					return
				}
				// The backoff is a minute; a lost reply is retried at once.
				// SkyNotify was done with it, so its lease ends at once too.
				if _, err := pool.Exec(context.Background(), `
					UPDATE mail_outbox SET next_attempt_at=now(), claimed_until=NULL
					WHERE claim_token IS NULL AND (claimed_until IS NOT NULL OR done_at IS NULL AND next_attempt_at>now())`); err != nil {
					t.Errorf("due: %v", err)
					return
				}
			}
		})
	}
	var saved []string
	for i := range saves {
		saved = append(saved, fmt.Sprintf("Yanıt %d", i))
		d.save(saved[i], "")
		time.Sleep(rand.N(12 * time.Millisecond))
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		var open int
		if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM mail_outbox WHERE done_at IS NULL OR claimed_until IS NOT NULL`).Scan(&open); err != nil {
			t.Fatal(err)
		}
		if open == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d rows never settled", open)
		}
	}
	stop()
	workers.Wait()
	got := d.inbox.got()
	if len(got) == 0 || got[len(got)-1] != saved[saves-1] {
		t.Fatalf("the reporter did not end up with the last answer: %q", got)
	}
	at := -1
	for _, text := range got {
		next := slices.Index(saved, text)
		if next <= at {
			t.Fatalf("an answer went twice or out of order: %q", got)
		}
		at = next
	}
	var sent, other int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE outcome='sent'), count(*) FILTER (WHERE outcome='skipped' AND error_code='superseded')
        FROM mail_outbox WHERE ref_id=$1`, d.report).Scan(&sent, &other); err != nil || sent == 0 || sent > len(got) || sent+other != saves {
		t.Fatalf("%d sent and %d superseded rows for %d mails and %d saves: %v", sent, other, len(got), saves, err)
	}
	t.Logf("%d saves, %d mails", saves, len(got))
}

func (d *answerDesk) requestDeletion() {
	d.t.Helper()
	if _, err := user.NewPostgresStore(d.pool).RequestDeletion(context.Background(), d.ref.reporter, nil); err != nil {
		d.t.Fatal(err)
	}
}
