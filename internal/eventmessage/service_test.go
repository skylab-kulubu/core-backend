package eventmessage

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestAccess(t *testing.T) {
	now := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	sub := uuid.New()
	ev := event.Event{ID: uuid.New(), OwnerTeam: "WEBLAB", Status: event.StatusPublished,
		CoOrganizers: []event.CoOrganizerTeam{{Code: "ARTLAB", Management: event.ManagementLeaders}, {Code: "MOBIL", Management: event.ManagementMembers}},
		DoorStaffIDs: []uuid.UUID{sub}}
	owner := "/UYELER/ARGE/WEBLAB/LIDERLER"
	for _, mode := range []authz.RoleMode{authz.RoleModeGroups, authz.RoleModeBoth, authz.RoleModeRoles} {
		policy := authz.DefaultPolicy()
		policy.RoleMode = mode
		az := authz.NewAuthorizer(policy)
		for _, tc := range []struct {
			name          string
			groups, roles []string
			write, all    bool
		}{
			{"owner", []string{owner}, nil, true, true},
			{"coordinator", []string{"/UYELER/ARGE/WEBLAB/KOORDINATORLER"}, nil, true, true},
			{"co-organizer team", []string{"/UYELER/ARTLAB/LIDERLER"}, nil, true, true},
			{"co-organizer member", []string{"/UYELER/ARTLAB"}, nil, false, false},
			{"open management", []string{"/UYELER/MOBIL"}, nil, true, true},
			{"unrelated team", []string{"/UYELER/OTHER/LIDERLER"}, nil, false, false},
			{"owner member", []string{"/UYELER/ARGE/WEBLAB"}, nil, false, false},
			{"door only", nil, nil, false, false},
			{"DK", []string{"/UYELER/DK"}, []string{authz.RoleGlobalRead}, false, true},
			{"DK and editor", []string{owner, "/UYELER/DK"}, []string{authz.RoleGlobalRead}, false, true},
			{"YK", []string{"/UYELER/YK"}, authz.PermissionRoles(), true, true},
			{"ADMIN", []string{"/ADMIN"}, authz.PermissionRoles(), true, true},
		} {
			p := authz.Principal{ID: sub.String(), Groups: tc.groups, Roles: tc.roles}
			v := accessFor(az, p, ev, now)
			if CanSend(v) != tc.write || CanReadAll(v) != tc.all {
				t.Errorf("%s %s: write %t, all %t", mode, tc.name, CanSend(v), CanReadAll(v))
			}
		}
	}
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	end := now.Add(-event.CoOrganizerPersonGrace)
	ev.EndDate = &end
	ev.CoOrganizerIDs = []uuid.UUID{sub}
	person := authz.Principal{ID: sub.String()}
	if !CanSend(accessFor(az, person, ev, now.Add(-1))) || CanReadAll(accessFor(az, person, ev, now)) {
		t.Fatal("personal co-organizer expiry")
	}
}

type testStore struct {
	ev        event.Event
	now       time.Time
	rows      []Message
	groups    map[uuid.UUID][]Group
	delivered map[uuid.UUID][]uuid.UUID
	requests  map[string]Message
	available bool
	directory error
	audiences int
	actions   []teamaudit.Action
	onAudit   func()
	onLock    func()
	inTx      bool
	failAudit bool
}

