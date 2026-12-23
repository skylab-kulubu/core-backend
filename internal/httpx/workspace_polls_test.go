package httpx_test

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

type pollOptionJSON struct {
	ID         string     `json:"id"`
	Title      string     `json:"title"`
	ProposedBy personJSON `json:"proposedBy"`
	Mine       *int       `json:"mine"`
	Result     *struct {
		Support, Neutral, Against, Score int
	} `json:"result"`
	TaskID *string `json:"taskId"`
}

type pollAnswer struct {
	ID             string             `json:"id"`
	Title          string             `json:"title"`
	Status         string             `json:"status"`
	Weights        *workspace.Weights `json:"weights"`
	MembersMayAdd  bool               `json:"membersMayAdd"`
	ClosedAt       *time.Time         `json:"closedAt"`
	Outcome        string             `json:"outcome"`
	Voters         int                `json:"voters"`
	ResultsVisible bool               `json:"resultsVisible"`
	Options        []pollOptionJSON   `json:"options"`
	Can            map[string]bool    `json:"can"`
}

func (p pollAnswer) option(t *testing.T, title string) pollOptionJSON {
	t.Helper()
	for _, o := range p.Options {
		if o.Title == title {
			return o
		}
	}
	t.Fatalf("no option %s in %+v", title, p.Options)
	return pollOptionJSON{}
}

func (p pollAnswer) order() string {
	var titles []string
	for _, o := range p.Options {
		titles = append(titles, o.Title)
	}
	return strings.Join(titles, ",")
}

// pollOf opens a poll as as and answers its route; it closes on 2026-12-08.
func (e *workspaceEnv) pollOf(as string, fields map[string]any) string {
	e.t.Helper()
	body := map[string]any{"title": "Sıradaki proje", "kind": "ideas", "closesAt": "2026-12-08T18:00:00Z"}
	for k, v := range fields {
		body[k] = v
	}
	raw, err := json.Marshal(body)
	if err != nil {
		e.t.Fatal(err)
	}
	got := e.send(as, fiber.MethodPost, e.ws(airlab)+"/polls", string(raw))
	wantStatus(e.t, as+" opens a poll", got, fiber.StatusCreated, "")
	return e.ws(airlab) + "/polls/" + decode[pollAnswer](e.t, got).ID
}

func pollOptions(titles ...string) []map[string]string {
	out := []map[string]string{}
	for _, title := range titles {
		out = append(out, map[string]string{"title": title})
	}
	return out
}

func (e *workspaceEnv) poll(as, route string) pollAnswer {
	e.t.Helper()
	got := e.send(as, fiber.MethodGet, route, "")
	wantStatus(e.t, as+" reads the poll", got, fiber.StatusOK, "")
	return decode[pollAnswer](e.t, got)
}

// ballot is a vote's body: value nil takes it back.
func ballot(option string, value *int) string {
	raw, _ := json.Marshal(map[string]any{"optionId": option, "value": value})
	return string(raw)
}

func (e *workspaceEnv) vote(as, route, option string, value int) {
	e.t.Helper()
	wantStatus(e.t, as+" votes", e.send(as, fiber.MethodPut, route+"/vote", ballot(option, &value)), fiber.StatusOK, "")
}

