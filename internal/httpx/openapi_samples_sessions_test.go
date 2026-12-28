package httpx_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/feedback"
	"github.com/skylab-kulubu/core-backend/internal/githubactivity"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/membershipterm"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
)

// The sample tests of api-belge 07 C: the Session, door, SkyPass,
// management membership and dashboard routes answer as the document says.

// sessionsSampleCall sends method path with token (none when empty) and a JSON body
// (none when empty) and returns the response unread.
func sessionsSampleCall(t *testing.T, app *fiber.App, token, method, path, body string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// sessionsSampleStatus checks resp against the document's operation and that it
// answered want.
func sessionsSampleStatus(t *testing.T, method, path string, resp *http.Response, want int) []byte {
	t.Helper()
	body := documentedResponse(t, method, path, resp)
	if resp.StatusCode != want {
		t.Fatalf("%s %s: %d, want %d: %s", method, path, resp.StatusCode, want, body)
	}
	return body
}

func TestOpenAPISampleSessions(t *testing.T) {
	e := newDoorQREnv(t, nil)
	app, yk, sessionID := e.app, e.yk, e.sessionID
	sessions := "/v1/sessions/" + sessionID

	created := sessionsSampleCall(t, app, yk, fiber.MethodPost, "/v1/sessions",
		`{"eventDayId":"`+e.dayID+`","title":"Panel","speakerName":"Ayşe","sessionType":"PANEL","feedbackAutoSend":false}`)
	sessionsSampleStatus(t, fiber.MethodPost, "/sessions", created, fiber.StatusCreated)
	sessionsSampleStatus(t, fiber.MethodGet, "/sessions/{id}", sessionsSampleCall(t, app, "", fiber.MethodGet, sessions, ""), fiber.StatusOK)
	sessionsSampleStatus(t, fiber.MethodPut, "/sessions/{id}", sessionsSampleCall(t, app, yk, fiber.MethodPut, sessions,
		`{"title":"Opening","speakerName":"Ada","sessionType":"PRESENTATION","orderIndex":1}`), fiber.StatusOK)
	sessionsSampleStatus(t, fiber.MethodPut, "/sessions/{id}", sessionsSampleCall(t, app, yk, fiber.MethodPut, sessions, `{"title":""}`), fiber.StatusBadRequest)
	qr := sessionsSampleCall(t, app, "", fiber.MethodGet, sessions+"/qr?size=128&logo=1", "")
	if png := sessionsSampleStatus(t, fiber.MethodGet, "/sessions/{id}/qr", qr, fiber.StatusOK); !strings.HasPrefix(string(png), "\x89PNG") {
		t.Fatalf("qr is not a PNG")
	}
	sessionsSampleStatus(t, fiber.MethodGet, "/sessions/{id}", sessionsSampleCall(t, app, "", fiber.MethodGet, "/v1/sessions/"+uuid.NewString(), ""), fiber.StatusNotFound)

	// The door: a QR for the screen, a guest checking in with it, the desk
	// and the activity.
	sessionsSampleStatus(t, fiber.MethodPost, "/sessions/{sessionId}/door-qr",
		sessionsSampleCall(t, app, yk, fiber.MethodPost, sessions+"/door-qr?svg=1", ""), fiber.StatusCreated)
	minted := sendJSON(t, app, yk, fiber.MethodPost, sessions+"/door-qr", "")
	token, _ := minted.body["token"].(string)
	sessionsSampleStatus(t, fiber.MethodPost, "/sessions/{sessionId}/check-in/guest", sessionsSampleCall(t, app, "", fiber.MethodPost,
		sessions+"/check-in/guest", `{"email":"ada@example.com","doorToken":"`+token+`"}`), fiber.StatusCreated)
	sessionsSampleStatus(t, fiber.MethodPost, "/sessions/{sessionId}/check-in/guest", sessionsSampleCall(t, app, "", fiber.MethodPost,
		sessions+"/check-in/guest", `{"email":"nobody@example.com","doorToken":"`+token+`"}`), fiber.StatusNotFound)
	sessionsSampleStatus(t, fiber.MethodPost, "/sessions/{sessionId}/check-in/resolve", sessionsSampleCall(t, app, yk, fiber.MethodPost,
		sessions+"/check-in/resolve", `{"query":"ada@example.com"}`), fiber.StatusConflict)
	activity := sendJSON(t, app, yk, fiber.MethodGet, sessions+"/check-ins", "")
	sessionsSampleStatus(t, fiber.MethodGet, "/sessions/{sessionId}/check-ins", sessionsSampleCall(t, app, yk, fiber.MethodGet, sessions+"/check-ins?kind=check_in", ""), fiber.StatusOK)
	items, _ := activity.body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("activity %v", activity.body)
	}
	checkInID, _ := items[0].(map[string]any)["id"].(string)
	sessionsSampleStatus(t, fiber.MethodDelete, "/sessions/{sessionId}/check-ins/{checkInId}",
		sessionsSampleCall(t, app, yk, fiber.MethodDelete, sessions+"/check-ins/"+checkInID, ""), fiber.StatusNoContent)
	sessionsSampleStatus(t, fiber.MethodPost, "/sessions/{sessionId}/check-in/resolve", sessionsSampleCall(t, app, yk, fiber.MethodPost,
		sessions+"/check-in/resolve", `{"query":"ada@example.com"}`), fiber.StatusCreated)

	// A member's own check-in and the scanner: YK applies, checks in with
	// the door QR, and the scan of its SkyPass finds it in already.
	day := sendJSON(t, app, yk, fiber.MethodGet, "/v1/event-days/"+e.dayID, "")
	eventID, _ := day.body["eventId"].(string)
	if applied := sendJSON(t, app, yk, fiber.MethodPost, "/v1/events/"+eventID+"/applications/me", ""); applied.status != fiber.StatusCreated && applied.status != fiber.StatusOK {
		t.Fatalf("apply %d %v", applied.status, applied.body)
	}
	sessionsSampleStatus(t, fiber.MethodPost, "/sessions/{sessionId}/check-in/me",
		sessionsSampleCall(t, app, yk, fiber.MethodPost, sessions+"/check-in/me", `{"doorToken":"`+token+`"}`), fiber.StatusCreated)
	sessionsSampleStatus(t, fiber.MethodPost, "/sessions/{sessionId}/check-in/me",
		sessionsSampleCall(t, app, yk, fiber.MethodPost, sessions+"/check-in/me", ""), fiber.StatusConflict)
	pass := sendJSON(t, app, yk, fiber.MethodPost, "/v1/skypass/qr", "")
	passToken, _ := pass.body["token"].(string)
	sessionsSampleStatus(t, fiber.MethodPost, "/sessions/{sessionId}/check-in/scan", sessionsSampleCall(t, app, yk, fiber.MethodPost,
		sessions+"/check-in/scan", `{"token":"`+passToken+`"}`), fiber.StatusConflict)
	sessionsSampleStatus(t, fiber.MethodPost, "/sessions/{sessionId}/check-in/skypass", sessionsSampleCall(t, app, yk, fiber.MethodPost,
		sessions+"/check-in/skypass", `{"token":"`+passToken+`","scannedAt":"not a time"}`), fiber.StatusBadRequest)

	// A second Session the scan checks into, then archived and restored.
	second := sendJSON(t, app, yk, fiber.MethodPost, "/v1/sessions",
		`{"eventDayId":"`+e.dayID+`","title":"Talk","speakerName":"Ada","sessionType":"PRESENTATION"}`)
	secondID, _ := second.body["id"].(string)
	sessionsSampleStatus(t, fiber.MethodPost, "/sessions/{sessionId}/check-in/scan", sessionsSampleCall(t, app, yk, fiber.MethodPost,
		"/v1/sessions/"+secondID+"/check-in/scan", `{"token":"`+passToken+`"}`), fiber.StatusCreated)
	sessionsSampleStatus(t, fiber.MethodDelete, "/sessions/{id}", sessionsSampleCall(t, app, yk, fiber.MethodDelete, "/v1/sessions/"+secondID, ""), fiber.StatusNoContent)
	sessionsSampleStatus(t, fiber.MethodPost, "/sessions/{id}/restore",
		sessionsSampleCall(t, app, yk, fiber.MethodPost, "/v1/sessions/"+secondID+"/restore", ""), fiber.StatusOK)
	member := groupToken(t, e.keys, memberSub, "/UYELER/ARGE/GAMELAB")
	sessionsSampleStatus(t, fiber.MethodDelete, "/sessions/{id}", sessionsSampleCall(t, app, member, fiber.MethodDelete, "/v1/sessions/"+secondID, ""), fiber.StatusForbidden)
}

