package httpx_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
)

// The sample answers of api-belge 10 C: the short links (/v1/urls, /v1/go)
// and the routes another service calls with an application permission
// (tracking and recipients resolve, a News audience, a person's Teams, the
// club membership question), each checked against the document
// (documentedResponse).

// linksSampleCall sends one request (consentsSampleCall) and checks the
// answer against the document's operation method path and its status.
func linksSampleCall(t *testing.T, app *fiber.App, method, target, path, token, body string, want int, headers ...string) string {
	t.Helper()
	contentType := ""
	if body != "" {
		contentType = fiber.MIMEApplicationJSON
	}
	return consentsSampleStatus(t, method, path, consentsSampleCall(t, app, method, target, token, contentType, body, headers...), want)
}

// linksSampleServiceToken is a client-credentials token of client holding
// core's roles.
func linksSampleServiceToken(t *testing.T, keys *testauth.Bundle, client string, roles ...string) string {
	t.Helper()
	return keys.Token(t, jwt.MapClaims{
		"sub": uuid.NewString(), "azp": client, "client_id": client,
		"resource_access": map[string]any{"core": map[string]any{"roles": roles}},
	})
}

// A YK member's personal link from creation to restore, its hop, QR and
// statistics, and a form's link as Forms' service account (url:forms) keeps
// it.
func TestOpenAPISampleLinksShortLinks(t *testing.T) {
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	yk := groupToken(t, keys, uuid.NewString(), "/UYELER/YK")
	member := groupToken(t, keys, uuid.NewString(), "/UYELER/ARGE/WEBLAB")

	created := linksSampleCall(t, app, fiber.MethodPost, "/v1/urls", "/urls", yk, `{"url":"example.com/etkinlik","alias":"gecekodu"}`, fiber.StatusCreated)
	var link struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(created), &link); err != nil || link.ID == "" {
		t.Fatalf("created %s: %v", created, err)
	}
	linksSampleCall(t, app, fiber.MethodPost, "/v1/urls", "/urls", yk, `{"url":"https://example.com","alias":"gecekodu"}`, fiber.StatusConflict)
	linksSampleCall(t, app, fiber.MethodPost, "/v1/urls", "/urls", yk, `{"url":"https://example.com","alias":"go"}`, fiber.StatusBadRequest)
	linksSampleCall(t, app, fiber.MethodPost, "/v1/urls", "/urls", "", `{"url":"https://example.com"}`, fiber.StatusUnauthorized)
	linksSampleCall(t, app, fiber.MethodGet, "/v1/urls", "/urls", yk, "", fiber.StatusOK)
	linksSampleCall(t, app, fiber.MethodGet, "/v1/urls?lifecycle=archived", "/urls", yk, "", fiber.StatusBadRequest)
	linksSampleCall(t, app, fiber.MethodGet, "/v1/urls/all?lifecycle=all&source=personal", "/urls/all", yk, "", fiber.StatusOK)
	linksSampleCall(t, app, fiber.MethodGet, "/v1/urls/all", "/urls/all", member, "", fiber.StatusForbidden)
	linksSampleCall(t, app, fiber.MethodGet, "/v1/urls/availability?alias=gecekodu", "/urls/availability", yk, "", fiber.StatusOK)

	// The hop: anonymous, with a channel suffix, a person's token, a bad
	// token, an unknown alias; the QR; the alias-less root.
	linksSampleCall(t, app, fiber.MethodGet, "/v1/go/gecekodu?utm_source=qr", "/go/{alias}", "", "", fiber.StatusMovedPermanently)
	linksSampleCall(t, app, fiber.MethodGet, "/v1/go/gecekodu/ig", "/go/{alias}/{channel}", member, "", fiber.StatusMovedPermanently)
	linksSampleCall(t, app, fiber.MethodGet, "/v1/go/gecekodu", "/go/{alias}", "not-a-jwt", "", fiber.StatusUnauthorized)
	linksSampleCall(t, app, fiber.MethodGet, "/v1/go/yok", "/go/{alias}", "", "", fiber.StatusNotFound)
	linksSampleCall(t, app, fiber.MethodGet, "/v1/go/yok/wa", "/go/{alias}/{channel}", "", "", fiber.StatusNotFound)
	linksSampleCall(t, app, fiber.MethodGet, "/v1/go/gecekodu/qr?size=128&utm_source=instagram", "/go/{alias}/qr", "", "", fiber.StatusOK)
	linksSampleCall(t, app, fiber.MethodGet, "/v1/go/gecekodu/qr?format=svg&logo=1", "/go/{alias}/qr", "", "", fiber.StatusOK)
	linksSampleCall(t, app, fiber.MethodGet, "/v1/go/yok/qr", "/go/{alias}/qr", "", "", fiber.StatusNotFound)
	linksSampleCall(t, app, fiber.MethodGet, "/v1/go", "/go", "", "", fiber.StatusFound)

	hits := linksSampleCall(t, app, fiber.MethodGet, "/v1/urls/"+link.ID+"/hits", "/urls/{id}/hits", yk, "", fiber.StatusOK)
	if !strings.Contains(hits, `"source":"qr"`) {
		t.Fatalf("hits %s", hits)
	}
	linksSampleCall(t, app, fiber.MethodGet, "/v1/urls/"+uuid.NewString()+"/hits", "/urls/{id}/hits", yk, "", fiber.StatusNotFound)
	linksSampleCall(t, app, fiber.MethodGet, "/v1/urls/"+link.ID+"/stats?days=7", "/urls/{id}/stats", yk, "", fiber.StatusOK)
	linksSampleCall(t, app, fiber.MethodGet, "/v1/urls/"+link.ID+"/stats?days=0", "/urls/{id}/stats", yk, "", fiber.StatusBadRequest)
	linksSampleCall(t, app, fiber.MethodPatch, "/v1/urls/"+link.ID, "/urls/{id}", yk, `{"alias":"gecekodu-2026"}`, fiber.StatusOK)
	linksSampleCall(t, app, fiber.MethodPatch, "/v1/urls/nope", "/urls/{id}", yk, `{"alias":"x"}`, fiber.StatusBadRequest)
	linksSampleCall(t, app, fiber.MethodDelete, "/v1/urls/"+link.ID, "/urls/{id}", yk, "", fiber.StatusNoContent)
	// A disabled link: a problem to a program, the 410 page to a browser.
	linksSampleCall(t, app, fiber.MethodGet, "/v1/go/gecekodu-2026", "/go/{alias}", "", "", fiber.StatusNotFound)
	page := linksSampleCall(t, app, fiber.MethodGet, "/v1/go/gecekodu-2026", "/go/{alias}", "", "", fiber.StatusGone,
		fiber.HeaderAccept, "text/html,application/xhtml+xml")
	if !strings.Contains(page, "<!doctype html>") {
		t.Fatalf("410 page %q", page)
	}
	linksSampleCall(t, app, fiber.MethodPost, "/v1/urls/"+link.ID+"/restore", "/urls/{id}/restore", yk, "", fiber.StatusOK)
	linksSampleCall(t, app, fiber.MethodPost, "/v1/urls/"+uuid.NewString()+"/restore", "/urls/{id}/restore", yk, "", fiber.StatusNotFound)

	// A form's link, as Forms' service account keeps it.
	forms := linksSampleServiceToken(t, keys, "forms", "url:forms")
	formID := uuid.NewString()
	formURL := "https://forms.example.com/f/" + formID
	linksSampleCall(t, app, fiber.MethodPut, "/v1/urls/forms/"+formID, "/urls/forms/{formId}", forms,
		fmt.Sprintf(`{"url":%q,"label":"Gecekodu başvurusu","alias":"gecekodu-basvuru"}`, formURL), fiber.StatusOK)
	linksSampleCall(t, app, fiber.MethodPut, "/v1/urls/forms/"+uuid.NewString(), "/urls/forms/{formId}", forms,
		fmt.Sprintf(`{"url":%q}`, formURL), fiber.StatusBadRequest)
	linksSampleCall(t, app, fiber.MethodGet, "/v1/urls/forms/"+formID, "/urls/forms/{formId}", forms, "", fiber.StatusOK)
	linksSampleCall(t, app, fiber.MethodGet, "/v1/urls/forms/"+uuid.NewString(), "/urls/forms/{formId}", forms, "", fiber.StatusNotFound)
	linksSampleCall(t, app, fiber.MethodPatch, "/v1/urls/forms/"+formID, "/urls/forms/{formId}", forms, `{"alias":"basvuru-2026"}`, fiber.StatusOK)
	linksSampleCall(t, app, fiber.MethodPatch, "/v1/urls/forms/"+formID, "/urls/forms/{formId}", forms, `{"alias":"gecekodu"}`, fiber.StatusConflict)
	linksSampleCall(t, app, fiber.MethodGet, "/v1/urls/forms/"+formID+"/stats", "/urls/forms/{formId}/stats", forms, "", fiber.StatusOK)
	linksSampleCall(t, app, fiber.MethodGet, "/v1/urls/forms/"+formID+"/stats", "/urls/forms/{formId}/stats", member, "", fiber.StatusForbidden)
	linksSampleCall(t, app, fiber.MethodGet, "/v1/urls/availability?alias=v1", "/urls/availability", forms, "", fiber.StatusOK)
	// The form's link is Forms' to change, not the generic routes'.
	var formLink struct {
		ID string `json:"id"`
	}
	got := linksSampleCall(t, app, fiber.MethodGet, "/v1/urls/forms/"+formID, "/urls/forms/{formId}", forms, "", fiber.StatusOK)
	if err := json.Unmarshal([]byte(got), &formLink); err != nil {
		t.Fatal(err)
	}
	linksSampleCall(t, app, fiber.MethodPatch, "/v1/urls/"+formLink.ID, "/urls/{id}", yk, `{"alias":"baska"}`, fiber.StatusConflict)
}