func testPrincipal(groups ...string) authz.Principal {
	return authz.Principal{ID: uuid.NewString(), Groups: groups}
}
func asActor(ctx context.Context, p authz.Principal) context.Context {
	return teamaudit.WithActor(ctx, teamaudit.Actor{ID: uuid.MustParse(p.ID)})
}
func newFixture() (*Service, *testStore, authz.Principal) {
	f := &testStore{
		ev:  event.Event{ID: uuid.New(), OwnerTeam: "WEBLAB", Status: event.StatusPublished},
		now: time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC), available: true,
		groups: make(map[uuid.UUID][]Group), requests: make(map[string]Message),
	}
	return &Service{Store: f, Authz: authz.NewAuthorizer(authz.DefaultPolicy()), Audit: f, Audience: f}, f, testPrincipal("/UYELER/ARGE/WEBLAB/LIDERLER")
}
func (f *testStore) WithEvent(_ context.Context, id uuid.UUID, _ bool, fn func(Tx) error) error {
	if id != f.ev.ID {
		return ErrNotFound
	}
	f.inTx = true
	defer func() { f.inTx = false }()
	return fn(f)
}
func (f *testStore) Event() event.Event { return f.ev }
func (f *testStore) Now() time.Time     { return f.now }
func (f *testStore) Replay(_ context.Context, actor uuid.UUID, hash string) (Message, bool, error) {
	m, ok := f.requests[actor.String()+hash]
	return m, ok, nil
}
func (f *testStore) History(context.Context) ([]Schedule, error) {
	var rows []Schedule
	for _, r := range f.rows {
		rows = append(rows, r.Schedule)
	}
	return rows, nil
}
func (f *testStore) Insert(_ context.Context, actor uuid.UUID, hash string, d Draft) (Message, error) {
	m := Message{ID: uuid.New(), EventID: f.ev.ID, CreatedBy: actor, Draft: d, Schedule: Schedule{CreatedAt: f.now, Status: Queued}}
	if hash != "" {
		f.requests[actor.String()+hash] = m
	}
	f.rows = append(f.rows, m)
	return m, nil
}
func (f *testStore) LockMessage(_ context.Context, id uuid.UUID) (Message, error) {
	if f.onLock != nil {
		f.onLock()
	}
	for _, m := range f.rows {
		if m.ID == id {
			return m, nil
		}
	}
	return Message{}, ErrNotFound
}
func (f *testStore) Cancel(_ context.Context, id uuid.UUID) error {
	for i := range f.rows {
		if f.rows[i].ID == id {
			return f.rows[i].Schedule.Cancel(f.now)
		}
	}
	return ErrNotFound
}
func (f *testStore) List(context.Context) ([]Message, error) { return f.rows, nil }

// holderTicket is the stable Ticket of a holder in one status.
func holderTicket(sub uuid.UUID, g Group) uuid.UUID { return uuid.NewSHA1(sub, []byte(g)) }

// Current gives each holder a registered Ticket per group. available adds
// someone in both groups. The real rule then selects the recipients.
func (f *testStore) Current(_ context.Context, id uuid.UUID, audience []Group) (Snapshot, error) {
	if f.inTx {
		return Snapshot{}, errors.New("audience read inside a transaction")
	}
	if id != f.ev.ID || !validAudience(audience) {
		return Snapshot{}, ErrNotFound
	}
	if f.directory != nil {
		return Snapshot{}, f.directory
	}
	f.audiences++
	s := Snapshot{Owners: map[uuid.UUID]user.User{}, Verified: map[string]commpref.VerifiedAddress{}}
	hold := func(sub uuid.UUID, g Group) {
		s.Owners[sub] = user.User{ID: sub, AccountState: user.AccountActive}
		s.Tickets = append(s.Tickets, ticket.Ticket{ID: holderTicket(sub, g), EventID: id, TicketType: ticket.Registered, OwnerID: &sub, Status: ticket.Status(g)})
	}
	for sub, groups := range f.groups {
		for _, g := range groups {
			hold(sub, g)
		}
	}
	if f.available {
		hold(uuid.UUID{9}, Active)
		hold(uuid.UUID{9}, Waitlisted)
	}
	return s, nil
}
func (f *testStore) Delivered(_ context.Context, tickets []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error) {
	out := make(map[uuid.UUID][]uuid.UUID)
	for message, ids := range f.delivered {
		for _, id := range ids {
			if slices.Contains(tickets, id) {
				out[message] = append(out[message], id)
			}
		}
	}
	return out, nil
}
func (f *testStore) BeginEventAudit(_ context.Context, _ authz.Principal, _ event.Event, action teamaudit.Action) (*ticket.EventAudit, error) {
	if f.inTx || f.failAudit {
		return nil, teamaudit.ErrUnavailable
	}
	f.actions = append(f.actions, action)
	if f.onAudit != nil {
		f.onAudit()
	}
	return new(ticket.EventAudit), nil
}

