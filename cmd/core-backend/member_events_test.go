package main

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/events"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/memberstate"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// fakeMarks is the record as the Keycloak events and memberWatch see it.
type fakeMarks struct {
	in, before, after []uuid.UUID
	wakes, passes     int
	beforeErr         error
	order             []string
}

func (f *fakeMarks) MarkIn(_ context.Context, _ memberstate.Execer, subs ...uuid.UUID) error {
	f.in = append(f.in, subs...)
	return nil
}
func (f *fakeMarks) Wake()          { f.wakes++ }
func (f *fakeMarks) WakeReconcile() { f.passes++ }
func (f *fakeMarks) MarkBefore(_ context.Context, sub uuid.UUID) error {
	f.order = append(f.order, "before")
	if f.beforeErr != nil {
		return f.beforeErr
	}
	f.before = append(f.before, sub)
	return nil
}
func (f *fakeMarks) MarkAfter(_ context.Context, sub uuid.UUID) error {
	f.order = append(f.order, "after")
	f.after = append(f.after, sub)
	return nil
}

// With core's member events on, the person of a user event, of an admin's
// USER event and of a GROUP_MEMBERSHIP event is marked in the event's
// transaction; a deleted Group brings the pass forward; anything else
// marks nobody (and is still unrelated when nothing else acts on it).
func TestKeycloakEventsMarkMembers(t *testing.T) {
	const person = "5f7c2a8e-0000-4000-8000-000000000001"
	const group = "9a1c4e7b-4444-4444-8444-000000000005"
	for name, tc := range map[string]struct {
		key, body string
		marked    bool
		pass      bool
	}{
		"a sign-up":        {"KK.EVENT.CLIENT.e-skylab.SUCCESS.account.REGISTER", `{"id":"1","type":"REGISTER","userId":"` + person + `"}`, true, false},
		"a profile change": {"KK.EVENT.CLIENT.e-skylab.SUCCESS.account.UPDATE_PROFILE", `{"id":"1","type":"UPDATE_PROFILE","userId":"` + person + `"}`, true, false},
		"an admin's change": {"KK.EVENT.ADMIN.e-skylab.SUCCESS.USER.UPDATE",
			`{"id":"1","resourceType":"USER","operationType":"UPDATE","resourcePath":"users/` + person + `"}`, true, false},
		"added to a Group": {"KK.EVENT.ADMIN.e-skylab.SUCCESS.GROUP_MEMBERSHIP.CREATE",
			`{"id":"1","resourceType":"GROUP_MEMBERSHIP","operationType":"CREATE","resourcePath":"users/` + person + `/groups/` + group + `"}`, true, false},
		"removed from a Group": {"KK.EVENT.ADMIN.e-skylab.SUCCESS.GROUP_MEMBERSHIP.DELETE",
			`{"id":"1","resourceType":"GROUP_MEMBERSHIP","operationType":"DELETE","resourcePath":"users/` + person + `/groups/` + group + `"}`, true, false},
		"a deleted Group": {"KK.EVENT.ADMIN.e-skylab.SUCCESS.GROUP.DELETE",
			`{"id":"1","resourceType":"GROUP","operationType":"DELETE","resourcePath":"groups/` + group + `"}`, false, true},
		"a sign-in":          {"KK.EVENT.CLIENT.e-skylab.SUCCESS.account.LOGIN", `{"id":"1","type":"LOGIN","userId":"` + person + `"}`, false, false},
		"a failed change":    {"KK.EVENT.ADMIN.e-skylab.ERROR.USER.UPDATE", `{"id":"1","resourceType":"USER","operationType":"UPDATE","resourcePath":"users/` + person + `","error":"x"}`, false, false},
		"no id in the event": {"KK.EVENT.CLIENT.e-skylab.SUCCESS.account.REGISTER", `{"id":"1","type":"REGISTER","userId":"u"}`, false, false},
		"another realm": {"KK.EVENT.ADMIN.e-skylab-sandbox.SUCCESS.GROUP_MEMBERSHIP.CREATE",
			`{"id":"1","resourceType":"GROUP_MEMBERSHIP","operationType":"CREATE","resourcePath":"users/` + person + `/groups/` + group + `"}`, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			marks := &fakeMarks{}
			s := keycloakEvents(&keycloakHandling{realm: "e-skylab", members: marks, logf: func(string, ...any) {}})
			e, err := s.Decode(events.Message{Body: []byte(tc.body), ContentType: "application/json", RoutingKey: tc.key})
			if err != nil {
				t.Fatal(err)
			}
			e.Queue = s.Queue
			err = s.Handle(context.Background(), nil, e)
			acted := tc.marked || tc.pass
			if acted != (err == nil) || (!acted && !errors.Is(err, events.ErrUnrelated)) {
				t.Fatalf("err = %v", err)
			}
			if tc.marked != (len(marks.in) == 1 && marks.in[0] == uuid.MustParse(person) && marks.wakes == 1) {
				t.Fatalf("marked %v, woken %d", marks.in, marks.wakes)
			}
			if tc.pass != (marks.passes == 1) {
				t.Fatalf("passes %d", marks.passes)
			}
		})
	}
}

