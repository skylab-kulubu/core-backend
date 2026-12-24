package httpx_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/handlers"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// staffEnv is the app with a WEBLAB Competition and the people an organizer
// may assign: a Member with an account in core, one who never signed in,
// and a person outside the club.
type staffEnv struct {
	app                          *fiber.App
	keys                         *testauth.Bundle
	eventID, one                 string
	member, newcomer, outsider   uuid.UUID
	yk, memberToken, leaderToken string
}

func newStaffEnv(t *testing.T, down bool) staffEnv {
	t.Helper()
	ctx := t.Context()
	e := staffEnv{keys: testauth.New(t), member: uuid.New(), newcomer: uuid.New(), outsider: uuid.New()}
	dir := identity.NewMemory()
	dir.PutGroup(identity.Group{ID: "g-weblab", Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB"})
	users := user.NewMemoryStore()
	for _, p := range []struct {
		id           uuid.UUID
		first, email string
		in, account  bool
	}{
		{e.member, "Ayşe", "ayse@example.test", true, true},
		{e.newcomer, "Ayşen", "aysen@example.test", true, false},
		{e.outsider, "Ayşegül", "aysegul@example.test", false, true},
	} {
		dir.PutUser(identity.Person{ID: p.id, Email: p.email, FirstName: p.first, LastName: "Yılmaz"})
		if p.in {
			if err := dir.AddMember(ctx, "g-weblab", p.id); err != nil {
				t.Fatal(err)
			}
		}
		if p.account {
			if _, _, err := users.Upsert(ctx, user.User{ID: p.id, Email: p.email, FirstName: p.first, LastName: "Yılmaz", SchoolEmail: "ayse.yilmaz@std.yildiz.edu.tr"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	events, tickets := event.NewMemoryStore(), ticket.NewMemoryStore()
	var source identity.ClubMemberDirectory = dir
	if down {
		source = clubGroupsDown{dir}
	}
	deps := memoryDepsDecidedBy(dir, identity.Options{}, az)
	deps.ParseToken = e.keys.Parse()
	deps.Users = user.NewService(users)
	deps.Events = event.NewService(events, az)
	deps.Tickets = ticket.NewService(tickets, events, az, users, dir)
	deps.Competitions = competition.NewService(competition.NewMemoryStore(events, tickets, users), events, az,
		competition.WithStaffPeople(identity.NewClubMembers(source, users, authz.DefaultPrivilegedRoots())))
	e.app = httpx.New(deps)
	e.yk = groupToken(t, e.keys, uuid.NewString(), "/UYELER/YK")
	e.leaderToken = groupToken(t, e.keys, uuid.NewString(), "/UYELER/ARGE/WEBLAB/LIDERLER")
	e.memberToken = groupToken(t, e.keys, e.member.String(), "/UYELER/ARGE/GAMELAB")
	e.eventID = competitionsSampleEvent(t, e.app, e.yk)
	e.one = "/v1/competitions/" + e.create(t, "AGC Hafta 1")
	return e
}

func (e staffEnv) create(t *testing.T, name string) string {
	t.Helper()
	body := competitionsSampleStatus(t, fiber.MethodPost, "/events/{eventId}/competitions",
		competitionsSampleCall(t, e.app, e.yk, fiber.MethodPost, "/v1/events/"+e.eventID+"/competitions", `{"name":"`+name+`"}`), fiber.StatusCreated)
	return competitionsSampleField(t, body, "id")
}

func (e staffEnv) call(t *testing.T, token, method, target, body string) *http.Response {
	t.Helper()
	return competitionsSampleCall(t, e.app, token, method, target, body)
}

func staffProblem(t *testing.T, body []byte) (code, reason string) {
	t.Helper()
	var got struct{ Code, Reason string }
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return got.Code, got.Reason
}

// The organizers find a Member, assign them, see them and take them back;
// the person finds the Competition among their own.
func TestCompetitionStaffRoutes(t *testing.T) {
	t.Parallel()
	const (
		get, post, del = fiber.MethodGet, fiber.MethodPost, fiber.MethodDelete
		staff          = "/competitions/{id}/staff"
		candidates     = "/competitions/{id}/staff-candidates"
		mine           = "/competitions/mine-staff"
	)
	e := newStaffEnv(t, false)
	grant := func(token string, id uuid.UUID, want int) []byte {
		t.Helper()
		return competitionsSampleStatus(t, post, staff, e.call(t, token, post, e.one+"/staff", `{"userId":"`+id.String()+`"}`), want)
	}

	var found []competition.StaffCandidate
	if err := json.Unmarshal(competitionsSampleStatus(t, get, candidates, e.call(t, e.leaderToken, get, e.one+"/staff-candidates?q=yilmaz", ""), fiber.StatusOK), &found); err != nil {
		t.Fatal(err)
	}
	if len(found) != 2 || found[0].UserID != e.member || found[0].Email == "" || strings.Contains(found[0].Email, "ayse") || found[0].Staff || found[1].UserID != e.newcomer {
		t.Fatalf("found %+v", found)
	}
	code, reason := staffProblem(t, competitionsSampleStatus(t, get, candidates, e.call(t, e.yk, get, e.one+"/staff-candidates?q=ay", ""), fiber.StatusBadRequest))
	if code != "competition_invalid" || reason != "staff_query_too_short" {
		t.Fatalf("a short q: %s %s", code, reason)
	}

	competitionsSampleStatus(t, post, staff, e.call(t, "", post, e.one+"/staff", `{"userId":"`+e.member.String()+`"}`), fiber.StatusUnauthorized)
	competitionsSampleStatus(t, post, staff, e.call(t, e.yk, post, e.one+"/staff", `{}`), fiber.StatusBadRequest)
	if _, reason := staffProblem(t, grant(e.yk, e.outsider, fiber.StatusBadRequest)); reason != "staff_not_member" {
		t.Fatalf("outside the club: %s", reason)
	}
	if _, reason := staffProblem(t, grant(e.yk, e.newcomer, fiber.StatusBadRequest)); reason != "staff_no_account" {
		t.Fatalf("no account: %s", reason)
	}
	competitionsSampleStatus(t, get, "/competitions/{id}", e.call(t, e.memberToken, get, e.one, ""), fiber.StatusForbidden)
	granted := grant(e.leaderToken, e.member, fiber.StatusCreated)
	if competitionsSampleField(t, granted, "userId") != e.member.String() || competitionsSampleField(t, granted, "name") != "Ayşe Yılmaz" ||
		competitionsSampleField(t, granted, "status") != "active" {
		t.Fatalf("assigned %s", granted)
	}
	if code, _ := staffProblem(t, grant(e.yk, e.member, fiber.StatusConflict)); code != "staff_assigned" {
		t.Fatalf("twice: %s", code)
	}
	if listed := competitionsSampleStatus(t, get, staff, e.call(t, e.memberToken, get, e.one+"/staff", ""), fiber.StatusOK); competitionsSampleField(t, listed, "status") != "active" {
		t.Fatalf("listed %s", listed)
	}
	competitionsSampleStatus(t, get, "/competitions/{id}", e.call(t, e.memberToken, get, e.one, ""), fiber.StatusOK)
	grant(e.memberToken, e.member, fiber.StatusForbidden)

	var own []competition.MyStaffCompetition
	if err := json.Unmarshal(competitionsSampleStatus(t, get, mine, e.call(t, e.memberToken, get, "/v1/competitions/mine-staff", ""), fiber.StatusOK), &own); err != nil {
		t.Fatal(err)
	}
	if len(own) != 1 || own[0].Competition.Name != "AGC Hafta 1" || own[0].Event.ID.String() != e.eventID {
		t.Fatalf("mine %+v", own)
	}
	competitionsSampleStatus(t, get, mine, e.call(t, "", get, "/v1/competitions/mine-staff", ""), fiber.StatusUnauthorized)

	one := "/competitions/{id}/staff/{userId}"
	target := e.one + "/staff/" + e.member.String()
	competitionsSampleStatus(t, del, one, e.call(t, e.memberToken, del, target, ""), fiber.StatusForbidden)
	competitionsSampleStatus(t, del, one, e.call(t, e.yk, del, e.one+"/staff/x", ""), fiber.StatusBadRequest)
	competitionsSampleStatus(t, del, one, e.call(t, e.yk, del, target, ""), fiber.StatusNoContent)
	if code, _ := staffProblem(t, competitionsSampleStatus(t, del, one, e.call(t, e.yk, del, target, ""), fiber.StatusNotFound)); code != "staff_not_found" {
		t.Fatalf("twice: %s", code)
	}
	competitionsSampleStatus(t, get, "/competitions/{id}", e.call(t, e.memberToken, get, e.one, ""), fiber.StatusForbidden)
	history := competitionsSampleStatus(t, get, "/competitions/{id}/history", e.call(t, e.yk, get, e.one+"/history", ""), fiber.StatusOK)
	if !strings.Contains(string(history), `"staff_granted"`) || !strings.Contains(string(history), `"personName":"Ayşe Yılmaz"`) {
		t.Fatalf("history %s", history)
	}

	over := time.Now().UTC().AddDate(0, 0, -31).Format(time.RFC3339)
	if moved := sendJSON(t, e.app, e.yk, fiber.MethodPatch, "/v1/events/"+e.eventID, `{"startDate":"`+over+`","endDate":"`+over+`"}`); moved.status != fiber.StatusOK {
		t.Fatalf("move the Event %d %v", moved.status, moved.body)
	}
	if code, _ := staffProblem(t, grant(e.yk, e.member, fiber.StatusConflict)); code != "staff_expired" {
		t.Fatalf("once over: %s", code)
	}
}

// With Keycloak down nobody is found or assigned; one person's searches have
// a budget of their own.
func TestCompetitionStaffDirectory(t *testing.T) {
	t.Parallel()
	const get, post = fiber.MethodGet, fiber.MethodPost
	e := newStaffEnv(t, true)
	candidates, search := "/competitions/{id}/staff-candidates", e.one+"/staff-candidates?q=yilmaz"
	body := competitionsSampleStatus(t, post, "/competitions/{id}/staff",
		e.call(t, e.yk, post, e.one+"/staff", `{"userId":"`+e.member.String()+`"}`), fiber.StatusServiceUnavailable)
	if code, _ := staffProblem(t, body); code != "directory_unavailable" {
		t.Fatalf("assign: %s", code)
	}
	competitionsSampleStatus(t, get, candidates, e.call(t, e.yk, get, search, ""), fiber.StatusServiceUnavailable)
	for range handlers.StaffCandidatesPerMinute - 1 {
		e.call(t, e.yk, get, search, "").Body.Close()
	}
	limited := e.call(t, e.yk, get, search, "")
	if limited.Header.Get(fiber.HeaderRetryAfter) == "" {
		t.Fatal("no Retry-After")
	}
	if code, _ := staffProblem(t, competitionsSampleStatus(t, get, candidates, limited, fiber.StatusTooManyRequests)); code != "staff_search_rate_limited" {
		t.Fatalf("limited: %s", code)
	}
	competitionsSampleStatus(t, get, candidates, e.call(t, e.leaderToken, get, search, ""), fiber.StatusServiceUnavailable)
}

// Being staff opens nothing of the Event: each of its routes answers the
// person as it did before they were assigned, and never lets them in.
func TestCompetitionStaffGetNoEventRight(t *testing.T) {
	t.Parallel()
	const (
		get, post, put, patch, del = fiber.MethodGet, fiber.MethodPost, fiber.MethodPut, fiber.MethodPatch, fiber.MethodDelete
	)
	e := newStaffEnv(t, false)
	other := e.create(t, "AGC Hafta 2")
	guest := sendJSON(t, e.app, e.yk, post, "/v1/events/"+e.eventID+"/applications/guest", `{"firstName":"Ada","lastName":"Lovelace","email":"ada@example.com"}`)
	if guest.status != fiber.StatusCreated && guest.status != fiber.StatusOK {
		t.Fatalf("guest apply %d %v", guest.status, guest.body)
	}
	candidates := competitionsSampleStatus(t, get, "/competitions/{id}/entrant-candidates", e.call(t, e.yk, get, e.one+"/entrant-candidates", ""), fiber.StatusOK)
	ticketID := competitionsSampleField(t, candidates, "ticketId")
	ev, tk, id := "/v1/events/"+e.eventID, "/v1/tickets/"+ticketID, uuid.NewString()
	start := time.Now().UTC().Format(time.RFC3339)
	routes := []struct{ method, target, body string }{
		{patch, ev, `{"name":"x"}`},
		{del, ev, ""},
		{post, ev + "/publish", ""},
		{post, ev + "/unpublish", ""},
		{post, ev + "/cancel", `{"reason":"x"}`},
		{post, ev + "/copy", `{}`},
		{get, ev + "/organizers", ""},
		{put, ev + "/organizers", `{}`},
		{get, ev + "/certificate-rule", ""},
		{put, ev + "/certificate-rule", `{}`},
		{post, ev + "/images", `["` + id + `"]`},
		{post, "/v1/event-days", `{"eventId":"` + e.eventID + `","name":"x","startDate":"` + start + `","endDate":"` + start + `"}`},
		{post, ev + "/applications/users/" + id, ""},
		{get, ev + "/assignable-users", ""},
		{get, ev + "/tickets", ""},
		{get, ev + "/door-attendees?q=ada", ""},
		{get, ev + "/door-staff", ""},
		{get, ev + "/door-staff/stats", ""},
		{get, ev + "/entries", ""},
		{get, ev + "/entries/summary", ""},
		{post, ev + "/entries/resolve", `{"code":"x"}`},
		{get, ev + "/certificates", ""},
		{get, ev + "/certificates/attendance", ""},
		{get, ev + "/certificate-batches", ""},
		{post, ev + "/certificates/issue", `{}`},
		{post, ev + "/certificates/finalize", `{}`},
		{get, ev + "/competitors", ""},
		{post, "/v1/competitors", `{"eventId":"` + e.eventID + `","userId":"` + id + `","points":1}`},
		{get, tk, ""},
		{post, tk + "/cancel", `{"reason":"x"}`},
		{get, ev + "/competitions", ""},
		{post, ev + "/competitions", `{"name":"x"}`},
		{get, "/v1/competitions/" + other, ""},
		{patch, "/v1/competitions/" + other, `{"name":"x"}`},
		{get, "/v1/competitions/" + other + "/entrant-candidates", ""},
		{put, e.one + "/series", `{"seriesId":null}`},
		{post, e.one + "/archive", ""},
		{post, "/v1/series", `{"ownerTeam":"WEBLAB","name":"x"}`},
	}
	answers := func() []int {
		t.Helper()
		out := make([]int, len(routes))
		for i, r := range routes {
			resp := e.call(t, e.memberToken, r.method, r.target, r.body)
			resp.Body.Close()
			out[i] = resp.StatusCode
		}
		return out
	}
	before := answers()
	competitionsSampleStatus(t, post, "/competitions/{id}/staff",
		e.call(t, e.leaderToken, post, e.one+"/staff", `{"userId":"`+e.member.String()+`"}`), fiber.StatusCreated)
	competitionsSampleStatus(t, get, "/competitions/{id}/entrant-candidates",
		e.call(t, e.memberToken, get, e.one+"/entrant-candidates", ""), fiber.StatusOK)
	for i, got := range answers() {
		if r := routes[i]; got != before[i] || got < fiber.StatusBadRequest || got >= fiber.StatusInternalServerError {
			t.Errorf("%s %s: %d before, %d as staff", r.method, r.target, before[i], got)
		}
	}
}