func TestSendReplayAndLimit(t *testing.T) {
	s, f, p := newFixture()
	ctx := asActor(t.Context(), p)
	send := func(key string) (Item, error) { return s.Send(ctx, p, f.ev.ID, validDraft(), key) }
	if _, err := send(strings.Repeat("a", 129)); !errors.Is(err, ticket.ErrInvalid) {
		t.Fatal("long idempotency key")
	}
	f.available = false
	if _, err := send(""); !errors.Is(err, ErrNoRecipients) {
		t.Fatal("empty audience")
	}
	f.available = true
	first, err := send("request")
	if err != nil || first.Status != Queued || !first.SendsAt.Equal(f.now.Add(time.Minute)) {
		t.Fatalf("first send: %v", err)
	}
	hash, _ := ticket.RequestHash("request")
	if _, ok := f.requests[p.ID+hash]; !ok {
		t.Fatal("key was not hashed")
	}
	if len(f.actions) != 1 || f.actions[0] != teamaudit.ActionEventMessageSend {
		t.Fatal("audit action")
	}
	for i := 1; i < 5; i++ {
		if _, err := send(""); err != nil {
			t.Fatal(err)
		}
	}
	if replay, err := send(" request "); err != nil || replay.ID != first.ID || len(f.actions) != 5 || len(f.rows) != 5 {
		t.Fatal("replay under quota")
	}
	var limited *RateLimitError
	if _, err := send("another"); !errors.As(err, &limited) || limited.RetryAfter != 24*time.Hour {
		t.Fatal("missing limit")
	}
	if err := s.Cancel(ctx, p, f.ev.ID, first.ID); err != nil || f.actions[5] != teamaudit.ActionEventMessageCancel {
		t.Fatalf("undo: %v", err)
	}
	if _, err := send(""); err != nil {
		t.Fatal("cancelled row uses quota")
	}
}

// The audience check applies the worker's rule outside the transactions
// and before the audit row, so an empty audience takes no daily slot.
func TestSendAudienceRule(t *testing.T) {
	s, f, p := newFixture()
	ctx := asActor(t.Context(), p)
	f.available = false
	holder := uuid.New()
	f.groups[holder] = []Group{Waitlisted, "cancelled"}
	d := validDraft()
	d.Audience = []Group{Active}
	if _, err := s.Send(ctx, p, f.ev.ID, d, ""); !errors.Is(err, ErrNoRecipients) || len(f.actions) != 0 || len(f.rows) != 0 {
		t.Fatalf("empty audience: %v", err)
	}
	d.Audience = []Group{Waitlisted}
	if _, err := s.Send(ctx, p, f.ev.ID, d, ""); err != nil || len(f.rows) != 1 || f.audiences != 2 {
		t.Fatalf("waiting list: %v", err)
	}
	f.directory = commpref.ErrAddressDirectoryUnavailable
	if _, err := s.Send(ctx, p, f.ev.ID, d, ""); !errors.Is(err, commpref.ErrAddressDirectoryUnavailable) || len(f.rows) != 1 {
		t.Fatal("unavailable directory")
	}
	if _, err := s.List(t.Context(), authz.Principal{ID: holder.String()}, f.ev.ID); !errors.Is(err, commpref.ErrAddressDirectoryUnavailable) {
		t.Fatal("holder list without directory")
	}
	// A replay needs no audience read.
	f.directory = nil
	first, err := s.Send(ctx, p, f.ev.ID, d, "key")
	if err != nil {
		t.Fatal(err)
	}
	reads := f.audiences
	if again, err := s.Send(ctx, p, f.ev.ID, d, "key"); err != nil || again.ID != first.ID || f.audiences != reads {
		t.Fatal("replay read the audience")
	}
	s.Audience = nil
	if _, err := s.Send(ctx, p, f.ev.ID, d, ""); !errors.Is(err, ErrWorker) {
		t.Fatal("send without the delivery rule")
	}
}

