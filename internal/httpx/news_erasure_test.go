package httpx_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// A News whose writer's account was erased while its draft was theirs: it is
// read and listed with what came back, an editor still open is refused, and the
// next draft takes a number no audit row names.
func TestNewsAfterItsWriterIsErased(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"members"}`)
	id, _ := e.mustCreate("member", newsAirlab, fullHaber)
	e.mustAction("member", id, "submit", "")
	e.mustAction("leader", id, "review/return", `{"versionId":"`+e.pending(id)+`","note":"görsel ekle"}`)
	open := e.send("leader", fiber.MethodGet, "/v1/news/"+id, "")

	ctx := context.Background()
	store := user.NewPostgresStore(e.pool)
	if _, err := store.RequestDeletion(ctx, e.people["member"], nil); err != nil {
		t.Fatal(err)
	}
	if err := store.AnonymizeAccount(ctx, e.people["member"], time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}

	d := e.doc(id)
	last, _ := d["lastDecided"].(map[string]any)
	if d["draft"] != nil || d["createdBy"] != nil || last["state"] != news.StateReturned || last["submittedBy"] != nil || last["title"] != "Yapay zekâ atölyesi" {
		t.Fatalf("read: draft %v, createdBy %v, last %v", d["draft"], d["createdBy"], last)
	}
	if list := newsDoc(t, e.send("leader", fiber.MethodGet, "/v1/news?view=team", ""))["items"].([]any); len(list) != 1 {
		t.Fatalf("listed %v", list)
	}
	wantStatus(t, "an editor open since before", e.patch("leader", id, open.etag, `{"title":"x"}`).rawResponse, 412, news.CodeVersionConflict)
	// The version that came back is still a draft's start.
	r := e.sendToken(e.token("leader"), fiber.MethodPost, "/v1/news/"+id+"/versions/1/restore", "",
		map[string]string{"If-Match": e.send("leader", fiber.MethodGet, "/v1/news/"+id, "").etag})
	if r.status != 200 || draftOf(t, r)["title"] != "Yapay zekâ atölyesi" {
		t.Fatalf("restore: %d %s", r.status, r.body)
	}
	// Once a sweep has deleted every version, the numbers go on from the
	// audit rows'.
	if _, err := e.pool.Exec(ctx, `DELETE FROM news_versions WHERE news_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	var named int
	if err := e.pool.QueryRow(ctx, `SELECT max(version_number) FROM news_events WHERE news_id = $1`, id).Scan(&named); err != nil {
		t.Fatal(err)
	}
	r = e.patch("leader", id, e.send("leader", fiber.MethodGet, "/v1/news/"+id, "").etag, `{"title":"Yeniden"}`)
	if d := draftOf(t, r); fmt.Sprint(d["number"]) != fmt.Sprint(named+1) {
		t.Fatalf("the draft after version %d: %v", named, d["number"])
	}
}

