package ticket_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/doorqr"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// endedDoor is newUndoFixture with an Event that ended ago before now and a
// Session dated sessionAgo before now.
func endedDoor(t *testing.T, ago, sessionAgo time.Duration) undoFixture {
	t.Helper()
	ctx := context.Background()
	f := newUndoFixture(t, event.StatusPublished)
	end := time.Now().Add(-ago)
	start := end.Add(-3 * time.Hour)
	f.ev.StartDate, f.ev.EndDate = &start, &end
	ev, err := f.events.Update(ctx, f.ev)
	if err != nil {
		t.Fatal(err)
	}
	f.ev = ev
	from, until := time.Now().Add(-sessionAgo-time.Hour), time.Now().Add(-sessionAgo)
	f.sess.StartTime, f.sess.EndTime = &from, &until
	if f.sess, err = f.events.UpdateSession(ctx, f.sess); err != nil {
		t.Fatal(err)
	}
	return f
}

// sessionDoorCalls are the Session door's calls, each on a Ticket that is
// checked in for the ones that take it back.
func sessionDoorCalls(ctx context.Context, t *testing.T, f undoFixture, p authz.Principal) map[string]error {
	t.Helper()
	out := map[string]error{}
	_, out["check in"] = f.svc.CheckIn(ctx, p, f.tk.ID, f.sess.ID)
	_, _ = f.tickets.RemoveCheckIn(ctx, f.tk.ID, f.sess.ID, nil)
	_, out["resolve"] = f.svc.ResolveAndCheckIn(ctx, p, f.sess.ID, ticket.DoorCheckInTarget{Query: "ada@example.com"})
	_, _ = f.tickets.RemoveCheckIn(ctx, f.tk.ID, f.sess.ID, nil)
	add := func() ticket.CheckIn {
		ci, err := f.tickets.AddCheckIn(ctx, ticket.CheckIn{TicketID: f.tk.ID, SessionID: f.sess.ID, EventDayID: f.day.ID})
		if err != nil {
			t.Fatal(err)
		}
		return ci
	}
	add()
	out["undo"] = f.svc.UndoCheckIn(ctx, p, f.tk.ID, f.sess.ID)
	_, _ = f.tickets.RemoveCheckIn(ctx, f.tk.ID, f.sess.ID, nil)
	out["undo by id"] = f.svc.UndoCheckInByID(ctx, p, f.sess.ID, add().ID)
	_, _ = f.tickets.RemoveCheckIn(ctx, f.tk.ID, f.sess.ID, nil)
	out["authorize a scan"] = f.svc.AuthorizeSessionDoor(ctx, p, f.sess.ID)
	_, out["door activity"] = f.svc.DoorActivity(ctx, p, f.sess.ID)
	_, out["session check-ins"] = f.svc.SessionCheckIns(ctx, p, f.sess.ID)
	return out
}