func TestListForTicketHolder(t *testing.T) {
	s, f, p := newFixture()
	other := testPrincipal("/UYELER/OTHER/LIDERLER")
	f.groups[uuid.MustParse(other.ID)] = []Group{Waitlisted}
	for _, status := range []Status{Sent, Queued, Failed, Cancelled, Sending} {
		for _, group := range []Group{Active, Waitlisted} {
			m := Message{ID: uuid.New(), EventID: f.ev.ID, CreatedBy: uuid.MustParse(p.ID), CreatorName: "Yazan", Draft: validDraft(), Schedule: Schedule{CreatedAt: f.now, Status: status}, Counts: Counts{People: 5}}
			m.Audience = []Group{group}
			if status == Sent {
				m.SentAt = &f.now
			}
			f.rows = append(f.rows, m)
		}
	}
	list := func(p authz.Principal) ([]Item, error) { return s.List(t.Context(), p, f.ev.ID) }
	rows, err := list(other)
	if err != nil || len(rows) != 1 || rows[0].ID != f.rows[1].ID || rows[0].Details != nil {
		t.Fatal("holder visibility")
	}
	b, err := json.Marshal(rows[0])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(b, &fields); err != nil || len(fields) != 4 || fields["id"] == nil || fields["title"] == nil || fields["body"] == nil || fields["sentAt"] == nil {
		t.Fatal("unexpected holder fields")
	}
	// An unfinished or failed message shows only where an accepted delivery
	// reached one of the holder's Tickets in that audience. Order: Sent,
	// Queued, Failed, Cancelled, Sending, each for Active then Waitlisted.
	waiting := holderTicket(uuid.MustParse(other.ID), Waitlisted)
	f.delivered = map[uuid.UUID][]uuid.UUID{
		f.rows[3].ID: {waiting}, f.rows[4].ID: {waiting}, f.rows[5].ID: {waiting},
		f.rows[7].ID: {waiting}, f.rows[9].ID: {uuid.New()},
	}
	ids := func(items []Item) []uuid.UUID {
		var out []uuid.UUID
		for _, i := range items {
			out = append(out, i.ID)
		}
		return out
	}
	if rows, err = list(other); err != nil || !slices.Equal(ids(rows), []uuid.UUID{f.rows[1].ID, f.rows[5].ID}) || rows[1].SentAt != nil || rows[1].Details != nil {
		t.Fatalf("delivered visibility: %v", err)
	}
	f.delivered[f.rows[9].ID] = []uuid.UUID{waiting}
	if rows, err = list(other); err != nil || !slices.Equal(ids(rows), []uuid.UUID{f.rows[1].ID, f.rows[5].ID, f.rows[9].ID}) {
		t.Fatal("delivered unfinished message hidden")
	}
	f.groups[uuid.MustParse(other.ID)] = []Group{Active}
	if rows, err = list(other); err != nil || !slices.Equal(ids(rows), []uuid.UUID{f.rows[0].ID}) {
		t.Fatal("delivery to a former waiting-list Ticket still shown")
	}
	f.groups[uuid.MustParse(other.ID)] = []Group{"cancelled"}
	if _, err := list(other); !errors.Is(err, ErrForbidden) {
		t.Fatal("cancelled ticket")
	}
	f.rows[0].CreatedBy = uuid.Nil
	for _, editor := range []authz.Principal{p, testPrincipal("/UYELER/DK")} {
		all, err := list(editor)
		if err != nil || len(all) != len(f.rows) || all[0].Counts.People != 5 || all[0].CreatedBy.Name != user.DeletedDisplayName || all[0].CreatedBy.ID != nil {
			t.Fatal("organizer visibility")
		}
	}
	f.ev.Status = event.StatusDraft
	if _, err := list(other); !errors.Is(err, ErrNotFound) {
		t.Fatal("hidden draft")
	}
	if _, err := list(p); err != nil {
		t.Fatal(err)
	}
}

