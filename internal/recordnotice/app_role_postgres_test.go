package recordnotice_test

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/recordnotice"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type notice struct {
	typ    string
	person uuid.UUID
	vars   map[string]any
	// email and name, for a guest alone.
	email, name string
}

type outbox struct {
	t    *testing.T
	pool *pgxpool.Pool
	sent []notice
	// What Keycloak says of Ada's roles ("client:role"): those she holds
	// directly, those through a Group, or that it cannot be read.
	direct, viaGroup map[string]bool
	unread           error
}

func (o *outbox) EffectiveClientRoles(_ context.Context, _ uuid.UUID, client string) ([]string, error) {
	var names []string
	for _, held := range []map[string]bool{o.direct, o.viaGroup} {
		for key, holds := range held {
			if name, ok := strings.CutPrefix(key, client+":"); ok && holds {
				names = append(names, name)
			}
		}
	}
	return names, o.unread
}

func (o *outbox) RecordNotice(_ context.Context, typ, _ string, person uuid.UUID, vars map[string]any) error {
	o.sent = append(o.sent, notice{typ: typ, person: person, vars: vars})
	return nil
}

func (o *outbox) RecordMail(_ context.Context, typ, _, email, fullName string, vars map[string]string) error {
	n := notice{typ: typ, email: email, name: fullName, vars: map[string]any{}}
	for k, v := range vars {
		n.vars[k] = v
	}
	o.sent = append(o.sent, n)
	return nil
}

func newOutbox(t *testing.T) *outbox {
	t.Helper()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	return &outbox{t: t, pool: pool, direct: map[string]bool{}, viaGroup: map[string]bool{}}
}

func (o *outbox) exec(sql string, args ...any) {
	o.t.Helper()
	if _, err := o.pool.Exec(o.t.Context(), sql, args...); err != nil {
		o.t.Fatal(err)
	}
}

func (o *outbox) person(first, last string) uuid.UUID {
	o.t.Helper()
	id := uuid.New()
	if _, _, err := user.NewService(user.NewPostgresStore(o.pool)).Ensure(o.t.Context(), id, user.Profile{Email: id.String() + "@example.test", FirstName: first, LastName: last}); err != nil {
		o.t.Fatal(err)
	}
	return id
}

// pass sends what waits, once its delay is over, and says how much still does.
func (o *outbox) pass() ([]notice, int) {
	o.t.Helper()
	notices, err := recordnotice.New(o.pool, o, o)
	if err != nil {
		o.t.Fatal(err)
	}
	var early int
	if err := o.pool.QueryRow(o.t.Context(), `SELECT count(*) FROM mail_outbox WHERE done_at IS NULL AND next_attempt_at <= now()`).Scan(&early); err != nil || early != 0 {
		o.t.Fatalf("%d due before their delay: %v", early, err)
	}
	o.exec(`UPDATE mail_outbox SET next_attempt_at = now() WHERE done_at IS NULL`)
	o.sent = nil
	if _, err := mailoutbox.NewWorker(mailoutbox.NewPostgresStore(o.pool), notices.Deliverers(), o.t.Logf).Pass(o.t.Context(), 100); err != nil {
		o.t.Fatal(err)
	}
	var left int
	if err := o.pool.QueryRow(o.t.Context(), `SELECT count(*) FROM mail_outbox WHERE done_at IS NULL OR outcome NOT IN ('sent', 'skipped')`).Scan(&left); err != nil {
		o.t.Fatal(err)
	}
	return o.sent, left
}

func (o *outbox) told(when string, want ...notice) {
	o.t.Helper()
	got, left := o.pass()
	if len(got) != len(want) || left != 0 {
		o.t.Fatalf("%s: told %+v and %d not settled, want %d", when, got, left, len(want))
	}
	for i := range want {
		if got[i].typ != want[i].typ || got[i].person != want[i].person || got[i].email != want[i].email || got[i].name != want[i].name || !maps.Equal(got[i].vars, want[i].vars) {
			o.t.Fatalf("%s: told %+v\nwant %+v", when, got[i], want[i])
		}
	}
}