// sampleFeedback sends and closes every form at once: three Tickets queued,
// two reminders cancelled.
type sampleFeedback struct{}

func (sampleFeedback) Counts(context.Context, uuid.UUID) (feedback.Counts, error) {
	return feedback.Counts{}, nil
}

func (sampleFeedback) SendNow(context.Context, feedback.Target, time.Time) (bool, int, error) {
	return true, 3, nil
}

func (sampleFeedback) CancelReminders(context.Context, feedback.Target, time.Time) (int, error) {
	return 2, nil
}

func TestOpenAPISampleSessionFeedback(t *testing.T) {
	keys := testauth.New(t)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	deps.FeedbackInvites = sampleFeedback{}
	deps.FeedbackSender = sampleFeedback{}
	deps.FeedbackReminders = sampleFeedback{}
	app := httpx.New(deps)
	yk := groupToken(t, keys, ykSub, "/UYELER/YK")
	ev := sendJSON(t, app, yk, fiber.MethodPost, "/v1/events", `{"name":"Hack","location":"YTÜ","ownerTeam":"WEBLAB"}`)
	day := sendJSON(t, app, yk, fiber.MethodPost, "/v1/event-days", `{"eventId":"`+ev.body["id"].(string)+`","name":"Day 1"}`)
	sess := sendJSON(t, app, yk, fiber.MethodPost, "/v1/sessions",
		`{"eventDayId":"`+day.body["id"].(string)+`","title":"Opening","speakerName":"Ada","sessionType":"PRESENTATION"}`)
	if sess.status != fiber.StatusCreated {
		t.Fatalf("session %d %v", sess.status, sess.body)
	}
	path := "/v1/sessions/" + sess.body["id"].(string)

	sessionsSampleStatus(t, fiber.MethodPost, "/sessions/{id}/feedback/send", sessionsSampleCall(t, app, yk, fiber.MethodPost, path+"/feedback/send", ""), fiber.StatusAccepted)
	sessionsSampleStatus(t, fiber.MethodPost, "/sessions/{id}/feedback/close", sessionsSampleCall(t, app, yk, fiber.MethodPost, path+"/feedback/close", ""), fiber.StatusOK)
	sessionsSampleStatus(t, fiber.MethodPost, "/sessions/{id}/feedback/close", sessionsSampleCall(t, app, "", fiber.MethodPost, path+"/feedback/close", ""), fiber.StatusUnauthorized)
}

