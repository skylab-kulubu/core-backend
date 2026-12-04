package memberstate_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/memberstate"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// fakeDir answers as identity.ClubMembers would: the people it knows, the
// rest not found; a tree; and a failure when told.
type fakeDir struct {
	mu      sync.Mutex
	answers map[uuid.UUID]identity.ClubMemberStatus
	tree    []identity.ClubTreeMember
	fail    error
	// failFor fails every question that names it.
	failFor uuid.UUID
	// failOne fails every question that names one person only.
	failOne error
	// hang keeps every question until its context ends (a Keycloak that
	// never answers), then fails it as identity.ClubMembers does.
	hang bool
	// during runs inside Resolve (a mark that comes while a person is read).
	during func()
	asked  [][]uuid.UUID
}

// set answers sub with the account on (identity answers Enabled for a
// person found and not being erased only).
func (f *fakeDir) set(sub uuid.UUID, found, erasing, member, yk bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[sub] = identity.ClubMemberStatus{Sub: sub, Found: found, Erasing: erasing, Member: member, YK: yk,
		Enabled: found && !erasing}
}

// setOff answers sub found with the account turned off in Keycloak.
func (f *fakeDir) setOff(sub uuid.UUID, member, yk bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[sub] = identity.ClubMemberStatus{Sub: sub, Found: true, Member: member, YK: yk}
}

// setTree replaces the trees.
func (f *fakeDir) setTree(tree ...identity.ClubTreeMember) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tree = tree
}

func (f *fakeDir) Resolve(ctx context.Context, subs []uuid.UUID) ([]identity.ClubMemberStatus, error) {
	f.mu.Lock()
	during := f.during
	f.during = nil
	f.asked = append(f.asked, append([]uuid.UUID(nil), subs...))
	if f.hang {
		f.mu.Unlock()
		<-ctx.Done()
		return nil, fmt.Errorf("%w: person: %v", identity.ErrClubMembersUnreachable, ctx.Err())
	}
	if f.fail != nil {
		f.mu.Unlock()
		return nil, f.fail
	}
	if f.failOne != nil && len(subs) == 1 {
		f.mu.Unlock()
		return nil, f.failOne
	}
	for _, sub := range subs {
		if f.failFor != uuid.Nil && sub == f.failFor {
			f.mu.Unlock()
			return nil, errors.New("identity: club members unavailable: person")
		}
	}
	out := make([]identity.ClubMemberStatus, len(subs))
	for i, sub := range subs {
		a, ok := f.answers[sub]
		if !ok {
			a = identity.ClubMemberStatus{Sub: sub}
		}
		out[i] = a
	}
	f.mu.Unlock()
	if during != nil {
		during()
	}
	return out, nil
}

func (f *fakeDir) Tree(context.Context) ([]identity.ClubTreeMember, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return nil, f.fail
	}
	return append([]identity.ClubTreeMember(nil), f.tree...), nil
}

