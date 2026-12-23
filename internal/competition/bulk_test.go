package competition_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// comeIn checks the Tickets in at two Sessions of the Event.
func (f fixture) comeIn(t *testing.T, tickets ...ticket.Ticket) {
	t.Helper()
	day, err := f.events.CreateDay(t.Context(), event.Day{EventID: f.event.ID, Name: "Gün 1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"Sabah", "Öğleden sonra"} {
		sess, err := f.events.CreateSession(t.Context(), event.Session{EventDayID: day.ID, Title: title, SpeakerName: "Ada", SessionType: "PRESENTATION"})
		if err != nil {
			t.Fatal(err)
		}
		for _, tk := range tickets {
			if _, err := f.tickets.AddCheckIn(t.Context(), ticket.CheckIn{TicketID: tk.ID, EventDayID: day.ID, SessionID: sess.ID}); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// refused are the items a bulk write was refused for.
func refused(t *testing.T, err error) []competition.ScoreItemError {
	t.Helper()
	var scores *competition.ScoresError
	if !errors.As(err, &scores) {
		t.Fatalf("got %v, want a ScoresError", err)
	}
	return scores.Items
}

func TestServiceAddsWhoCame(t *testing.T) {
	t.Parallel()
	runFromAttendance(t, newFixture(t, memoryStore))
}

func TestPostgresAddsWhoCame(t *testing.T) {
	f, _ := postgresFixture(t)
	runFromAttendance(t, f)
}

func runFromAttendance(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c := f.create(t)
	add := func(scope competition.AttendanceScope, skipped int, names ...string) []competition.Entrant {
		t.Helper()
		got, err := f.svc.AddEntrantsFromAttendance(ctx, agcLeader, c.ID, scope)
		if err != nil {
			t.Fatalf("%s: %v", scope, err)
		}
		added := make([]string, 0, len(got.Added))
		for _, e := range got.Added {
			added = append(added, e.DisplayName)
		}
		if got.Added == nil || got.Skipped != skipped || !slices.Equal(added, names) {
			t.Fatalf("%s: added %v, skipped %d, want %v, %d", scope, added, got.Skipped, names, skipped)
		}
		return got.Added
	}
	add(competition.AttendanceAll, 0)

	ada, grace := f.registered(t, "Ada", "Lovelace"), f.guest(t, "Grace", "Hopper")
	f.registered(t, "Alan", "Turing")
	gone := f.guest(t, "Linus", "Torvalds")
	f.comeIn(t, ada, grace)
	tickets := f.tickets.(interface {
		Cancel(ctx context.Context, id uuid.UUID, by ticket.CancelledBy, reason string) (ticket.Ticket, bool, error)
	})
	if _, _, err := tickets.Cancel(ctx, gone.ID, ticket.CancelledByOperator, "Vazgeçti"); err != nil {
		t.Fatal(err)
	}

	came := add(competition.AttendanceCheckedIn, 0, "Ada Lovelace", "Grace Hopper")
	if m := came[1].Members; len(m) != 1 || m[0].TicketType != ticket.Guest || came[1].Status != competition.EntrantActive {
		t.Errorf("the guest %+v", came[1])
	}
	add(competition.AttendanceCheckedIn, 2)
	// One that was taken out does not come back this way.
	if _, err := f.svc.Withdraw(ctx, agcLeader, c.ID, came[0].ID, "Ayrıldı"); err != nil {
		t.Fatal(err)
	}
	add(competition.AttendanceAll, 2, "Alan Turing")
	add(competition.AttendanceAll, 3)

	_, err := f.svc.AddEntrantsFromAttendance(ctx, agcLeader, c.ID, "everyone")
	wantInvalidReason(t, err, competition.ErrAttendanceScope)
	for _, move := range []func() error{
		func() error { _, err := f.svc.Open(ctx, agcLeader, c.ID); return err },
		func() error { _, err := f.svc.Start(ctx, agcLeader, c.ID); return err },
	} {
		if err := move(); err != nil {
			t.Fatal(err)
		}
		add(competition.AttendanceAll, 3)
	}
	if _, err := f.svc.Close(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AddEntrantsFromAttendance(ctx, agcLeader, c.ID, competition.AttendanceAll); !errors.Is(err, competition.ErrStatus) {
		t.Errorf("a closed competition: %v", err)
	}
	if list, err := f.svc.Entrants(ctx, agcLeader, c.ID); err != nil || len(list) != 3 {
		t.Errorf("entrants %d %v", len(list), err)
	}
}

// Who came on an Event with no live Session is who entered: the door writes
// no check-in there. With a live Session only its check-ins count, as the
// certificate rule has it.
func TestServiceWhoCame(t *testing.T) {
	t.Parallel()
	runWhoCame(t, newFixture(t, memoryStore))
}

func TestPostgresWhoCame(t *testing.T) {
	f, _ := postgresFixture(t)
	runWhoCame(t, f)
}

func runWhoCame(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	entered, scanned, both := f.guest(t, "Giren", "Kişi"), f.guest(t, "Okutan", "Kişi"), f.guest(t, "İkisi", "Birden")
	f.guest(t, "Gelmeyen", "Kişi")
	for _, tk := range []ticket.Ticket{entered, both} {
		for _, date := range []string{"2026-12-23", "2026-12-24"} {
			if _, err := f.tickets.AddVenueEntry(ctx, ticket.VenueEntry{TicketID: tk.ID, EventID: f.event.ID, EntryDate: date, Source: ticket.EntryScan}); err != nil {
				t.Fatal(err)
			}
		}
	}
	came := func(step string, want ...string) {
		t.Helper()
		// A new Competition each time: the scope is what is looked at.
		c := f.create(t)
		yes := true
		candidates, err := f.svc.EntrantCandidates(ctx, agcLeader, c.ID, competition.CandidateFilter{CheckedIn: &yes})
		if err != nil {
			t.Fatal(err)
		}
		added, err := f.svc.AddEntrantsFromAttendance(ctx, agcLeader, c.ID, competition.AttendanceCheckedIn)
		if err != nil {
			t.Fatal(err)
		}
		var listed, names []string
		for _, cand := range candidates {
			listed = append(listed, cand.DisplayName)
		}
		for _, e := range added.Added {
			names = append(names, e.DisplayName)
		}
		if !slices.Equal(listed, want) || !slices.Equal(names, want) || added.Skipped != 0 {
			t.Errorf("%s: candidates %v, added %v, skipped %d, want %v", step, listed, names, added.Skipped, want)
		}
	}
	came("no session", "Giren Kişi", "İkisi Birden")

	day, err := f.events.CreateDay(ctx, event.Day{EventID: f.event.ID, Name: "Gün 1"})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := f.events.CreateSession(ctx, event.Session{EventDayID: day.ID, Title: "Atölye", SpeakerName: "Ada", SessionType: "PRESENTATION"})
	if err != nil {
		t.Fatal(err)
	}
	came("a live session nobody attended")
	for _, tk := range []ticket.Ticket{scanned, both} {
		if _, err := f.tickets.AddCheckIn(ctx, ticket.CheckIn{TicketID: tk.ID, EventDayID: day.ID, SessionID: sess.ID}); err != nil {
			t.Fatal(err)
		}
	}
	came("a live session", "Okutan Kişi", "İkisi Birden")

	sess.Cancelled = true
	if _, err := f.events.UpdateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	came("its session cancelled", "Giren Kişi", "İkisi Birden")
}

// Nobody is left behind a deleted account's Ticket, or an erased guest's:
// they are not added.
func TestServiceLeavesDeletedAccountsOut(t *testing.T) {
	t.Parallel()
	runDeletedAccounts(t, newFixture(t, memoryStore))
}

func TestPostgresLeavesDeletedAccountsOut(t *testing.T) {
	f, pool := postgresFixture(t)
	runDeletedAccounts(t, f)
	// Anonymized, the Ticket has no owner any more.
	ctx := t.Context()
	users := user.NewPostgresStore(pool)
	gone := f.registered(t, "Silinen", "Hesap")
	if _, err := users.RequestDeletion(ctx, *gone.OwnerID, nil); err != nil {
		t.Fatal(err)
	}
	if err := users.AnonymizeAccount(ctx, *gone.OwnerID, time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}
	if got, err := f.svc.EntrantCandidates(ctx, agcLeader, f.create(t).ID, competition.CandidateFilter{}); err != nil || len(got) != 1 {
		t.Errorf("anonymized, candidates: %+v %v", got, err)
	}
	if _, err := f.svc.AddEntrants(ctx, agcLeader, f.create(t).ID, []uuid.UUID{gone.ID}); !errors.Is(err, competition.ErrTicketInvalid) {
		t.Errorf("anonymized, by hand: %v", err)
	}
	got, err := f.svc.AddEntrantsFromAttendance(ctx, agcLeader, f.create(t).ID, competition.AttendanceAll)
	if err != nil || len(got.Added) != 1 || got.Skipped != 3 {
		t.Errorf("anonymized: %+v %v", got, err)
	}
}

func runDeletedAccounts(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	ada := f.registered(t, "Ada", "Lovelace")
	gone, erased := f.registered(t, "Alan", "Turing"), f.guest(t, "Grace", "Hopper")
	f.comeIn(t, gone, erased)
	if _, err := f.users.RequestDeletion(ctx, *gone.OwnerID, nil); err != nil {
		t.Fatal(err)
	}
	erased.GuestFirstName, erased.GuestLastName = "", ""
	if _, err := f.tickets.Update(ctx, erased); err != nil {
		t.Fatal(err)
	}
	c := f.create(t)
	// Nor are they candidates, by name, by check-in or without a filter.
	yes := true
	for name, tc := range map[string]struct {
		filter competition.CandidateFilter
		want   int
	}{
		"all":        {competition.CandidateFilter{}, 1},
		"by name":    {competition.CandidateFilter{Query: "silinmiş"}, 0},
		"checked in": {competition.CandidateFilter{CheckedIn: &yes}, 0},
	} {
		got, err := f.svc.EntrantCandidates(ctx, agcLeader, c.ID, tc.filter)
		if err != nil || len(got) != tc.want || (tc.want == 1 && got[0].DisplayName != "Ada Lovelace") {
			t.Errorf("candidates, %s: %+v %v", name, got, err)
		}
	}
	// Nor are they added by hand, alone or with somebody who is: nothing is
	// written.
	for name, ids := range map[string][]uuid.UUID{
		"deleted account": {gone.ID}, "erased guest": {erased.ID}, "with another": {ada.ID, gone.ID},
	} {
		if _, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, ids); !errors.Is(err, competition.ErrTicketInvalid) {
			t.Errorf("added by hand, %s: %v", name, err)
		}
	}
	if list, err := f.svc.Entrants(ctx, agcLeader, c.ID); err != nil || len(list) != 0 {
		t.Errorf("entrants after the refusals %+v %v", list, err)
	}
	for scope, want := range map[competition.AttendanceScope]int{competition.AttendanceCheckedIn: 0, competition.AttendanceAll: 1} {
		got, err := f.svc.AddEntrantsFromAttendance(ctx, agcLeader, f.create(t).ID, scope)
		if err != nil || len(got.Added) != want || got.Skipped != 2 {
			t.Errorf("%s: %+v %v", scope, got, err)
		}
	}
	if got, err := f.svc.AddEntrantsFromAttendance(ctx, agcLeader, c.ID, competition.AttendanceAll); err != nil || len(got.Added) != 1 || got.Added[0].DisplayName != "Ada Lovelace" {
		t.Errorf("added %+v %v", got, err)
	}
}

// The longest list is written whole, first as new scores, then as
// corrections of every one.
func TestServiceBulkScoresAtTheLimit(t *testing.T) {
	t.Parallel()
	runBulkLimit(t, newFixture(t, memoryStore))
}

func TestPostgresBulkScoresAtTheLimit(t *testing.T) {
	f, _ := postgresFixture(t)
	runBulkLimit(t, f)
}

func runBulkLimit(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c := f.create(t)
	for range competition.MaxScoresPerRequest {
		f.guest(t, "Yarışmacı", "Kişi")
	}
	entrants, err := f.svc.AddEntrantsFromAttendance(ctx, agcLeader, c.ID, competition.AttendanceAll)
	if err != nil || len(entrants.Added) != competition.MaxScoresPerRequest {
		t.Fatalf("added %d %v", len(entrants.Added), err)
	}
	in := competition.ScoresInput{Reason: "Yeniden okundu", RequestKey: "ilk"}
	for i, e := range entrants.Added {
		in.Items = append(in.Items, competition.ScoreItem{EntrantID: e.ID, Points: pts(float64(i))})
	}
	for _, key := range []string{"ilk", "ikinci"} {
		in.RequestKey = key
		rows, err := f.svc.SetScores(ctx, agcLeader, c.ID, in)
		if err != nil || len(rows) != len(in.Items) {
			t.Fatalf("%s: %d rows %v", key, len(rows), err)
		}
		for i, row := range rows {
			if row.EntrantID != in.Items[i].EntrantID || *row.Points != in.Items[i].Points {
				t.Fatalf("%s: row %d is %+v, want %+v", key, i, row, in.Items[i])
			}
			in.Items[i].ReplacesID, in.Items[i].Points = &rows[i].ID, in.Items[i].Points+pts(1)
		}
	}
	rows, err := f.svc.Entries(ctx, agcLeader, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	live := 0
	for _, row := range rows {
		if row.RevokedAt == nil {
			live++
		}
	}
	if len(rows) != 2*len(in.Items) || live != len(in.Items) {
		t.Errorf("ledger %d rows, %d live", len(rows), live)
	}
}

func TestServiceBulkScores(t *testing.T) {
	t.Parallel()
	runBulkScores(t, newFixture(t, memoryStore))
}

func TestPostgresBulkScores(t *testing.T) {
	f, _ := postgresFixture(t)
	runBulkScores(t, f)
}

func runBulkScores(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c := f.create(t)
	tickets := []uuid.UUID{f.guest(t, "A", "A").ID, f.guest(t, "B", "B").ID, f.guest(t, "C", "C").ID, f.guest(t, "D", "D").ID}
	entrants, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, tickets)
	if err != nil {
		t.Fatal(err)
	}
	a, b, d, out := entrants[0].ID, entrants[1].ID, entrants[2].ID, entrants[3].ID
	if _, err := f.svc.Withdraw(ctx, agcLeader, c.ID, out, "Ayrıldı"); err != nil {
		t.Fatal(err)
	}
	item := func(entrant uuid.UUID, points float64, replaces *uuid.UUID) competition.ScoreItem {
		return competition.ScoreItem{EntrantID: entrant, Points: pts(points), ReplacesID: replaces}
	}
	set := func(reason string, items ...competition.ScoreItem) ([]competition.Entry, error) {
		return f.svc.SetScores(ctx, agcLeader, c.ID, competition.ScoresInput{Items: items, Reason: reason})
	}
	ledger := func() []competition.Entry {
		t.Helper()
		rows, err := f.svc.Entries(ctx, agcLeader, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}

	// The first scores, in the items' order.
	first, err := set("", item(b, 20, nil), item(a, 30.5, nil))
	if err != nil || len(first) != 2 || first[0].EntrantID != b || first[1].EntrantID != a || *first[1].Points != pts(30.5) {
		t.Fatalf("first %+v %v", first, err)
	}
	for _, row := range first {
		if row.Basis != string(authz.BasisLeader) || row.RecordedBy == nil || row.RecordedBy.String() != agcLeader.ID ||
			row.Source != scoring.SourceManual || row.ReplacesID != nil || row.RevokedAt != nil || row.StageID != c.Stages[0].ID {
			t.Errorf("row %+v", row)
		}
	}
	// The raw scores change under an adjustment that stays.
	five := pts(5)
	if _, err := f.svc.Adjust(ctx, agcLeader, c.ID, competition.AdjustmentInput{EntrantID: a, Kind: competition.AdjustmentPenalty, Points: &five, Reason: "Geç"}); err != nil {
		t.Fatal(err)
	}

	// A correction and a first score together.
	second, err := set(" Yeniden okundu ", item(a, 40, &first[1].ID), item(d, 10, nil))
	if err != nil || len(second) != 2 || second[0].ReplacesID == nil || *second[0].ReplacesID != first[1].ID || second[1].ReplacesID != nil {
		t.Fatalf("second %+v %v", second, err)
	}
	for _, row := range ledger() {
		if replaced := row.ID == first[1].ID; replaced != (row.RevokedAt != nil) ||
			replaced && (row.RevokeReason != "Yeniden okundu" || row.RevokedBasis != string(authz.BasisLeader)) {
			t.Errorf("ledger row %+v", row)
		}
	}
	if got := f.ranks(t, c, []uuid.UUID{a, b, d}); !slices.Equal(got, []int{1, 2, 3}) {
		t.Errorf("ranks %v", got)
	}
	board, err := f.svc.Leaderboard(ctx, agcLeader, c.ID)
	if err != nil || *board.Rows[0].Score != pts(35) || *board.Rows[0].RawScore != pts(40) {
		t.Errorf("leaderboard %+v %v", board, err)
	}

	// Every refused item is named and nothing is written, the good ones
	// neither.
	before := len(ledger())
	stranger := uuid.New()
	for _, tc := range []struct {
		name   string
		reason string
		items  []competition.ScoreItem
		index  []int
		want   []error
	}{
		{"mixed", "x", []competition.ScoreItem{
			item(b, 25, &first[0].ID), item(a, 50, nil), item(stranger, 5, nil), item(out, 5, nil), item(b, 5, nil), item(d, 1e9+1, nil),
		}, []int{1, 2, 3, 4, 5}, []error{competition.ErrScoreChanged, competition.ErrUnknownEntrant, competition.ErrUnknownEntrant, competition.ErrDuplicateEntrant, scoring.ErrInvalidPoints}},
		{"replaced already", "x", []competition.ScoreItem{item(b, 25, &first[0].ID), item(a, 50, &first[1].ID)}, []int{1}, []error{competition.ErrScoreChanged}},
		{"no reason", " ", []competition.ScoreItem{item(b, 25, &first[0].ID)}, []int{0}, []error{competition.ErrReasonRequired}},
	} {
		_, err := set(tc.reason, tc.items...)
		got := refused(t, err)
		if len(got) != len(tc.want) {
			t.Fatalf("%s: %+v", tc.name, got)
		}
		for i := range got {
			if got[i].Index != tc.index[i] || !errors.Is(got[i].Err, tc.want[i]) {
				t.Errorf("%s: item %d: %v, want item %d: %v", tc.name, got[i].Index, got[i].Err, tc.index[i], tc.want[i])
			}
		}
	}
	if n := len(ledger()); n != before {
		t.Errorf("a refused request wrote %d rows", n-before)
	}
	// The live score the caller did not see comes back with the refusal.
	_, err = set("x", item(a, 50, nil))
	var changed *competition.ScoreChangedError
	if !errors.As(refused(t, err)[0].Err, &changed) || changed.Current == nil || changed.Current.ID != second[0].ID {
		t.Errorf("current: %+v", changed)
	}

	_, err = set("")
	wantInvalidReason(t, err, competition.ErrScoreListEmpty)
	many := make([]competition.ScoreItem, competition.MaxScoresPerRequest+1)
	for i := range many {
		many[i] = item(uuid.New(), 1, nil)
	}
	_, err = set("", many...)
	wantInvalidReason(t, err, competition.ErrTooManyScores)
	if got := refused(t, func() error { _, err := set("", many[1:]...); return err }()); len(got) != competition.MaxScoresPerRequest {
		t.Errorf("500 items: %d refused", len(got))
	}
	_, err = set(strings.Repeat("ş", competition.MaxReasonRunes+1), item(b, 25, &first[0].ID))
	wantInvalidReason(t, err, competition.ErrReasonTooLong)

	// Closed takes them, cancelled does not.
	for _, move := range []func() error{
		func() error { _, err := f.svc.Open(ctx, agcLeader, c.ID); return err },
		func() error { _, err := f.svc.Start(ctx, agcLeader, c.ID); return err },
		func() error { _, err := f.svc.Close(ctx, agcLeader, c.ID); return err },
	} {
		if err := move(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := set("Geç düzeltme", item(b, 26, &first[0].ID)); err != nil {
		t.Errorf("closed: %v", err)
	}
	if _, err := f.svc.Cancel(ctx, agcLeader, c.ID, "İptal"); err != nil {
		t.Fatal(err)
	}
	if _, err := set("", item(d, 26, nil)); !errors.Is(err, competition.ErrStatus) {
		t.Errorf("cancelled: %v", err)
	}
}

// Nobody writes a list with a score of their own, Leader and Privileged
// included.
func TestServiceBulkScoresAreNotOnesOwn(t *testing.T) {
	t.Parallel()
	f := newFixture(t, memoryStore)
	c := f.create(t)
	entrants, err := f.svc.AddEntrants(t.Context(), agcLeader, c.ID, []uuid.UUID{f.guest(t, "Ada", "Lovelace").ID, f.owned(t, agcLeader).ID, f.owned(t, ykMember).ID})
	if err != nil {
		t.Fatal(err)
	}
	items := make([]competition.ScoreItem, len(entrants))
	for i, e := range entrants {
		items[i] = competition.ScoreItem{EntrantID: e.ID, Points: pts(10)}
	}
	for i, p := range []authz.Principal{agcLeader, ykMember} {
		_, err := f.svc.SetScores(t.Context(), p, c.ID, competition.ScoresInput{Items: items})
		if got := refused(t, err); len(got) != 1 || got[0].Index != i+1 || !errors.Is(got[0].Err, competition.ErrOwnEntrant) {
			t.Errorf("%v: %+v", p.Groups, got)
		}
	}
	if rows, err := f.svc.Entries(t.Context(), agcLeader, c.ID); err != nil || len(rows) != 0 {
		t.Errorf("written %+v %v", rows, err)
	}
	// With the setting on, a member writes them and the rows say so.
	f = f.decidedBy(authz.NewAuthorizer(authz.DefaultPolicy(), authz.WithTeamSettings(allMembers{})))
	rows, err := f.svc.SetScores(t.Context(), agcMember, c.ID, competition.ScoresInput{Items: items})
	if err != nil || len(rows) != 3 || rows[2].Basis != string(authz.BasisMemberSetting) {
		t.Errorf("a member: %+v %v", rows, err)
	}
}

func TestServiceBulkScoreRequests(t *testing.T) {
	t.Parallel()
	runBulkRequests(t, newFixture(t, memoryStore))
}

func TestPostgresBulkScoreRequests(t *testing.T) {
	f, _ := postgresFixture(t)
	runBulkRequests(t, f)
}

// The same request twice writes once; the key belongs to its author, in one
// Competition, and to its scores.
func runBulkRequests(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c, e := f.scoredEntrants(t, 60, 50)
	unscored, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{f.guest(t, "Yeni", "Gelen").ID})
	if err != nil {
		t.Fatal(err)
	}
	old := latest(t, f, c.ID, e[0])
	in := func(change func(*competition.ScoresInput)) competition.ScoresInput {
		in := competition.ScoresInput{RequestKey: "tek", Reason: "Yeniden okundu", Items: []competition.ScoreItem{
			{EntrantID: e[0], Points: pts(70), ReplacesID: &old.ID}, {EntrantID: unscored[0].ID, Points: pts(5)},
		}}
		if change != nil {
			change(&in)
		}
		return in
	}
	send := func(p authz.Principal, change func(*competition.ScoresInput)) ([]competition.Entry, error) {
		return f.svc.SetScores(ctx, p, c.ID, in(change))
	}
	first, err := send(agcLeader, nil)
	if err != nil {
		t.Fatal(err)
	}
	ids := func(rows []competition.Entry) (out []uuid.UUID) {
		for _, row := range rows {
			out = append(out, row.ID)
		}
		return out
	}
	again, err := send(agcLeader, nil)
	if err != nil || !slices.Equal(ids(again), ids(first)) {
		t.Fatalf("again %+v %v, want %v", again, err, ids(first))
	}
	for name, change := range map[string]func(*competition.ScoresInput){
		"other points":  func(in *competition.ScoresInput) { in.Items[1].Points = pts(6) },
		"other reason":  func(in *competition.ScoresInput) { in.Reason = "Başka" },
		"another list":  func(in *competition.ScoresInput) { in.Items = in.Items[:1] },
		"no correction": func(in *competition.ScoresInput) { in.Items[0].ReplacesID = nil },
		"one twice":     func(in *competition.ScoresInput) { in.Items[1] = in.Items[0] },
	} {
		if _, err := send(agcLeader, change); !errors.Is(err, competition.ErrIdempotencyConflict) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Another person's key and a new key are other requests.
	if _, err := send(ykMember, nil); len(refused(t, err)) != 2 {
		t.Errorf("another author: %v", err)
	}
	if _, err := send(agcLeader, func(in *competition.ScoresInput) { in.RequestKey = "" }); len(refused(t, err)) != 2 {
		t.Errorf("without a key: %v", err)
	}
	// The answer is the rows as they are now, whatever happened since.
	if _, err := f.svc.Revoke(ctx, agcLeader, c.ID, first[1].ID, "Hatalı"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Cancel(ctx, agcLeader, c.ID, "İptal"); err != nil {
		t.Fatal(err)
	}
	again, err = send(agcLeader, nil)
	if err != nil || !slices.Equal(ids(again), ids(first)) || again[1].RevokedAt == nil {
		t.Errorf("after the cancellation %+v %v", again, err)
	}
	if rows, err := f.svc.Entries(ctx, agcLeader, c.ID); err != nil || len(rows) != 4 {
		t.Errorf("ledger %d %v", len(rows), err)
	}
}

// Ten requests for the same five Entrants at once, each in another order:
// one is written whole, the others not at all, and none waits for another
// forever. Then the same with single writes among them.
func TestPostgresConcurrentBulkScoresOneWins(t *testing.T) {
	f, _ := postgresFixture(t)
	ctx := t.Context()
	c := f.create(t)
	tickets := make([]uuid.UUID, 5)
	for i := range tickets {
		tickets[i] = f.guest(t, "Yarışmacı", string(rune('A'+i))).ID
	}
	entrants, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, tickets)
	if err != nil {
		t.Fatal(err)
	}
	live := func() map[uuid.UUID]competition.Entry {
		t.Helper()
		rows, err := f.svc.Entries(ctx, agcLeader, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		out := map[uuid.UUID]competition.Entry{}
		for _, row := range rows {
			if row.RevokedAt == nil {
				if _, twice := out[row.EntrantID]; twice {
					t.Fatalf("two live scores of %s", row.EntrantID)
				}
				out[row.EntrantID] = row
			}
		}
		return out
	}
	const requests = 10
	for round := range 3 {
		seen := live()
		errs := make([]error, requests)
		single := make([]error, len(entrants))
		start := make(chan struct{})
		var wg sync.WaitGroup
		points := func(request int) scoring.Points { return pts(float64(100*round + request + 1)) }
		replaces := func(entrant uuid.UUID) *uuid.UUID {
			if row, ok := seen[entrant]; ok {
				return &row.ID
			}
			return nil
		}
		for i := range errs {
			items := make([]competition.ScoreItem, len(entrants))
			for j := range items {
				e := entrants[(i*3+j)%len(entrants)].ID
				items[j] = competition.ScoreItem{EntrantID: e, Points: points(i), ReplacesID: replaces(e)}
			}
			if i%2 == 1 {
				slices.Reverse(items)
			}
			wg.Go(func() {
				<-start
				_, errs[i] = f.svc.SetScores(ctx, agcLeader, c.ID, competition.ScoresInput{Items: items, Reason: "Yeniden okundu"})
			})
		}
		// The last round has a single write of each Entrant as well.
		if round == 2 {
			for i, e := range entrants {
				wg.Go(func() {
					<-start
					_, single[i] = f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: e.ID, Points: points(50), ReplacesID: replaces(e.ID), Reason: "Tek"})
				})
			}
		}
		close(start)
		wg.Wait()

		won := -1
		for i, err := range errs {
			if err == nil {
				if won >= 0 {
					t.Errorf("round %d: requests %d and %d both wrote", round, won, i)
				}
				won = i
				continue
			}
			for _, item := range refused(t, err) {
				if !errors.Is(item.Err, competition.ErrScoreChanged) {
					t.Errorf("round %d, request %d, item %d: %v", round, i, item.Index, item.Err)
				}
			}
		}
		now := live()
		if len(now) != len(entrants) {
			t.Fatalf("round %d: %d live scores", round, len(now))
		}
		singles := 0
		for i, e := range entrants {
			want := points(won)
			if round == 2 {
				if single[i] == nil {
					singles++
					want = points(50)
				} else if !errors.Is(single[i], competition.ErrScoreChanged) {
					t.Errorf("single write %d: %v", i, single[i])
				} else if won < 0 {
					t.Errorf("single write %d lost to nobody: %v", i, single[i])
				}
			}
			if *now[e.ID].Points != want {
				t.Errorf("round %d: entrant %d has %v, want %v", round, i, *now[e.ID].Points, want)
			}
		}
		if round < 2 && won < 0 {
			t.Fatalf("round %d: nobody wrote: %v", round, errs)
		}
		if won >= 0 && singles > 0 {
			t.Errorf("a list was written with %d single writes of the same score", singles)
		}
	}
}

// One request sent several times at once is written once, and all get it.
func TestPostgresConcurrentSameBulkRequest(t *testing.T) {
	f, _ := postgresFixture(t)
	c, e := f.scoredEntrants(t, 60, 50)
	old := latest(t, f, c.ID, e[0])
	other := latest(t, f, c.ID, e[1])
	ids, errs := make([][2]uuid.UUID, 8), make([]error, 8)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			rows, err := f.svc.SetScores(t.Context(), agcLeader, c.ID, competition.ScoresInput{RequestKey: "tek", Reason: "Yeniden okundu", Items: []competition.ScoreItem{
				{EntrantID: e[0], Points: pts(70), ReplacesID: &old.ID}, {EntrantID: e[1], Points: pts(80), ReplacesID: &other.ID},
			}})
			if errs[i] = err; err == nil {
				ids[i] = [2]uuid.UUID{rows[0].ID, rows[1].ID}
			}
		})
	}
	wg.Wait()
	for i := range ids {
		if errs[i] != nil || ids[i] != ids[0] {
			t.Errorf("request %d: %v %v, want %v", i, ids[i], errs[i], ids[0])
		}
	}
	if rows, err := f.svc.Entries(t.Context(), agcLeader, c.ID); err != nil || len(rows) != 4 {
		t.Errorf("ledger %d %v", len(rows), err)
	}
}

// What passed the service's checks and changed before the write: the
// transaction decides again and writes nothing.
func TestPostgresBulkScoresDecideInTheTransaction(t *testing.T) {
	f, _ := postgresFixture(t)
	ctx := t.Context()
	c, e := f.scoredEntrants(t, 60, 50, 40)
	if _, err := f.svc.Withdraw(ctx, agcLeader, c.ID, e[1], "Ayrıldı"); err != nil {
		t.Fatal(err)
	}
	old := latest(t, f, c.ID, e[0])
	gone := uuid.New()
	_, err := f.store.SetManualScores(ctx, competition.ManualScores{CompetitionID: c.ID, StageID: c.Stages[0].ID, Reason: "x", Items: []competition.ScoreItem{
		{EntrantID: e[0], Points: pts(70), ReplacesID: &old.ID},
		{EntrantID: e[1], Points: pts(70)},
		{EntrantID: e[2], Points: pts(70), ReplacesID: &gone},
	}})
	got := refused(t, err)
	if len(got) != 2 || got[0].Index != 1 || !errors.Is(got[0].Err, competition.ErrUnknownEntrant) ||
		got[1].Index != 2 || !errors.Is(got[1].Err, competition.ErrScoreChanged) {
		t.Errorf("refused %+v", got)
	}
	if now := latest(t, f, c.ID, e[0]); now.ID != old.ID || now.RevokedAt != nil {
		t.Errorf("the good item was written: %+v", now)
	}
}

// Requests to add who came at once add each Ticket once and are not refused;
// a Ticket cancelled meanwhile is waited for and left out.
func TestPostgresAddsWhoComesOnce(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	c := f.create(t)
	for i := range 6 {
		f.guest(t, "Yarışmacı", string(rune('A'+i)))
	}
	var wg sync.WaitGroup
	got, errs := make([]competition.AttendanceEntrants, 6), make([]error, 6)
	for i := range got {
		wg.Go(func() {
			got[i], errs[i] = f.svc.AddEntrantsFromAttendance(ctx, agcLeader, c.ID, competition.AttendanceAll)
		})
	}
	wg.Wait()
	added := 0
	for i := range got {
		added += len(got[i].Added)
		if errs[i] != nil || len(got[i].Added)+got[i].Skipped != 6 {
			t.Errorf("request %d: %+v %v", i, got[i], errs[i])
		}
	}
	if added != 6 {
		t.Errorf("added %d", added)
	}

	// So does adding it by its id, which is refused.
	for name, add := range map[string]func(late uuid.UUID) error{
		"who came": func(uuid.UUID) error {
			after, err := f.svc.AddEntrantsFromAttendance(ctx, agcLeader, c.ID, competition.AttendanceAll)
			if err == nil && (len(after.Added) != 0 || after.Skipped != 6) {
				return fmt.Errorf("after the cancellation %+v", after)
			}
			return err
		},
		"by id": func(late uuid.UUID) error {
			if _, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{late}); !errors.Is(err, competition.ErrTicketInvalid) {
				return fmt.Errorf("after the cancellation: %w", err)
			}
			return nil
		},
	} {
		late := f.guest(t, "Linus", "Torvalds").ID
		cancel, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer cancel.Rollback(ctx) //nolint:errcheck // committed below
		if _, err := cancel.Exec(ctx, `UPDATE tickets SET status = 'cancelled', cancelled_at = now(), cancelled_by = 'operator' WHERE id = $1`, late); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- add(late) }()
		deadline := time.Now().Add(20 * time.Second)
		for waiting := false; !waiting; {
			if err := cancel.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks l JOIN pg_stat_activity a USING (pid)
				WHERE NOT l.granted AND a.datname = current_database())`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if !waiting && time.Now().After(deadline) {
				t.Fatalf("%s: it did not wait for the ticket's cancellation", name)
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := cancel.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
