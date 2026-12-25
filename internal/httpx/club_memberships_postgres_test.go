package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/membership"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// membershipEnv is a delegationEnv that serves the club memberships over one
// database, in each role mode, at now.
type membershipEnv struct {
	*delegationEnv
	apps map[authz.RoleMode]*fiber.App
	now  time.Time
	// thisYear and nextYear are Seasons with a year: 2026-10-01 to 2027-09-30
	// and the one after it.
	thisYear, nextYear uuid.UUID
	directory          *verifiedBook
	groups             *groupReads
	logs               bytes.Buffer
}

// verifiedBook is the accounts' verified addresses.
type verifiedBook struct {
	owners map[string]uuid.UUID
	err    error
}

func (b *verifiedBook) Owner(_ context.Context, address string) (uuid.UUID, bool, error) {
	id, ok := b.owners[address]
	return id, ok, b.err
}

func (b *verifiedBook) Of(_ context.Context, accounts ...uuid.UUID) (map[uuid.UUID][]string, error) {
	out := map[uuid.UUID][]string{}
	for address, id := range b.owners {
		if slices.Contains(accounts, id) {
			out[id] = append(out[id], address)
		}
	}
	return out, b.err
}

// groupReads are the Group paths Keycloak answers for a person.
type groupReads struct {
	paths map[uuid.UUID][]string
	err   error
	reads int
}

func (g *groupReads) Paths(_ context.Context, id uuid.UUID) ([]string, bool, error) {
	g.reads++
	return g.paths[id], false, g.err
}

// people of the tests besides the delegation realm's.
var membershipPeople = []string{"granted", "ayse", "mert", "elif"}

func newMembershipEnv(t *testing.T) *membershipEnv {
	t.Helper()
	e := &membershipEnv{delegationEnv: newDelegationEnv(t, delegationSetup{}), apps: map[authz.RoleMode]*fiber.App{},
		directory: &verifiedBook{owners: map[string]uuid.UUID{}}, groups: &groupReads{paths: map[uuid.UUID][]string{}}}
	e.withBoards()
	for _, name := range membershipPeople {
		e.person(name, "")
	}
	e.at("2026-12-24T12:00:00+03:00")
	e.postgresDeps(false)
	for _, mode := range []authz.RoleMode{authz.RoleModeGroups, authz.RoleModeBoth, authz.RoleModeRoles} {
		e.apps[mode] = e.serve(mode, true)
	}
	e.app = e.apps[authz.RoleModeGroups]
	e.thisYear, e.nextYear = e.season("2026"), e.season("2027")
	yk := e.as("yk", authz.RoleModeGroups)
	wantStatus(t, "this year", e.send(yk, fiber.MethodPut, "/v1/seasons/"+e.thisYear.String()+"/membership",
		`{"startsOn":"2026-10-01","endsOn":"2027-09-30","feeKurus":2000,"paymentNote":"Standa elden"}`), 200, "")
	wantStatus(t, "next year", e.send(yk, fiber.MethodPut, "/v1/seasons/"+e.nextYear.String()+"/membership",
		`{"startsOn":"2027-10-01","endsOn":"2028-09-30","feeKurus":2500}`), 200, "")
	return e
}

func (e *membershipEnv) serve(mode authz.RoleMode, on bool) *fiber.App {
	policy := authz.DefaultPolicy()
	policy.RoleMode, policy.ClubMembership = mode, on
	az := authz.NewAuthorizer(policy)
	deps := memoryDepsDecidedBy(e.dir, identity.Options{TeamAudit: e.audit}, az)
	deps.ParseToken = e.keys.Parse()
	if on {
		deps.ClubMembership = &membership.Service{
			Store: membership.NewPostgresStore(e.pool, func() time.Time { return e.now }),
			Authz: az, Addresses: e.directory, Groups: e.groups, Audit: e.audit,
			PrivilegedRoots: policy.PrivilegedRoots, LeaderSubgroups: policy.LeaderSubgroups,
			Logf: log.New(&e.logs, "", 0).Printf,
		}
	}
	return httpx.New(deps)
}

func (e *membershipEnv) at(moment string) {
	e.t.Helper()
	now, err := time.Parse(time.RFC3339, moment)
	if err != nil {
		e.t.Fatal(err)
	}
	e.now = now
}