func TestOpenAPISampleSkyPass(t *testing.T) {
	keys := testauth.New(t)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	app := httpx.New(deps)
	yk := groupToken(t, keys, ykSub, "/UYELER/YK")

	sessionsSampleStatus(t, fiber.MethodGet, "/skypass/jwks", sessionsSampleCall(t, app, "", fiber.MethodGet, "/v1/skypass/jwks", ""), fiber.StatusOK)
	sessionsSampleStatus(t, fiber.MethodGet, "/door/jwks", sessionsSampleCall(t, app, "", fiber.MethodGet, "/v1/door/jwks", ""), fiber.StatusOK)
	qr := sessionsSampleCall(t, app, yk, fiber.MethodPost, "/v1/skypass/qr", "")
	pass := sendJSON(t, app, yk, fiber.MethodPost, "/v1/skypass/qr", "")
	sessionsSampleStatus(t, fiber.MethodPost, "/skypass/qr", qr, fiber.StatusOK)
	token, _ := pass.body["token"].(string)
	sessionsSampleStatus(t, fiber.MethodPost, "/skypass/verify", sessionsSampleCall(t, app, yk, fiber.MethodPost, "/v1/skypass/verify", `{"token":"`+token+`"}`), fiber.StatusOK)
	sessionsSampleStatus(t, fiber.MethodPost, "/skypass/verify", sessionsSampleCall(t, app, yk, fiber.MethodPost, "/v1/skypass/verify", `{"token":"x"}`), fiber.StatusBadRequest)
	sessionsSampleStatus(t, fiber.MethodPost, "/skypass/card-bind", sessionsSampleCall(t, app, yk, fiber.MethodPost, "/v1/skypass/card-bind", `{"uid":"04:a1:b2:c3"}`), fiber.StatusOK)
	sessionsSampleStatus(t, fiber.MethodGet, "/skypass/card", sessionsSampleCall(t, app, yk, fiber.MethodGet, "/v1/skypass/card?uid=04A1B2C3", ""), fiber.StatusOK)
	sessionsSampleStatus(t, fiber.MethodDelete, "/skypass/card-bind", sessionsSampleCall(t, app, yk, fiber.MethodDelete, "/v1/skypass/card-bind", ""), fiber.StatusNoContent)
	sessionsSampleStatus(t, fiber.MethodGet, "/skypass/card", sessionsSampleCall(t, app, yk, fiber.MethodGet, "/v1/skypass/card?uid=04A1B2C3", ""), fiber.StatusNotFound)
	sessionsSampleStatus(t, fiber.MethodGet, "/skypass/wallet", sessionsSampleCall(t, app, yk, fiber.MethodGet, "/v1/skypass/wallet", ""), fiber.StatusOK)
	// Google Wallet is not set up here.
	sessionsSampleStatus(t, fiber.MethodPost, "/skypass/wallet/google", sessionsSampleCall(t, app, yk, fiber.MethodPost, "/v1/skypass/wallet/google", ""), fiber.StatusServiceUnavailable)
	sessionsSampleStatus(t, fiber.MethodDelete, "/skypass/wallet/google", sessionsSampleCall(t, app, yk, fiber.MethodDelete, "/v1/skypass/wallet/google", ""), fiber.StatusServiceUnavailable)
	// Nor is Apple Wallet.
	sessionsSampleStatus(t, fiber.MethodPost, "/skypass/wallet/apple", sessionsSampleCall(t, app, yk, fiber.MethodPost, "/v1/skypass/wallet/apple", ""), fiber.StatusServiceUnavailable)
	sessionsSampleStatus(t, fiber.MethodDelete, "/skypass/wallet/apple", sessionsSampleCall(t, app, yk, fiber.MethodDelete, "/v1/skypass/wallet/apple", ""), fiber.StatusServiceUnavailable)
}

