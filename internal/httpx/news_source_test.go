package httpx_test

import (
	"context"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// tokenVia is name's token issued to client (its azp).
func (e *newsEnv) tokenVia(name, client string) string {
	e.t.Helper()
	mine, err := e.dir.GroupsForUser(context.Background(), e.people[name])
	if err != nil {
		e.t.Fatal(err)
	}
	return e.keys.Token(e.t, jwt.MapClaims{
		"sub": e.people[name].String(), "email": name + "@example.test", "given_name": name, "family_name": "K",
		"groups": identity.GroupPaths(mine), "azp": client,
	})
}

// newsSources is the News's source and its audit rows' kinds and sources.
func newsSources(t *testing.T, e *newsEnv, id string) (string, map[string]string) {
	t.Helper()
	ctx := context.Background()
	var source string
	if err := e.pool.QueryRow(ctx, `SELECT source FROM news WHERE id = $1`, id).Scan(&source); err != nil {
		t.Fatal(err)
	}
	rows, err := e.pool.Query(ctx, `SELECT kind, source FROM news_events WHERE news_id = $1`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	events := map[string]string{}
	for rows.Next() {
		var kind, src string
		if err := rows.Scan(&kind, &src); err != nil {
			t.Fatal(err)
		}
		events[kind] = src
	}
	return source, events
}

// A write names its source by the token's client (azp): sky-app's
// (skyapp) skyapp, the panel's (core-frontend) and any other client
// panel. Only the record reads it: the rights are the same.
func TestNewsSourceByClient(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	r := e.sendToken(e.tokenVia("leader", "skyapp"), fiber.MethodPost, "/v1/news",
		`{"ownerTeamId":"`+e.ids[newsAirlab]+`",`+fullHaber[1:], nil)
	if r.status != 201 {
		t.Fatalf("create via skyapp: %d %s", r.status, r.body)
	}
	id := newsDoc(t, r)["id"].(string)
	etag := e.send("leader", fiber.MethodGet, "/v1/news/"+id, "").etag
	if r := e.sendToken(e.tokenVia("leader", "skyapp"), fiber.MethodPost, "/v1/news/"+id+"/submit", "",
		map[string]string{"If-Match": etag}); r.status != 200 {
		t.Fatalf("submit via skyapp: %d %s", r.status, r.body)
	}
	if r := e.sendToken(e.tokenVia("yk", "core-frontend"), fiber.MethodPost, "/v1/news/"+id+"/approve",
		`{"versionId":"`+e.pending(id)+`"}`, nil); r.status != 200 {
		t.Fatalf("approve via core-frontend: %d %s", r.status, r.body)
	}
	source, events := newsSources(t, e, id)
	if source != news.SourceSkyApp {
		t.Errorf("news.source %q, want skyapp", source)
	}
	for kind, want := range map[string]string{news.EventCreated: news.SourceSkyApp, news.EventSubmitted: news.SourceSkyApp, news.EventApproved: news.SourcePanel} {
		if events[kind] != want {
			t.Errorf("%s row source %q, want %q (%v)", kind, events[kind], want, events)
		}
	}

	r = e.sendToken(e.tokenVia("leader", "some-other-client"), fiber.MethodPost, "/v1/news",
		`{"ownerTeamId":"`+e.ids[newsAirlab]+`",`+fullHaber[1:], nil)
	if r.status != 201 {
		t.Fatalf("create via another client: %d %s", r.status, r.body)
	}
	other := newsDoc(t, r)["id"].(string)
	if source, events := newsSources(t, e, other); source != news.SourcePanel || events[news.EventCreated] != news.SourcePanel {
		t.Errorf("another client: news.source %q, rows %v, want panel", source, events)
	}
}
