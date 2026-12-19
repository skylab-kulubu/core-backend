package problemreport

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestPostgresProblemReportTeamUpdate(t *testing.T) {
	ctx := t.Context()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	reporter, actor, other := uuid.New(), uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{reporter, actor, other} {
		if _, err := pool.Exec(ctx, `INSERT INTO users(id,email,first_name,last_name) VALUES($1,$2,'Ada','A')`, id, id.String()+"@example.test"); err != nil {
			t.Fatal(err)
		}
	}
	s := NewPostgresStore(pool)
	ref := reportRef{app: "skyapp", team: uuid.New(), reporter: reporter}
	r, err := s.Create(ctx, reporter, ref.team, Input{App: ref.app, Kind: "bug", Description: "An example report"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Even a timestamp ahead of the database clock advances.
	if err := pool.QueryRow(ctx, `UPDATE problem_reports SET updated_at=now()+interval '1 hour' WHERE id=$1 RETURNING updated_at`, r.ID).Scan(&r.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	u := teamUpdate{id: r.ID, actor: actor, ref: ref, expected: r.UpdatedAt, answer: "İlk yanıt", status: "closed"}
	for _, wrong := range []reportRef{{"another", ref.team, reporter}, {ref.app, uuid.New(), reporter}, {ref.app, ref.team, other}} {
		bad := u
		bad.ref = wrong
		if _, err := s.teamUpdate(ctx, bad); err != ErrNotFound {
			t.Fatalf("changed authorization inputs: %v", err)
		}
	}
	var wg sync.WaitGroup
	var results [2]TeamDetail
	var errs [2]error
	for i := range errs {
		wg.Go(func() { results[i], errs[i] = s.teamUpdate(ctx, u) })
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(errors.Join(errs[:]...), ErrChanged) {
		t.Fatalf("competing changes: %v", errs)
	}
	d := results[0]
	if errs[0] != nil {
		d = results[1]
	}
	if d.Status != "closed" || d.Answer == nil || *d.Answer != u.answer || d.UpdatedAt.Sub(u.expected) != time.Microsecond || d.Reporter == nil || d.Reporter.ID != reporter || d.Reporter.DisplayName != "Ada A" {
		t.Fatal("wrong updated detail")
	}
	check := func(want int, by uuid.UUID) {
		t.Helper()
		var n, linked int
		var stored uuid.UUID
		if err := pool.QueryRow(ctx, `SELECT count(*),count(m.id) FROM problem_report_answer_notices n
         LEFT JOIN mail_outbox m ON m.ref_id=n.id AND m.kind='problem_answered' AND m.done_at IS NULL
         WHERE n.report_id=$1`, r.ID).Scan(&n, &linked); err != nil || n != want || linked != want {
			t.Fatalf("notices %d linked %d: %v", n, linked, err)
		}
		if err := pool.QueryRow(ctx, `SELECT answered_by FROM problem_reports WHERE id=$1`, r.ID).Scan(&stored); err != nil || stored != by {
			t.Fatalf("responder: %v", err)
		}
	}
	check(1, actor)
	u.actor, u.expected = other, d.UpdatedAt
	if same, err := s.teamUpdate(ctx, u); err != nil || !same.UpdatedAt.Equal(u.expected) {
		t.Fatalf("repeat: %v", err)
	}
	check(1, actor)
	// Simulate an enqueue that reports no insert. Neither the correction
	// nor reopening nor a pending snapshot may survive.
	if _, err := pool.Exec(ctx, `CREATE FUNCTION suppress_answer() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END; $$;
       CREATE TRIGGER suppress_answer BEFORE INSERT ON mail_outbox FOR EACH ROW EXECUTE FUNCTION suppress_answer()`); err != nil {
		t.Fatal(err)
	}
	u.status, u.answer = "open", "Yeni yanıt"
	if _, err := s.teamUpdate(ctx, u); err != ErrUnavailable {
		t.Fatalf("outbox failure: %v", err)
	}
	check(1, actor)
	if _, err := pool.Exec(ctx, `DROP TRIGGER suppress_answer ON mail_outbox`); err != nil {
		t.Fatal(err)
	}
	users := user.NewPostgresStore(pool)
	if _, err := users.RequestDeletion(ctx, actor, nil); err != nil {
		t.Fatal(err)
	}
	inactive := u
	inactive.actor = actor
	if _, err := s.teamUpdate(ctx, inactive); err != ErrForbidden {
		t.Fatalf("inactive writer: %v", err)
	}
	reopen := u
	reopen.answer = ""
	reopened, err := s.teamUpdate(ctx, reopen)
	if err != nil || reopened.Status != "open" || reopened.Answer == nil || *reopened.Answer != *d.Answer {
		t.Fatalf("status only: %v", err)
	}
	check(1, actor)
	u.expected = reopened.UpdatedAt
	fixed, err := s.teamUpdate(ctx, u)
	if err != nil || fixed.Answer == nil || *fixed.Answer != u.answer {
		t.Fatalf("correction: %v", err)
	}
	check(2, other)
	var first, second string
	if err := pool.QueryRow(ctx, `SELECT min(answer) FILTER (WHERE revision_at=$1), min(answer) FILTER (WHERE revision_at=$2)
           FROM problem_report_answer_notices WHERE report_id=$3`, d.UpdatedAt, fixed.UpdatedAt, r.ID).Scan(&first, &second); err != nil || first != *d.Answer || second != *fixed.Answer {
		t.Fatal("revision text changed")
	}
	u.actor, u.expected = reporter, fixed.UpdatedAt
	if own, err := s.teamUpdate(ctx, u); err != nil || own.Reporter != nil {
		t.Fatalf("own detail: %v", err)
	}
	if _, err := users.RequestDeletion(ctx, reporter, nil); err != nil {
		t.Fatal(err)
	}
	u.actor = other
	if _, err := s.teamUpdate(ctx, u); err != ErrNotFound {
		t.Fatalf("inactive reporter: %v", err)
	}
	if err := users.AnonymizeAccount(ctx, reporter, time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM problem_report_answer_notices WHERE report_id=$1`, r.ID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("private copies after erasure: %d %v", left, err)
	}
}