// Who works the door alone (door staff, a member through the Team door
// scan, the ticket:validate role) works a Session's door until a day after
// the Event's end, as the Event's door; who runs the Event corrects its
// attendance after that too.
func TestSessionDoorClosesForDoorStaffADayAfterTheEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	coPerson := authz.Principal{ID: uuid.NewString()}
	for name, tc := range map[string]struct {
		ago    time.Duration
		p      func(undoFixture) authz.Principal
		closed bool
	}{
		"door staff within the day":  {23 * time.Hour, func(f undoFixture) authz.Principal { return f.staff }, false},
		"door staff after it":        {25 * time.Hour, func(f undoFixture) authz.Principal { return f.staff }, true},
		"the Leader weeks later":     {21 * 24 * time.Hour, func(undoFixture) authz.Principal { return weblabLead }, false},
		"YK weeks later":             {21 * 24 * time.Hour, func(undoFixture) authz.Principal { return authz.Principal{ID: "yk", Groups: []string{"/UYELER/YK"}} }, false},
		"a Co-organizer weeks later": {21 * 24 * time.Hour, func(undoFixture) authz.Principal { return coPerson }, false},
		"door staff who also leads": {21 * 24 * time.Hour, func(f undoFixture) authz.Principal {
			return authz.Principal{ID: f.staff.ID, Groups: weblabLead.Groups}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := endedDoor(t, tc.ago, tc.ago)
			if tc.p(f).ID == coPerson.ID {
				if _, err := f.events.SetCoOrganizers(ctx, event.CoOrganizersWrite{
					EventID: f.ev.ID, OwnerTeam: f.ev.OwnerTeam, People: []uuid.UUID{uuid.MustParse(coPerson.ID)},
				}); err != nil {
					t.Fatal(err)
				}
			}
			for call, err := range sessionDoorCalls(ctx, t, f, tc.p(f)) {
				if !tc.closed && err != nil {
					t.Errorf("%s: %v", call, err)
				}
				if tc.closed && (!errors.Is(err, ticket.ErrSessionClosed) || !errors.Is(err, event.ErrEnded)) {
					t.Errorf("%s: %v, want the Session closed, the Event ended", call, err)
				}
			}
			_, err := f.svc.SearchDoorAttendees(ctx, tc.p(f), f.ev.ID, "ada")
			var closed *ticket.EventClosedError
			if !tc.closed && err != nil {
				t.Errorf("attendees: %v", err)
			}
			if tc.closed && (!errors.As(err, &closed) || closed.Reason != "event_ended") {
				t.Errorf("attendees: %v, want event_ended", err)
			}
		})
	}
}

// The Team door scan and the ticket:validate role open the door alone, so
// they close with it; a member of a team whose members edit its Events
// (GECEKODU) is one of who runs the Event.
func TestSessionDoorEndForTeamScanAndTheDoorRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	policy := authz.DefaultPolicy()
	policy.RoleMode = authz.RoleModeBoth
	for name, tc := range map[string]struct {
		team string
		p    authz.Principal
		want error
	}{
		"a member through the Team door scan": {"WEBLAB", authz.Principal{ID: "wm", Groups: []string{"/UYELER/ARGE/WEBLAB"}}, ticket.ErrSessionEnded},
		"the ticket:validate role":            {"WEBLAB", authz.Principal{ID: "tv", Roles: []string{authz.RoleTicketValidate}}, ticket.ErrSessionEnded},
		"the event:manage and door roles":     {"WEBLAB", authz.Principal{ID: "em", Roles: []string{authz.RoleTicketValidate, authz.RoleEventManage}}, nil},
		"a GECEKODU member":                   {"GECEKODU", authz.Principal{ID: "gm", Groups: []string{"/UYELER/ORGANIZASYON/GECEKODU"}}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := identity.NewMemory()
			scan := map[string]string{"team_door_scan": "true"}
			dir.PutGroup(identity.Group{ID: "g-weblab", Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB", Attributes: scan})
			dir.PutGroup(identity.Group{ID: "g-gecekodu", Name: "GECEKODU", Path: "/UYELER/ORGANIZASYON/GECEKODU", Attributes: scan})
			f := endedDoor(t, 30*time.Hour, 30*time.Hour)
			f.ev.OwnerTeam = tc.team
			if _, err := f.events.Update(ctx, f.ev); err != nil {
				t.Fatal(err)
			}
			svc := ticket.NewService(f.tickets, f.events, authz.NewAuthorizer(policy), dir)
			if _, err := svc.CheckIn(ctx, tc.p, f.tk.ID, f.sess.ID); !errors.Is(err, tc.want) {
				t.Fatalf("%v, want %v", err, tc.want)
			}
		})
	}
}