// SkyNotify's questions: whom a send may track, who a News send goes to and
// which chosen recipients are a person; a person's token is refused.
func TestOpenAPISampleLinksAudience(t *testing.T) {
	env := newAudienceEnv(t, true)
	tracking := env.service(t, commpref.TrackingResolveRole)
	audience := env.service(t, commpref.AudienceRole)
	person := groupToken(t, env.keys, env.person.String(), "/UYELER/ARGE/WEBLAB")

	linksSampleCall(t, env.app, fiber.MethodPost, trackingResolvePath, "/communication-preferences/tracking/resolve", tracking,
		fmt.Sprintf(`{"subs":[%q,%q]}`, env.person, uuid.New()), fiber.StatusOK)
	linksSampleCall(t, env.app, fiber.MethodPost, trackingResolvePath, "/communication-preferences/tracking/resolve", tracking,
		`{"subs":["NOT-A-UUID"]}`, fiber.StatusBadRequest)
	linksSampleCall(t, env.app, fiber.MethodPost, trackingResolvePath, "/communication-preferences/tracking/resolve", person,
		`{"subs":[]}`, fiber.StatusForbidden)

	linksSampleCall(t, env.app, fiber.MethodPost, "/v1/audiences/resolve", "/audiences/resolve", audience, weblabDuyuru, fiber.StatusOK)
	linksSampleCall(t, env.app, fiber.MethodPost, "/v1/audiences/resolve?countOnly=true", "/audiences/resolve", audience, weblabDuyuru, fiber.StatusOK)
	linksSampleCall(t, env.app, fiber.MethodPost, "/v1/audiences/resolve?limit=1", "/audiences/resolve", audience,
		`{"type":"members","newsKind":"haber"}`, fiber.StatusOK)
	linksSampleCall(t, env.app, fiber.MethodPost, "/v1/audiences/resolve", "/audiences/resolve", audience,
		`{"type":"teams","teams":["/UYELER/YOK"],"newsKind":"duyuru"}`, fiber.StatusBadRequest)
	linksSampleCall(t, env.app, fiber.MethodPost, "/v1/audiences/resolve", "/audiences/resolve", "", weblabDuyuru, fiber.StatusUnauthorized)

	off := newAudienceEnv(t, false)
	linksSampleCall(t, off.app, fiber.MethodPost, "/v1/audiences/resolve", "/audiences/resolve", off.service(t, commpref.AudienceRole),
		weblabDuyuru, fiber.StatusServiceUnavailable)

	recipients := newRecipientsEnv(t, true, false)
	skynotify := recipients.service(t, commpref.AudienceRole)
	linksSampleCall(t, recipients.app, fiber.MethodPost, recipientsResolvePath, "/audiences/recipients/resolve", skynotify,
		fmt.Sprintf(`{"channel":"email","category":"team:g-weblab:duyuru","recipients":[{"email":"dis@example.com"},{"email":"uye@example.test"},{"sub":%q}]}`, recipients.person),
		fiber.StatusOK)
	linksSampleCall(t, recipients.app, fiber.MethodPost, recipientsResolvePath, "/audiences/recipients/resolve", skynotify,
		`{"channel":"sms","category":"club:duyuru","recipients":[{"email":"uye@example.test"}]}`, fiber.StatusBadRequest)
	linksSampleCall(t, recipients.app, fiber.MethodPost, recipientsResolvePath, "/audiences/recipients/resolve",
		recipients.service(t, commpref.TrackingResolveRole), `{"channel":"email","category":"club:duyuru","recipients":[{"email":"uye@example.test"}]}`,
		fiber.StatusForbidden)
}