// sampleTermStore holds one open term; every other Store method is unused.
type sampleTermStore struct {
	membershipterm.Store
	term membershipterm.Term
}

func (s sampleTermStore) Open(context.Context) ([]membershipterm.Term, error) {
	return []membershipterm.Term{s.term}, nil
}

func (s sampleTermStore) Get(_ context.Context, id uuid.UUID) (membershipterm.Term, error) {
	if id != s.term.ID {
		return membershipterm.Term{}, membershipterm.ErrNotFound
	}
	return s.term, nil
}

// unusedMemberships are never asked: a reader of Groups sees every term.
type unusedMemberships struct{ membershipterm.Memberships }

func TestOpenAPISampleManagementMemberships(t *testing.T) {
	keys := testauth.New(t)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	dir := identity.NewMemory()
	ends := time.Date(2027, 9, 30, 20, 59, 59, 0, time.UTC)
	term := membershipterm.Term{
		ID: uuid.New(), UserID: uuid.New(), GroupID: uuid.New(), GroupPath: "/UYELER/YK",
		EndsAt: &ends, Source: membershipterm.SourceRoute, StartedAt: time.Now().UTC(),
	}
	terms, err := membershipterm.NewService(membershipterm.Config{Mode: membershipterm.ModeApply,
		Store: sampleTermStore{term: term}, Directory: dir, Seasons: season.NewMemoryStore(),
		Rosters: teammail.DirectoryRosters{Directory: dir}, Audit: teamaudit.NewMemory(), Authz: deps.Authz})
	if err != nil {
		t.Fatal(err)
	}
	terms.UseMemberships(unusedMemberships{})
	deps.ManagementTerms = terms
	app := httpx.New(deps)
	yk := groupToken(t, keys, ykSub, "/UYELER/YK")

	body := sessionsSampleStatus(t, fiber.MethodGet, "/management-memberships",
		sessionsSampleCall(t, app, yk, fiber.MethodGet, "/v1/management-memberships?role=board&status=active", ""), fiber.StatusOK)
	if !strings.Contains(string(body), term.ID.String()) {
		t.Fatalf("list %s", body)
	}
	sessionsSampleStatus(t, fiber.MethodGet, "/management-memberships",
		sessionsSampleCall(t, app, yk, fiber.MethodGet, "/v1/management-memberships?status=old", ""), fiber.StatusBadRequest)
	sessionsSampleStatus(t, fiber.MethodPost, "/management-memberships/{termId}/extend", sessionsSampleCall(t, app, yk, fiber.MethodPost,
		"/v1/management-memberships/"+uuid.NewString()+"/extend", `{"endsAt":"2027-09-30"}`), fiber.StatusNotFound)
	sessionsSampleStatus(t, fiber.MethodPost, "/management-memberships/{termId}/handover", sessionsSampleCall(t, app, yk, fiber.MethodPost,
		"/v1/management-memberships/"+term.ID.String()+"/handover", `{"userId":"`+uuid.Nil.String()+`"}`), fiber.StatusBadRequest)
	sessionsSampleStatus(t, fiber.MethodDelete, "/management-memberships/{termId}", sessionsSampleCall(t, app, yk, fiber.MethodDelete,
		"/v1/management-memberships/"+term.ID.String(), ""), fiber.StatusConflict)

	// A malformed id is refused as one, a request with no token before that.
	for _, route := range []struct{ method, suffix, body string }{
		{fiber.MethodPost, "/extend", `{"endsAt":"2027-09-30"}`},
		{fiber.MethodPost, "/handover", `{"userId":"` + uuid.NewString() + `","mode":"immediate"}`},
		{fiber.MethodDelete, "", ""},
	} {
		sessionsSampleStatus(t, route.method, "/management-memberships/{termId}"+route.suffix, sessionsSampleCall(t, app, yk, route.method,
			"/v1/management-memberships/not-a-uuid"+route.suffix, route.body), fiber.StatusBadRequest)
		sessionsSampleStatus(t, route.method, "/management-memberships/{termId}"+route.suffix, sessionsSampleCall(t, app, "", route.method,
			"/v1/management-memberships/not-a-uuid"+route.suffix, route.body), fiber.StatusUnauthorized)
	}
}

