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