// A person's Teams, as SkyNotify (audience:read) and Forms (users:read) ask.
func TestOpenAPISampleLinksPersonTeams(t *testing.T) {
	env := newDelegationEnv(t, delegationSetup{})
	path := "/users/{sub}/teams"
	for _, token := range []string{env.serviceToken(t, "skynotify", commpref.AudienceRole), env.serviceToken(t, "forms", "users:read")} {
		got := linksSampleCall(t, env.app, fiber.MethodGet, personTeamsPath(env.people["frontLeader"].String()), path, token, "", fiber.StatusOK)
		if !strings.Contains(got, `"role":"leader"`) {
			t.Fatalf("teams %s", got)
		}
	}
	skynotify := env.serviceToken(t, "skynotify", commpref.AudienceRole)
	linksSampleCall(t, env.app, fiber.MethodGet, personTeamsPath("nope"), path, skynotify, "", fiber.StatusBadRequest)
	linksSampleCall(t, env.app, fiber.MethodGet, personTeamsPath(uuid.NewString()), path, env.serviceToken(t, "place", "users:read"), "", fiber.StatusForbidden)
	linksSampleCall(t, env.app, fiber.MethodGet, personTeamsPath(uuid.NewString()), path, "", "", fiber.StatusUnauthorized)
}