// A role given or taken directly is told as an app assignment is, once, and
// the two undo each other; what the console does tells nobody.
func TestDirectRoleChanges(t *testing.T) {
	o := newOutbox(t)
	ada, admin := o.person("Ada", "Lovelace"), o.person("Leyla", "Test")
	audit := teamaudit.NewPostgres(o.pool)
	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	audit.SetClock(func() time.Time { return now })
	audit.NotifyAppRoles(true)
	record := func(by uuid.UUID, given bool, roles ...string) teamaudit.Record {
		now = now.Add(time.Second)
		for _, role := range roles {
			o.direct[role] = given
		}
		r := teamaudit.Record{
			Actor:  teamaudit.Actor{ID: by, Basis: teamaudit.BasisPrivileged},
			Action: teamaudit.ActionUserRoles, TargetUserID: ada,
		}
		if state := (&teamaudit.State{Roles: roles}); given {
			r.After = state
		} else {
			r.Before = state
		}
		return r
	}
	write := func(ctx context.Context, r teamaudit.Record) {
		t.Helper()
		id, err := audit.Begin(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		if err := audit.Finish(ctx, id, teamaudit.OutcomeOK, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	direct := func(given bool, role string) {
		t.Helper()
		write(t.Context(), record(admin, given, role))
	}
	assignment := func(action teamaudit.Action, client, role string) {
		t.Helper()
		r := record(admin, action == teamaudit.ActionAppAssign, client+":"+role)
		r.Before = nil
		r.Action, r.After = action, &teamaudit.State{Client: client, Role: role}
		write(t.Context(), r)
	}
	console := func(given bool, roles ...string) {
		t.Helper()
		r := record(admin, given, roles...)
		r.Actor.Basis, r.Via = teamaudit.BasisConsole, teamaudit.ViaConsole
		if ok, err := audit.RecordConsole(t.Context(), r, now, uuid.NewString()); err != nil || !ok {
			t.Fatalf("console row: %v %v", ok, err)
		}
	}
	told := func(action, role string) notice {
		return notice{typ: mail.AppRoleType, person: ada, vars: map[string]any{
			"AppName": "Panel: kısa link ve sertifika", "RoleName": role, "Action": action,
			"EffectiveAt": "23.12.2026", "ActorName": "Leyla Test",
		}}
	}

	direct(true, "core:url:create")
	o.told("given", told("added", "Kısa link açma"))
	direct(false, "core:url:create")
	o.told("taken", told("removed", "Kısa link açma"))

	write(t.Context(), record(ada, false, "core:url:create"))
	write(teamaudit.WithoutNotice(t.Context()), record(admin, true, "core:url:create"))
	direct(false, "core:event:manage")
	o.told("their own, a service account's, a role of no app")

	direct(true, "core:url:create")
	direct(false, "core:url:create")
	assignment(teamaudit.ActionAppAssign, "core", "url:get")
	direct(false, "core:url:get")
	o.told("undone, by the same way and by the other")
	assignment(teamaudit.ActionAppAssign, "core", "url:get")
	direct(true, "core:event:manage")
	o.told("another role's change", told("added", "Kısa linkleri görme"))

	console(true, "core:url:create", "core:url:delete")
	console(false, "core:url:delete")
	o.told("in the console")
	direct(true, "core:url:delete")
	console(false, "core:url:get", "core:url:delete")
	o.told("given, then taken in the console")

	assignment(teamaudit.ActionAppAssign, "core", "url:get")
	o.told("assigned", told("added", "Kısa linkleri görme"))
	direct(true, "core:url:update")
	o.told("given", told("added", "Kısa link düzenleme"))
	o.viaGroup["core:url:get"], o.viaGroup["core:url:update"] = true, true
	assignment(teamaudit.ActionAppUnassign, "core", "url:get")
	direct(false, "core:url:update")
	o.told("taken, but their Group gives them")
	o.viaGroup["core:url:get"], o.viaGroup["core:url:update"] = false, false

	direct(true, "core:url:get")
	o.unread = errors.New("keycloak is down")
	if got, left := o.pass(); len(got) != 0 || left != 1 {
		t.Fatalf("Keycloak unreadable: told %+v, %d wait; want nothing told and one waiting", got, left)
	}
	o.unread = nil
	o.told("Keycloak is back", told("added", "Kısa linkleri görme"))
	direct(false, "core:url:get")
	o.unread = identity.ErrNotFound
	if got, left := o.pass(); len(got) != 0 || left != 1 {
		t.Fatalf("the first 404: told %+v, %d wait; want nothing told and one waiting", got, left)
	}
	o.told("no longer in Keycloak")
}

func TestAppRoleChanges(t *testing.T) {
	o := newOutbox(t)
	ada, admin := o.person("Ada", "Lovelace"), o.person("Leyla", "Test")
	audit := teamaudit.NewPostgres(o.pool)
	now := time.Date(2026, 12, 22, 22, 30, 0, 0, time.UTC) // The 23rd in Istanbul.
	audit.SetClock(func() time.Time { return now })
	change := func(by uuid.UUID, action teamaudit.Action, to uuid.UUID, role string, outcome teamaudit.Outcome) {
		t.Helper()
		now = now.Add(time.Second)
		if to == ada && outcome == teamaudit.OutcomeOK {
			o.direct["core:"+role] = action == teamaudit.ActionAppAssign
		}
		r := teamaudit.Record{
			Actor:  teamaudit.Actor{ID: by, Basis: teamaudit.BasisPrivileged},
			Action: action, TargetUserID: to, After: &teamaudit.State{Client: "core", Role: role},
		}
		if to == uuid.Nil {
			group := uuid.NewString()
			r.GroupID, r.GroupPath, r.After.ID, r.After.Path = group, "/UYELER/ARGE/WEBLAB", group, "/UYELER/ARGE/WEBLAB"
		}
		id, err := audit.Begin(t.Context(), r)
		if err != nil {
			t.Fatal(err)
		}
		code := ""
		if outcome == teamaudit.OutcomeFailed {
			code = "keycloak_400"
		}
		if err := audit.Finish(t.Context(), id, outcome, code, nil); err != nil {
			t.Fatal(err)
		}
	}
	told := func(action, role, actor string) notice {
		return notice{typ: mail.AppRoleType, person: ada, vars: map[string]any{"AppName": "Panel: kısa link ve sertifika", "RoleName": role, "Action": action, "EffectiveAt": "23.12.2026", "ActorName": actor}}
	}

	change(admin, teamaudit.ActionAppAssign, ada, "certificate:issue", teamaudit.OutcomeOK)
	o.told("off")

	audit.NotifyAppRoles(true)
	change(admin, teamaudit.ActionAppAssign, ada, "certificate:issue", teamaudit.OutcomeOK)
	o.told("given", told("added", "Sertifika verme", "Leyla Test"))
	change(admin, teamaudit.ActionAppUnassign, ada, "certificate:issue", teamaudit.OutcomeOK)
	o.told("taken back", told("removed", "Sertifika verme", "Leyla Test"))

	change(ada, teamaudit.ActionAppAssign, ada, "certificate:issue", teamaudit.OutcomeOK)
	change(admin, teamaudit.ActionAppAssign, uuid.Nil, "certificate:issue", teamaudit.OutcomeOK)
	change(admin, teamaudit.ActionAppAssign, ada, "url:create", teamaudit.OutcomeFailed)
	o.told("their own, a Group's, a failed one")

	change(admin, teamaudit.ActionAppAssign, ada, "url:create", teamaudit.OutcomeOK)
	change(admin, teamaudit.ActionAppUnassign, ada, "url:create", teamaudit.OutcomeOK)
	o.told("given and taken back at once")
	change(admin, teamaudit.ActionAppAssign, ada, "url:create", teamaudit.OutcomeOK)
	change(admin, teamaudit.ActionAppAssign, ada, "url:update", teamaudit.OutcomeOK)
	change(admin, teamaudit.ActionAppUnassign, ada, "url:update", teamaudit.OutcomeOK)
	o.told("another role's undoing", told("added", "Kısa link açma", "Leyla Test"))
	change(admin, teamaudit.ActionAppUnassign, ada, "url:create", teamaudit.OutcomeOK)
	change(admin, teamaudit.ActionAppAssign, ada, "url:create", teamaudit.OutcomeOK)
	change(admin, teamaudit.ActionAppUnassign, ada, "url:create", teamaudit.OutcomeOK)
	o.told("the last of several", told("removed", "Kısa link açma", "Leyla Test"))
	change(admin, teamaudit.ActionAppAssign, ada, "url:create", teamaudit.OutcomeOK)
	change(ada, teamaudit.ActionAppUnassign, ada, "url:create", teamaudit.OutcomeOK)
	o.told("given, then given up by themself")

	change(admin, teamaudit.ActionAppAssign, ada, "url:get", teamaudit.OutcomeOK)
	users := user.NewPostgresStore(o.pool)
	if _, err := users.RequestDeletion(t.Context(), admin, nil); err != nil {
		t.Fatal(err)
	}
	o.told("by an account being erased", told("added", "Kısa linkleri görme", ""))

	change(admin, teamaudit.ActionAppUnassign, ada, "url:get", teamaudit.OutcomeOK)
	if _, err := users.RequestDeletion(t.Context(), ada, nil); err != nil {
		t.Fatal(err)
	}
	o.told("the person is being erased")
}