// Who opens, reads, votes in and closes a poll: a Sub-team's poll is its
// Leader's and the Team's to manage, its people's to vote in, and nobody
// else's to see.
func TestWorkspacePollAccess(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	cv := e.ids[airlab+"/CV"]
	open := `{"title":"x","kind":"ideas","closesAt":"2026-12-08T18:00:00Z","scope":["` + cv + `"]}`
	for as, status := range map[string]int{"cvMember": 403, "dk": 403, "nlpMember": 403, "webLeader": 403, "outsider": 403, "service": 403, "cvLeader": 201, "yk": 201} {
		wantStatus(t, as+" opens", e.send(as, fiber.MethodPost, e.ws(airlab)+"/polls", open), status, "")
	}
	wantStatus(t, "cvLeader opens the whole Team's", e.send("cvLeader", fiber.MethodPost, e.ws(airlab)+"/polls",
		`{"title":"x","kind":"ideas","closesAt":"2026-12-08T18:00:00Z"}`), fiber.StatusForbidden, "")
	route := e.pollOf("cvLeader", map[string]any{"title": "CV projesi", "scope": []string{cv}, "options": pollOptions("Drone", "Kol")})
	drone := e.poll("cvLeader", route).option(t, "Drone").ID
	one := ballot(drone, new(int))
	for _, c := range []struct {
		as                       string
		read, vote, add, manages int
		voteCode                 string
	}{
		{"cvLeader", 200, 200, 201, 200, ""}, {"cvMember", 200, 200, 201, 403, ""},
		{"leader", 200, 403, 201, 200, workspace.CodeNotInScope}, {"yk", 200, 403, 201, 200, workspace.CodeNotInScope},
		{"dk", 200, 403, 403, 403, workspace.CodeNotInScope},
		{"nlpMember", 404, 404, 404, 404, ""}, {"member", 404, 404, 404, 404, ""},
		{"webLeader", 403, 403, 403, 403, ""}, {"outsider", 403, 403, 403, 403, ""}, {"service", 403, 403, 403, 403, ""},
	} {
		wantStatus(t, c.as+" reads", e.send(c.as, fiber.MethodGet, route, ""), c.read, "")
		wantStatus(t, c.as+" votes", e.send(c.as, fiber.MethodPut, route+"/vote", one), c.vote, c.voteCode)
		wantStatus(t, c.as+" adds an idea", e.send(c.as, fiber.MethodPost, route+"/options", `{"title":"Fikir"}`), c.add, "")
		wantStatus(t, c.as+" changes it", e.send(c.as, fiber.MethodPatch, route, `{"description":"y"}`), c.manages, "")
		if c.manages != 200 {
			wantStatus(t, c.as+" closes it", e.send(c.as, fiber.MethodPost, route+"/close", `{}`), c.manages, "")
			wantStatus(t, c.as+" archives it", e.send(c.as, fiber.MethodPost, route+"/archive", ""), c.manages, "")
			wantStatus(t, c.as+" removes an option", e.send(c.as, fiber.MethodDelete, route+"/options/"+drone, ""), c.manages, "")
			wantStatus(t, c.as+" makes a task", e.send(c.as, fiber.MethodPost, route+"/options/"+drone+"/to-task", `{}`), c.manages, "")
		}
	}
	list := func(as, query string) int {
		t.Helper()
		got := e.send(as, fiber.MethodGet, e.ws(airlab)+"/polls"+query, "")
		wantStatus(t, as+" lists", got, fiber.StatusOK, "")
		return len(decode[[]pollAnswer](t, got))
	}
	for as, n := range map[string]int{"cvMember": 3, "leader": 3, "dk": 3, "nlpMember": 0, "member": 0} {
		if got := list(as, ""); got != n {
			t.Errorf("%s lists %d polls, want %d", as, got, n)
		}
	}
	if a, b, c := list("cvMember", "?status=closed"), list("cvMember", "?scope="+cv), list("cvMember", "?scope="+e.ids[airlab]); a != 0 || b != 3 || c != 0 {
		t.Errorf("closed %d, CV %d, whole Team %d", a, b, c)
	}
	for _, param := range []string{"status", "season", "scope"} {
		wantStatus(t, "a bad "+param, e.send("member", fiber.MethodGet, e.ws(airlab)+"/polls?"+param+"=x", ""), fiber.StatusBadRequest, "invalid_query")
	}

	// Members add none once the poll says so.
	wantStatus(t, "no more ideas", e.send("cvLeader", fiber.MethodPatch, route, `{"membersMayAdd":false}`), fiber.StatusOK, "")
	wantStatus(t, "cvMember adds", e.send("cvMember", fiber.MethodPost, route+"/options", `{"title":"Fikir"}`), fiber.StatusForbidden, workspace.CodeOptionsClosed)
	if e.poll("cvMember", route).Can["addOption"] || !e.poll("cvLeader", route).Can["addOption"] {
		t.Error("can.addOption")
	}

	// Who leaves the scope neither reads nor votes; the vote they gave counts.
	before := e.poll("cvLeader", route).Voters
	if err := e.dir.RemoveMember(context.Background(), cv, e.people["cvMember"]); err != nil {
		t.Fatal(err)
	}
	if err := e.dir.AddMember(context.Background(), e.ids[airlab+"/NLP"], e.people["cvMember"]); err != nil {
		t.Fatal(err)
	}
	e.delegation.ForgetAll()
	wantStatus(t, "who left reads", e.send("cvMember", fiber.MethodGet, route, ""), fiber.StatusNotFound, "")
	wantStatus(t, "who left votes", e.send("cvMember", fiber.MethodPut, route+"/vote", one), fiber.StatusNotFound, "")
	if after := e.poll("cvLeader", route).Voters; after != before || before != 2 {
		t.Errorf("%d voters, %d after one left", before, after)
	}

	off := newWorkspaceEnv(t, "off")
	wantStatus(t, "off", off.send("leader", fiber.MethodGet, off.ws(airlab)+"/polls", ""), fiber.StatusNotFound, "")
}