// A closed door takes nothing back and writes nothing.
func TestSessionDoorAfterTheEndChangesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := endedDoor(t, 30*time.Hour, 30*time.Hour)
	if _, err := f.svc.CheckIn(ctx, f.staff, f.tk.ID, f.sess.ID); !errors.Is(err, ticket.ErrSessionEnded) {
		t.Fatalf("check in: %v", err)
	}
	if ok, _ := f.tickets.HasCheckIn(ctx, f.tk.ID, f.sess.ID); ok {
		t.Fatal("a check-in was written")
	}
	if _, err := f.svc.CheckIn(ctx, weblabLead, f.tk.ID, f.sess.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.UndoCheckIn(ctx, f.staff, f.tk.ID, f.sess.ID); !errors.Is(err, ticket.ErrSessionEnded) {
		t.Fatalf("undo: %v", err)
	}
	if ok, _ := f.tickets.HasCheckIn(ctx, f.tk.ID, f.sess.ID); !ok {
		t.Fatal("the check-in was taken back")
	}
	if _, err := f.svc.MintDoorQR(ctx, f.staff, f.sess.ID, doorqr.ClassDoor); !errors.Is(err, ticket.ErrSessionClosed) {
		t.Fatalf("door QR: %v", err)
	}
	// Someone with no right at the door hears no more than before.
	if _, err := f.svc.CheckIn(ctx, otherMember, f.tk.ID, f.sess.ID); !errors.Is(err, ticket.ErrForbidden) {
		t.Fatalf("a stranger: %v", err)
	}
}

// The later of the Event's and the Session's end counts: a postponed Event
// whose Session kept its old date keeps its door, and an undated Event never
// closes it.
func TestSessionDoorStaysOpenForAPostponedEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	postponed := endedDoor(t, -5*24*time.Hour, 10*24*time.Hour)
	if _, err := postponed.svc.CheckIn(ctx, postponed.staff, postponed.tk.ID, postponed.sess.ID); err != nil {
		t.Fatalf("postponed: %v", err)
	}
	if _, err := postponed.svc.SearchDoorAttendees(ctx, postponed.staff, postponed.ev.ID, "ada"); err != nil {
		t.Fatalf("postponed, attendees: %v", err)
	}
	undated := newUndoFixture(t, event.StatusPublished)
	if _, err := undated.svc.CheckIn(ctx, undated.staff, undated.tk.ID, undated.sess.ID); err != nil {
		t.Fatalf("undated: %v", err)
	}
}

// An Event with no end date counts as a day long: with Sessions on three
// days its door staff work the third day's until a day after it, and the
// first day's no longer. The attendee search follows the last live Session.
func TestSessionDoorOfAThreeDayEventWithoutAnEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newUndoFixture(t, event.StatusPublished)
	now := time.Now()
	start := now.Add(-50 * time.Hour)
	f.ev.StartDate = &start
	if _, err := f.events.Update(ctx, f.ev); err != nil {
		t.Fatal(err)
	}
	from, until := start, start.Add(2*time.Hour)
	f.sess.StartTime, f.sess.EndTime = &from, &until
	if _, err := f.events.UpdateSession(ctx, f.sess); err != nil {
		t.Fatal(err)
	}
	// The third day's Session says no end time: its day's end is its own.
	dayEnd := now.Add(4 * time.Hour)
	third, err := f.events.CreateDay(ctx, event.Day{EventID: f.ev.ID, Name: "Day 3", EndDate: &dayEnd})
	if err != nil {
		t.Fatal(err)
	}
	running := seedSession(t, f.events, third.ID, "Closing")
	if _, err := f.svc.CheckIn(ctx, f.staff, f.tk.ID, running.ID); err != nil {
		t.Fatalf("the third day's Session: %v", err)
	}
	if err := f.svc.UndoCheckIn(ctx, f.staff, f.tk.ID, running.ID); err != nil {
		t.Fatalf("the third day's Session, undo: %v", err)
	}
	if err := f.svc.AuthorizeSessionDoor(ctx, f.staff, running.ID); err != nil {
		t.Fatalf("the third day's Session, scan: %v", err)
	}
	if _, err := f.svc.SearchDoorAttendees(ctx, f.staff, f.ev.ID, "ada"); err != nil {
		t.Fatalf("attendees: %v", err)
	}
	if _, err := f.svc.CheckIn(ctx, f.staff, f.tk.ID, f.sess.ID); !errors.Is(err, ticket.ErrSessionEnded) {
		t.Fatalf("the first day's Session: %v", err)
	}
	// Another Event's running Session opens nothing here.
	other, err := f.events.Create(ctx, event.Event{Name: "Other", Location: "YTÜ", OwnerTeam: "WEBLAB", Status: event.StatusPublished})
	if err != nil {
		t.Fatal(err)
	}
	otherDay, err := f.events.CreateDay(ctx, event.Day{EventID: other.ID, Name: "Day 1", EndDate: &dayEnd})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.CheckIn(ctx, f.staff, f.tk.ID, seedSession(t, f.events, otherDay.ID, "Elsewhere").ID); !errors.Is(err, ticket.ErrSessionEnded) {
		t.Fatalf("another Event's Session: %v", err)
	}
	// A cancelled Session keeps no door open.
	running.Cancelled = true
	if _, err := f.events.UpdateSession(ctx, running); err != nil {
		t.Fatal(err)
	}
	var closed *ticket.EventClosedError
	if _, err := f.svc.SearchDoorAttendees(ctx, f.staff, f.ev.ID, "ada"); !errors.As(err, &closed) || closed.Reason != "event_ended" {
		t.Fatalf("attendees with the last Session cancelled: %v", err)
	}
}