func TestRejectNonPerson(t *testing.T) {
	s, f, p := newFixture()
	for _, bad := range []authz.Principal{{}, {ID: "guest"}, {ID: user.DeletedSubject.String()}, {ID: uuid.Nil.String()}, {ID: p.ID, Groups: p.Groups, Product: authz.ProductForms}, {ID: p.ID, Groups: p.Groups, ServiceAccount: true}} {
		f.groups[uuid.MustParse(p.ID)] = []Group{Active}
		if _, err := s.Send(t.Context(), bad, f.ev.ID, validDraft(), ""); !errors.Is(err, ErrForbidden) {
			t.Fatal("non-person send")
		}
		if err := s.Cancel(t.Context(), bad, f.ev.ID, uuid.New()); !errors.Is(err, ErrForbidden) {
			t.Fatal("non-person cancel")
		}
		if _, err := s.List(t.Context(), bad, f.ev.ID); !errors.Is(err, ErrForbidden) {
			t.Fatal("non-person list")
		}
	}
}

func TestRecheckAfterLock(t *testing.T) {
	s, f, p := newFixture()
	ctx := asActor(t.Context(), p)
	f.onAudit = func() { f.ev.OwnerTeam = "ARTLAB" }
	if _, err := s.Send(ctx, p, f.ev.ID, validDraft(), ""); !errors.Is(err, ErrForbidden) || len(f.rows) != 0 {
		t.Fatal("lost edit rights")
	}
	f.ev.OwnerTeam = "WEBLAB"
	f.onAudit = nil
	m, err := s.Send(ctx, p, f.ev.ID, validDraft(), "")
	if err != nil {
		t.Fatal(err)
	}
	f.onLock = func() { f.now = m.SendsAt }
	if err := s.Cancel(ctx, p, f.ev.ID, m.ID); !errors.Is(err, ErrAlreadySending) || f.rows[0].Status != Queued {
		t.Fatal("undo crossed the deadline")
	}
}

func TestNoWriteWithoutAudit(t *testing.T) {
	s, f, p := newFixture()
	for _, ctx := range []context.Context{t.Context(), asActor(t.Context(), testPrincipal())} {
		if _, err := s.Send(ctx, p, f.ev.ID, validDraft(), ""); !errors.Is(err, teamaudit.ErrUnavailable) {
			t.Fatal("missing or different audit actor")
		}
	}
	f.failAudit = true
	ctx := asActor(t.Context(), p)
	if _, err := s.Send(ctx, p, f.ev.ID, validDraft(), ""); !errors.Is(err, teamaudit.ErrUnavailable) {
		t.Fatal("missing audit")
	}
	if len(f.rows) != 0 {
		t.Fatal("wrote without audit")
	}
}

func TestConcurrentSend(t *testing.T) {
	s, f, p := newFixture()
	ctx := asActor(t.Context(), p)
	var first Message
	f.onAudit = func() {
		hash, _ := ticket.RequestHash("key")
		first, _ = f.Insert(ctx, uuid.MustParse(p.ID), hash, validDraft())
	}
	replay, err := s.Send(ctx, p, f.ev.ID, validDraft(), "key")
	if err != nil || replay.ID != first.ID || len(f.rows) != 1 {
		t.Fatal("concurrent replay queued another message")
	}
	f.onAudit = func() {
		for len(f.rows) < 5 {
			_, _ = f.Insert(ctx, uuid.New(), "", validDraft())
		}
	}
	var limited *RateLimitError
	if _, err := s.Send(ctx, p, f.ev.ID, validDraft(), "other"); !errors.As(err, &limited) || len(f.rows) != 5 {
		t.Fatal("concurrent quota")
	}
}

func TestCheckEventAtSubmission(t *testing.T) {
	s, f, p := newFixture()
	other := testPrincipal()
	f.ev.Status = event.StatusDraft
	if _, err := s.Send(asActor(t.Context(), other), other, f.ev.ID, validDraft(), ""); !errors.Is(err, ErrNotFound) {
		t.Fatal("draft leak")
	}
	ctx := asActor(t.Context(), p)
	send := func() error { _, err := s.Send(ctx, p, f.ev.ID, validDraft(), ""); return err }
	if !errors.Is(send(), ErrNotPublished) {
		t.Fatal("draft")
	}
	f.ev.Status = event.StatusPublished
	end := f.now.Add(-7 * 24 * time.Hour)
	f.ev.EndDate = &end
	if !errors.Is(send(), ErrEnded) {
		t.Fatal("seven days")
	}
	f.ev.EndDate = nil
	f.onAudit = func() { f.ev.Status = event.StatusCancelled }
	if !errors.Is(send(), ErrCancelled) || len(f.rows) != 0 {
		t.Fatal("cancelled event")
	}
	f.ev.ArchivedAt = &f.now
	if !errors.Is(send(), ErrNotFound) {
		t.Fatal("archived event")
	}
}

