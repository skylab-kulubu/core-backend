package problemreport

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type answerToken func()

func (before answerToken) Token(context.Context) (string, error) {
	before()
	return "synthetic", nil
}

func TestPostgresAnswerMailer(t *testing.T) {
	ctx := t.Context()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	st := NewPostgresStore(pool)
	actor, reporter, report := uuid.New(), uuid.New(), uuid.New()
	for _, person := range []uuid.UUID{actor, reporter} {
		exec(`INSERT INTO users(id,email,first_name,last_name) VALUES ($1,$2,'A','B')`, person, person.String()+"@example.test")
	}
	ref := reportRef{app: "skyapp", team: uuid.New(), reporter: reporter}
	exec(`INSERT INTO problem_reports(id,reporter_id,team_group_id,app,kind,description,created_at)
        VALUES ($1,$2,$3,'skyapp','bug','Private description','2026-12-17 21:15:00+00')`, report, reporter, ref.team)
	var revision time.Time
	if err := pool.QueryRow(ctx, `SELECT updated_at FROM problem_reports WHERE id=$1`, report).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"İlk yanıt", "Düzeltme", "Son yanıt"} {
		d, err := st.teamUpdate(ctx, teamUpdate{id: report, actor: actor, ref: ref, expected: revision, answer: text})
		if err != nil {
			t.Fatal(err)
		}
		revision = d.UpdatedAt
	}
	outbox := mailoutbox.NewPostgresStore(pool)
	claim := func() mailoutbox.Row {
		t.Helper()
		rows, err := outbox.Claim(ctx, []mailoutbox.Kind{mailoutbox.KindProblemAnswered}, 10, time.Minute)
		if err != nil || len(rows) != 1 {
			t.Fatalf("expected only the oldest answer, got %d: %v", len(rows), err)
		}
		return rows[0]
	}
	row := claim()
	want := "İlk yanıt"
	sent := 0
	trip := answerTrip(func(req *http.Request) (*http.Response, error) {
		sent++
		var n mail.Notification
		if json.NewDecoder(req.Body).Decode(&n) != nil || len(n.Recipients) != 1 || n.Recipients[0].Sub != reporter ||
			n.Variables["Answer"] != want || n.Variables["ReportId"] != report.String() ||
			n.Variables["ReportDate"] != "18 Aralık 2026" || req.Header.Get("Idempotency-Key") != mailoutbox.IdempotencyKey(row.Kind, row.ID) {
			t.Fatal("wrong revision, date or recipient")
		}
		return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody}, nil
	})
	sky := &mail.SkyNotify{BaseURL: "https://notify.invalid", Tokens: mail.StaticToken("test"), HTTP: &http.Client{Transport: trip}}
	m, err := NewAnswerMailer(st, sky, []string{"skyapp"})
	if err != nil || m == nil {
		t.Fatalf("mailer: %v", err)
	}
	send := func() error {
		return m.DeliverMail(ctx, row.Ref, mailoutbox.IdempotencyKey(row.Kind, row.ID))
	}
	for i, text := range []string{"İlk yanıt", "Düzeltme"} {
		want = text
		if err := send(); err != nil || sent != i+1 {
			t.Fatalf("delivery %d: %v", i, err)
		}
		if err := outbox.Finish(ctx, row.ID, row.ClaimToken, mailoutbox.Sent, "", 0); err != nil {
			t.Fatal(err)
		}
		row = claim()
	}
	// A slow token request can outlast a lease, the private copy's
	// lifetime, or the account. No notification may leave after any of these.
	sky.Tokens = answerToken(func() {
		exec(`UPDATE mail_outbox SET claimed_until=now()-interval '1 second' WHERE id=$1`, row.ID)
	})
	if err := send(); err != mailoutbox.ErrLeaseLost || sent != 2 {
		t.Fatal("lost lease should leave the answer pending")
	}
	row = claim()
	sky.Tokens = answerToken(func() {
		exec(`UPDATE mail_outbox SET created_at=now()-interval '48 hours' WHERE id=$1`, row.ID)
	})
	if err := send(); err != mailoutbox.ErrNothingToSend || sent != 2 {
		t.Fatal("sent an expired private copy")
	}
	exec(`UPDATE mail_outbox SET created_at=now() WHERE id=$1`, row.ID)
	sky.Tokens = answerToken(func() {
		if _, err := user.NewPostgresStore(pool).RequestDeletion(ctx, reporter, nil); err != nil {
			t.Fatal(err)
		}
	})
	if err := send(); err != mailoutbox.ErrNothingToSend || sent != 2 {
		t.Fatal("sent to a person awaiting erasure")
	}
}
