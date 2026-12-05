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
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The sample answers of api-belge 10 B: the certificate templates, their
// bindings, assets and fonts, and the certificate batches, each checked
// against the document (documentedResponse).

// certTemplatesSamplePDF is a renderer that draws every page as the same
// small PDF.
type certTemplatesSamplePDF struct{}

func (certTemplatesSamplePDF) PDF(context.Context, string) ([]byte, error) {
	return []byte("%PDF-1.4\n% örnek\n"), nil
}

// certTemplatesSampleEnv is the assembled app with a certificate service
// that draws (certTemplatesSamplePDF) over stores the test reaches too.
type certTemplatesSampleEnv struct {
	app    *fiber.App
	keys   *testauth.Bundle
	store  *certificate.MemoryStore
	events *event.MemoryStore
}

func certTemplatesSampleApp(t *testing.T) certTemplatesSampleEnv {
	t.Helper()
	keys := testauth.New(t)
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	events := event.NewMemoryStore()
	tickets := ticket.NewMemoryStore()
	users := user.NewMemoryStore()
	store := certificate.NewMemoryStore()
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	deps.Events = event.NewService(events, az)
	deps.Certificates = certificate.NewServiceWithOptions(store, tickets, events, users, az, certTemplatesSamplePDF{}, nil, certificate.Options{
		PublicAPIOrigin: "https://api.example.test", VerifyOrigin: "https://skyl.app/c",
	})
	return certTemplatesSampleEnv{app: httpx.New(deps), keys: keys, store: store, events: events}
}

// certTemplatesSampleCall sends method target with token (none when empty)
// and a JSON body (none when empty), and returns the response unread.
func certTemplatesSampleCall(t *testing.T, app *fiber.App, token, method, target, body string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		req.Header.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSON)
	}
	if token != "" {
		req.Header.Set(fiber.HeaderAuthorization, "Bearer "+token)
	}
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// certTemplatesSampleStatus checks resp against the document's operation
// and that it answered want; it returns the body.
func certTemplatesSampleStatus(t *testing.T, method, path string, resp *http.Response, want int) []byte {
	t.Helper()
	body := documentedResponse(t, method, path, resp)
	if resp.StatusCode != want {
		t.Fatalf("%s %s: %d, want %d: %s", method, path, resp.StatusCode, want, body)
	}
	return body
}

// certTemplatesSampleID is the id field of a JSON object body.
func certTemplatesSampleID(t *testing.T, body []byte) string {
	t.Helper()
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.ID == "" {
		t.Fatalf("no id in %s: %v", body, err)
	}
	return out.ID
}

// certTemplatesSampleDraft is a team template's draft: an A4 landscape page
// with the participant's name and the verification QR.
const certTemplatesSampleDraft = `{"name":"WEBLAB sertifikası","ownerTeam":"WEBLAB","sourceKind":"sky","layout":{` +
	`"width":1123,"height":794,"orientation":"landscape","backgroundColor":"#ffffff","elements":[` +
	`{"id":"recipientName-1","kind":"recipientName","x":140,"y":285,"width":843,"height":64,"fontFamily":"Arial",` +
	`"fontSize":48,"minFontSize":12,"fontWeight":700,"lineHeight":1.15,"color":"#111111","align":"center","fit":"shrink"},` +
	`{"id":"verificationQr-1","kind":"verificationQr","x":910,"y":610,"width":130,"height":130}]}}`