// Every way a draft is made or written says whether anybody but its maker
// wrote any of it, whoever saved it last; the erasure of its maker leaves such
// a draft, with what the other wrote.
func TestNewsDraftKeepsWhatOthersWrote(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"members"}`)
	ctx := context.Background()
	says := func(what, id, want string) {
		t.Helper()
		var got string
		if err := e.pool.QueryRow(ctx, `SELECT COALESCE(v.others_wrote::text, 'null') FROM news n JOIN news_versions v ON v.id = n.draft_version_id
			WHERE n.id = $1`, id).Scan(&got); err != nil || got != want {
			t.Errorf("%s: %q (%v), want %s", what, got, err, want)
		}
	}
	save := func(as, id, patch string) {
		t.Helper()
		etag := e.send(as, fiber.MethodGet, "/v1/news/"+id, "").etag
		wantStatus(t, as+" saves", e.patch(as, id, etag, patch).rawResponse, 200, "")
	}
	// written is a News the member wrote, sent by who.
	written := func(who string) string {
		t.Helper()
		id, _ := e.mustCreate("member", newsAirlab, fullHaber)
		e.mustAction(who, id, "submit", "")
		return id
	}
	back := func(as, id, action string) {
		t.Helper()
		e.mustAction(as, id, action, `{"versionId":"`+e.pending(id)+`","note":"kısalt"}`)
	}

	// The Leader rewrites the member's draft, the member changes one letter.
	edited, _ := e.mustCreate("member", newsAirlab, fullHaber)
	says("a new draft", edited, "false")
	save("member", edited, `{"title":"Atölye"}`)
	says("its maker saves", edited, "false")
	save("leader", edited, `{"body":"<p>Liderin metni</p>"}`)
	says("another saves", edited, "true")
	save("member", edited, `{"title":"Atölyeler"}`)
	says("its maker saves last", edited, "true")
	e.mustAction("member", edited, "submit", "")
	back("leader", edited, "review/return")
	says("the copy of what two wrote", edited, "true")

	// What the member wrote comes back in the Leader's name.
	sent := written("leader")
	back("yk", sent, "return")
	says("returned to the Leader who sent it", sent, "true")
	withdrawn := written("member")
	e.mustAction("leader", withdrawn, "withdraw", "")
	says("withdrawn by the Leader", withdrawn, "true")
	archived := written("leader")
	e.mustAction("yk", archived, "archive", "")
	says("archived while it waited", archived, "true")

	own := written("member")
	back("leader", own, "review/return")
	says("returned to who wrote it", own, "false")
	r := e.sendToken(e.token("leader"), fiber.MethodPost, "/v1/news/"+own+"/versions/1/restore", "",
		map[string]string{"If-Match": e.send("leader", fiber.MethodGet, "/v1/news/"+own, "").etag})
	wantStatus(t, "restores over it", r.rawResponse, 200, "")
	says("a version restored over it by another", own, "true")

	// A draft over the live version starts from its text.
	live := e.livePublished(newsAirlab, fullHaber)
	save("leader", live, `{"title":"Yine"}`)
	says("over one's own version", live, "false")
	theirs := written("leader")
	wantStatus(t, "approves the member's text", e.approve("yk", theirs, "").rawResponse, 200, "")
	save("leader", theirs, `{"title":"Yine"}`)
	says("over another's version", theirs, "true")

	// Not known stays not known.
	unknown, _ := e.mustCreate("member", newsAirlab, fullHaber)
	if _, err := e.pool.Exec(ctx, `UPDATE news_versions SET others_wrote = NULL WHERE news_id = $1`, unknown); err != nil {
		t.Fatal(err)
	}
	save("member", unknown, `{"title":"Atölye"}`)
	says("one from before", unknown, "null")
	e.mustAction("member", unknown, "submit", "")
	back("leader", unknown, "review/return")
	says("the copy of one from before", unknown, "null")

	dropped := written("leader")
	e.pass(8 * 24 * time.Hour)
	says("dropped after a week", dropped, "true")
	e.pass(0)

	// The versions that came back are gone, as the sweep does in a year: the
	// drafts alone hold the text.
	if _, err := e.pool.Exec(ctx, `DELETE FROM news_versions WHERE state IN ('returned', 'withdrawn', 'dropped')`); err != nil {
		t.Fatal(err)
	}
	store := user.NewPostgresStore(e.pool)
	for _, who := range []string{"member", "leader"} {
		if _, err := store.RequestDeletion(ctx, e.people[who], nil); err != nil {
			t.Fatal(err)
		}
		if err := store.AnonymizeAccount(ctx, e.people[who], time.Now().UTC(), nil); err != nil {
			t.Fatal(err)
		}
	}
	for name, id := range map[string]string{"edited": edited, "sent": sent, "withdrawn": withdrawn, "archived": archived, "own": own,
		"theirs": theirs, "unknown": unknown, "dropped": dropped} {
		d, _ := e.doc(id)["draft"].(map[string]any)
		want := "<p>Gövde metni</p>"
		if name == "edited" {
			want = "<p>Liderin metni</p>"
		}
		if d == nil || d["body"] != want || d["createdBy"] != nil {
			t.Errorf("%s: the draft left is %v", name, d)
		}
	}
	if d := e.doc(live)["draft"]; d != nil {
		t.Errorf("the Leader's own draft is left: %v", d)
	}
}