// memberWatch marks the person durably before core's membership write and
// at once after it, whatever the write answered; a mark it cannot write
// before stops the write. A Group moved or deleted brings the pass forward.
func TestMemberWatch(t *testing.T) {
	ctx := context.Background()
	m := identity.NewMemory()
	m.PutGroup(identity.Group{ID: "g", Name: "UYELER", Path: "/UYELER"})
	m.PutGroup(identity.Group{ID: "t", Name: "T", Path: "/UYELER/T"})
	m.PutGroup(identity.Group{ID: "p", Name: "P", Path: "/UYELER/P"})
	person := uuid.New()
	m.PutUser(identity.Person{ID: person})
	marks := &fakeMarks{}
	w := &memberWatch{Directory: m, marks: marks, logf: t.Logf}
	if err := w.AddMember(ctx, "g", person); err != nil {
		t.Fatal(err)
	}
	if err := w.RemoveMember(ctx, "g", person); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(marks.order, []string{"before", "after", "before", "after"}) || len(marks.before) != 2 || len(marks.after) != 2 {
		t.Fatalf("marks %v", marks.order)
	}
	// A write that fails still marks after: it may have happened.
	if err := w.AddMember(ctx, "nope", person); err == nil {
		t.Fatal("added to a Group that is not there")
	}
	if len(marks.after) != 3 {
		t.Fatalf("after a failed write: %v", marks.order)
	}
	// No durable mark, no write.
	marks.beforeErr = errors.New("database down")
	if err := w.AddMember(ctx, "g", person); !errors.Is(err, teamaudit.ErrUnavailable) {
		t.Fatalf("wrote without a mark: %v", err)
	}
	if groups, _ := m.GroupsForUser(ctx, person); len(groups) != 0 {
		t.Fatalf("the write went through: %v", groups)
	}
	if _, err := w.MoveGroup(ctx, "t", "p"); err != nil {
		t.Fatal(err)
	}
	if err := w.DeleteGroup(ctx, "t"); err != nil {
		t.Fatal(err)
	}
	if marks.passes != 2 {
		t.Fatalf("passes %d", marks.passes)
	}
}

// accountWatch marks the person whose account core turns off or on, before
// and after the write, whatever it answered; a mark it cannot write before
// stops the write. The other account writes pass through unmarked.
func TestAccountWatch(t *testing.T) {
	ctx := context.Background()
	accounts := identity.NewMemoryAccounts()
	person := uuid.New()
	accounts.PutAccount(identity.AccountUser{ID: person, Enabled: true})
	marks := &fakeMarks{}
	w := &accountWatch{AccountDirectory: accounts, watch: &memberWatch{marks: marks, logf: t.Logf}}
	if err := w.SetEnabled(ctx, person, false); err != nil {
		t.Fatal(err)
	}
	if u, _ := accounts.AccountUser(ctx, person); u.Enabled {
		t.Fatal("not turned off")
	}
	if err := w.SetEnabled(ctx, person, true); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(marks.order, []string{"before", "after", "before", "after"}) || !slices.Equal(marks.after, []uuid.UUID{person, person}) {
		t.Fatalf("marks %v %v", marks.order, marks.after)
	}
	if err := w.LogoutAllSessions(ctx, person); err != nil {
		t.Fatal(err)
	}
	if len(marks.order) != 4 {
		t.Fatalf("a write other than enable marked: %v", marks.order)
	}
	// No durable mark, no write.
	marks.beforeErr = errors.New("database down")
	if err := w.SetEnabled(ctx, person, false); !errors.Is(err, teamaudit.ErrUnavailable) {
		t.Fatalf("wrote without a mark: %v", err)
	}
	if u, _ := accounts.AccountUser(ctx, person); !u.Enabled {
		t.Fatal("the write went through")
	}
	if accountDirectory(accounts, nil, t.Logf) != identity.AccountDirectory(accounts) {
		t.Fatal("watched with the events off")
	}
}