func TestLostAccessAndUndo(t *testing.T) {
	s, f, p := newFixture()
	ctx := asActor(t.Context(), p)
	m, err := s.Send(ctx, p, f.ev.ID, validDraft(), "same")
	if err != nil {
		t.Fatal(err)
	}
	dk := testPrincipal("/UYELER/DK")
	if err := s.Cancel(asActor(t.Context(), dk), dk, f.ev.ID, m.ID); !errors.Is(err, ErrForbidden) {
		t.Fatal("auditor cancelled a message")
	}
	f.onAudit = func() { f.ev.OwnerTeam = "ARTLAB" }
	if err := s.Cancel(ctx, p, f.ev.ID, m.ID); !errors.Is(err, ErrForbidden) || f.rows[0].Status != Queued {
		t.Fatal("lost rights during undo")
	}
	if _, err := s.Send(ctx, p, f.ev.ID, validDraft(), "same"); !errors.Is(err, ErrForbidden) {
		t.Fatal("replay after losing rights")
	}
}

func TestCrossEventMessage(t *testing.T) {
	s, f, p := newFixture()
	ctx := asActor(t.Context(), p)
	m, err := s.Send(ctx, p, f.ev.ID, validDraft(), "")
	if err != nil {
		t.Fatal(err)
	}
	f.rows[0].EventID = uuid.New()
	if err := s.Cancel(ctx, p, f.ev.ID, m.ID); !errors.Is(err, ErrNotFound) || f.rows[0].Status != Queued {
		t.Fatal("cancel another event's message")
	}
	if rows, err := s.List(ctx, p, f.ev.ID); !errors.Is(err, ErrNotFound) || rows != nil {
		t.Fatal("listed another event's messages")
	}
}

// Reader roots remain a veto for organizer messages even if the token lacks
// global:read. Full list access must still follow the Event's ReadFull check.
func TestReaderRootMessageAccess(t *testing.T) {
	for _, mode := range []authz.RoleMode{authz.RoleModeGroups, authz.RoleModeBoth, authz.RoleModeRoles} {
		for _, tc := range []struct {
			name            string
			groups, roles   []string
			coPerson, write bool
		}{
			{"DK and leader", []string{"/UYELER/DK", "/UYELER/ARGE/WEBLAB/LIDERLER"}, nil, false, false},
			{"DK and co-organizer", []string{"/DK/ALT"}, nil, true, false},
			{"custom reader and co-organizer", []string{"/KURULLAR/IZLEME/ALT"}, nil, true, false},
			{"DK and YK", []string{"/DK", "/UYELER/YK"}, authz.PermissionRoles(), false, true},
			{"ADMIN and DK", []string{"/ADMIN", "/UYELER/DK"}, authz.PermissionRoles(), false, true},
		} {
			t.Run(string(mode)+"/"+tc.name, func(t *testing.T) {
				s, f, owner := newFixture()
				policy := authz.DefaultPolicy()
				policy.RoleMode = mode
				policy.PrivilegedRoots = append(policy.PrivilegedRoots, "/KURULLAR/IZLEME")
				policy.PrivilegedReaderRoots = append(policy.PrivilegedReaderRoots, "/KURULLAR/IZLEME")
				s.Authz = authz.NewAuthorizer(policy)
				p := testPrincipal(tc.groups...)
				p.Roles = tc.roles
				if tc.coPerson {
					f.ev.CoOrganizerIDs = []uuid.UUID{uuid.MustParse(p.ID)}
				}
				m, err := s.Send(asActor(t.Context(), owner), owner, f.ev.ID, validDraft(), "")
				if err != nil {
					t.Fatal(err)
				}
				ctx := asActor(t.Context(), p)
				rows, err := s.List(ctx, p, f.ev.ID)
				if err != nil || len(rows) != 1 || rows[0].Details == nil {
					t.Fatal("missing full list")
				}
				_, sendErr := s.Send(ctx, p, f.ev.ID, validDraft(), "")
				cancelErr := s.Cancel(ctx, p, f.ev.ID, m.ID)
				if tc.write {
					if sendErr != nil || cancelErr != nil {
						t.Errorf("write lost: send %v cancel %v", sendErr, cancelErr)
					}
				} else if !errors.Is(sendErr, ErrForbidden) || !errors.Is(cancelErr, ErrForbidden) || len(f.actions) != 1 || len(f.rows) != 1 || f.rows[0].Status != Queued {
					t.Errorf("reader write: send %v cancel %v", sendErr, cancelErr)
				}
			})
		}
	}
}

