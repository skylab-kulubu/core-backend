package usersync

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// The log line and the counters say how many rows changed and whether it was
// the address or the name, and name nobody.
func TestPassCountsWhatItChanged(t *testing.T) {
	t.Parallel()
	old := at(cutoff.Add(-time.Hour))
	address, name, both, school, filled, same := person(old), person(old), person(old), person(old), person(old), person(old)
	school.SchoolEmail, filled.SchoolEmail = "new@std.yildiz.edu.tr", "ada@std.yildiz.edu.tr"
	rows := newFakeRows()
	seed := func(p identity.Person, change func(*State)) {
		st := State{Email: p.Email, FirstName: p.FirstName, LastName: p.LastName, SkyNumber: "SKY-0000001", Active: true}
		change(&st)
		rows.rows[p.ID] = &row{State: st}
	}
	seed(address, func(st *State) { st.Email = "old@example.com" })
	seed(name, func(st *State) { st.LastName = "Byron" })
	seed(both, func(st *State) { st.Email, st.FirstName = "older@example.com", "Augusta" })
	seed(school, func(st *State) { st.SchoolEmail = "old@std.yildiz.edu.tr" })
	seed(filled, func(*State) {})
	seed(same, func(*State) {})

	var lines []string
	w := worker(&fakeDir{people: []identity.Person{address, name, both, school, filled, same}}, rows, &fakeMailer{})
	w.logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	w.pass(context.Background())
	if len(lines) != 1 || !strings.Contains(lines[0], `"profile_filled":1,"profile_updated":4,"email_updated":2,"name_updated":2,`) {
		t.Fatalf("log %q", lines)
	}
	for _, held := range []string{"@", "Ada", "Byron", "Augusta", "Lovelace", address.ID.String()} {
		if strings.Contains(lines[0], held) {
			t.Fatalf("the log line carries %q", held)
		}
	}
	if text := w.Prometheus(); !strings.Contains(text, `skylab_user_sync_accounts_total{change="profile_updated"} 4`) {
		t.Fatalf("metrics\n%s", text)
	}
	w.pass(context.Background())
	if len(lines) != 1 {
		t.Fatalf("a pass that changed nothing logged %q", lines[1:])
	}
}

// A row written after the pass began to read Keycloak keeps its values and
// is left to the next pass; its blanks are filled.
func TestPassLeavesANewerRowToTheNextPass(t *testing.T) {
	t.Parallel()
	p := person(at(cutoff.Add(-time.Hour)))
	rows := newFakeRows()
	rows.rows[p.ID] = &row{State: State{LastName: "Yeni", SkyNumber: "SKY-0000001", Active: true}}
	rows.fresh = map[uuid.UUID]bool{p.ID: true}
	dir := &fakeDir{people: []identity.Person{p}}

	report, err := worker(dir, rows, nil).Pass(context.Background())
	if got := rows.rows[p.ID]; err != nil || report.Filled != 1 || report.Updated != 0 || got.Email != p.Email || got.LastName != "Yeni" {
		t.Fatalf("report %+v %v, row %+v", report, err, got.State)
	}
	report, err = worker(dir, rows, nil).Pass(context.Background())
	if err != nil || report.Deferred != 1 || report.Updated != 0 || rows.rows[p.ID].LastName != "Yeni" {
		t.Fatalf("report %+v %v, row %+v", report, err, rows.rows[p.ID].State)
	}
	rows.fresh = nil
	report, err = worker(dir, rows, nil).Pass(context.Background())
	if err != nil || report.Updated != 1 || rows.rows[p.ID].LastName != p.LastName {
		t.Fatalf("report %+v %v, row %+v", report, err, rows.rows[p.ID].State)
	}
}

// The first and last name are one name: with one of them blank in Keycloak
// and not in the row, neither is written. The rest of the row still follows.
func TestPassKeepsBothNamesWhenKeycloakHasHalf(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ first, last, rowFirst, rowLast, wantFirst, wantLast string }{
		"no last name in Keycloak":  {"Ali Veli", "", "Ali", "Veli", "Ali", "Veli"},
		"no first name in Keycloak": {" ", "Ali Veli", "Ali", "Veli", "Ali", "Veli"},
		"no last name in either":    {"Ali Can", "", "Ali", "", "Ali Can", ""},
		"no first name in either":   {"", "Veli", "", "Eski", "", "Veli"},
		"blank row":                 {"Ali Veli", "", "", "", "Ali Veli", ""},
	} {
		p := person(at(cutoff.Add(-time.Hour)))
		p.FirstName, p.LastName = tc.first, tc.last
		rows := newFakeRows()
		rows.rows[p.ID] = &row{State: State{Email: "old@example.com", FirstName: tc.rowFirst, LastName: tc.rowLast, SkyNumber: "SKY-0000001", Active: true}}
		report, err := worker(&fakeDir{people: []identity.Person{p}}, rows, nil).Pass(context.Background())
		if got := rows.rows[p.ID]; err != nil || report.EmailUpdated != 1 || got.Email != p.Email || got.FirstName != tc.wantFirst || got.LastName != tc.wantLast {
			t.Errorf("%s: report %+v %v, row %+v", name, report, err, got.State)
		}
	}
}
