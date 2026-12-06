package httpx_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/account"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/consent"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
)

// The sample answers of api-belge 07 B: the contact consents, the person's
// own consents, communication and App preferences, the unsubscribe link,
// the data subject register and self-deletion, each checked against the
// document (documentedResponse).

// consentsSampleCall sends one request: a bearer token when token is set, a body of
// contentType when body is set, then headers as name, value pairs.
func consentsSampleCall(t *testing.T, app *fiber.App, method, target, token, contentType, body string, headers ...string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		req.Header.Set(fiber.HeaderContentType, contentType)
	}
	if token != "" {
		req.Header.Set(fiber.HeaderAuthorization, "Bearer "+token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// consentsSampleStatus checks resp against the document and its status.
func consentsSampleStatus(t *testing.T, method, path string, resp *http.Response, want int) string {
	t.Helper()
	status := resp.StatusCode
	body := documentedResponse(t, method, path, resp)
	if status != want {
		t.Fatalf("%s %s: %d, want %d: %s", method, path, status, want, body)
	}
	return string(body)
}

// The products' and SkyNotify's consent routes, the link pages and the
// person's own consents, over PostgreSQL.
func TestOpenAPISampleConsents(t *testing.T) {
	env := newConsentEnv(t, true)
	record := env.serviceToken(t, "place", consent.RoleRecord)
	skynotify := env.serviceToken(t, "skynotify", consent.RoleAudienceRead)
	const jsonType = fiber.MIMEApplicationJSON

	consentsSampleStatus(t, fiber.MethodPost, "/consents", consentsSampleCall(t, env.app, fiber.MethodPost, "/v1/consents", record, jsonType,
		`{"purpose":"event_invitations","textVersion":"davet-v2","email":"ayse@example.com","emailVerified":true}`), fiber.StatusCreated)
	consentsSampleStatus(t, fiber.MethodPost, "/consents", consentsSampleCall(t, env.app, fiber.MethodPost, "/v1/consents",
		groupToken(t, env.keys, memberSub), jsonType, `{"purpose":"event_invitations","email":"ayse@example.com"}`), fiber.StatusForbidden)
	consentsSampleStatus(t, fiber.MethodPost, "/consents/lookup", consentsSampleCall(t, env.app, fiber.MethodPost, "/v1/consents/lookup", record, jsonType,
		`{"purpose":"event_invitations","emails":["Ayse@example.com","yok@example.com"]}`), fiber.StatusOK)
	audience := consentsSampleStatus(t, fiber.MethodGet, "/consents/audience",
		consentsSampleCall(t, env.app, fiber.MethodGet, "/v1/consents/audience?purpose=event_invitations&limit=10", skynotify, "", ""), fiber.StatusOK)
	consentsSampleStatus(t, fiber.MethodPost, "/consents/renewal-requests", consentsSampleCall(t, env.app, fiber.MethodPost, "/v1/consents/renewal-requests", skynotify, jsonType,
		`{"purpose":"event_invitations","ids":["`+uuid.NewString()+`"]}`), fiber.StatusOK)

	var page struct {
		Items []struct {
			WithdrawURL string `json:"withdrawUrl"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(audience), &page); err != nil || len(page.Items) != 1 {
		t.Fatalf("audience %s: %v", audience, err)
	}
	link := pathOf(t, page.Items[0].WithdrawURL)
	consentsSampleStatus(t, fiber.MethodGet, "/consents/withdraw", consentsSampleCall(t, env.app, fiber.MethodGet, link, "", "", ""), fiber.StatusOK)
	if got := consentsSampleStatus(t, fiber.MethodPost, "/consents/withdraw", consentsSampleCall(t, env.app, fiber.MethodPost, link, "",
		fiber.MIMEApplicationForm, "List-Unsubscribe=One-Click"), fiber.StatusOK); got != "ok" {
		t.Fatalf("one-click %q", got)
	}
	consentsSampleStatus(t, fiber.MethodGet, "/consents/confirm",
		consentsSampleCall(t, env.app, fiber.MethodGet, consent.ConfirmPath+"?token=forged", "", "", ""), fiber.StatusBadRequest)
	consentsSampleStatus(t, fiber.MethodPost, "/consents/confirm",
		consentsSampleCall(t, env.app, fiber.MethodPost, consent.ConfirmPath, "", fiber.MIMEApplicationForm, "token=forged"), fiber.StatusBadRequest)
	consentsSampleStatus(t, fiber.MethodPost, "/consents/withdrawals", consentsSampleCall(t, env.app, fiber.MethodPost, "/v1/consents/withdrawals", record, jsonType,
		`{"purpose":"event_invitations","email":"ayse@example.com"}`), fiber.StatusOK)

	person := groupToken(t, env.keys, memberSub)
	consentsSampleStatus(t, fiber.MethodPost, "/users/me/consents", consentsSampleCall(t, env.app, fiber.MethodPost, "/v1/users/me/consents", person, jsonType,
		`{"purpose":"promotional","source":"signup"}`), fiber.StatusCreated)
	consentsSampleStatus(t, fiber.MethodGet, "/users/me/consents", consentsSampleCall(t, env.app, fiber.MethodGet, "/v1/users/me/consents", person, "", ""), fiber.StatusOK)
	consentsSampleStatus(t, fiber.MethodDelete, "/users/me/consents/{purpose}",
		consentsSampleCall(t, env.app, fiber.MethodDelete, "/v1/users/me/consents/promotional", person, "", ""), fiber.StatusOK)
	consentsSampleStatus(t, fiber.MethodDelete, "/users/me/consents/{purpose}",
		consentsSampleCall(t, env.app, fiber.MethodDelete, "/v1/users/me/consents/nope", person, "", ""), fiber.StatusBadRequest)
}

// Consents off (no key) answer 503 as the document says: a problem on the
// API routes, an HTML page on the link pages. No database.
func TestOpenAPISampleConsentsOff(t *testing.T) {
	keys := testauth.New(t)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	app := httpx.New(deps)
	service := keys.Token(t, map[string]any{
		"sub": uuid.NewString(), "azp": "place", "client_id": "place",
		"resource_access": map[string]any{"core": map[string]any{"roles": []string{consent.RoleRecord}}},
	})
	consentsSampleStatus(t, fiber.MethodPost, "/consents", consentsSampleCall(t, app, fiber.MethodPost, "/v1/consents", service, fiber.MIMEApplicationJSON,
		`{"purpose":"event_invitations","email":"ayse@example.com"}`), fiber.StatusServiceUnavailable)
	consentsSampleStatus(t, fiber.MethodGet, "/users/me/consents",
		consentsSampleCall(t, app, fiber.MethodGet, "/v1/users/me/consents", groupToken(t, keys, memberSub), "", ""), fiber.StatusServiceUnavailable)
	consentsSampleStatus(t, fiber.MethodGet, "/consents/withdraw",
		consentsSampleCall(t, app, fiber.MethodGet, consent.WithdrawPath+"?token=x", "", "", ""), fiber.StatusServiceUnavailable)
}

// The person's communication preferences and the unsubscribe link of a News
// mail.
func TestOpenAPISampleCommunicationPreferences(t *testing.T) {
	env := newPrefEnv(t, true)
	token := env.token(t)
	consentsSampleStatus(t, fiber.MethodGet, "/users/me/communication-preferences",
		consentsSampleCall(t, env.app, fiber.MethodGet, "/v1/users/me/communication-preferences", token, "", ""), fiber.StatusOK)
	consentsSampleStatus(t, fiber.MethodPut, "/users/me/communication-preferences",
		consentsSampleCall(t, env.app, fiber.MethodPut, "/v1/users/me/communication-preferences", token, fiber.MIMEApplicationJSON,
			`{"items":[{"category":"club:haber","channel":"email","enabled":false},{"category":"team:g-airlab:duyuru","channel":"email","enabled":true}]}`), fiber.StatusOK)
	consentsSampleStatus(t, fiber.MethodPut, "/users/me/communication-preferences",
		consentsSampleCall(t, env.app, fiber.MethodPut, "/v1/users/me/communication-preferences", token, fiber.MIMEApplicationJSON,
			`{"items":[{"category":"club","channel":"email","enabled":false}]}`), fiber.StatusBadRequest)

	link := env.link(t, commpref.Club(commpref.KindAnnouncement))
	consentsSampleStatus(t, fiber.MethodGet, "/communication-preferences/unsubscribe", consentsSampleCall(t, env.app, fiber.MethodGet, link, "", "", ""), fiber.StatusOK)
	if got := consentsSampleStatus(t, fiber.MethodPost, "/communication-preferences/unsubscribe",
		consentsSampleCall(t, env.app, fiber.MethodPost, link, "", fiber.MIMEApplicationForm, "List-Unsubscribe=One-Click"), fiber.StatusOK); got != "ok" {
		t.Fatalf("one-click %q", got)
	}
	consentsSampleStatus(t, fiber.MethodPost, "/communication-preferences/unsubscribe",
		consentsSampleCall(t, env.app, fiber.MethodPost, commpref.UnsubscribePath, "", fiber.MIMEApplicationForm, "t=forged&kapsam=all"), fiber.StatusBadRequest)
}

// App preferences: the app's own client writes and reads its namespace,
// Account center reads the summary and resets; the API reference's client,
// mapped to no app, is refused.
func TestOpenAPISampleAppPreferences(t *testing.T) {
	env := newAppPrefEnv(t, "forms:skyforms,account:account-center")
	forms, center := env.token(t, "skyforms"), env.token(t, "account-center")
	const key = "/v1/users/me/app-preferences/forms/formlarim.details"
	resp := consentsSampleCall(t, env.app, fiber.MethodPut, key, forms, fiber.MIMEApplicationJSON, `{"value":{"open":true},"schemaVersion":2}`)
	if resp.Header.Get(fiber.HeaderETag) != `"1"` {
		t.Fatalf("ETag %q", resp.Header.Get(fiber.HeaderETag))
	}
	consentsSampleStatus(t, fiber.MethodPut, "/users/me/app-preferences/{app}/{key}", resp, fiber.StatusOK)
	consentsSampleStatus(t, fiber.MethodPut, "/users/me/app-preferences/{app}/{key}",
		consentsSampleCall(t, env.app, fiber.MethodPut, key, forms, fiber.MIMEApplicationJSON, `{"value":false}`, fiber.HeaderIfMatch, `"7"`), fiber.StatusPreconditionFailed)
	consentsSampleStatus(t, fiber.MethodGet, "/users/me/app-preferences/{app}",
		consentsSampleCall(t, env.app, fiber.MethodGet, "/v1/users/me/app-preferences/forms", forms, "", ""), fiber.StatusOK)
	consentsSampleStatus(t, fiber.MethodGet, "/users/me/app-preferences/{app}",
		consentsSampleCall(t, env.app, fiber.MethodGet, "/v1/users/me/app-preferences/forms", env.token(t, "api-docs"), "", ""), fiber.StatusForbidden)
	consentsSampleStatus(t, fiber.MethodGet, "/users/me/app-preferences",
		consentsSampleCall(t, env.app, fiber.MethodGet, "/v1/users/me/app-preferences", center, "", ""), fiber.StatusOK)
	consentsSampleStatus(t, fiber.MethodDelete, "/users/me/app-preferences/{app}/{key}",
		consentsSampleCall(t, env.app, fiber.MethodDelete, key, forms, "", ""), fiber.StatusNoContent)
	consentsSampleStatus(t, fiber.MethodDelete, "/users/me/app-preferences/{app}",
		consentsSampleCall(t, env.app, fiber.MethodDelete, "/v1/users/me/app-preferences/forms", center, "", ""), fiber.StatusNoContent)
	consentsSampleStatus(t, fiber.MethodDelete, "/users/me/app-preferences/{app}",
		consentsSampleCall(t, env.app, fiber.MethodDelete, "/v1/users/me/app-preferences/nope", center, "", ""), fiber.StatusNotFound)
}

// The data subject register, as YK keeps it.
func TestOpenAPISampleSubjectRequests(t *testing.T) {
	e := newRoleModeEnv(t, authz.RoleModeGroups)
	yk := e.token(t, []string{"/UYELER/YK"})
	created := consentsSampleStatus(t, fiber.MethodPost, "/subject-requests",
		consentsSampleCall(t, e.app, fiber.MethodPost, "/v1/subject-requests", yk, fiber.MIMEApplicationJSON, subjectRequestBody), fiber.StatusCreated)
	var request struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(created), &request); err != nil {
		t.Fatal(err)
	}
	id := request.ID
	consentsSampleStatus(t, fiber.MethodGet, "/subject-requests",
		consentsSampleCall(t, e.app, fiber.MethodGet, "/v1/subject-requests", yk, "", ""), fiber.StatusOK)
	consentsSampleStatus(t, fiber.MethodPatch, "/subject-requests/{id}", consentsSampleCall(t, e.app, fiber.MethodPatch, "/v1/subject-requests/"+id, yk,
		fiber.MIMEApplicationJSON, `{"answerSummary":"Silindi.","status":"answered","answeredOn":"`+subjectRequestReceived.Format(time.DateOnly)+`"}`), fiber.StatusOK)
	consentsSampleStatus(t, fiber.MethodGet, "/subject-requests/{id}",
		consentsSampleCall(t, e.app, fiber.MethodGet, "/v1/subject-requests/"+id, yk, "", ""), fiber.StatusOK)
	consentsSampleStatus(t, fiber.MethodPatch, "/subject-requests/{id}", consentsSampleCall(t, e.app, fiber.MethodPatch, "/v1/subject-requests/"+id, yk,
		fiber.MIMEApplicationJSON, `{"responder":"","updatedAt":"2001-01-01T00:00:00Z"}`), fiber.StatusConflict)
	consentsSampleStatus(t, fiber.MethodGet, "/subject-requests",
		consentsSampleCall(t, e.app, fiber.MethodGet, "/v1/subject-requests", e.token(t, []string{"/UYELER"}), "", ""), fiber.StatusForbidden)
}

// sampleSelfDeletion answers every receipt with a deletion under way.
type sampleSelfDeletion struct{}

func (sampleSelfDeletion) view() account.SelfDeletionView {
	now := time.Now().UTC()
	return account.SelfDeletionView{
		Receipt: "adr_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", Status: account.SelfDeletionProcessing,
		PlatformBlocked: true, RequestedAt: now, UpdatedAt: now, ReceiptExpiresAt: now.Add(time.Hour),
	}
}

func (s sampleSelfDeletion) Begin(context.Context, uuid.UUID, string) (account.SelfDeletionView, error) {
	return s.view(), nil
}

func (sampleSelfDeletion) Replay(context.Context, uuid.UUID, string) (account.SelfDeletionView, error) {
	return account.SelfDeletionView{}, account.ErrSelfDeletionNotAccepted
}

func (s sampleSelfDeletion) Status(_ context.Context, receipt string) (account.SelfDeletionView, error) {
	if receipt != s.view().Receipt {
		return account.SelfDeletionView{}, account.ErrSelfDeletionReceiptNotFound
	}
	return s.view(), nil
}

func (s sampleSelfDeletion) Retry(ctx context.Context, receipt string) (account.SelfDeletionView, error) {
	return s.Status(ctx, receipt)
}

// Self-deletion: the intake with its own proof, then the receipt's routes.
func TestOpenAPISampleAccountDeletion(t *testing.T) {
	subject := uuid.New()
	app := httpx.New(httpx.Deps{
		SelfDeletion: sampleSelfDeletion{},
		ParseSelfDeleteContext: func(token, idToken string) (authn.Identity, error) {
			if token != "account-center-token" || idToken != "fresh-id-token" {
				return authn.Identity{}, authn.ErrInvalidToken
			}
			return authn.Identity{ID: subject}, nil
		},
	})
	const self = "/v1/account-deletion-requests/self"
	key := "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY"
	consentsSampleStatus(t, fiber.MethodPost, "/account-deletion-requests/self", consentsSampleCall(t, app, fiber.MethodPost, self, "account-center-token", "", "",
		"X-Account-Reauth-Token", "fresh-id-token", "Idempotency-Key", key), fiber.StatusAccepted)
	consentsSampleStatus(t, fiber.MethodPost, "/account-deletion-requests/self", consentsSampleCall(t, app, fiber.MethodPost, self, "account-center-token", "", "",
		"X-Account-Reauth-Token", "stale", "Idempotency-Key", key), fiber.StatusUnauthorized)

	receipt := "DeletionReceipt " + sampleSelfDeletion{}.view().Receipt
	consentsSampleStatus(t, fiber.MethodGet, "/account-deletion-requests/status", consentsSampleCall(t, app, fiber.MethodGet, "/v1/account-deletion-requests/status", "", "", "",
		fiber.HeaderAuthorization, receipt), fiber.StatusOK)
	consentsSampleStatus(t, fiber.MethodGet, "/account-deletion-requests/status", consentsSampleCall(t, app, fiber.MethodGet, "/v1/account-deletion-requests/status", "", "", "",
		fiber.HeaderAuthorization, "DeletionReceipt adr_unknown"), fiber.StatusNotFound)
	consentsSampleStatus(t, fiber.MethodPost, "/account-deletion-requests/status/retry", consentsSampleCall(t, app, fiber.MethodPost, "/v1/account-deletion-requests/status/retry", "", "", "",
		fiber.HeaderAuthorization, receipt), fiber.StatusAccepted)
}