// The ideas are ordered by their weighted score, then by support; the
// counts are always beside it, and new weights order them again.
func TestWorkspacePollOrder(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	route := e.pollOf("leader", map[string]any{"options": pollOptions("A", "B", "C", "D")})
	p := e.poll("leader", route)
	if *p.Weights != workspace.DefaultWeights || p.order() != "A,B,C,D" {
		t.Fatalf("new poll %+v", p)
	}
	for who, votes := range map[string]map[string]int{
		// B: 2 support, 1 against = 15. C: 1 support, 2 neutral = 14.
		// D: 1 support, 1 against = 5. A: none.
		"member": {"B": 1, "C": 1, "D": 1}, "cvMember": {"B": 1, "C": 0, "D": -1}, "nlpMember": {"B": -1, "C": 0},
	} {
		for title, value := range votes {
			e.vote(who, route, p.option(t, title).ID, value)
		}
	}
	p = e.poll("member", route)
	b, c := p.option(t, "B").Result, p.option(t, "C").Result
	if p.order() != "B,C,D,A" || b.Support != 2 || b.Against != 1 || b.Score != 15 || c.Neutral != 2 || c.Score != 14 || p.Voters != 3 {
		t.Fatalf("order %s, B %+v, C %+v, %d voters", p.order(), b, c, p.Voters)
	}
	// New weights: C 3, B 1, and D and A both 0, where D has the support.
	wantStatus(t, "weights", e.send("leader", fiber.MethodPatch, route, `{"weights":{"support":1,"neutral":1,"against":-1}}`), fiber.StatusOK, "")
	if p = e.poll("member", route); p.order() != "C,B,D,A" || p.option(t, "C").Result.Score != 3 || p.option(t, "D").Result.Score != 0 {
		t.Fatalf("new weights: %s", p.order())
	}

	// A weight left out stays as it was; a new poll's is the default.
	wantStatus(t, "one weight", e.send("leader", fiber.MethodPatch, route, `{"weights":{"neutral":0}}`), fiber.StatusOK, "")
	if p = e.poll("member", route); *p.Weights != (workspace.Weights{Support: 1, Neutral: 0, Against: -1}) {
		t.Fatalf("one weight changed: %+v", *p.Weights)
	}
	wantStatus(t, "back", e.send("leader", fiber.MethodPatch, route, `{"weights":{"neutral":1}}`), fiber.StatusOK, "")
	if other := e.poll("leader", e.pollOf("leader", map[string]any{"weights": map[string]int{"support": 20}})); *other.Weights != (workspace.Weights{Support: 20, Neutral: 2, Against: -5}) {
		t.Fatalf("a new poll with one weight: %+v", *other.Weights)
	}

	// A vote changes while the poll is open, and is taken back.
	bID := p.option(t, "B").ID
	e.vote("nlpMember", route, bID, 1)
	if p = e.poll("nlpMember", route); p.option(t, "B").Result.Support != 3 || p.option(t, "B").Result.Against != 0 || *p.option(t, "B").Mine != 1 || p.Voters != 3 {
		t.Fatalf("changed %+v", p.option(t, "B"))
	}
	wantStatus(t, "take back", e.send("nlpMember", fiber.MethodPut, route+"/vote", ballot(bID, nil)), fiber.StatusOK, "")
	if p = e.poll("nlpMember", route); p.option(t, "B").Result.Support != 2 || p.option(t, "B").Mine != nil {
		t.Fatalf("taken back %+v", p.option(t, "B"))
	}
	// An option removed takes its votes with it.
	wantStatus(t, "remove C", e.send("leader", fiber.MethodDelete, route+"/options/"+p.option(t, "C").ID, ""), fiber.StatusNoContent, "")
	if p = e.poll("leader", route); p.order() != "B,D,A" || p.Voters != 2 {
		t.Fatalf("without C: %s, %d voters", p.order(), p.Voters)
	}
}

// A person has one single choice whatever they send at once, and many
// people voting at once are all counted.
func TestWorkspacePollConcurrentVotes(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	single := e.pollOf("leader", map[string]any{"kind": "single", "options": pollOptions("Salı", "Çarşamba", "Perşembe")})
	multi := e.pollOf("leader", map[string]any{"kind": "multi", "options": pollOptions("Salı", "Çarşamba")})
	voters := []string{"leader", "member", "cvLeader", "cvMember", "nlpMember", "dk"}
	choices, days := e.poll("leader", single).Options, e.poll("leader", multi).Options
	yes := workspace.VoteSupport
	var wg sync.WaitGroup
	for _, who := range voters {
		token := e.token(who)
		send := func(route, option string) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				d := &delegationEnv{t: t, app: e.app}
				if got := d.send(token, fiber.MethodPut, route+"/vote", ballot(option, &yes)); got.status != fiber.StatusOK {
					t.Errorf("a vote: %d %s", got.status, got.body)
				}
			}()
		}
		for range 2 {
			for _, o := range choices {
				send(single, o.ID)
			}
			for _, o := range days {
				send(multi, o.ID)
			}
		}
	}
	wg.Wait()
	sum := func(p pollAnswer) (n int) {
		for _, o := range p.Options {
			n += o.Result.Support
			if o.Result.Score != o.Result.Support {
				t.Errorf("a choice's score %+v", o.Result)
			}
		}
		return n
	}
	if p := e.poll("member", single); sum(p) != len(voters) || p.Voters != len(voters) || p.Weights != nil {
		t.Errorf("single: %d votes of %d people (%d voters)", sum(p), len(voters), p.Voters)
	}
	if p := e.poll("member", multi); sum(p) != 2*len(voters) || p.Voters != len(voters) {
		t.Errorf("multi: %d votes of %d voters", sum(p), p.Voters)
	}
	for _, value := range []int{0, -1, 2} {
		wantStatus(t, "a choice of another value", e.send("member", fiber.MethodPut, single+"/vote", ballot(choices[0].ID, &value)),
			fiber.StatusBadRequest, workspace.CodeFieldInvalid)
	}
	wantStatus(t, "another poll's option", e.send("member", fiber.MethodPut, single+"/vote", ballot(days[0].ID, &yes)), fiber.StatusNotFound, workspace.CodeOptionUnknown)
}