// A missing global:read mapping must not become a new grant of full
// visibility. A reader who only has a Ticket sees the holder projection.
func TestReaderRootWithoutReadFull(t *testing.T) {
	s, f, _ := newFixture()
	policy := authz.DefaultPolicy()
	policy.RoleMode = authz.RoleModeRoles
	s.Authz = authz.NewAuthorizer(policy)
	p := testPrincipal("/DK")
	f.rows = []Message{{ID: uuid.New(), EventID: f.ev.ID, Draft: validDraft(), Schedule: Schedule{Status: Sent}, SentAt: &f.now}}
	if _, err := s.List(t.Context(), p, f.ev.ID); !errors.Is(err, ErrForbidden) {
		t.Fatal("unexpected full list")
	}
	f.groups[uuid.MustParse(p.ID)] = []Group{Active}
	items, err := s.List(t.Context(), p, f.ev.ID)
	if err != nil || len(items) != 1 || items[0].Details != nil {
		t.Fatal("expected only holder fields")
	}
}

func withTicketAudit(s *Service, groups ...identity.Group) *teamaudit.Memory {
	dir, audit := identity.NewMemory(), teamaudit.NewMemory()
	for _, g := range groups {
		dir.PutGroup(g)
	}
	s.Audit = ticket.NewService(ticket.NewMemoryStore(), event.NewMemoryStore(), s.Authz, dir, audit).(ticket.EventAuditor)
	return audit
}

func TestClubMessageAudit(t *testing.T) {
	team := identity.Group{ID: uuid.NewString(), Name: "ARTLAB", Path: "/UYELER/SANAT/ARTLAB"}
	for _, tc := range []struct {
		name  string
		p     authz.Principal
		basis teamaudit.Basis
		via   string
	}{
		{"YK", testPrincipal("/UYELER/YK"), teamaudit.BasisPrivileged, ""},
		{"ADMIN", testPrincipal("/ADMIN"), teamaudit.BasisPrivileged, ""},
		{"person", testPrincipal(), teamaudit.BasisEventEditor, ""},
		{"leader", testPrincipal(team.Path + "/LIDERLER"), teamaudit.BasisLeader, team.ID},
		{"member", testPrincipal(team.Path), teamaudit.BasisEventEditor, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, _ := newFixture()
			f.ev.OwnerTeam = ""
			f.ev.CoOrganizers = []event.CoOrganizerTeam{{Code: team.Name, Management: event.ManagementMembers}}
			if tc.name == "person" {
				f.ev.CoOrganizerIDs = []uuid.UUID{uuid.MustParse(tc.p.ID)}
			}
			audit := withTicketAudit(s, team)
			ctx := asActor(t.Context(), tc.p)
			item, err := s.Send(ctx, tc.p, f.ev.ID, validDraft(), "")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Cancel(ctx, tc.p, f.ev.ID, item.ID); err != nil {
				t.Fatal(err)
			}
			rows := audit.Rows()
			if len(rows) != 2 {
				t.Fatalf("%d audit rows", len(rows))
			}
			for i, action := range []teamaudit.Action{teamaudit.ActionEventMessageSend, teamaudit.ActionEventMessageCancel} {
				r := rows[i]
				if r.Action != action || r.Outcome != teamaudit.OutcomeOK || r.Actor.Basis != tc.basis || r.Actor.ViaGroupID != tc.via ||
					r.GroupID != "" || r.GroupPath != "" || r.After == nil || r.After.EventID != f.ev.ID.String() || r.After.Reason != "" {
					t.Fatalf("wrong audit for %s", action)
				}
			}
		})
	}
}