func (e *membershipEnv) season(name string) uuid.UUID {
	e.t.Helper()
	id := uuid.New()
	if _, err := e.pool.Exec(e.t.Context(), `INSERT INTO seasons (id, name) VALUES ($1, $2)`, id, name); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// as is a person's token in the mode: "granted" is a member of WEBLAB given
// membership:record, the rest as boardToken.
func (e *membershipEnv) as(name string, mode authz.RoleMode) string {
	e.t.Helper()
	if name != "granted" {
		return e.boardToken2(name, mode)
	}
	return e.keys.Token(e.t, jwt.MapClaims{"sub": e.people[name].String(), "azp": "admin", "email": name + "@example.test",
		"given_name": name, "family_name": "K", "groups": []string{"/UYELER/ARGE/WEBLAB"},
		"resource_access": map[string]any{"core": map[string]any{"roles": []string{authz.RoleMembershipRecord}}}})
}

// boardToken2 is boardToken for the boards, and a token without core roles
// for everyone else: a Leader's and a member's.
func (e *membershipEnv) boardToken2(name string, mode authz.RoleMode) string {
	switch name {
	case "yk", "admin", "dk":
		return e.boardToken(name, mode)
	}
	return e.token(name)
}

func (e *membershipEnv) post(token, key, body string) rawResponse {
	e.t.Helper()
	req := httptest.NewRequest(fiber.MethodPost, "/v1/memberships", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := e.app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return rawResponse{status: resp.StatusCode, body: raw}
}

// payment is a record's body for a person without an account, or an account.
func (e *membershipEnv) payment(year uuid.UUID, who string) string {
	if id, ok := e.people[who]; ok {
		return `{"seasonId":"` + year.String() + `","userId":"` + id.String() + `","method":"cash"}`
	}
	return `{"seasonId":"` + year.String() + `","name":"` + who + ` Kaya","email":"` + who + `@posta.test","method":"cash"}`
}

type recordAnswer struct {
	Membership struct {
		ID, SeasonID, State, UserID, Name, Email, Method, ReceivedOn string
		AmountKurus                                                  int
		ReceivedBy, RecordedBy, CancelledBy                          *struct{ ID, Name string }
		CancelledAt                                                  string
	}
	Replayed bool
}

func (e *membershipEnv) recorded(token, key, body string, status int) recordAnswer {
	e.t.Helper()
	got := e.post(token, key, body)
	if got.status != status {
		e.t.Fatalf("record %s: %d %s", body, got.status, got.body)
	}
	var out recordAnswer
	got.decode(e.t, &out)
	return out
}

func (e *membershipEnv) count() (n int) {
	e.t.Helper()
	if err := e.pool.QueryRow(e.t.Context(), `SELECT count(*) FROM club_memberships`).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// Who reads, records and manages the memberships on every route, in every
// role mode; what a person may not do changes nothing.
func TestClubMembershipAuthorization(t *testing.T) {
	t.Parallel()
	e := newMembershipEnv(t)
	yk := e.as("yk", authz.RoleModeGroups)
	const read, record, manage, own = "read", "record", "manage", "own"
	people := []struct {
		name string
		may  []string
	}{
		{"admin", []string{read, record, manage, own}},
		{"yk", []string{read, record, manage, own}},
		{"granted", []string{read, record, own}},
		{"dk", []string{read, own}},
		{"webLeader", []string{own}},
		{"member", []string{own}},
		{"outsider", []string{own}},
		{"service", nil},
	}
	year := e.thisYear.String()
	next := 0
	for mode, app := range e.apps {
		for _, person := range people {
			token := ""
			if person.name == "service" {
				token = e.serviceToken(t, "some-service", authz.PermissionRoles()...)
			} else {
				token = e.as(person.name, mode)
			}
			for _, route := range []struct{ needs, method, path string }{
				{read, fiber.MethodGet, "/v1/memberships/years"},
				{read, fiber.MethodGet, "/v1/memberships?seasonId=" + year},
				{read, fiber.MethodGet, "/v1/users/" + e.people["ayse"].String() + "/memberships"},
				{record, fiber.MethodGet, "/v1/memberships/people?q=ayse"},
				{record, fiber.MethodPost, "/v1/memberships"},
				{manage, fiber.MethodPost, "/v1/memberships/:id/cancel"},
				{manage, fiber.MethodPut, "/v1/seasons/" + year + "/membership"},
				{own, fiber.MethodGet, "/v1/users/me/membership"},
			} {
				what := string(mode) + ": " + person.name + " " + route.method + " " + route.path
				path, body, allowed := route.path, "", fiber.StatusOK
				next++
				who := "kisi" + strings.Repeat("a", next%7) + uuid.NewString()[:8]
				switch {
				case strings.HasSuffix(path, "/cancel"):
					e.app = e.apps[authz.RoleModeGroups]
					path = strings.Replace(path, ":id", e.recorded(yk, "", e.payment(e.thisYear, who), 201).Membership.ID, 1)
				case route.method == fiber.MethodPost:
					body, allowed = e.payment(e.thisYear, who), fiber.StatusCreated
				case route.method == fiber.MethodPut:
					body = `{"startsOn":"2026-10-01","endsOn":"2027-09-30","feeKurus":2000,"paymentNote":"` + who + `"}`
				}
				e.app = app
				before, rows := e.state(), len(e.audit.Rows())
				got := e.send(token, route.method, path, body)
				if slices.Contains(person.may, route.needs) {
					wantStatus(t, what, got, allowed, "")
					continue
				}
				wantStatus(t, what, got, fiber.StatusForbidden, "")
				for _, secret := range []string{"amountKurus", "Kişi", "posta.test"} {
					if bytes.Contains(got.body, []byte(secret)) {
						t.Errorf("%s: the refusal tells %s", what, got.body)
					}
				}
				if after := e.state(); after != before || len(e.audit.Rows()) != rows {
					t.Errorf("%s: refused, but %s became %s", what, before, after)
				}
			}
		}
	}
}

// state is everything the routes write.
func (e *membershipEnv) state() (out string) {
	e.t.Helper()
	if err := e.pool.QueryRow(e.t.Context(), `SELECT
		(SELECT count(*) || ' records, ' || count(cancelled_at) || ' cancelled' FROM club_memberships)
		|| ', ' || (SELECT string_agg(membership_payment_note, ',' ORDER BY id) FROM seasons)`).Scan(&out); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func TestClubMembershipOff(t *testing.T) {
	t.Parallel()
	e := newMembershipEnv(t)
	for _, mode := range []authz.RoleMode{authz.RoleModeGroups, authz.RoleModeBoth, authz.RoleModeRoles} {
		on := e.capability(e.apps[mode], e.as("yk", mode))
		off := e.serve(mode, false)
		no := e.capability(off, e.as("yk", mode))
		for _, key := range []string{"membership.read", "membership.record", "membership.manage"} {
			if v, ok := no[key]; !on[key] || v || !ok {
				t.Errorf("%s: %s is %v on, %v off", mode, key, on[key], v)
			}
		}
		if can := e.capability(e.apps[mode], e.as("granted", mode)); !can["membership.read"] || !can["membership.record"] || can["membership.manage"] {
			t.Errorf("%s: a granted person can %v", mode, can)
		}
		e.app = off
		id := uuid.NewString()
		for _, route := range [][2]string{
			{fiber.MethodGet, "/v1/memberships/years"}, {fiber.MethodPut, "/v1/seasons/" + e.thisYear.String() + "/membership"},
			{fiber.MethodGet, "/v1/memberships?seasonId=" + e.thisYear.String()}, {fiber.MethodGet, "/v1/memberships/people?q=ayse"},
			{fiber.MethodPost, "/v1/memberships"}, {fiber.MethodPost, "/v1/memberships/" + id + "/cancel"},
			{fiber.MethodGet, "/v1/users/" + e.people["ayse"].String() + "/memberships"}, {fiber.MethodGet, "/v1/users/me/membership"},
		} {
			wantStatus(t, "off: "+route[0]+" "+route[1], e.send(e.as("yk", mode), route[0], route[1], e.payment(e.thisYear, "ayse")), fiber.StatusNotFound, "route_not_found")
		}
	}
}

func (e *membershipEnv) capability(app *fiber.App, token string) map[string]bool {
	e.t.Helper()
	e.app = app
	var out struct{ Can map[string]bool }
	e.send(token, fiber.MethodGet, "/v1/users/me/capabilities", "").decode(e.t, &out)
	return out.Can
}

// A year that has not begun takes nobody, whoever asks and whatever day they
// name; only who sets the years sees it.
func TestNobodyIsRecordedInAYearToCome(t *testing.T) {
	t.Parallel()
	e := newMembershipEnv(t)
	for mode, app := range e.apps {
		e.app = app
		for _, name := range []string{"yk", "admin", "granted"} {
			token := e.as(name, mode)
			for _, who := range []string{"ayse", "hesapsiz"} {
				body := e.payment(e.nextYear, who)
				wantStatus(t, name+" for "+who, e.post(token, "", body), 422, "membership_year_not_started")
				wantStatus(t, name+" for "+who+", a day of it", e.post(token, "", strings.Replace(body, `{`, `{"receivedOn":"2027-10-01",`, 1)), 422, "membership_year_not_started")
			}
			wantStatus(t, name+", tomorrow", e.post(token, "", strings.Replace(e.payment(e.thisYear, "ayse"), `{`, `{"receivedOn":"2026-12-25",`, 1)), 422, "membership_received_outside_year")
		}
		for name, sees := range map[string]bool{"yk": true, "admin": true, "granted": false, "dk": false} {
			var years []struct{ SeasonID, Label, State string }
			e.send(e.as(name, mode), fiber.MethodGet, "/v1/memberships/years", "").decode(t, &years)
			want := []string{"2026–2027 current"}
			list := fiber.StatusNotFound
			if sees {
				want, list = append([]string{"2027–2028 upcoming"}, want...), fiber.StatusOK
			}
			got := []string{}
			for _, y := range years {
				got = append(got, y.Label+" "+y.State)
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s: %s sees %v, want %v", mode, name, got, want)
			}
			wantStatus(t, name+" lists the year to come", e.send(e.as(name, mode), fiber.MethodGet, "/v1/memberships?seasonId="+e.nextYear.String(), ""), list, "")
		}
	}
	if n := e.count(); n != 0 {
		t.Fatalf("%d records", n)
	}
	e.at("2027-10-01T00:00:00+03:00")
	e.recorded(e.as("granted", authz.RoleModeGroups), "", e.payment(e.nextYear, "ayse"), 201)
}

func TestRecordingAMembership(t *testing.T) {
	t.Parallel()
	e := newMembershipEnv(t)
	desk := e.as("granted", authz.RoleModeGroups)
	first := e.recorded(desk, "stant-1", strings.Replace(e.payment(e.thisYear, "ayse"), `{`, `{"receivedBy":"`+e.people["mert"].String()+`","receivedOn":"2026-12-20",`, 1), 201)
	if m := first.Membership; first.Replayed || m.State != "active" || m.UserID != e.people["ayse"].String() || m.Name != "ayse Kişi" || m.Email != "a***@example.test" ||
		m.AmountKurus != 2000 || m.Method != "cash" || m.ReceivedOn != "2026-12-20" || m.ReceivedBy.Name != "mert Kişi" || m.RecordedBy.ID != e.people["granted"].String() {
		t.Fatalf("recorded %+v", first)
	}

	// The same person again: the day and who recorded it, no amount.
	again := e.post(e.as("yk", authz.RoleModeGroups), "", e.payment(e.thisYear, "ayse"))
	wantStatus(t, "a second time", again, 409, "membership_exists")
	existing, _ := again.problem()["membership"].(map[string]any)
	by, _ := existing["recordedBy"].(map[string]any)
	if existing["id"] != first.Membership.ID || existing["name"] != "ayse Kişi" || existing["receivedOn"] != "2026-12-20" || by["name"] != "granted Kişi" || bytes.Contains(again.body, []byte("Kurus")) {
		t.Errorf("exists: %s", again.body)
	}

	// A key answers with its record, one that was cancelled since as such.
	unlinked := e.payment(e.thisYear, "hesapsiz")
	written := e.recorded(desk, "stant-2", unlinked, 201)
	if m := written.Membership; m.State != "unlinked" || m.UserID != "" || m.Email != "hesapsiz@posta.test" || m.ReceivedOn != "2026-12-24" || m.ReceivedBy.ID != e.people["granted"].String() {
		t.Fatalf("without an account %+v", written)
	}
	if replay := e.recorded(desk, "stant-2", unlinked, 200); !replay.Replayed || replay.Membership.ID != written.Membership.ID || replay.Membership.State != "unlinked" {
		t.Errorf("the same key %+v", replay)
	}
	wantStatus(t, "the key for another", e.post(desk, "stant-2", e.payment(e.thisYear, "mert")), 409, "idempotency_conflict")
	var cancelled struct{ State, CancelledAt string }
	e.send(e.as("yk", authz.RoleModeGroups), fiber.MethodPost, "/v1/memberships/"+written.Membership.ID+"/cancel", "").decode(t, &cancelled)
	if cancelled.State != "cancelled" || cancelled.CancelledAt == "" {
		t.Errorf("cancelled %+v", cancelled)
	}
	wantStatus(t, "cancelled twice", e.send(e.as("yk", authz.RoleModeGroups), fiber.MethodPost, "/v1/memberships/"+written.Membership.ID+"/cancel", ""), 409, "membership_already_cancelled")
	wantStatus(t, "cancelling nothing", e.send(e.as("yk", authz.RoleModeGroups), fiber.MethodPost, "/v1/memberships/"+uuid.NewString()+"/cancel", ""), 404, "")
	if replay := e.recorded(desk, "stant-2", unlinked, 200); !replay.Replayed || replay.Membership.State != "cancelled" || replay.Membership.CancelledAt == "" {
		t.Errorf("the same key after the cancellation %+v", replay)
	}
	if n := e.count(); n != 2 {
		t.Fatalf("%d records", n)
	}
	if again := e.recorded(desk, "stant-3", unlinked, 201); again.Replayed || again.Membership.State != "unlinked" {
		t.Errorf("recorded again %+v", again)
	}

	for what, bad := range map[string][3]string{
		"no year":              {`{"name":"A B","email":"a@posta.test","method":"cash"}`, "seasonId", "required"},
		"a year that is no id": {`{"seasonId":"2026","name":"A B","email":"a@posta.test","method":"cash"}`, "seasonId", "format"},
		"nobody":               {`{"seasonId":"%","method":"cash"}`, "person", "required"},
		"no address":           {`{"seasonId":"%","name":"A B","method":"cash"}`, "email", "required"},
		"a Turkish letter":     {`{"seasonId":"%","name":"Ayşe B","email":"ayşe@posta.test","method":"cash"}`, "email", "ascii"},
		"no address at all":    {`{"seasonId":"%","name":"A B","email":"posta.test","method":"cash"}`, "email", "format"},
		"a stranger":           {`{"seasonId":"%","userId":"` + uuid.NewString() + `","method":"cash"}`, "userId", "account"},
		"a receiver unknown":   {`{"seasonId":"%","name":"A B","email":"a@posta.test","method":"cash","receivedBy":"` + uuid.NewString() + `"}`, "receivedBy", "account"},
		"another method":       {`{"seasonId":"%","name":"A B","email":"a@posta.test","method":"card"}`, "method", "format"},
	} {
		got := e.post(desk, "", strings.Replace(bad[0], "%", e.thisYear.String(), 1))
		wantStatus(t, what, got, 400, "membership_invalid")
		if problem := got.problem(); problem["field"] != bad[1] || problem["reason"] != bad[2] {
			t.Errorf("%s: %s", what, got.body)
		}
		if strings.Contains(string(got.body), "ayse@") {
			t.Errorf("%s: the answer proposes an address: %s", what, got.body)
		}
	}
	wantStatus(t, "a club address", e.post(desk, "", strings.Replace(unlinked, "posta.test", "yildizskylab.com", 1)), 422, "membership_address_refused")
	wantStatus(t, "a year not set", e.post(desk, "", e.payment(e.season("2030"), "mert")), 422, "membership_year_not_set")
	wantStatus(t, "no such Season", e.post(desk, "", e.payment(uuid.New(), "mert")), 404, "")
	wantStatus(t, "no JSON", e.post(desk, "", `{`), 400, "invalid_body")
	wantStatus(t, "a long key", e.post(desk, strings.Repeat("k", 129), unlinked), 400, "request_key_too_long")
	if n := e.count(); n != 3 {
		t.Fatalf("%d records", n)
	}
}

// An address an open account has verified is that account's: one person has
// one record a year, whether the desk names the account or the address.
func TestOnePersonByAccountOrAddress(t *testing.T) {
	t.Parallel()
	e := newMembershipEnv(t)
	desk := e.as("granted", authz.RoleModeGroups)
	ayse, mert, elif := e.people["ayse"], e.people["mert"], e.people["elif"]
	e.directory.owners["ayse@posta.test"], e.directory.owners["ayse@okul.test"] = ayse, ayse

	got := e.post(desk, "", strings.Replace(e.payment(e.thisYear, "x"), "x@posta", "Ayse@Posta", 1))
	wantStatus(t, "an account's address", got, 409, "membership_address_has_account")
	if person, _ := got.problem()["person"].(map[string]any); person["id"] != ayse.String() || person["name"] != "ayse Kişi" || len(person) != 2 {
		t.Errorf("person: %s", got.body)
	}
	if n := e.count(); n != 0 {
		t.Fatalf("%d records", n)
	}
	record := e.recorded(desk, "", e.payment(e.thisYear, "ayse"), 201)
	got = e.post(desk, "", strings.Replace(e.payment(e.thisYear, "x"), "x@posta", "ayse@okul", 1))
	wantStatus(t, "the address of an account that has a record", got, 409, "membership_exists")
	if existing, _ := got.problem()["membership"].(map[string]any); existing["id"] != record.Membership.ID {
		t.Errorf("existing: %s", got.body)
	}

	// Recorded with an address first, which the person then verified: their
	// account finds that record.
	waiting := e.recorded(desk, "bekleyen", e.payment(e.thisYear, "mertin"), 201)
	e.directory.owners["mertin@posta.test"] = mert
	got = e.post(desk, "", e.payment(e.thisYear, "mert"))
	wantStatus(t, "the account of an address that has a record", got, 409, "membership_exists")
	if existing, _ := got.problem()["membership"].(map[string]any); existing["id"] != waiting.Membership.ID {
		t.Errorf("existing: %s", got.body)
	}
	var people []struct {
		Name       string
		YearMember bool
	}
	e.send(desk, fiber.MethodGet, "/v1/memberships/people?q=mert", "").decode(t, &people)
	if len(people) != 1 || !people[0].YearMember {
		t.Errorf("search: %+v", people)
	}
	// The desk's own retry still answers as it did.
	if replay := e.recorded(desk, "bekleyen", e.payment(e.thisYear, "mertin"), 200); !replay.Replayed || replay.Membership.ID != waiting.Membership.ID {
		t.Errorf("replay %+v", replay)
	}
	// Cancelled, it is in nobody's way.
	wantStatus(t, "cancel", e.send(e.as("yk", authz.RoleModeGroups), fiber.MethodPost, "/v1/memberships/"+waiting.Membership.ID+"/cancel", ""), 200, "")
	e.recorded(desk, "", e.payment(e.thisYear, "mert"), 201)

	// An account that is being deleted holds no address any more.
	e.directory.owners["elif@posta.test"] = elif
	if _, err := e.pool.Exec(t.Context(), `UPDATE users SET account_state = 'deletion_pending' WHERE id = $1`, elif); err != nil {
		t.Fatal(err)
	}
	if m := e.recorded(desk, "", e.payment(e.thisYear, "elifin"), 201); m.Membership.State != "unlinked" {
		t.Errorf("%+v", m)
	}

	// Whose the address is cannot be read: nothing is written.
	n := e.count()
	e.directory.err = errors.New("down")
	wantStatus(t, "addresses unread", e.post(desk, "", e.payment(e.thisYear, "baska")), 503, "membership_unavailable")
	wantStatus(t, "addresses unread, an account", e.post(desk, "", e.payment(e.thisYear, "yk")), 503, "membership_unavailable")
	if e.count() != n {
		t.Fatal("recorded with the addresses unread")
	}
	e.send(desk, fiber.MethodGet, "/v1/memberships/people?q=ayse", "").decode(t, &people)
	if len(people) != 1 || !people[0].YearMember {
		t.Errorf("search with the addresses unread: %+v", people)
	}
}

func TestMembershipPeopleSearch(t *testing.T) {
	t.Parallel()
	e := newMembershipEnv(t)
	desk := e.as("granted", authz.RoleModeGroups)
	if _, err := e.pool.Exec(t.Context(), `UPDATE users SET first_name = 'Şule', last_name = 'Işık', school_email = 'sule@okul.test' WHERE id = $1`, e.people["ayse"]); err != nil {
		t.Fatal(err)
	}
	e.recorded(desk, "", e.payment(e.thisYear, "ayse"), 201)
	search := func(q string) (rawResponse, []string) {
		got := e.send(desk, fiber.MethodGet, "/v1/memberships/people?q="+q, "")
		var people []map[string]any
		if got.status == 200 {
			got.decode(t, &people)
		}
		out := []string{}
		for _, p := range people {
			line, _ := json.Marshal([]any{p["name"], p["email"], p["yearMember"]})
			out = append(out, string(line))
			if len(p) != 4 {
				t.Errorf("%s: %v", q, p)
			}
		}
		return got, out
	}
	sule := `["Şule Işık","a***@example.test",true]`
	for q, want := range map[string][]string{
		"sule%20isik":        {sule},
		"%20%20ULE%20%20IS":  {sule},
		"AYSE@example.test":  {sule},
		"sule@okul.test":     {sule},
		"ayse@example":       {},
		"example.test":       {},
		"%25%25%25":          {},
		"mert":               {`["mert Kişi","m***@example.test",false]`},
		"boyle%20biri%20yok": {},
	} {
		if got, people := search(q); got.status != 200 || !slices.Equal(people, want) {
			t.Errorf("%q: %d %v, want %v", q, got.status, people, want)
		}
	}
	for _, q := range []string{"", "su", "%20s%20u%20", "%C5%9Fu"} {
		got, _ := search(q)
		wantStatus(t, "short "+q, got, 400, "query_too_short")
		if got.problem()["min"] != float64(3) {
			t.Errorf("%s", got.body)
		}
	}
	// Everyone here is a "Kişi": ten of them at most.
	if _, people := search("kisi"); len(people) != 10 {
		t.Errorf("%d people", len(people))
	}
}

type mineAnswer struct {
	Status  string
	Year    *struct{ Label, StartsOn, EndsOn, PaymentNote string }
	Payment *struct {
		AmountKurus        int
		Method, ReceivedOn string
	}
	Reminder bool
	Past     []string
}

func TestMyMembership(t *testing.T) {
	t.Parallel()
	e := newMembershipEnv(t)
	mine := func(token string) (mineAnswer, string) {
		t.Helper()
		got := e.send(token, fiber.MethodGet, "/v1/users/me/membership", "")
		wantStatus(t, "mine", got, 200, "")
		var out mineAnswer
		got.decode(t, &out)
		return out, string(got.body)
	}
	// Only a team member who is not a member this year is reminded, from the
	// token's Groups or, without any there, Keycloak's.
	for name, want := range map[string]bool{"member": true, "webLeader": true, "yk": true, "outsider": false} {
		if got, _ := mine(e.token(name)); got.Status != "not_member" || got.Reminder != want || got.Year == nil || got.Year.Label != "2026–2027" ||
			got.Year.PaymentNote != "Standa elden" || got.Payment != nil || len(got.Past) != 0 {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if e.groups.reads != 1 {
		t.Errorf("%d reads of Keycloak, want the one for the person without Groups", e.groups.reads)
	}
	bare := e.keys.Token(t, jwt.MapClaims{"sub": e.people["ayse"].String(), "azp": "account-center", "email": "ayse@example.test", "given_name": "ayse", "family_name": "K"})
	e.groups.paths[e.people["ayse"]] = []string{"/UYELER"}
	if got, _ := mine(bare); got.Reminder {
		t.Errorf("signed up only: %+v", got)
	}
	e.groups.paths[e.people["ayse"]] = []string{"/UYELER", "/UYELER/ARGE/WEBLAB"}
	if got, _ := mine(bare); !got.Reminder {
		t.Errorf("a team member: %+v", got)
	}
	e.groups.err = errors.New("down")
	if got, _ := mine(bare); got.Reminder || got.Status != "not_member" {
		t.Errorf("Groups unread: %+v", got)
	}
	e.groups.err = nil

	e.recorded(e.as("granted", authz.RoleModeGroups), "", strings.Replace(e.payment(e.thisYear, "ayse"), `"cash"`, `"transfer"`, 1), 201)
	got, body := mine(bare)
	if got.Status != "member" || got.Reminder || got.Payment == nil || got.Payment.AmountKurus != 2000 || got.Payment.Method != "transfer" || got.Payment.ReceivedOn != "2026-12-24" {
		t.Errorf("a member: %+v", got)
	}
	// Neither who took the money nor the year to come.
	for _, secret := range []string{"granted", "received", "2027–2028", "2028"} {
		if strings.Contains(strings.ReplaceAll(body, "receivedOn", ""), secret) {
			t.Errorf("a member is told %q: %s", secret, body)
		}
	}
	// The last day in Istanbul still counts, the next begins another year.
	e.at("2027-09-30T23:59:59+03:00")
	if got, _ := mine(bare); got.Status != "member" {
		t.Errorf("the last evening: %+v", got)
	}
	e.at("2027-10-01T00:00:00+03:00")
	if got, _ := mine(bare); got.Status != "not_member" || got.Year.Label != "2027–2028" || !slices.Equal(got.Past, []string{"2026–2027"}) || got.Payment != nil {
		t.Errorf("the next year: %+v", got)
	}
	e.at("2028-10-01T00:00:00+03:00")
	if got, _ := mine(bare); got.Status != "no_year" || got.Year != nil || got.Reminder || !slices.Equal(got.Past, []string{"2026–2027"}) {
		t.Errorf("no year: %+v", got)
	}
}

// A person whose verified address a payment waits with is a member at once, on
// their own page and on their card; what was typed for the address, and who
// took the money, comes only with the link.
func TestAVerifiedAddressMakesAMemberBeforeTheLink(t *testing.T) {
	t.Parallel()
	e := newMembershipEnv(t)
	const address = "hesapsiz@posta.test"
	ayse := e.people["ayse"]
	// The token and core's row have the address, verified or not.
	own := e.keys.Token(t, jwt.MapClaims{"sub": ayse.String(), "azp": "account-center", "email": address, "email_verified": true, "given_name": "ayse", "family_name": "K"})
	if _, err := e.pool.Exec(t.Context(), `UPDATE users SET email = $2 WHERE id = $1`, ayse, address); err != nil {
		t.Fatal(err)
	}
	e.groups.paths[ayse] = []string{"/UYELER", "/UYELER/ARGE/WEBLAB"}
	desk, yk, dk := e.as("granted", authz.RoleModeGroups), e.as("yk", authz.RoleModeGroups), e.as("dk", authz.RoleModeGroups)
	want := func(when, status string, reminder, linked bool, items int) {
		t.Helper()
		got := e.send(own, fiber.MethodGet, "/v1/users/me/membership", "")
		wantStatus(t, when, got, 200, "")
		var mine mineAnswer
		got.decode(t, &mine)
		if mine.Status != status || mine.Reminder != reminder || (mine.Payment != nil) != linked || mine.Year == nil || len(mine.Past) != 0 {
			t.Errorf("%s: own %s", when, got.body)
		}
		read := e.send(dk, fiber.MethodGet, "/v1/users/"+ayse.String()+"/memberships", "")
		wantStatus(t, when, read, 200, "")
		var card struct {
			Status string
			Items  []struct{ State string }
		}
		read.decode(t, &card)
		if card.Status != status || len(card.Items) != items {
			t.Errorf("%s: card %s", when, read.body)
		}
		if linked {
			return
		}
		for _, body := range [][]byte{got.body, read.body} {
			for _, secret := range []string{"hesapsiz", "Kaya", "posta.test", "granted", `"payment":`, "receivedBy", "recordedBy"} {
				if strings.Contains(string(body), secret) {
					t.Errorf("%s: %q is told before the link: %s", when, secret, body)
				}
			}
		}
	}
	want("nothing paid", "not_member", true, false, 0)
	waiting := e.recorded(desk, "", e.payment(e.thisYear, "hesapsiz"), 201)
	want("not verified", "not_member", true, false, 0)
	e.directory.owners[address] = ayse
	want("just verified", "member", false, false, 0)
	// Not known to be no member: nobody who may have paid is reminded.
	e.directory.err = errors.New("no directory")
	want("the addresses cannot be read", "not_member", false, false, 0)
	e.directory.err = nil
	wantStatus(t, "cancel", e.send(yk, fiber.MethodPost, "/v1/memberships/"+waiting.Membership.ID+"/cancel", ""), 200, "")
	want("cancelled", "not_member", true, false, 0)

	// Paid again; the desk may write the address only while no account has it.
	delete(e.directory.owners, address)
	again := e.recorded(desk, "", e.payment(e.thisYear, "hesapsiz"), 201)
	e.directory.owners[address] = ayse
	want("paid again", "member", false, false, 0)
	on := e.app
	e.app = e.serve(authz.RoleModeGroups, false)
	for token, path := range map[string]string{own: "/v1/users/me/membership", dk: "/v1/users/" + ayse.String() + "/memberships"} {
		wantStatus(t, "off", e.send(token, fiber.MethodGet, path, ""), fiber.StatusNotFound, "route_not_found")
	}
	e.app = on
	store := membership.NewPostgresStore(e.pool, func() time.Time { return e.now })
	if outcome, err := store.Link(t.Context(), uuid.MustParse(again.Membership.ID), ayse, address); err != nil || outcome != membership.Linked {
		t.Fatalf("link: %v %v", outcome, err)
	}
	want("linked", "member", false, true, 1)
	// The year after, the record that waited is no membership of it.
	e.at("2027-10-01T00:00:00+03:00")
	var next mineAnswer
	e.send(own, fiber.MethodGet, "/v1/users/me/membership", "").decode(t, &next)
	if next.Status != "not_member" || !slices.Equal(next.Past, []string{"2026–2027"}) {
		t.Errorf("the next year: %+v", next)
	}
}

func TestTheMembershipListAndACard(t *testing.T) {
	t.Parallel()
	e := newMembershipEnv(t)
	desk, dk := e.as("granted", authz.RoleModeGroups), e.as("dk", authz.RoleModeGroups)
	first := e.recorded(desk, "", e.payment(e.thisYear, "ayse"), 201)
	e.at("2026-12-24T13:00:00+03:00")
	e.recorded(e.as("yk", authz.RoleModeGroups), "", e.payment(e.thisYear, "hesapsiz"), 201)
	type item struct {
		ID, State, Name, Email string
		AmountKurus            int
		ReceivedBy             struct{ Name string }
	}
	type page struct {
		Items             []item
		Total, Page, Size int
	}
	listAs := func(token, query string) (out page) {
		t.Helper()
		got := e.send(token, fiber.MethodGet, "/v1/memberships?seasonId="+e.thisYear.String()+query, "")
		wantStatus(t, "list "+query, got, 200, "")
		got.decode(t, &out)
		return out
	}
	list := func(query string) page { return listAs(desk, query) }
	all := list("")
	if all.Total != 2 || all.Page != 1 || all.Size != 50 || len(all.Items) != 2 {
		t.Fatalf("%+v", all)
	}
	if a, b := all.Items[0], all.Items[1]; a.Email != "hesapsiz@posta.test" || a.State != "unlinked" || a.ReceivedBy.Name != "yk Kişi" || b.Email != "a***@example.test" || b.AmountKurus != 2000 {
		t.Errorf("items %+v", all.Items)
	}
	for query, want := range map[string]int{
		"&state=unlinked": 1, "&state=cancelled": 0, "&q=AYSE": 1, "&q=ayse%40example.test": 1, "&q=hesapsiz%40": 1,
		// A part of the masked address is not told.
		"&q=ayse%40exa": 0, "&page=2&size=1": 2, "&size=500": 2,
	} {
		if got := list(query); got.Total != want || got.Size > 100 {
			t.Errorf("%s: %+v", query, got)
		}
	}
	// A reader who records nobody needs no address: masked, found only whole.
	if read := listAs(dk, ""); read.Total != 2 || read.Items[0].Email != "h***@posta.test" || read.Items[0].Name != "hesapsiz Kaya" || read.Items[0].AmountKurus != 2000 {
		t.Errorf("a reader's list %+v", read)
	}
	if part, whole := listAs(dk, "&q=hesapsiz%40"), listAs(dk, "&q=HESAPSIZ%40posta.test"); part.Total != 0 || whole.Total != 1 {
		t.Errorf("a reader finds %d by a part of the address, %d by the whole", part.Total, whole.Total)
	}
	if second := list("&page=2&size=1"); len(second.Items) != 1 || second.Items[0].ID != first.Membership.ID || second.Page != 2 || second.Size != 1 {
		t.Errorf("page 2: %+v", second)
	}
	for query, param := range map[string]string{"?state=active": "seasonId", "?seasonId=x": "seasonId", "?seasonId=" + e.thisYear.String() + "&state=erased": "state",
		"?seasonId=" + e.thisYear.String() + "&page=0": "page", "?seasonId=" + e.thisYear.String() + "&size=x": "size"} {
		got := e.send(dk, fiber.MethodGet, "/v1/memberships"+query, "")
		wantStatus(t, query, got, 400, "invalid_query")
		if got.problem()["param"] != param {
			t.Errorf("%s: %s", query, got.body)
		}
	}
	wantStatus(t, "a Season without a year", e.send(dk, fiber.MethodGet, "/v1/memberships?seasonId="+e.season("2040").String(), ""), 404, "")

	var years []struct {
		Members, Unlinked, Cancelled, AmountKurus int
		Receivers                                 []struct {
			Receiver    struct{ Name string }
			Payments    int
			AmountKurus int
		}
	}
	e.send(dk, fiber.MethodGet, "/v1/memberships/years", "").decode(t, &years)
	if len(years) != 1 || years[0].Members != 2 || years[0].Unlinked != 1 || years[0].AmountKurus != 4000 || len(years[0].Receivers) != 2 || years[0].Receivers[0].AmountKurus != 2000 {
		t.Errorf("years %+v", years)
	}

	wantStatus(t, "cancel", e.send(e.as("yk", authz.RoleModeGroups), fiber.MethodPost, "/v1/memberships/"+first.Membership.ID+"/cancel", ""), 200, "")
	var card struct {
		Status string
		Year   struct{ Label, State string }
		Items  []struct {
			State string
			Year  struct{ Label, State string }
		}
	}
	read := func(who uuid.UUID) rawResponse {
		return e.send(dk, fiber.MethodGet, "/v1/users/"+who.String()+"/memberships", "")
	}
	read(e.people["ayse"]).decode(t, &card)
	if card.Status != "not_member" || card.Year.State != "current" || len(card.Items) != 1 || card.Items[0].State != "cancelled" || card.Items[0].Year.Label != "2026–2027" || card.Items[0].Year.State != "current" {
		t.Errorf("a cancelled member's card %+v", card)
	}
	e.recorded(desk, "", e.payment(e.thisYear, "ayse"), 201)
	read(e.people["ayse"]).decode(t, &card)
	if card.Status != "member" || len(card.Items) != 2 {
		t.Errorf("a member's card %+v", card)
	}
	wantStatus(t, "nobody's card", read(uuid.New()), 404, "")
}

// A change of a year is in the Team audit record, a refused one too, and
// without the record there is no change.
func TestAMembershipYearIsAudited(t *testing.T) {
	t.Parallel()
	e := newMembershipEnv(t)
	yk := e.as("yk", authz.RoleModeGroups)
	path := "/v1/seasons/" + e.thisYear.String() + "/membership"
	rows := e.audit.Rows()
	if first := rows[0]; first.Action != teamaudit.ActionMembershipYear || first.Before != nil || first.Outcome != teamaudit.OutcomeOK || first.Actor.ID != e.people["yk"] {
		t.Fatalf("the first setting %+v", first)
	}
	got := e.send(yk, fiber.MethodPut, path, `{"startsOn":"2026-09-01","endsOn":"2027-09-30","feeKurus":3000,"paymentNote":"IBAN TR00 Elif Kaya"}`)
	wantStatus(t, "change", got, 200, "")
	var year struct {
		SeasonID, Label, StartsOn, PaymentNote, State string
		FeeKurus                                      int
	}
	got.decode(t, &year)
	if year.SeasonID != e.thisYear.String() || year.Label != "2026–2027" || year.StartsOn != "2026-09-01" || year.FeeKurus != 3000 || year.PaymentNote != "IBAN TR00 Elif Kaya" || year.State != "current" {
		t.Errorf("year %s", got.body)
	}
	last := e.audit.Rows()[len(rows)]
	if last.Before.MembershipYear.FeeKurus != 2000 || *last.After.MembershipYear != (teamaudit.MembershipYearInfo{SeasonID: e.thisYear.String(), StartsOn: "2026-09-01", EndsOn: "2027-09-30", FeeKurus: 3000, NoteChanged: true}) {
		t.Errorf("row %+v %+v", last.Before.MembershipYear, last.After.MembershipYear)
	}
	if text, _ := json.Marshal(last); bytes.Contains(text, []byte("Elif")) || bytes.Contains(text, []byte("TR00")) {
		t.Errorf("the row holds the note: %s", text)
	}

	wantStatus(t, "over the next year", e.send(yk, fiber.MethodPut, path, `{"startsOn":"2026-09-01","endsOn":"2027-10-01","feeKurus":3000}`), 409, "membership_year_overlap")
	last = e.audit.Rows()[len(rows)+1]
	if last.Outcome != teamaudit.OutcomeFailed || last.ErrorCode != "membership_year_overlap" {
		t.Errorf("refused %+v", last)
	}
	e.recorded(yk, "", e.payment(e.thisYear, "ayse"), 201)
	wantStatus(t, "a later first day", e.send(yk, fiber.MethodPut, path, `{"startsOn":"2026-10-01","endsOn":"2027-09-30","feeKurus":3000}`), 409, "membership_year_has_payments")
	wantStatus(t, "ending it before today", e.send(yk, fiber.MethodPut, path, `{"startsOn":"2026-09-01","endsOn":"2026-12-23","feeKurus":3000}`), 409, "membership_year_closed")
	n := len(e.audit.Rows())
	for body, field := range map[string]string{`{"startsOn":"01.09.2026","endsOn":"2027-09-30","feeKurus":3000}`: "startsOn", `{"startsOn":"2026-09-01","endsOn":"2027-09-30"}`: "feeKurus"} {
		got := e.send(yk, fiber.MethodPut, path, body)
		wantStatus(t, field, got, 400, "membership_invalid")
		if got.problem()["field"] != field {
			t.Errorf("%s: %s", field, got.body)
		}
	}
	if len(e.audit.Rows()) != n {
		t.Error("a request that cannot be read is in the audit record")
	}
	wantStatus(t, "no such Season", e.send(yk, fiber.MethodPut, "/v1/seasons/"+uuid.NewString()+"/membership", `{"startsOn":"2030-09-01","endsOn":"2031-09-30","feeKurus":3000}`), 404, "")

	e.audit.SetUnavailable(true)
	before := e.state()
	wantStatus(t, "no audit record", e.send(yk, fiber.MethodPut, path, `{"startsOn":"2026-09-01","endsOn":"2027-09-30","feeKurus":9000,"paymentNote":"yok"}`), 503, "audit_unavailable")
	if after := e.state(); after != before {
		t.Errorf("changed without the audit record: %s", after)
	}
}

// What the routes log names nobody and no amount. Not parallel: it reads the
// process's log.
func TestMembershipLogsNameNobody(t *testing.T) {
	e := newMembershipEnv(t)
	previous := log.Writer()
	log.SetOutput(&e.logs)
	defer log.SetOutput(previous)
	desk, yk := e.as("granted", authz.RoleModeGroups), e.as("yk", authz.RoleModeGroups)
	e.directory.owners["ayse@posta.test"] = e.people["ayse"]
	record := e.recorded(desk, "", e.payment(e.thisYear, "hesapsiz"), 201)
	e.post(desk, "", e.payment(e.thisYear, "hesapsiz"))
	e.post(desk, "", strings.Replace(e.payment(e.thisYear, "x"), "x@posta", "ayse@posta", 1))
	e.send(yk, fiber.MethodPost, "/v1/memberships/"+record.Membership.ID+"/cancel", "")
	e.send(desk, fiber.MethodGet, "/v1/memberships/people?q=mert", "")
	e.send(desk, fiber.MethodGet, "/v1/memberships?q=hesapsiz&seasonId="+e.thisYear.String(), "")
	e.directory.err = errors.New("down")
	e.post(desk, "", e.payment(e.thisYear, "baska"))
	text := e.logs.String()
	if !strings.Contains(text, `"event":"club_membership_recorded"`) || !strings.Contains(text, `"event":"club_membership_cancelled"`) || !strings.Contains(text, "verified addresses") {
		t.Errorf("logs: %s", text)
	}
	for _, secret := range []string{"hesapsiz", "Kaya", "posta.test", "ayse", "mert", "amount", "urus", "example.test", "Kişi"} {
		if strings.Contains(text, secret) {
			t.Errorf("the logs hold %q: %s", secret, text)
		}
	}
}
