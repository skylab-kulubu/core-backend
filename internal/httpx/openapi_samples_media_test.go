package httpx_test

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/transit"
	"github.com/skylab-kulubu/core-backend/internal/transit/transittest"
)

// The sample answers of api-belge 09 D: the Media routes (/v1/media) and
// Direct upload (/v1/uploads), each checked against the document
// (documentedResponse).

// mediaSampleCall sends one request: a bearer token when token is set, a
// body of contentType when contentType is set.
func mediaSampleCall(t *testing.T, app *fiber.App, method, target, token, contentType string, body io.Reader) *http.Response {
	t.Helper()
	req := httptest.NewRequest(method, target, body)
	if contentType != "" {
		req.Header.Set(fiber.HeaderContentType, contentType)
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

// mediaSampleJSON sends a JSON body (none when body is "").
func mediaSampleJSON(t *testing.T, app *fiber.App, method, target, token, body string) *http.Response {
	t.Helper()
	if body == "" {
		return mediaSampleCall(t, app, method, target, token, "", nil)
	}
	return mediaSampleCall(t, app, method, target, token, fiber.MIMEApplicationJSON, strings.NewReader(body))
}

// mediaSampleStatus checks resp against the document and its status, and
// returns its body read as a JSON object (nil for none or another type).
func mediaSampleStatus(t *testing.T, method, path string, resp *http.Response, want int) map[string]any {
	t.Helper()
	status := resp.StatusCode
	body := documentedResponse(t, method, path, resp)
	if status != want {
		t.Fatalf("%s %s: %d, want %d: %s", method, path, status, want, body)
	}
	var got map[string]any
	_ = json.Unmarshal(body, &got)
	return got
}

// mediaSampleForm is a multipart upload of a PNG for the purpose.
func mediaSampleForm(t *testing.T, purpose string) (io.Reader, string) {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("purpose", purpose); err != nil {
		t.Fatal(err)
	}
	part, err := form.CreateFormFile("file", "logo.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(pngPicture(t)); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	return &body, form.FormDataContentType()
}

// mediaSampleAdmin is a person in the YK Group: Privileged, so a Media
// manager.
func mediaSampleAdmin(t *testing.T, keys *testauth.Bundle) string {
	t.Helper()
	return keys.Token(t, jwt.MapClaims{
		"sub": uuid.NewString(), "email": "yk@example.com", "given_name": "Ayşe", "family_name": "Yılmaz",
		"groups": []string{"/UYELER/YK"},
	})
}

// A person uploads, reads and is refused; the CMS's service account looks
// the Media's address up, attaches and detaches it; a Media manager lists,
// archives and restores it.
func TestOpenAPISampleMedia(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	e := newEditor(t, keys)
	admin := mediaSampleAdmin(t, keys)
	cms := serviceToken(t, keys, cmsClient, "media:attach")

	form, formType := mediaSampleForm(t, "cms_image")
	created := mediaSampleStatus(t, fiber.MethodPost, "/media",
		mediaSampleCall(t, app, fiber.MethodPost, "/v1/media", e.token, formType, form), fiber.StatusCreated)
	id, _ := created["id"].(string)
	address, _ := created["url"].(string)
	form, formType = mediaSampleForm(t, "no_such_purpose")
	mediaSampleStatus(t, fiber.MethodPost, "/media",
		mediaSampleCall(t, app, fiber.MethodPost, "/v1/media", e.token, formType, form), fiber.StatusBadRequest)

	own := mediaSampleStatus(t, fiber.MethodGet, "/media/{id}", mediaSampleJSON(t, app, fiber.MethodGet, "/v1/media/"+id, e.token, ""), fiber.StatusOK)
	managed := mediaSampleStatus(t, fiber.MethodGet, "/media/{id}", mediaSampleJSON(t, app, fiber.MethodGet, "/v1/media/"+id, admin, ""), fiber.StatusOK)
	for who, seen := range map[string]map[string]any{"uploader": own, "media manager": managed} {
		if seen["uploadedBy"] != e.id || seen["name"] == nil {
			t.Fatalf("the %s did not see the uploader and the name: %v", who, seen)
		}
	}
	// Another signed-in person reads the record without its personal data.
	other := mediaSampleStatus(t, fiber.MethodGet, "/media/{id}", mediaSampleJSON(t, app, fiber.MethodGet, "/v1/media/"+id,
		keys.Token(t, jwt.MapClaims{"sub": uuid.NewString(), "groups": []string{"/UYELER/ARGE/AILAB"}}), ""), fiber.StatusOK)
	for _, field := range []string{"uploadedBy", "name", "deletedBy"} {
		if _, ok := other[field]; ok {
			t.Fatalf("another member saw %s: %v", field, other)
		}
	}
	if other["id"] != id || other["purpose"] != "cms_image" || other["url"] != address {
		t.Fatalf("another member: %v", other)
	}
	public := mediaSampleStatus(t, fiber.MethodGet, "/media/{id}", mediaSampleJSON(t, app, fiber.MethodGet, "/v1/media/"+id, "", ""), fiber.StatusOK)
	if _, named := public["name"]; named {
		t.Fatalf("a caller without a token saw the file's name: %v", public)
	}
	mediaSampleStatus(t, fiber.MethodGet, "/media/{id}", mediaSampleJSON(t, app, fiber.MethodGet, "/v1/media/"+uuid.NewString(), "", ""), fiber.StatusNotFound)

	mediaSampleStatus(t, fiber.MethodPost, "/media/lookup", mediaSampleJSON(t, app, fiber.MethodPost, "/v1/media/lookup", cms,
		`{"onBehalfOf":"`+e.id+`","addresses":["`+address+`","https://cdn.example.com/images/yok.png"]}`), fiber.StatusOK)
	mediaSampleStatus(t, fiber.MethodPost, "/media/lookup", mediaSampleJSON(t, app, fiber.MethodPost, "/v1/media/lookup", e.token,
		`{"onBehalfOf":"`+e.id+`","addresses":[]}`), fiber.StatusForbidden)

	attachments := "/v1/media/" + id + "/attachments"
	body := attachBody("cms", "page", aboutPage, "image", e.id)
	attached := mediaSampleStatus(t, fiber.MethodPost, "/media/{id}/attachments", mediaSampleJSON(t, app, fiber.MethodPost, attachments, cms, body), fiber.StatusCreated)
	mediaSampleStatus(t, fiber.MethodPost, "/media/{id}/attachments", mediaSampleJSON(t, app, fiber.MethodPost, attachments, cms, body), fiber.StatusOK)
	mediaSampleStatus(t, fiber.MethodPost, "/media/{id}/attachments", mediaSampleJSON(t, app, fiber.MethodPost, attachments, cms,
		attachBody("cms", "page", aboutPage, "answer", e.id)), fiber.StatusBadRequest)
	mediaSampleStatus(t, fiber.MethodPost, "/media/{id}/attachments", mediaSampleJSON(t, app, fiber.MethodPost, attachments, e.token, body), fiber.StatusForbidden)
	attachmentID, _ := attached["id"].(string)
	mediaSampleStatus(t, fiber.MethodDelete, "/media/{id}/attachments/{attachmentId}",
		mediaSampleJSON(t, app, fiber.MethodDelete, attachments+"/"+attachmentID, cms, ""), fiber.StatusNoContent)
	mediaSampleStatus(t, fiber.MethodDelete, "/media/{id}/attachments/{attachmentId}",
		mediaSampleJSON(t, app, fiber.MethodDelete, attachments+"/"+attachmentID, e.token, ""), fiber.StatusForbidden)

	mediaSampleStatus(t, fiber.MethodGet, "/media", mediaSampleJSON(t, app, fiber.MethodGet, "/v1/media?lifecycle=all", admin, ""), fiber.StatusOK)
	mediaSampleStatus(t, fiber.MethodGet, "/media", mediaSampleJSON(t, app, fiber.MethodGet, "/v1/media", e.token, ""), fiber.StatusForbidden)
	mediaSampleStatus(t, fiber.MethodGet, "/media", mediaSampleJSON(t, app, fiber.MethodGet, "/v1/media", "", ""), fiber.StatusUnauthorized)
	mediaSampleStatus(t, fiber.MethodDelete, "/media/{id}", mediaSampleJSON(t, app, fiber.MethodDelete, "/v1/media/"+id, e.token, ""), fiber.StatusForbidden)
	mediaSampleStatus(t, fiber.MethodDelete, "/media/{id}", mediaSampleJSON(t, app, fiber.MethodDelete, "/v1/media/"+id, admin, ""), fiber.StatusNoContent)
	mediaSampleStatus(t, fiber.MethodPost, "/media/{id}/restore", mediaSampleJSON(t, app, fiber.MethodPost, "/v1/media/"+id+"/restore", admin, ""), fiber.StatusOK)
	mediaSampleStatus(t, fiber.MethodPost, "/media/{id}/restore", mediaSampleJSON(t, app, fiber.MethodPost, "/v1/media/logo/restore", admin, ""), fiber.StatusBadRequest)
}

// Skyforms asks for a read link to an Answer file; the reviewer's browser
// opens it without a token, and a tampered token is refused.
func TestOpenAPISampleMediaReadLink(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	bao := transittest.NewServer(t)
	store := media.NewMemoryStore()
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	deps.Media = media.NewServiceWithOptions(store, media.NewMemoryBlob(), authz.NewAuthorizer(authz.DefaultPolicy()), "",
		media.ServiceOptions{
			ServiceProducts: deps.ServiceClients.Products(),
			Catalogue:       unscannedCatalogue(t),
			Private: &media.PrivateMedia{
				Storage: media.NewPrivateStorage(media.NewMemoryBlob(), transit.New(bao.Config())),
				LinkKey: bytes.Repeat([]byte{5}, 32), LinkOrigin: "https://api.example.test",
				AccessLog: store, Now: bao.Clock.Now,
			},
		})
	app := httpx.New(deps)
	respondent := newEditor(t, keys)
	id := uploadAs(t, app, respondent.token, "answer_file")
	forms := serviceToken(t, keys, "forms", "media:attach")
	links := "/v1/media/" + id + "/links"
	reviewer := `{"onBehalfOf":"` + uuid.NewString() + `"}`

	link := mediaSampleStatus(t, fiber.MethodPost, "/media/{id}/links", mediaSampleJSON(t, app, fiber.MethodPost, links, forms, reviewer), fiber.StatusCreated)
	mediaSampleStatus(t, fiber.MethodPost, "/media/{id}/links", mediaSampleJSON(t, app, fiber.MethodPost, links, respondent.token, reviewer), fiber.StatusForbidden)
	mediaSampleStatus(t, fiber.MethodPost, "/media/{id}/links", mediaSampleJSON(t, app, fiber.MethodPost, links, forms, `{}`), fiber.StatusBadRequest)

	address, _ := link["url"].(string)
	parsed, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	content := mediaSampleCall(t, app, fiber.MethodGet, parsed.RequestURI(), "", "", nil)
	if got := content.Header.Get(fiber.HeaderContentDisposition); !strings.HasPrefix(got, "attachment") {
		t.Fatalf("Content-Disposition %q", got)
	}
	mediaSampleStatus(t, fiber.MethodGet, "/media/{id}/content", content, fiber.StatusOK)
	mediaSampleStatus(t, fiber.MethodGet, "/media/{id}/content",
		mediaSampleCall(t, app, fiber.MethodGet, "/v1/media/"+id+"/content?token=yok.yok", "", "", nil), fiber.StatusForbidden)
}

// An organizer starts a Direct upload, asks for its parts again, sends them
// and completes it, over PostgreSQL and a fake S3.
func TestOpenAPISampleMediaDirectUpload(t *testing.T) {
	e := newDirectEnv(t, media.DefaultDirectUploadLimits())
	token := organizerToken(t, e.keys)
	file := pdfFile(1 << 10)

	started := mediaSampleStatus(t, fiber.MethodPost, "/uploads",
		mediaSampleJSON(t, e.app, fiber.MethodPost, "/v1/uploads", token, startBody("club_file", "program.pdf", len(file))), fiber.StatusCreated)
	mediaSampleStatus(t, fiber.MethodPost, "/uploads",
		mediaSampleJSON(t, e.app, fiber.MethodPost, "/v1/uploads", token, startBody("cms_image", "logo.png", len(file))), fiber.StatusBadRequest)
	id, _ := started["id"].(string)
	parts := mediaSampleStatus(t, fiber.MethodPost, "/uploads/{id}/parts",
		mediaSampleJSON(t, e.app, fiber.MethodPost, "/v1/uploads/"+id+"/parts", token, ""), fiber.StatusOK)
	mediaSampleStatus(t, fiber.MethodPost, "/uploads/{id}/parts",
		mediaSampleJSON(t, e.app, fiber.MethodPost, "/v1/uploads/"+uuid.NewString()+"/parts", token, ""), fiber.StatusNotFound)
	body := completeBody(t, sendParts(t, partsOf(t, parts), file))
	mediaSampleStatus(t, fiber.MethodPost, "/uploads/{id}/complete",
		mediaSampleJSON(t, e.app, fiber.MethodPost, "/v1/uploads/"+id+"/complete", token, body), fiber.StatusCreated)
}