func migrated(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

type outboxRow struct {
	Type    string
	Sub     string
	Version int64
}

// outbox empties the outbox and returns what it held, oldest first.
func outbox(t *testing.T, pool *pgxpool.Pool) []outboxRow {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `DELETE FROM core_event_outbox RETURNING type, body, created_at, id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type raw struct {
		row     outboxRow
		created time.Time
		id      uuid.UUID
	}
	var got []raw
	for rows.Next() {
		var kind string
		var body []byte
		var created time.Time
		var id uuid.UUID
		if err := rows.Scan(&kind, &body, &created, &id); err != nil {
			t.Fatal(err)
		}
		var envelope struct {
			ID   string           `json:"id"`
			Type string           `json:"type"`
			Data memberstate.Data `json:"data"`
		}
		if err := json.Unmarshal(body, &envelope); err != nil {
			t.Fatal(err)
		}
		if envelope.Type != "com.yildizskylab."+kind || envelope.ID != id.String() {
			t.Fatalf("row %s/%s carries %s/%s", id, kind, envelope.ID, envelope.Type)
		}
		got = append(got, raw{outboxRow{kind, envelope.Data.Sub, envelope.Data.Version}, created, id})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	out := make([]outboxRow, len(got))
	for i, r := range got {
		out[i] = r.row
	}
	return out
}

func recordedState(t *testing.T, pool *pgxpool.Pool, sub uuid.UUID) string {
	t.Helper()
	var member, yk, erasing, disabled bool
	err := pool.QueryRow(context.Background(), `SELECT member, yk, erasing, disabled FROM member_states WHERE sub = $1`, sub).
		Scan(&member, &yk, &erasing, &disabled)
	if err != nil {
		return "none"
	}
	s := ""
	for _, part := range []struct {
		on   bool
		name string
	}{{member, "member"}, {yk, "yk"}, {erasing, "erasing"}, {disabled, "off"}} {
		if part.on {
			if s != "" {
				s += "+"
			}
			s += part.name
		}
	}
	return s
}

func count(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

type relayWakes struct{ n int }

func (r *relayWakes) Wake() { r.n++ }

// The record's whole life against PostgreSQL: the first pass records
// everyone without events, marks wait for it, each change is recorded with
// its events in one transaction (version from the sequence), the erasure
// request marks its person in its own transaction, an erasure finished
// leaves without an event, a mark that comes during a read survives it, a
// failed read puts the marks off, and the hourly pass marks only what
// disagrees.
func TestRecorder(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	member, yk, newcomer, stranger := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	dir := &fakeDir{answers: map[uuid.UUID]identity.ClubMemberStatus{}, tree: []identity.ClubTreeMember{
		{Sub: member, Member: true},
		{Sub: yk, Member: true, YK: true},
	}}
	dir.set(member, true, false, true, false)
	dir.set(yk, true, false, true, true)
	relay := &relayWakes{}
	r := memberstate.NewRecorder(pool, dir, memberstate.Options{Relay: relay})

	// A deletion request before the first pass marks nobody (nothing
	// reads marks yet).
	users := user.NewPostgresStore(pool)
	if _, _, err := users.Upsert(ctx, user.User{ID: stranger, Email: "stranger@example.test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := users.RequestDeletion(ctx, stranger, nil); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT count(*) FROM member_state_checks`); n != 0 {
		t.Fatalf("marks before the first pass: %d", n)
	}
	// A mark made before the first pass waits for it.
	if err := r.MarkAfter(ctx, newcomer); err != nil {
		t.Fatal(err)
	}
	if n, err := r.ReadMarks(ctx); err != nil || n != 0 {
		t.Fatalf("read before the first pass: %d %v", n, err)
	}

	// The first pass: everyone recorded, no event.
	if ran, err := r.Reconcile(ctx, false); err != nil || !ran {
		t.Fatalf("first pass: %v %v", ran, err)
	}
	if recordedState(t, pool, member) != "member" || recordedState(t, pool, yk) != "member+yk" {
		t.Fatalf("baseline: %s %s", recordedState(t, pool, member), recordedState(t, pool, yk))
	}
	if got := outbox(t, pool); len(got) != 0 {
		t.Fatalf("the first pass published %v", got)
	}
	// Not due again within the hour.
	if ran, err := r.Reconcile(ctx, false); err != nil || ran {
		t.Fatalf("second pass at once: %v %v", ran, err)
	}

	// The waiting mark is read now: the newcomer is nobody yet.
	if n, err := r.ReadMarks(ctx); err != nil || n != 1 {
		t.Fatalf("read: %d %v", n, err)
	}
	if got := outbox(t, pool); len(got) != 0 || recordedState(t, pool, newcomer) != "none" {
		t.Fatalf("nobody published %v", got)
	}

	// The newcomer joins (core's own write: a mark before, one after).
	if err := r.MarkBefore(ctx, newcomer); err != nil {
		t.Fatal(err)
	}
	if n, _ := r.ReadMarks(ctx); n != 0 {
		t.Fatal("a mark before a write was read before the write could be over")
	}
	dir.set(newcomer, true, false, true, false)
	if err := r.MarkAfter(ctx, newcomer); err != nil {
		t.Fatal(err)
	}
	if n, err := r.ReadMarks(ctx); err != nil || n != 1 {
		t.Fatalf("read: %d %v", n, err)
	}
	joined := outbox(t, pool)
	if len(joined) != 1 || joined[0].Type != "core.member.joined" || joined[0].Sub != newcomer.String() || joined[0].Version < 1 {
		t.Fatalf("joined: %+v", joined)
	}
	if relay.n == 0 {
		t.Fatal("the relay was not woken")
	}

	// YK left and the club left, one change each; versions grow.
	dir.set(yk, true, false, true, false)
	dir.set(member, true, false, false, false)
	if err := r.MarkIn(ctx, pool, yk, member); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadMarks(ctx); err != nil {
		t.Fatal(err)
	}
	left := outbox(t, pool)
	types := map[string]outboxRow{}
	for _, e := range left {
		types[e.Type+" "+e.Sub] = e
	}
	ykLeft, memberLeft := types["core.yk.left "+yk.String()], types["core.member.left "+member.String()]
	if len(left) != 2 || ykLeft.Version <= joined[0].Version || memberLeft.Version <= joined[0].Version || ykLeft.Version == memberLeft.Version {
		t.Fatalf("left: %+v", left)
	}
	if recordedState(t, pool, yk) != "member" || recordedState(t, pool, member) != "none" {
		t.Fatalf("after leaving: %s %s", recordedState(t, pool, yk), recordedState(t, pool, member))
	}

	// The erasure request marks its person in its own transaction while
	// the recorder is on (Run says so at startup); off, nobody.
	if err := memberstate.SetEnabled(ctx, pool, false); err != nil {
		t.Fatal(err)
	}
	offPerson := uuid.New()
	if _, _, err := users.Upsert(ctx, user.User{ID: offPerson, Email: "off@example.test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := users.RequestDeletion(ctx, offPerson, nil); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT count(*) FROM member_state_checks WHERE sub = $1`, offPerson); n != 0 {
		t.Fatalf("marked while off: %d", n)
	}
	if err := memberstate.SetEnabled(ctx, pool, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := users.Upsert(ctx, user.User{ID: yk, Email: "yk@example.test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := users.RequestDeletion(ctx, yk, nil); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT count(*) FROM member_state_checks WHERE sub = $1`, yk); n != 1 {
		t.Fatalf("the erasure request did not mark: %d", n)
	}
	dir.set(yk, true, true, false, false)
	if _, err := r.ReadMarks(ctx); err != nil {
		t.Fatal(err)
	}
	erasing := outbox(t, pool)
	if len(erasing) != 1 || erasing[0].Type != "core.account.erasure_started" || recordedState(t, pool, yk) != "member+erasing" {
		t.Fatalf("erasure: %+v %s", erasing, recordedState(t, pool, yk))
	}
	// Finished: the person leaves the record without an event.
	dir.set(yk, false, false, false, false)
	if err := r.MarkIn(ctx, pool, yk); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadMarks(ctx); err != nil {
		t.Fatal(err)
	}
	if got := outbox(t, pool); len(got) != 0 || recordedState(t, pool, yk) != "none" {
		t.Fatalf("erasure done: %+v %s", got, recordedState(t, pool, yk))
	}

	// A mark that comes while the person is read is not lost.
	dir.mu.Lock()
	dir.during = func() {
		if err := memberstate.Mark(ctx, pool, []uuid.UUID{newcomer}, 0); err != nil {
			t.Error(err)
		}
	}
	dir.mu.Unlock()
	if err := r.MarkIn(ctx, pool, newcomer); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadMarks(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT count(*) FROM member_state_checks WHERE sub = $1 AND leased_until IS NULL`, newcomer); n != 1 {
		t.Fatalf("a mark made during the read was lost: %d", n)
	}
	if n, err := r.ReadMarks(ctx); err != nil || n != 1 {
		t.Fatalf("read again: %d %v", n, err)
	}
	if n := count(t, pool, `SELECT count(*) FROM member_state_checks`); n != 0 {
		t.Fatalf("marks left: %d", n)
	}

	// A reader whose lease went to another changes nothing.
	dir.set(newcomer, true, false, false, false)
	dir.mu.Lock()
	dir.during = func() {
		if _, err := pool.Exec(ctx, `UPDATE member_state_checks SET lease = gen_random_uuid()`); err != nil {
			t.Error(err)
		}
	}
	dir.mu.Unlock()
	if err := r.MarkIn(ctx, pool, newcomer); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadMarks(ctx); err != nil {
		t.Fatal(err)
	}
	if got := outbox(t, pool); len(got) != 0 || recordedState(t, pool, newcomer) != "member" {
		t.Fatalf("a lost lease recorded %+v %s", got, recordedState(t, pool, newcomer))
	}
	if _, err := pool.Exec(ctx, `DELETE FROM member_state_checks`); err != nil {
		t.Fatal(err)
	}
	dir.set(newcomer, true, false, true, false)

	// One person core cannot answer for waits alone: the others are
	// recorded.
	stuck := uuid.New()
	dir.set(stuck, true, false, true, false)
	dir.mu.Lock()
	dir.failFor = stuck
	dir.mu.Unlock()
	alone := uuid.New()
	dir.set(alone, true, false, true, true)
	if err := r.MarkIn(ctx, pool, stuck, alone); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadMarks(ctx); err == nil {
		t.Fatal("the person core could not answer for was not reported")
	}
	if got := outbox(t, pool); len(got) != 2 || recordedState(t, pool, alone) != "member+yk" || recordedState(t, pool, stuck) != "none" {
		t.Fatalf("isolation: %+v %s %s", got, recordedState(t, pool, alone), recordedState(t, pool, stuck))
	}
	if n := count(t, pool, `SELECT count(*) FROM member_state_checks WHERE sub = $1 AND attempts = 1 AND lease IS NULL`, stuck); n != 1 {
		t.Fatalf("the person core could not answer for was not put off alone: %d", n)
	}
	dir.mu.Lock()
	dir.failFor = uuid.Nil
	dir.mu.Unlock()
	if _, err := pool.Exec(ctx, `DELETE FROM member_state_checks`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM member_states WHERE sub = $1`, alone); err != nil {
		t.Fatal(err)
	}

	// A read that fails puts the marks off; nothing is recorded.
	dir.mu.Lock()
	dir.fail = errors.New("identity: club members unavailable")
	dir.mu.Unlock()
	if err := r.MarkIn(ctx, pool, newcomer); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadMarks(ctx); err == nil {
		t.Fatal("a failed read was not reported")
	}
	if n := count(t, pool, `SELECT count(*) FROM member_state_checks WHERE sub = $1 AND attempts = 1 AND leased_until IS NULL AND due_at > clock_timestamp()`, newcomer); n != 1 {
		t.Fatalf("the mark was not put off: %d", n)
	}
	// A failed tree read marks nobody.
	if ran, err := r.Reconcile(ctx, true); !ran || err == nil {
		t.Fatalf("a failed pass: %v %v", ran, err)
	}
	dir.mu.Lock()
	dir.fail = nil
	dir.mu.Unlock()
	if _, err := pool.Exec(ctx, `DELETE FROM member_state_checks`); err != nil {
		t.Fatal(err)
	}

	// The hourly pass marks only who disagrees: someone added in the
	// console (no event), the newcomer recorded the same is not marked.
	console := uuid.New()
	dir.mu.Lock()
	dir.tree = []identity.ClubTreeMember{{Sub: newcomer, Member: true}, {Sub: console, Member: true, YK: true}}
	dir.mu.Unlock()
	dir.set(console, true, false, true, true)
	if ran, err := r.Reconcile(ctx, true); err != nil || !ran {
		t.Fatalf("pass: %v %v", ran, err)
	}
	if n := count(t, pool, `SELECT count(*) FROM member_state_checks`); n != 1 ||
		count(t, pool, `SELECT count(*) FROM member_state_checks WHERE sub = $1`, console) != 1 {
		t.Fatalf("the pass marked %d", n)
	}
	if _, err := r.ReadMarks(ctx); err != nil {
		t.Fatal(err)
	}
	if got := outbox(t, pool); len(got) != 2 {
		t.Fatalf("console change: %+v", got)
	}
	metrics := r.Prometheus()
	for _, want := range []string{
		`skylab_member_state_changes_total{type="com.yildizskylab.core.member.joined"} 3`,
		`skylab_member_state_passes_total{result="baseline"} 1`,
		`skylab_member_state_passes_total{result="failed"} 1`,
		`skylab_member_state_read_failures_total 2`,
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("metrics lack %s:\n%s", want, metrics)
		}
	}
}

// core.account.disabled and core.account.enabled (docs/core-events.md):
// the first pass records the account's flag without an event; a Keycloak
// event's mark publishes the change once, in the change's transaction,
// whoever turned it; the same answer read again publishes nothing; the
// hourly pass catches a change no mark brought; an erasure publishes only
// erasure_started; an account without a relation publishes nothing.
func TestRecorderAccountFlag(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	on, offFirst, erased, stranger := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	dir := &fakeDir{answers: map[uuid.UUID]identity.ClubMemberStatus{}}
	dir.setTree(
		identity.ClubTreeMember{Sub: on, Member: true},
		identity.ClubTreeMember{Sub: offFirst, Member: true, YK: true, Disabled: true},
		identity.ClubTreeMember{Sub: erased, YK: true},
	)
	dir.set(on, true, false, true, false)
	dir.setOff(offFirst, true, true)
	dir.set(erased, true, false, false, true)
	r := memberstate.NewRecorder(pool, dir, memberstate.Options{})
	read := func(subs ...uuid.UUID) []outboxRow {
		t.Helper()
		if len(subs) > 0 {
			if err := r.MarkIn(ctx, pool, subs...); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := r.ReadMarks(ctx); err != nil {
			t.Fatal(err)
		}
		return outbox(t, pool)
	}
	only := func(what string, got []outboxRow, typ string, sub uuid.UUID) {
		t.Helper()
		if len(got) != 1 || got[0].Type != typ || got[0].Sub != sub.String() || got[0].Version < 1 {
			t.Fatalf("%s: %+v, want one %s for %s", what, got, typ, sub)
		}
	}

	// The first pass records the flag, with no event.
	if ran, err := r.Reconcile(ctx, false); err != nil || !ran {
		t.Fatalf("first pass: %v %v", ran, err)
	}
	if recordedState(t, pool, on) != "member" || recordedState(t, pool, offFirst) != "member+yk+off" {
		t.Fatalf("baseline: %s %s", recordedState(t, pool, on), recordedState(t, pool, offFirst))
	}
	if got := outbox(t, pool); len(got) != 0 {
		t.Fatalf("the first pass published %v", got)
	}

	// Turned off (an admin's USER UPDATE marks the person): one event.
	dir.setOff(on, true, false)
	only("turned off", read(on), "core.account.disabled", on)
	if recordedState(t, pool, on) != "member+off" {
		t.Fatalf("after turning off: %s", recordedState(t, pool, on))
	}
	// The same answer read again publishes nothing.
	if got := read(on); len(got) != 0 {
		t.Fatalf("read again: %+v", got)
	}
	// Turned on again.
	dir.set(on, true, false, true, false)
	only("turned on", read(on), "core.account.enabled", on)
	if recordedState(t, pool, on) != "member" {
		t.Fatalf("after turning on: %s", recordedState(t, pool, on))
	}

	// A change no mark brought (a lost Keycloak event): the hourly pass
	// sees the trees' flag differ and marks the person.
	dir.setOff(on, true, false)
	dir.setTree(
		identity.ClubTreeMember{Sub: on, Member: true, Disabled: true},
		identity.ClubTreeMember{Sub: offFirst, Member: true, YK: true, Disabled: true},
		identity.ClubTreeMember{Sub: erased, YK: true},
	)
	if ran, err := r.Reconcile(ctx, true); err != nil || !ran {
		t.Fatalf("pass: %v %v", ran, err)
	}
	if n := count(t, pool, `SELECT count(*) FROM member_state_checks`); n != 1 {
		t.Fatalf("the pass marked %d, want the one turned off", n)
	}
	only("the pass", read(), "core.account.disabled", on)

	// An erasure turns the account off itself: only erasure_started.
	dir.set(erased, true, true, false, false)
	only("erasure", read(erased), "core.account.erasure_started", erased)
	if recordedState(t, pool, erased) != "yk+erasing" {
		t.Fatalf("erasure: %s", recordedState(t, pool, erased))
	}

	// An account without a relation is not core's to publish.
	dir.setOff(stranger, false, false)
	if got := read(stranger); len(got) != 0 || recordedState(t, pool, stranger) != "none" {
		t.Fatalf("a stranger: %+v %s", got, recordedState(t, pool, stranger))
	}

	// Turned on as they leave: the consumer's block is not left behind.
	dir.set(offFirst, true, false, false, false)
	got := read(offFirst)
	types := []string{}
	for _, e := range got {
		types = append(types, e.Type)
	}
	if strings.Join(types, " ") != "core.member.left core.yk.left core.account.enabled" || got[0].Version != got[2].Version {
		t.Fatalf("turned on as they leave: %+v", got)
	}
}

// A Keycloak that does not answer keeps no mark past its lease: at its
// first failure everyone not answered yet is put off (not asked one by one,
// 30 seconds each), and a question that hangs ends before the lease does.
func TestReadMarksKeycloakUnreachable(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	dir := &fakeDir{answers: map[uuid.UUID]identity.ClubMemberStatus{}}
	const lease = 2 * time.Second
	r := memberstate.NewRecorder(pool, dir, memberstate.Options{Lease: lease})
	if ran, err := r.Reconcile(ctx, false); err != nil || !ran {
		t.Fatalf("first pass: %v %v", ran, err)
	}
	people := []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}
	unreachable := fmt.Errorf("%w: person: keycloak user read failed", identity.ErrClubMembersUnreachable)
	for name, c := range map[string]struct {
		set   func()
		asked int
	}{
		// The batch's question gets no answer: nobody is asked alone.
		"batch": {func() { dir.fail, dir.failFor, dir.failOne, dir.hang = unreachable, uuid.Nil, nil, false }, 1},
		// The batch fails for one person, the first question alone gets
		// no answer: the rest are not asked.
		"alone": {func() { dir.fail, dir.failFor, dir.failOne, dir.hang = nil, people[0], unreachable, false }, 2},
		// Keycloak keeps the question: it ends before the lease does.
		"hang": {func() { dir.fail, dir.failFor, dir.failOne, dir.hang = nil, uuid.Nil, nil, true }, 1},
	} {
		// Whatever the order, the next case starts clean.
		if _, err := pool.Exec(ctx, `DELETE FROM member_state_checks`); err != nil {
			t.Fatal(err)
		}
		dir.mu.Lock()
		c.set()
		dir.asked = nil
		dir.mu.Unlock()
		if err := r.MarkIn(ctx, pool, people...); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		n, err := r.ReadMarks(ctx)
		took := time.Since(start)
		if n != len(people) || !errors.Is(err, identity.ErrClubMembersUnreachable) {
			t.Fatalf("%s: %d %v", name, n, err)
		}
		if took >= lease {
			t.Fatalf("%s: the read took %v, past the lease", name, took)
		}
		dir.mu.Lock()
		asked := len(dir.asked)
		dir.mu.Unlock()
		if asked != c.asked {
			t.Fatalf("%s: %d questions, want %d", name, asked, c.asked)
		}
		if got := count(t, pool, `SELECT count(*) FROM member_state_checks
			WHERE attempts = 1 AND lease IS NULL AND leased_until IS NULL AND due_at > clock_timestamp()`); got != len(people) {
			t.Fatalf("%s: %d marks put off, want %d", name, got, len(people))
		}
		if got := outbox(t, pool); len(got) != 0 {
			t.Fatalf("%s: published %+v", name, got)
		}
	}
	if metrics := r.Prometheus(); !strings.Contains(metrics, "skylab_member_state_read_failures_total 9\n") {
		t.Fatalf("metrics:\n%s", metrics)
	}
}

// Mark's two kinds: a mark before a write is due after the grace and puts
// an immediate one off; a mark after brings it forward. Each moves the
// generation on.
func TestMark(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	sub := uuid.New()
	due := func() (time.Duration, int64) {
		var seconds float64
		var generation int64
		if err := pool.QueryRow(ctx, `SELECT EXTRACT(EPOCH FROM due_at - clock_timestamp())::float8, generation FROM member_state_checks WHERE sub = $1`, sub).
			Scan(&seconds, &generation); err != nil {
			t.Fatal(err)
		}
		return time.Duration(seconds * float64(time.Second)), generation
	}
	if err := memberstate.Mark(ctx, pool, []uuid.UUID{sub, uuid.Nil}, 0); err != nil {
		t.Fatal(err)
	}
	if in, g := due(); in > time.Second || g != 1 {
		t.Fatalf("immediate: %s %d", in, g)
	}
	if err := memberstate.Mark(ctx, pool, []uuid.UUID{sub}, memberstate.WriteGrace); err != nil {
		t.Fatal(err)
	}
	if in, g := due(); in < memberstate.WriteGrace-5*time.Second || g != 2 {
		t.Fatalf("before a write: %s %d", in, g)
	}
	if err := memberstate.Mark(ctx, pool, []uuid.UUID{sub}, 0); err != nil {
		t.Fatal(err)
	}
	if in, g := due(); in > time.Second || g != 3 {
		t.Fatalf("after the write: %s %d", in, g)
	}
	if n := count(t, pool, `SELECT count(*) FROM member_state_checks`); n != 1 {
		t.Fatalf("the nil id was marked: %d", n)
	}
}