func TestClubMessageAuditScope(t *testing.T) {
	s, f, _ := newFixture()
	f.ev.OwnerTeam = ""
	audit := withTicketAudit(s)
	p := testPrincipal("/UYELER/YK")
	ctx := asActor(t.Context(), p)
	if _, err := s.Audit.BeginEventAudit(ctx, p, f.ev, teamaudit.ActionRaffleDraw); !errors.Is(err, teamaudit.ErrUnavailable) {
		t.Fatal("raffle without a team")
	}
	dk := testPrincipal("/DK")
	f.ev.CoOrganizerIDs = []uuid.UUID{uuid.MustParse(dk.ID)}
	if _, err := s.Send(asActor(t.Context(), dk), dk, f.ev.ID, validDraft(), ""); !errors.Is(err, ErrForbidden) {
		t.Fatal("DK wrote a message")
	}
	audit.SetUnavailable(true)
	if _, err := s.Send(ctx, p, f.ev.ID, validDraft(), ""); !errors.Is(err, teamaudit.ErrUnavailable) {
		t.Fatal("audit outage")
	}
	audit.SetUnavailable(false)
	leader := testPrincipal("/UYELER/SANAT/ARTLAB/LIDERLER")
	f.ev.CoOrganizers = []event.CoOrganizerTeam{{Code: "ARTLAB", Management: event.ManagementMembers}}
	if _, err := s.Send(asActor(t.Context(), leader), leader, f.ev.ID, validDraft(), ""); !errors.Is(err, teamaudit.ErrUnavailable) {
		t.Fatal("unresolved leader treated as a member")
	}
	f.ev.OwnerTeam = "UNKNOWN"
	if _, err := s.Send(ctx, p, f.ev.ID, validDraft(), ""); !errors.Is(err, teamaudit.ErrUnavailable) {
		t.Fatal("unresolved owner")
	}
	if len(f.rows) != 0 || len(audit.Rows()) != 0 {
		t.Fatal("unexpected writes")
	}
}

type competingSend struct {
	Store
	beforeLock func()
}

func (c competingSend) WithEvent(ctx context.Context, id uuid.UUID, write bool, fn func(Tx) error) error {
	if write {
		c.beforeLock()
	}
	return c.Store.WithEvent(ctx, id, write, fn)
}

func TestConcurrentMessageAudit(t *testing.T) {
	s, f, p := newFixture()
	team := identity.Group{ID: uuid.NewString(), Name: f.ev.OwnerTeam, Path: "/UYELER/ARGE/WEBLAB"}
	audit := withTicketAudit(s, team)
	ctx := asActor(t.Context(), p)
	winner := *s
	var first Item
	s.Store = competingSend{f, func() {
		var err error
		first, err = winner.Send(ctx, p, f.ev.ID, validDraft(), "same")
		if err != nil {
			t.Fatal(err)
		}
	}}
	for range 2 {
		got, err := s.Send(ctx, p, f.ev.ID, validDraft(), "same")
		if err != nil || got.ID != first.ID || first.ID == uuid.Nil {
			t.Fatal("replay did not return original")
		}
	}
	rows := audit.Rows()
	if len(f.rows) != 1 || len(rows) != 2 {
		t.Fatal("wrong write or audit count")
	}
	for i, want := range []string{"replayed", ""} {
		r := rows[i]
		if r.GroupID != team.ID || r.Outcome != teamaudit.OutcomeOK || r.ErrorCode != "" || r.After == nil || r.After.Reason != want {
			t.Fatalf("row %d: expected success with reason %q, got %s", i, want, r.Outcome)
		}
	}
}
