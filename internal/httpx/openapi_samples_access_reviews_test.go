package httpx_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/accessreview"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// A manual review by the routes, from its start to its close, each answer
// as the document has it; off, there are no routes.
func TestOpenAPISampleAccessReviews(t *testing.T) {
	pool := testpostgres.Start(t)
	if err := migrate.Apply(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	keys := testauth.New(t)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	dir := identity.NewMemory()
	member, team := uuid.New(), uuid.New()
	users := user.NewPostgresStore(pool)
	for _, id := range []uuid.UUID{uuid.MustParse(ykSub), member} {
		if _, _, err := users.Upsert(t.Context(), user.User{ID: id, Email: id.String() + "@example.test", FirstName: "Ayşe", LastName: "Yılmaz"}); err != nil {
			t.Fatal(err)
		}
		dir.PutUser(identity.Person{ID: id, Username: id.String(), Email: id.String() + "@example.test"})
	}
	dir.PutGroup(identity.Group{ID: team.String(), Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB"})
	for _, id := range []uuid.UUID{uuid.MustParse(ykSub), member} {
		if err := dir.AddMember(t.Context(), team.String(), id); err != nil {
			t.Fatal(err)
		}
	}
	policy := authz.DefaultPolicy()
	delegation := identity.NewTeamDelegation(policy, dir, dir, identity.TeamDelegationOptions{})
	config := accessreview.Config{
		Mode: accessreview.ModeDryRun, Rules: accessreview.Rules{PrivilegedRoots: policy.PrivilegedRoots, LeaderSubgroups: policy.LeaderSubgroups},
		Store: accessreview.NewPostgresStore(pool), Directory: dir, Seasons: season.NewMemoryStore(), Accounts: users,
		Teams: delegation, Rosters: teammail.DirectoryRosters{Directory: dir}, Authz: deps.Authz, Logf: t.Logf,
	}
	reviews, err := accessreview.NewService(config)
	if err != nil {
		t.Fatal(err)
	}
	members := identity.NewServiceWithOptions(dir, users, deps.Authz, identity.Options{Delegation: delegation})
	reviews.UseMemberships(members)
	deps.AccessReviews = reviews
	app := httpx.New(deps)
	yk, other := groupToken(t, keys, ykSub, "/UYELER/YK"), groupToken(t, keys, member.String(), "/UYELER/ARGE/WEBLAB")

	const list, items, decisions, closing, applying = "/access-reviews", "/access-reviews/{reviewId}/items", "/access-reviews/{reviewId}/decisions", "/access-reviews/{reviewId}/close", "/access-reviews/{reviewId}/apply"
	call := func(token, method, path, documented, body string, want int) []byte {
		t.Helper()
		return sessionsSampleStatus(t, method, documented, sessionsSampleCall(t, app, token, method, "/v1"+path, body), want)
	}
	code := func(body []byte, want string) {
		t.Helper()
		if !strings.Contains(string(body), `"code":"`+want+`"`) {
			t.Fatalf("no %s in %s", want, body)
		}
	}
	day := func(offset int) string {
		return time.Now().Add(time.Duration(offset) * 24 * time.Hour).In(time.FixedZone("TRT", 3*3600)).Format(time.DateOnly)
	}
	start := func(first, last, scopes string) string {
		return `{"opensAt":"` + first + `","closesAt":"` + last + `","scopes":[` + scopes + `]}`
	}

	call("", fiber.MethodGet, list, list, "", fiber.StatusUnauthorized)
	call(other, fiber.MethodGet, list, list, "", fiber.StatusForbidden)
	call(yk, fiber.MethodGet, list, list, "", fiber.StatusOK)
	call(other, fiber.MethodPost, list, list, start(day(0), day(3), `"team_member"`), fiber.StatusForbidden)
	code(call(yk, fiber.MethodPost, list, list, start(day(0), day(1), `"team_member"`), fiber.StatusBadRequest), "review_period")
	code(call(yk, fiber.MethodPost, list, list, start("today", day(1), `"team_member"`), fiber.StatusBadRequest), "invalid_body")
	code(call(yk, fiber.MethodPost, list, list, start(day(0), day(3), `"board"`), fiber.StatusBadRequest), "invalid_body")
	var review struct{ ID uuid.UUID }
	created := call(yk, fiber.MethodPost, list, list, start(day(0), day(3), `"team_member"`), fiber.StatusCreated)
	if err := json.Unmarshal(created, &review); err != nil {
		t.Fatal(err)
	}
	code(call(yk, fiber.MethodPost, list, list, start(day(0), day(3), `"admin"`), fiber.StatusConflict), "review_running")
	id := list + "/" + review.ID.String()
	answer := func(item uuid.UUID, decision string) string {
		return `{"decisions":[{"itemId":"` + item.String() + `","decision":"` + decision + `"}]}`
	}
	code(call(yk, fiber.MethodPut, id+"/decisions", decisions, answer(uuid.New(), "keep"), fiber.StatusConflict), "review_not_open")
	code(call(yk, fiber.MethodPost, id+"/apply", applying, "", fiber.StatusConflict), "review_not_open")
	if err := reviews.Run(t.Context()); err != nil {
		t.Fatal(err)
	}

	var page struct {
		Items []struct {
			ID     uuid.UUID
			UserID uuid.UUID
			Self   bool
		}
	}
	if err := json.Unmarshal(call(yk, fiber.MethodGet, id+"/items?scope=team_member&state=undecided&limit=200", items, "", fiber.StatusOK), &page); err != nil || len(page.Items) != 2 {
		t.Fatalf("%+v %v", page, err)
	}
	own, theirs := page.Items[0], page.Items[1]
	if !own.Self {
		own, theirs = theirs, own
	}
	for _, query := range []string{"scope=board", "state=open", "groupId=weblab", "limit=201", "cursor=x"} {
		code(call(yk, fiber.MethodGet, id+"/items?"+query, items, "", fiber.StatusBadRequest), "invalid_query")
	}
	code(call(yk, fiber.MethodGet, list+"/x/items", items, "", fiber.StatusBadRequest), "invalid_id")
	call(yk, fiber.MethodGet, list+"/"+uuid.NewString()+"/items", items, "", fiber.StatusNotFound)

	if body := string(call(yk, fiber.MethodGet, "/users/me/capabilities", "/users/me/capabilities", "", fiber.StatusOK)); !strings.Contains(body, `"accessReview":{"id":"`+review.ID.String()) ||
		!strings.Contains(body, `"pendingItems":1`) {
		t.Fatalf("capabilities %s", body)
	}
	if body := string(call(other, fiber.MethodGet, "/users/me/capabilities", "/users/me/capabilities", "", fiber.StatusOK)); !strings.Contains(body, `"accessReview":null`) ||
		!strings.Contains(body, `"accessReviews":true,"accessReviewsTrial":true`) {
		t.Fatalf("a member's capabilities %s", body)
	}

	refused := call(yk, fiber.MethodPut, id+"/decisions", decisions, answer(own.ID, "keep"), fiber.StatusForbidden)
	code(refused, "self_review")
	if !strings.Contains(string(refused), own.ID.String()) {
		t.Fatalf("the refusal does not name the item: %s", refused)
	}
	code(call(yk, fiber.MethodPut, id+"/decisions", decisions, answer(theirs.ID, "maybe"), fiber.StatusBadRequest), "invalid_body")
	many := make([]string, accessreview.MaxDecisions+1)
	for i := range many {
		many[i] = `{"itemId":"` + uuid.NewString() + `","decision":"remove"}`
	}
	batch := func(n int) string { return `{"decisions":[` + strings.Join(many[:n], ",") + `]}` }
	code(call(yk, fiber.MethodPut, id+"/decisions", decisions, batch(len(many)), fiber.StatusBadRequest), "invalid_body")
	// A full request fits the body limit.
	call(yk, fiber.MethodPut, id+"/decisions", decisions, batch(accessreview.MaxDecisions), fiber.StatusOK)
	call(yk, fiber.MethodPut, id+"/decisions", decisions, answer(theirs.ID, "remove"), fiber.StatusOK)
	call(yk, fiber.MethodGet, id+"/items", items, "", fiber.StatusOK)
	code(call(yk, fiber.MethodPost, id+"/apply", applying, "", fiber.StatusConflict), "review_trial")
	code(call(yk, fiber.MethodPost, list+"/x/apply", applying, "", fiber.StatusBadRequest), "invalid_id")

	call(yk, fiber.MethodPost, id+"/close", closing, "", fiber.StatusOK)
	code(call(yk, fiber.MethodPost, id+"/close", closing, "", fiber.StatusConflict), "review_closed")
	code(call(yk, fiber.MethodPut, id+"/decisions", decisions, answer(theirs.ID, "keep"), fiber.StatusConflict), "review_closed")
	if err := reviews.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if body := string(call(yk, fiber.MethodGet, list, list, "", fiber.StatusOK)); !strings.Contains(body, `"status":"closed"`) || !strings.Contains(body, `"remove":1`) {
		t.Fatalf("closed %s", body)
	}

	// In apply the caller's own answers are carried out on request.
	config.Mode = accessreview.ModeApply
	if reviews, err = accessreview.NewService(config); err != nil {
		t.Fatal(err)
	}
	reviews.UseMemberships(members)
	deps.AccessReviews = reviews
	app = httpx.New(deps)
	if err := json.Unmarshal(call(yk, fiber.MethodPost, list, list, start(day(0), day(3), `"team_member"`), fiber.StatusCreated), &review); err != nil {
		t.Fatal(err)
	}
	if err := reviews.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	id = list + "/" + review.ID.String()
	if err := json.Unmarshal(call(yk, fiber.MethodGet, id+"/items?limit=200", items, "", fiber.StatusOK), &page); err != nil {
		t.Fatal(err)
	}
	for _, item := range page.Items {
		if !item.Self {
			call(yk, fiber.MethodPut, id+"/decisions", decisions, answer(item.ID, "remove"), fiber.StatusOK)
		}
	}
	if body := string(call(yk, fiber.MethodGet, "/users/me/capabilities", "/users/me/capabilities", "", fiber.StatusOK)); !strings.Contains(body, `"trial":false}`) ||
		!strings.Contains(body, `"accessReviews":true,"accessReviewsTrial":false`) {
		t.Fatalf("no trial: %s", body)
	}
	call("", fiber.MethodPost, id+"/apply", applying, "", fiber.StatusUnauthorized)
	call(yk, fiber.MethodPost, list+"/"+uuid.NewString()+"/apply", applying, "", fiber.StatusNotFound)
	if body := string(call(yk, fiber.MethodPost, id+"/apply", applying, "", fiber.StatusOK)); !strings.Contains(body, `"removed":1`) || !strings.Contains(body, `"notApplied":[]`) {
		t.Fatalf("applied %s", body)
	}
	if body := string(call(yk, fiber.MethodGet, id+"/items?state=gone", items, "", fiber.StatusOK)); !strings.Contains(body, `"outcome":"removed"`) {
		t.Fatalf("after it %s", body)
	}

	config.Mode = accessreview.ModeOff
	if deps.AccessReviews, err = accessreview.NewService(config); err != nil {
		t.Fatal(err)
	}
	off := httpx.New(deps)
	if resp := sessionsSampleCall(t, off, yk, fiber.MethodGet, "/v1/access-reviews", ""); resp.StatusCode != fiber.StatusNotFound {
		t.Fatalf("off: %d", resp.StatusCode)
	}
	app = off
	if body := string(call(yk, fiber.MethodGet, "/users/me/capabilities", "/users/me/capabilities", "", fiber.StatusOK)); !strings.Contains(body, `"accessReview":null`) ||
		!strings.Contains(body, `"accessReviews":false,"accessReviewsTrial":false`) {
		t.Fatalf("off: %s", body)
	}
}