// SkyMail's club membership questions, and the budget the three routes
// share.
func TestOpenAPISampleLinksMembers(t *testing.T) {
	env := newClubMembersEnv(t, false, false)
	skymail := env.skymailToken(t, identity.ClubMembersRole)
	order := []string{env.people["yk"].String(), uuid.NewString(), env.people["member"].String(), env.people["outsider"].String(), env.people["erasing"].String()}

	linksSampleCall(t, env.app, fiber.MethodPost, membersResolvePath, "/members/resolve", skymail, resolveBody(order...), fiber.StatusOK)
	linksSampleCall(t, env.app, fiber.MethodPost, membersResolvePath, "/members/resolve", skymail, resolveBody("NOT-A-UUID"), fiber.StatusBadRequest)
	linksSampleCall(t, env.app, fiber.MethodPost, membersResolvePath, "/members/resolve", groupToken(t, env.keys, uuid.NewString(), "/YK"),
		resolveBody(order[0]), fiber.StatusForbidden)
	linksSampleCall(t, env.app, fiber.MethodGet, membersYKPath+"?limit=1", "/members/yk", skymail, "", fiber.StatusOK)
	linksSampleCall(t, env.app, fiber.MethodGet, membersYKPath+"?limit=0", "/members/yk", skymail, "", fiber.StatusBadRequest)

	off := newClubMembersEnv(t, false, true)
	linksSampleCall(t, off.app, fiber.MethodGet, membersYKPath, "/members/yk", off.skymailToken(t, identity.ClubMembersRole), "", fiber.StatusServiceUnavailable)

	// The budget is the client's (azp), whichever token it sends.
	limited := env.skymailToken(t, identity.ClubMembersRole)
	for i := 0; i < 60; i++ {
		resp := consentsSampleCall(t, env.app, fiber.MethodGet, membersYKPath, limited, "", "")
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests {
			break
		}
	}
	linksSampleCall(t, env.app, fiber.MethodGet, membersYKPath, "/members/yk", limited, "", fiber.StatusTooManyRequests)
}