// Who gave which vote is in no answer, whoever asks: with a person's vote
// changed for another's, everyone else reads the same bytes; and no id of a
// voter who wrote nothing else is anywhere.
func TestWorkspacePollVotesAreSecret(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	route := e.pollOf("leader", map[string]any{"options": pollOptions("A", "B")})
	a := e.poll("leader", route).option(t, "A").ID
	e.vote("member", route, a, 1)
	e.vote("cvMember", route, a, -1)
	readers := []string{"leader", "yk", "admin", "dk", "cvLeader", "nlpMember"}
	routes := []string{route, e.ws(airlab) + "/polls", e.ws(airlab) + "/polls?status=closed", e.ws(airlab), "/v1/users/me/work", "/v1/users/me/capabilities"}
	read := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		for _, as := range readers {
			for _, r := range routes {
				got := e.send(as, fiber.MethodGet, r, "")
				wantStatus(t, as+" reads "+r, got, fiber.StatusOK, "")
				out[as+" "+r] = string(got.body)
				for _, voter := range []string{"member", "cvMember"} {
					if strings.Contains(string(got.body), e.people[voter].String()) {
						t.Errorf("%s reads voter %s in %s: %s", as, voter, r, got.body)
					}
				}
			}
		}
		return out
	}
	same := func(step string, before, after map[string]string) {
		t.Helper()
		for key, body := range before {
			if after[key] != body {
				t.Errorf("%s: %s tells: %s, before %s", step, key, after[key], body)
			}
		}
	}
	before := read()
	// The two swap their votes: the counts stay, so nothing may change.
	swap := func(memberVote, cvVote int) {
		t.Helper()
		e.now = e.now.Add(time.Minute)
		e.vote("member", route, a, memberVote)
		e.vote("cvMember", route, a, cvVote)
	}
	swap(-1, 1)
	same("open", before, read())
	if got := e.poll("member", route).option(t, "A").Mine; got == nil || *got != -1 {
		t.Errorf("their own vote %v", got)
	}
	if got := e.poll("leader", route).option(t, "A").Mine; got != nil {
		t.Errorf("leader reads a vote as theirs: %v", *got)
	}
	wantStatus(t, "close", e.send("leader", fiber.MethodPost, route+"/close", `{"outcome":"A"}`), fiber.StatusOK, "")
	read()

	// Nothing but the votes' own table names a voter.
	ctx := context.Background()
	rows, err := e.pool.Query(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema = 'public' AND table_type = 'BASE TABLE'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		if table == "team_poll_votes" || table == "users" || !regexp.MustCompile(`^[a-z0-9_]+$`).MatchString(table) {
			continue
		}
		var n int
		if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM `+table+` x WHERE to_jsonb(x)::text LIKE '%' || $1 || '%'`, e.people["member"].String()).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			t.Errorf("%d rows of %s name a voter", n, table)
		}
	}
}

// With after_close only how many people voted is shown until the close, to
// its managers too; the visibility stays once somebody voted.
func TestWorkspacePollResultsAfterClose(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	route := e.pollOf("leader", map[string]any{"resultVisibility": "after_close", "options": pollOptions("A", "B")})
	wantStatus(t, "live before a vote", e.send("leader", fiber.MethodPatch, route, `{"resultVisibility":"live"}`), fiber.StatusOK, "")
	wantStatus(t, "back", e.send("leader", fiber.MethodPatch, route, `{"resultVisibility":"after_close"}`), fiber.StatusOK, "")
	e.vote("member", route, e.poll("member", route).option(t, "B").ID, 1)
	for _, as := range []string{"leader", "yk", "dk", "member"} {
		p := e.poll(as, route)
		if p.ResultsVisible || p.Voters != 1 || p.order() != "A,B" || p.Options[0].Result != nil || p.Options[1].Result != nil {
			t.Errorf("%s reads results early: %+v", as, p)
		}
	}
	if p := e.poll("member", route); p.option(t, "B").Mine == nil {
		t.Error("a person does not read their own vote")
	}
	wantStatus(t, "live after a vote", e.send("leader", fiber.MethodPatch, route, `{"resultVisibility":"live"}`), fiber.StatusConflict, workspace.CodePollHasVotes)
	wantStatus(t, "an outcome while open", e.send("leader", fiber.MethodPatch, route, `{"outcome":"B"}`), fiber.StatusConflict, workspace.CodePollNotClosed)
	wantStatus(t, "close", e.send("leader", fiber.MethodPost, route+"/close", `{}`), fiber.StatusOK, "")
	if p := e.poll("member", route); !p.ResultsVisible || p.order() != "B,A" || p.Status != "closed" || p.option(t, "B").Result.Score != 10 {
		t.Errorf("closed: %+v", p)
	}
}

// A poll closes by hand or at its date: no vote, option or setting after it;
// the counts are written, the outcome can still be, and an option becomes a
// task once.
func TestWorkspacePollClose(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	route := e.pollOf("leader", map[string]any{"options": pollOptions("A", "B")})
	b := e.poll("leader", route).option(t, "B").ID
	yes := workspace.VoteSupport
	e.vote("member", route, b, 1)
	e.vote("cvMember", route, b, 1)
	wantStatus(t, "a task while open", e.send("leader", fiber.MethodPost, route+"/options/"+b+"/to-task", `{"dueAt":"2026-12-20T18:00:00Z"}`),
		fiber.StatusConflict, workspace.CodePollNotClosed)

	// Past its date, before the job: closed all the same.
	e.now = time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)
	stored := func() (closed *time.Time, totals int) {
		t.Helper()
		if err := e.pool.QueryRow(context.Background(), `SELECT (SELECT closed_at FROM team_polls), (SELECT count(*) FROM team_poll_option_totals)`).Scan(&closed, &totals); err != nil {
			t.Fatal(err)
		}
		return closed, totals
	}
	refused := func(step string) {
		t.Helper()
		for name, c := range map[string][3]string{
			"vote": {fiber.MethodPut, "/vote", ballot(b, &yes)}, "take back": {fiber.MethodPut, "/vote", ballot(b, nil)},
			"option": {fiber.MethodPost, "/options", `{"title":"C"}`}, "remove": {fiber.MethodDelete, "/options/" + b, ""},
			"settings": {fiber.MethodPatch, "", `{"closesAt":"2026-12-10T18:00:00Z"}`}, "close": {fiber.MethodPost, "/close", `{}`},
		} {
			wantStatus(t, step+": "+name, e.send("leader", c[0], route+c[1], c[2]), fiber.StatusConflict, workspace.CodePollClosed)
		}
		p := e.poll("cvMember", route)
		if p.Status != "closed" || p.ClosedAt == nil || !p.ClosedAt.Equal(e.now) || p.Voters != 2 || p.option(t, "B").Result.Support != 2 || p.Can["vote"] {
			t.Fatalf("%s: %+v", step, p)
		}
	}
	refused("at its date")
	if closed, totals := stored(); closed != nil || totals != 0 {
		t.Fatalf("closed %v with %d totals before the job", closed, totals)
	}
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() { defer wg.Done(); e.svc.RunOnce(context.Background()) }()
	}
	wg.Wait()
	if closed, totals := stored(); closed == nil || !closed.Equal(e.now) || totals != 2 {
		t.Fatalf("the job: closed %v, %d totals", closed, totals)
	}
	refused("after the job")

	// The votes go; the counts and the number of voters stay.
	if _, err := e.pool.Exec(context.Background(), `DELETE FROM team_poll_votes`); err != nil {
		t.Fatal(err)
	}
	if p := e.poll("member", route); p.Voters != 2 || p.option(t, "B").Result.Support != 2 || p.option(t, "B").Result.Score != 20 || p.option(t, "B").Mine != nil {
		t.Fatalf("without the votes: %+v", p)
	}
	wantStatus(t, "the outcome", e.send("leader", fiber.MethodPatch, route, `{"outcome":"**B** yapılacak"}`), fiber.StatusOK, "")
	if p := e.poll("member", route); p.Outcome != "**B** yapılacak" {
		t.Fatalf("outcome %q", p.Outcome)
	}

	task := route + "/options/" + b + "/to-task"
	wantStatus(t, "no due", e.send("leader", fiber.MethodPost, task, `{}`), fiber.StatusBadRequest, workspace.CodeFieldRequired)
	wantStatus(t, "a due past", e.send("leader", fiber.MethodPost, task, `{"dueAt":"2026-12-08T17:00:00Z"}`), fiber.StatusConflict, workspace.CodeTaskDuePassed)
	created := e.send("leader", fiber.MethodPost, task, `{"dueAt":"2026-12-20T18:00:00Z"}`)
	wantStatus(t, "a task", created, fiber.StatusCreated, "")
	draft := decode[taskAnswer](t, created)
	if draft.Title != "B" || draft.Status != "draft" || draft.SubmissionType != "none" {
		t.Fatalf("task %s", created.body)
	}
	wantStatus(t, "a second one", e.send("leader", fiber.MethodPost, task, `{"dueAt":"2026-12-20T18:00:00Z"}`), fiber.StatusConflict, workspace.CodeOptionHasTask)
	if got := e.poll("leader", route).option(t, "B").TaskID; got == nil || *got != draft.ID {
		t.Errorf("leader reads task %v", got)
	}
	if got := e.poll("member", route).option(t, "B").TaskID; got != nil {
		t.Errorf("a member reads of a draft task: %v", *got)
	}
	wantStatus(t, "archive the task", e.send("leader", fiber.MethodPost, e.ws(airlab)+"/tasks/"+draft.ID+"/archive", ""), fiber.StatusOK, "")
	if got := e.poll("leader", route).option(t, "B").TaskID; got != nil {
		t.Errorf("leader reads the archived task %v", *got)
	}
	again := e.send("leader", fiber.MethodPost, task, `{"dueAt":"2026-12-20T18:00:00Z"}`)
	wantStatus(t, "another after it", again, fiber.StatusCreated, "")
	if got, want := e.poll("leader", route).option(t, "B").TaskID, decode[taskAnswer](t, again).ID; got == nil || *got != want {
		t.Errorf("leader reads task %v, want the new one %s", got, want)
	}
}

// With the switch off the job still closes a poll at its date, with its
// counts: the votes' deletion counts from the close.
func TestWorkspacePollClosesWithTheSwitchOff(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	route := e.pollOf("leader", map[string]any{"options": pollOptions("A")})
	open := e.pollOf("leader", map[string]any{"title": "Sonraki", "closesAt": "2026-12-20T18:00:00Z"})
	e.vote("member", route, e.poll("leader", route).option(t, "A").ID, 1)
	off := e.service("off", "")
	closedAt := func(route string) (at *time.Time, support int) {
		t.Helper()
		if err := e.pool.QueryRow(context.Background(), `SELECT p.closed_at, (SELECT COALESCE(sum(t.support), 0) FROM team_poll_option_totals t
			JOIN team_poll_options o ON o.id = t.option_id WHERE o.poll_id = p.id) FROM team_polls p WHERE p.id = $1`, route[strings.LastIndex(route, "/")+1:]).
			Scan(&at, &support); err != nil {
			t.Fatal(err)
		}
		return at, support
	}
	off.RunOnce(context.Background())
	if at, _ := closedAt(route); at != nil {
		t.Fatalf("closed at %v before its date", at)
	}
	due := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)
	e.now = due.Add(72 * time.Hour)
	off.RunOnce(context.Background())
	if at, support := closedAt(route); at == nil || !at.Equal(due) || support != 1 {
		t.Fatalf("closed at %v with %d support, want %v with 1", at, support, due)
	}
	if at, _ := closedAt(open); at != nil {
		t.Fatalf("a poll still to come closed at %v", at)
	}
}

// A member adds ten options at most, so nobody fills the poll alone; one
// taken out makes room, and the managers and the other members are not bound
// by it.
func TestWorkspacePollMembersOptions(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	route := e.pollOf("leader", nil)
	add := func(as string, i int) rawResponse {
		return e.send(as, fiber.MethodPost, route+"/options", fmt.Sprintf(`{"title":"%s %d"}`, as, i))
	}
	for i := range workspace.MaxOwnOptions {
		wantStatus(t, "member adds", add("member", i), fiber.StatusCreated, "")
		wantStatus(t, "leader adds", add("leader", i), fiber.StatusCreated, "")
	}
	wantStatus(t, "an eleventh", add("member", 10), fiber.StatusConflict, workspace.CodeTooManyOwnOptions)
	wantStatus(t, "another member's", add("cvMember", 0), fiber.StatusCreated, "")
	wantStatus(t, "the leader's eleventh", add("leader", 10), fiber.StatusCreated, "")
	wantStatus(t, "take one out", e.send("leader", fiber.MethodDelete, route+"/options/"+e.poll("leader", route).option(t, "member 0").ID, ""), fiber.StatusNoContent, "")
	wantStatus(t, "member adds again", add("member", 11), fiber.StatusCreated, "")
}

// A close and votes at once: a vote either counts in the totals or was
// refused, never lost.
func TestWorkspacePollCloseCountsEveryVote(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	route := e.pollOf("leader", map[string]any{"options": pollOptions("A")})
	a := e.poll("leader", route).option(t, "A").ID
	voters := []string{"leader", "member", "cvLeader", "cvMember", "nlpMember", "dk"}
	yes := workspace.VoteSupport
	closer := e.token("yk")
	statuses := make([]int, len(voters))
	var wg sync.WaitGroup
	for i, who := range voters {
		token := e.token(who)
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := &delegationEnv{t: t, app: e.app}
			statuses[i] = d.send(token, fiber.MethodPut, route+"/vote", ballot(a, &yes)).status
			if i == 2 {
				d.send(closer, fiber.MethodPost, route+"/close", `{}`)
			}
		}()
	}
	wg.Wait()
	counted := 0
	for _, status := range statuses {
		if status == fiber.StatusOK {
			counted++
		} else if status != fiber.StatusConflict {
			t.Errorf("a vote: %d", status)
		}
	}
	if p := e.poll("member", route); p.Status != "closed" || p.Voters != counted || p.option(t, "A").Result.Support != counted {
		t.Errorf("%d votes taken, %d voters, %+v", counted, p.Voters, p.option(t, "A").Result)
	}
}

// Every rule a body breaks is a code that names the field.
func TestWorkspacePollRules(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	const base = `"title":"x","kind":"ideas","closesAt":"2026-12-08T18:00:00Z"`
	for name, c := range map[string][3]string{
		"no JSON":            {`[`, "invalid_body", ""},
		"an unknown field":   {`{` + base + `,"anonymous":false}`, "invalid_body", ""},
		"no title":           {`{"kind":"ideas","closesAt":"2026-12-08T18:00:00Z"}`, "field_required", "title"},
		"no kind":            {`{"title":"x","closesAt":"2026-12-08T18:00:00Z"}`, "field_required", "kind"},
		"no date":            {`{"title":"x","kind":"ideas"}`, "field_required", "closesAt"},
		"a kind unknown":     {`{"title":"x","kind":"ranked","closesAt":"2026-12-08T18:00:00Z"}`, "field_invalid", "kind"},
		"a date past":        {`{"title":"x","kind":"ideas","closesAt":"2026-12-01T08:00:00Z"}`, "field_invalid", "closesAt"},
		"a date far":         {`{"title":"x","kind":"ideas","closesAt":"2028-12-08T18:00:00Z"}`, "field_invalid", "closesAt"},
		"a long title":       {`{"title":"` + strings.Repeat("ş", 121) + `","kind":"ideas","closesAt":"2026-12-08T18:00:00Z"}`, "field_too_long", "title"},
		"weights too big":    {`{` + base + `,"weights":{"support":101}}`, "field_invalid", "weights"},
		"a visibility":       {`{` + base + `,"resultVisibility":"never"}`, "field_invalid", "resultVisibility"},
		"an outcome":         {`{` + base + `,"outcome":"x"}`, "field_invalid", "outcome"},
		"an option untitled": {`{` + base + `,"options":[{"title":" "}]}`, "field_required", "options.title"},
		"an option's link":   {`{` + base + `,"options":[{"title":"a","link":"javascript:x"}]}`, "field_invalid", "options.link"},
		"one choice":         {`{"title":"x","kind":"single","closesAt":"2026-12-08T18:00:00Z","options":[{"title":"a"}]}`, "too_few_options", "options"},
		"a choice weighted":  {`{"title":"x","kind":"multi","closesAt":"2026-12-08T18:00:00Z","options":[{"title":"a"},{"title":"b"}],"weights":{"support":1}}`, "field_invalid", "weights"},
		"another Team":       {`{` + base + `,"scope":["` + e.ids["/UYELER/ARGE/WEBLAB"] + `"]}`, "scope_invalid", ""},
	} {
		got := e.send("leader", fiber.MethodPost, e.ws(airlab)+"/polls", c[0])
		wantStatus(t, name, got, fiber.StatusBadRequest, c[1])
		if f := decode[problemFields](t, got); f.Field != c[2] {
			t.Errorf("%s names %q, want %q", name, f.Field, c[2])
		}
	}
	route := e.pollOf("leader", map[string]any{"options": pollOptions("A")})
	for name, c := range map[string][2]string{
		"kind": {`{"kind":"single"}`, "field_invalid"}, "scope": {`{"scope":[]}`, "field_invalid"}, "options": {`{"options":[]}`, "field_invalid"},
		"an empty title": {`{"title":""}`, "field_required"}, "both": {`{"title":"x","outcome":"y"}`, "field_invalid"},
	} {
		wantStatus(t, "change "+name, e.send("leader", fiber.MethodPatch, route, c[0]), fiber.StatusBadRequest, c[1])
	}
	for name, c := range map[string][2]string{
		"no option": {`{"value":1}`, "field_required"}, "no value": {`{"optionId":"` + uuid.NewString() + `"}`, "field_required"},
		"a value unknown": {`{"optionId":"` + uuid.NewString() + `","value":2}`, "field_invalid"}, "a name": {`{"optionId":"x","value":1}`, "invalid_body"},
		"for another": {`{"optionId":"` + uuid.NewString() + `","value":1,"userId":"` + e.people["cvMember"].String() + `"}`, "invalid_body"},
	} {
		wantStatus(t, "vote: "+name, e.send("member", fiber.MethodPut, route+"/vote", c[0]), fiber.StatusBadRequest, c[1])
	}
	// Archived, it takes nothing and leaves the list and "İşlerim".
	wantStatus(t, "archive", e.send("leader", fiber.MethodPost, route+"/archive", ""), fiber.StatusOK, "")
	wantStatus(t, "archive again", e.send("leader", fiber.MethodPost, route+"/archive", ""), fiber.StatusConflict, workspace.CodePollArchived)
	yes := workspace.VoteSupport
	wantStatus(t, "vote in it", e.send("member", fiber.MethodPut, route+"/vote", ballot(e.poll("member", route).Options[0].ID, &yes)), fiber.StatusConflict, workspace.CodePollArchived)
	wantStatus(t, "restore", e.send("leader", fiber.MethodPost, route+"/restore", ""), fiber.StatusOK, "")
	wantStatus(t, "restore again", e.send("leader", fiber.MethodPost, route+"/restore", ""), fiber.StatusConflict, workspace.CodePollNotArchived)
}

// "İşlerim" lists the open polls the person may vote in, and whether they
// did; an account being erased votes no more, and its votes go.
func TestWorkspacePollWorkAndErasure(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	route := e.pollOf("leader", map[string]any{"options": pollOptions("A")})
	closed := e.pollOf("leader", map[string]any{"title": "Biten", "options": pollOptions("A")})
	cv := e.pollOf("cvLeader", map[string]any{"title": "CV", "scope": []string{e.ids[airlab+"/CV"]}, "closesAt": "2026-12-05T18:00:00Z"})
	a, old := e.poll("member", route).Options[0].ID, e.poll("member", closed).Options[0].ID
	for _, who := range []string{"member", "cvMember"} {
		e.vote(who, route, a, 1)
		e.vote(who, closed, old, 1)
	}
	wantStatus(t, "close", e.send("leader", fiber.MethodPost, closed+"/close", `{}`), fiber.StatusOK, "")
	type work struct {
		Polls []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
			Voted bool   `json:"voted"`
		} `json:"polls"`
	}
	mine := func(as string) work {
		t.Helper()
		got := e.send(as, fiber.MethodGet, "/v1/users/me/work", "")
		wantStatus(t, as+"'s work", got, fiber.StatusOK, "")
		return decode[work](t, got)
	}
	if got := mine("cvMember").Polls; len(got) != 2 || !strings.HasSuffix(cv, got[0].ID) || got[0].Voted || got[1].Title != "Sıradaki proje" || !got[1].Voted {
		t.Errorf("cvMember's polls %+v", got)
	}
	if got := mine("nlpMember").Polls; len(got) != 1 || got[0].Voted {
		t.Errorf("nlpMember's polls %+v", got)
	}
	if got := mine("yk").Polls; got == nil || len(got) != 0 {
		t.Errorf("yk's polls %+v", got)
	}

	ctx := context.Background()
	users := user.NewPostgresStore(e.pool)
	if _, err := users.RequestDeletion(ctx, e.people["cvMember"], nil); err != nil {
		t.Fatal(err)
	}
	no := workspace.VoteAgainst
	wantStatus(t, "an account being erased votes", e.send("cvMember", fiber.MethodPut, route+"/vote", ballot(a, &no)), fiber.StatusNotFound, "")
	if err := users.AnonymizeAccount(ctx, e.people["cvMember"], time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}
	if p := e.poll("member", route); p.Voters != 1 || p.Options[0].Result.Support != 1 {
		t.Errorf("the open poll still counts the erased account: %+v", p)
	}
	if p := e.poll("member", closed); p.Voters != 2 || p.Options[0].Result.Support != 2 {
		t.Errorf("the closed poll lost a count: %+v", p)
	}
	var left int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM team_poll_votes WHERE user_id = $1`, e.people["cvMember"]).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d votes left: %v", left, err)
	}
}