// A Session with no end of its own or its day's ends a day after its start,
// else its day's, as an Event does: the door stays open a day after that.
func TestSessionDoorOfASessionWithoutAnEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, test := range map[string]struct {
		session, day time.Duration // How long ago each started; 0: no start.
		open         bool
	}{
		"started today":                       {session: 2 * time.Hour, open: true},
		"started 47 hours ago":                {session: 47 * time.Hour, open: true},
		"started 49 hours ago":                {session: 49 * time.Hour},
		"its day started today":               {day: 2 * time.Hour, open: true},
		"its day started 49 hours ago":        {day: 49 * time.Hour},
		"its own start counts, not its day's": {session: 49 * time.Hour, day: 2 * time.Hour},
		"no date at all":                      {},
	} {
		t.Run(name, func(t *testing.T) {
			f := newUndoFixture(t, event.StatusPublished)
			ago := func(d time.Duration) *time.Time {
				if d == 0 {
					return nil
				}
				at := time.Now().Add(-d)
				return &at
			}
			f.ev.StartDate = ago(72 * time.Hour)
			if _, err := f.events.Update(ctx, f.ev); err != nil {
				t.Fatal(err)
			}
			third, err := f.events.CreateDay(ctx, event.Day{EventID: f.ev.ID, Name: "Day 3", StartDate: ago(test.day)})
			if err != nil {
				t.Fatal(err)
			}
			sess := seedSession(t, f.events, third.ID, "Closing")
			sess.StartTime = ago(test.session)
			if _, err := f.events.UpdateSession(ctx, sess); err != nil {
				t.Fatal(err)
			}
			if _, err := f.svc.CheckIn(ctx, f.staff, f.tk.ID, sess.ID); (err == nil) != test.open || (err != nil && !errors.Is(err, ticket.ErrSessionEnded)) {
				t.Errorf("check-in: %v, want open %v", err, test.open)
			}
			if _, err := f.svc.SearchDoorAttendees(ctx, f.staff, f.ev.ID, "ada"); (err == nil) != test.open {
				t.Errorf("attendees: %v, want open %v", err, test.open)
			}
		})
	}
}

// A scan an offline door sends later is judged at the moment it was taken,
// as at the Event's door (docs/offline-door.md).
func TestSessionDoorJudgesALateScanAtItsMoment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := endedDoor(t, 40*time.Hour, 40*time.Hour)
	inTime := ticket.WithScannedAt(ctx, time.Now().Add(-41*time.Hour))
	if err := f.svc.AuthorizeSessionDoor(inTime, f.staff, f.sess.ID); err != nil {
		t.Fatalf("taken before the end: %v", err)
	}
	tooLate := ticket.WithScannedAt(ctx, time.Now().Add(-10*time.Hour))
	if err := f.svc.AuthorizeSessionDoor(tooLate, f.staff, f.sess.ID); !errors.Is(err, ticket.ErrSessionEnded) {
		t.Fatalf("taken after the day: %v", err)
	}
}