func TestOpenAPISampleDashboard(t *testing.T) {
	keys := testauth.New(t)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	app := httpx.New(deps)
	yk := groupToken(t, keys, ykSub, "/UYELER/YK")
	if ev := sendJSON(t, app, yk, fiber.MethodPost, "/v1/events", `{"name":"Hack","location":"YTÜ","ownerTeam":"WEBLAB"}`); ev.status != fiber.StatusCreated {
		t.Fatalf("event %d %v", ev.status, ev.body)
	}

	sessionsSampleStatus(t, fiber.MethodGet, "/dashboard/summary", sessionsSampleCall(t, app, yk, fiber.MethodGet, "/v1/dashboard/summary", ""), fiber.StatusOK)
	sessionsSampleStatus(t, fiber.MethodGet, "/dashboard/event-stats", sessionsSampleCall(t, app, yk, fiber.MethodGet, "/v1/dashboard/event-stats", ""), fiber.StatusOK)
	sessionsSampleStatus(t, fiber.MethodGet, "/dashboard/summary", sessionsSampleCall(t, app, "", fiber.MethodGet, "/v1/dashboard/summary", ""), fiber.StatusUnauthorized)

	gh := quietGitHub(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ghApp, ghKeys := githubActivityApp(t, func(az authz.Authorizer) *githubactivity.Service {
		return githubactivity.New(githubactivity.Config{Org: "skylab-kulubu", AppID: 1, InstallationID: 9, PrivateKey: key, WindowDays: 30},
			az, githubactivity.Options{APIURL: gh.URL, HTTP: gh.Client()})
	})
	sessionsSampleStatus(t, fiber.MethodGet, "/dashboard/github-activity", githubActivityRequest(t, ghApp, groupToken(t, ghKeys, ykSub, "/UYELER/YK")), fiber.StatusOK)
	sessionsSampleStatus(t, fiber.MethodGet, "/dashboard/github-activity",
		githubActivityRequest(t, ghApp, groupToken(t, ghKeys, memberSub, "/UYELER/ARGE/GAMELAB")), fiber.StatusForbidden)
}