// A poll is reached only through its own Team, and a Team outside the pilot
// has none.
func TestWorkspacePollOfAnotherTeam(t *testing.T) {
	t.Parallel()
	const web = "/UYELER/ARGE/WEBLAB"
	on := newWorkspaceEnv(t, "on")
	route := on.pollOf("leader", map[string]any{"options": pollOptions("A")})
	option := on.poll("leader", route).Options[0].ID
	try := func(e *workspaceEnv, poll string) {
		t.Helper()
		yes := workspace.VoteSupport
		for _, as := range []string{"webLeader", "yk"} {
			for _, c := range [][3]string{
				{fiber.MethodGet, "", ""}, {fiber.MethodPatch, "", `{"title":"x"}`}, {fiber.MethodPut, "/vote", ballot(option, &yes)},
				{fiber.MethodPost, "/options", `{"title":"x"}`}, {fiber.MethodDelete, "/options/" + option, ""}, {fiber.MethodPost, "/close", `{}`},
				{fiber.MethodPost, "/archive", ""}, {fiber.MethodPost, "/options/" + option + "/to-task", `{"dueAt":"2026-12-20T18:00:00Z"}`},
			} {
				wantStatus(t, as+" "+c[0]+c[1], e.send(as, c[0], poll+c[1], c[2]), fiber.StatusNotFound, "")
			}
		}
	}
	try(on, on.ws(web)+route[strings.Index(route, "/polls/"):])
	if p := on.poll("leader", route); p.Status != "open" || p.Voters != 0 || len(p.Options) != 1 {
		t.Fatalf("another Team changed it: %+v", p)
	}
	pilot := newWorkspaceEnv(t, "pilot")
	try(pilot, pilot.ws(web)+"/polls/"+uuid.NewString())
	wantStatus(t, "outside the pilot", pilot.send("webLeader", fiber.MethodGet, pilot.ws(web)+"/polls", ""), fiber.StatusNotFound, "")
}