func TestOpenAPISampleCertificateTemplates(t *testing.T) {
	e := certTemplatesSampleApp(t)
	app := e.app
	yk := groupToken(t, e.keys, ykSub, "/UYELER/YK")
	member := groupToken(t, e.keys, memberSub, "/UYELER/ARGE/GAMELAB")

	// A team template: created, read, changed, previewed and published.
	created := certTemplatesSampleStatus(t, fiber.MethodPost, "/certificate-templates",
		certTemplatesSampleCall(t, app, yk, fiber.MethodPost, "/v1/certificate-templates", certTemplatesSampleDraft), fiber.StatusCreated)
	id := certTemplatesSampleID(t, created)
	tpl := "/v1/certificate-templates/" + id
	certTemplatesSampleStatus(t, fiber.MethodPost, "/certificate-templates",
		certTemplatesSampleCall(t, app, yk, fiber.MethodPost, "/v1/certificate-templates", `{"name":"","sourceKind":"sky"}`), fiber.StatusBadRequest)
	certTemplatesSampleStatus(t, fiber.MethodPost, "/certificate-templates",
		certTemplatesSampleCall(t, app, member, fiber.MethodPost, "/v1/certificate-templates", certTemplatesSampleDraft), fiber.StatusForbidden)
	certTemplatesSampleStatus(t, fiber.MethodGet, "/certificate-templates",
		certTemplatesSampleCall(t, app, yk, fiber.MethodGet, "/v1/certificate-templates", ""), fiber.StatusOK)
	certTemplatesSampleStatus(t, fiber.MethodGet, "/certificate-templates",
		certTemplatesSampleCall(t, app, "", fiber.MethodGet, "/v1/certificate-templates", ""), fiber.StatusUnauthorized)
	certTemplatesSampleStatus(t, fiber.MethodGet, "/certificate-templates/{id}",
		certTemplatesSampleCall(t, app, yk, fiber.MethodGet, tpl, ""), fiber.StatusOK)
	certTemplatesSampleStatus(t, fiber.MethodGet, "/certificate-templates/{id}",
		certTemplatesSampleCall(t, app, yk, fiber.MethodGet, "/v1/certificate-templates/"+uuid.NewString(), ""), fiber.StatusNotFound)
	certTemplatesSampleStatus(t, fiber.MethodPut, "/certificate-templates/{id}",
		certTemplatesSampleCall(t, app, yk, fiber.MethodPut, tpl, certTemplatesSampleDraft), fiber.StatusOK)
	pdf := certTemplatesSampleStatus(t, fiber.MethodPost, "/certificate-templates/{id}/preview",
		certTemplatesSampleCall(t, app, yk, fiber.MethodPost, tpl+"/preview", `{"recipientName":"Ayşe Yılmaz"}`), fiber.StatusOK)
	if !strings.HasPrefix(string(pdf), "%PDF-") {
		t.Fatalf("preview is not a PDF: %q", pdf)
	}
	certTemplatesSampleStatus(t, fiber.MethodPost, "/certificate-templates/{id}/publish",
		certTemplatesSampleCall(t, app, yk, fiber.MethodPost, tpl+"/publish", ""), fiber.StatusCreated)

	// Its binding to its team, listed and cleared; the club default stays.
	certTemplatesSampleStatus(t, fiber.MethodPut, "/certificate-template-bindings",
		certTemplatesSampleCall(t, app, yk, fiber.MethodPut, "/v1/certificate-template-bindings",
			`{"scope":"ownerTeam","scopeKey":"WEBLAB","templateId":"`+id+`"}`), fiber.StatusOK)
	certTemplatesSampleStatus(t, fiber.MethodPut, "/certificate-template-bindings",
		certTemplatesSampleCall(t, app, yk, fiber.MethodPut, "/v1/certificate-template-bindings",
			`{"scope":"ownerTeam","scopeKey":"WEBLAB","templateId":"`+uuid.NewString()+`"}`), fiber.StatusNotFound)
	certTemplatesSampleStatus(t, fiber.MethodGet, "/certificate-template-bindings",
		certTemplatesSampleCall(t, app, yk, fiber.MethodGet, "/v1/certificate-template-bindings", ""), fiber.StatusOK)
	certTemplatesSampleStatus(t, fiber.MethodDelete, "/certificate-template-bindings/{scope}/{scopeKey}",
		certTemplatesSampleCall(t, app, yk, fiber.MethodDelete, "/v1/certificate-template-bindings/ownerTeam/WEBLAB", ""), fiber.StatusNoContent)
	certTemplatesSampleStatus(t, fiber.MethodDelete, "/certificate-template-bindings/{scope}/{scopeKey}",
		certTemplatesSampleCall(t, app, yk, fiber.MethodDelete, "/v1/certificate-template-bindings/club/SKY_LAB", ""), fiber.StatusBadRequest)

	// An Event's template state, its Event template and its batches.
	ctx := context.Background()
	ev, err := e.events.Create(ctx, event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB"})
	if err != nil {
		t.Fatal(err)
	}
	evPath := "/v1/events/" + ev.ID.String()
	certTemplatesSampleStatus(t, fiber.MethodGet, "/events/{eventId}/certificate-template",
		certTemplatesSampleCall(t, app, yk, fiber.MethodGet, evPath+"/certificate-template", ""), fiber.StatusOK)
	certTemplatesSampleStatus(t, fiber.MethodPost, "/events/{eventId}/certificate-template",
		certTemplatesSampleCall(t, app, yk, fiber.MethodPost, evPath+"/certificate-template", `{"from":"blank"}`), fiber.StatusCreated)
	certTemplatesSampleStatus(t, fiber.MethodPost, "/events/{eventId}/certificate-template",
		certTemplatesSampleCall(t, app, yk, fiber.MethodPost, evPath+"/certificate-template", `{"from":"current"}`), fiber.StatusConflict)
	certTemplatesSampleStatus(t, fiber.MethodGet, "/events/{eventId}/certificate-template",
		certTemplatesSampleCall(t, app, yk, fiber.MethodGet, evPath+"/certificate-template", ""), fiber.StatusOK)
	certTemplatesSampleStatus(t, fiber.MethodGet, "/certificate-templates",
		certTemplatesSampleCall(t, app, yk, fiber.MethodGet, "/v1/certificate-templates?eventId="+ev.ID.String(), ""), fiber.StatusOK)

	// A batch with one job that failed for good: read, retried, and a batch
	// with nothing failed is 409.
	var versionID uuid.UUID
	if version, err := e.store.LatestVersion(ctx, uuid.MustParse(id)); err != nil {
		t.Fatal(err)
	} else {
		versionID = version.ID
	}
	batch, err := e.store.CreateBatch(ctx, certificate.Batch{
		EventID: ev.ID, TemplateVersionID: versionID, TemplateSource: certificate.SourceOwnerTeam, Reason: "manual",
	}, []uuid.UUID{uuid.New()})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := e.store.ClaimJobs(ctx, 1, time.Minute)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	if err := e.store.FailJob(ctx, claimed[0].ID, claimed[0].LeaseToken, "render_failed", time.Now(), true); err != nil {
		t.Fatal(err)
	}
	certTemplatesSampleStatus(t, fiber.MethodGet, "/events/{eventId}/certificate-batches",
		certTemplatesSampleCall(t, app, yk, fiber.MethodGet, evPath+"/certificate-batches", ""), fiber.StatusOK)
	certTemplatesSampleStatus(t, fiber.MethodGet, "/events/{eventId}/certificate-batches",
		certTemplatesSampleCall(t, app, yk, fiber.MethodGet, "/v1/events/nope/certificate-batches", ""), fiber.StatusBadRequest)
	batchPath := "/v1/certificate-batches/" + batch.ID.String()
	certTemplatesSampleStatus(t, fiber.MethodGet, "/certificate-batches/{id}",
		certTemplatesSampleCall(t, app, yk, fiber.MethodGet, batchPath, ""), fiber.StatusOK)
	certTemplatesSampleStatus(t, fiber.MethodGet, "/certificate-batches/{id}",
		certTemplatesSampleCall(t, app, yk, fiber.MethodGet, "/v1/certificate-batches/"+uuid.NewString(), ""), fiber.StatusNotFound)
	certTemplatesSampleStatus(t, fiber.MethodPost, "/certificate-batches/{id}/retry",
		certTemplatesSampleCall(t, app, yk, fiber.MethodPost, batchPath+"/retry", ""), fiber.StatusAccepted)
	certTemplatesSampleStatus(t, fiber.MethodPost, "/certificate-batches/{id}/retry",
		certTemplatesSampleCall(t, app, yk, fiber.MethodPost, batchPath+"/retry", ""), fiber.StatusConflict)
}

// The asset and font routes: this app keeps no asset storage and has no
// pdf-tools, so they answer their documented refusals; the fonts list
// answers.
func TestOpenAPISampleCertificateTemplatesAssetsAndFonts(t *testing.T) {
	e := certTemplatesSampleApp(t)
	app := e.app
	yk := groupToken(t, e.keys, ykSub, "/UYELER/YK")
	member := groupToken(t, e.keys, memberSub, "/UYELER/ARGE/GAMELAB")
	asset := "/v1/certificate-assets/" + uuid.NewString()

	// No asset storage is set up here: 503 asset_storage_unavailable.
	certTemplatesSampleStatus(t, fiber.MethodGet, "/certificate-assets/{id}/info",
		certTemplatesSampleCall(t, app, yk, fiber.MethodGet, asset+"/info", ""), fiber.StatusServiceUnavailable)
	certTemplatesSampleStatus(t, fiber.MethodGet, "/certificate-assets/{id}/preview",
		certTemplatesSampleCall(t, app, yk, fiber.MethodGet, asset+"/preview?max=8", ""), fiber.StatusBadRequest)
	certTemplatesSampleStatus(t, fiber.MethodGet, "/certificate-assets/{id}/text",
		certTemplatesSampleCall(t, app, yk, fiber.MethodGet, asset+"/text?template=nope", ""), fiber.StatusBadRequest)
	certTemplatesSampleStatus(t, fiber.MethodPost, "/certificate-assets/{id}/text-conversion",
		certTemplatesSampleCall(t, app, yk, fiber.MethodPost, asset+"/text-conversion",
			`{"spanIds":[],"page":{"width":1123,"height":794}}`), fiber.StatusBadRequest)
	certTemplatesSampleStatus(t, fiber.MethodPost, "/certificate-assets/{id}/text-conversion",
		certTemplatesSampleCall(t, app, yk, fiber.MethodPost, asset+"/text-conversion",
			`{"spanIds":["`+strings.Repeat("a", 300<<10)+`"]}`), fiber.StatusRequestEntityTooLarge)

	certTemplatesSampleStatus(t, fiber.MethodGet, "/certificate-fonts",
		certTemplatesSampleCall(t, app, yk, fiber.MethodGet, "/v1/certificate-fonts?team=WEBLAB", ""), fiber.StatusOK)
	certTemplatesSampleStatus(t, fiber.MethodGet, "/certificate-fonts",
		certTemplatesSampleCall(t, app, member, fiber.MethodGet, "/v1/certificate-fonts?team=WEBLAB", ""), fiber.StatusForbidden)
	certTemplatesSampleStatus(t, fiber.MethodPost, "/certificate-fonts",
		certTemplatesSampleCall(t, app, yk, fiber.MethodPost, "/v1/certificate-fonts",
			`{"mediaId":"`+uuid.NewString()+`","ownerTeam":"WEBLAB"}`), fiber.StatusServiceUnavailable)
	certTemplatesSampleStatus(t, fiber.MethodPost, "/certificate-fonts",
		certTemplatesSampleCall(t, app, member, fiber.MethodPost, "/v1/certificate-fonts",
			`{"mediaId":"`+uuid.NewString()+`","ownerTeam":"WEBLAB"}`), fiber.StatusForbidden)
	font := "/v1/certificate-fonts/" + uuid.NewString()
	certTemplatesSampleStatus(t, fiber.MethodGet, "/certificate-fonts/{id}/file",
		certTemplatesSampleCall(t, app, yk, fiber.MethodGet, font+"/file", ""), fiber.StatusNotFound)
	certTemplatesSampleStatus(t, fiber.MethodDelete, "/certificate-fonts/{id}",
		certTemplatesSampleCall(t, app, yk, fiber.MethodDelete, font, ""), fiber.StatusNotFound)
	certTemplatesSampleStatus(t, fiber.MethodDelete, "/certificate-fonts/{id}",
		certTemplatesSampleCall(t, app, yk, fiber.MethodDelete, "/v1/certificate-fonts/nope", ""), fiber.StatusBadRequest)
}
