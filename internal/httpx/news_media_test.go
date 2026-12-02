package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/clamd"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// newsPhoto is a JPEG whose EXIF carries a place.
func newsPhoto(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	for x := range 64 {
		for y := range 48 {
			img.Set(x, y, color.RGBA{R: uint8(x * 4), G: uint8(y * 5), B: 90, A: 255})
		}
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	data := out.Bytes()
	payload := []byte("Exif\x00\x00GPS-41.0255N-28.8890E")
	size := len(payload) + 2
	segment := append([]byte{0xFF, 0xE1, byte(size >> 8), byte(size)}, payload...)
	return append(append(append([]byte{}, data[:2]...), segment...), data[2:]...)
}

// uploadAs sends data as a single-step Media of the purpose as as ("" is
// no token).
func (e *newsEnv) uploadAs(as, purpose, name string, data []byte) rawResponse {
	e.t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("purpose", purpose); err != nil {
		e.t.Fatal(err)
	}
	part, err := form.CreateFormFile("file", name)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		e.t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		e.t.Fatal(err)
	}
	req := httptest.NewRequest(fiber.MethodPost, "/v1/media", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	if token := e.token(as); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := e.app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return rawResponse{status: resp.StatusCode, body: raw}
}

type uploadedMedia struct {
	ID    string `json:"id"`
	URL   string `json:"url"`
	Sizes map[string]struct {
		URL string `json:"url"`
	} `json:"sizes"`
}

// image uploads a News photo as as: its id and page address.
func (e *newsEnv) image(as string) uploadedMedia {
	e.t.Helper()
	got := e.uploadAs(as, media.PurposeNewsImage, "takim_fotografi.jpg", newsPhoto(e.t))
	wantStatus(e.t, as+" uploads a News image", got, fiber.StatusCreated, "")
	var m uploadedMedia
	if err := json.Unmarshal(got.body, &m); err != nil {
		e.t.Fatal(err)
	}
	return m
}

// file sends data by Direct upload as a news_file as as: the completion's
// answer.
func (e *newsEnv) file(as, name string, data []byte) jsonResponse {
	e.t.Helper()
	token := e.token(as)
	started := sendJSON(e.t, e.app, token, fiber.MethodPost, "/v1/uploads", startBody(media.PurposeNewsFile, name, len(data)))
	if started.status != fiber.StatusCreated {
		return started
	}
	sent := sendParts(e.t, partsOf(e.t, started.body), data)
	return sendJSON(e.t, e.app, token, fiber.MethodPost, "/v1/uploads/"+started.body["id"].(string)+"/complete", completeBody(e.t, sent))
}

// Who uploads a News image (docs/news-workflow.md "Media"): whoever writes
// News now: the Team's Leaders and coordinators, YK (news:manage), a
// member once the Team lets its members write; not a member before, not
// another Team's member, not DK alone, not a service account, never
// without a sign-in, and nobody while NEWS_WORKFLOW is off.
func TestNewsMediaUploadRuleHTTP(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	photo := newsPhoto(t)
	for who, want := range map[string]int{
		"leader": 201, "coord": 201, "cvLeader": 201, "yk": 201, "admin": 201, "dk": 201,
		"member": 403, "cvMember": 403, "outsider": 403, "dkOnly": 403, "service": 403, "": 401,
	} {
		got := e.uploadAs(who, media.PurposeNewsImage, "a.jpg", photo)
		code := ""
		if want == 403 {
			code = "purpose_forbidden"
		}
		wantStatus(t, who+" uploads", got, want, code)
	}
	wantStatus(t, "setting", e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"members"}`).rawResponse, 200, "")
	wantStatus(t, "a member of a Team that lets members write", e.uploadAs("member", media.PurposeNewsImage, "a.jpg", photo), 201, "")
	// A Sub-team's member is a member of the Team above: AIRLAB's setting
	// lets them write its News, so they upload too.
	wantStatus(t, "a Sub-team's member", e.uploadAs("cvMember", media.PurposeNewsImage, "a.jpg", photo), 201, "")
	// The News file is sent by Direct upload, and by the same rule.
	if started := sendJSON(t, e.app, e.token("leader"), fiber.MethodPost, "/v1/uploads", startBody(media.PurposeNewsFile, "a.pdf", 100)); started.status != fiber.StatusCreated {
		t.Errorf("the Leader starts a News file: %d %v", started.status, started.body)
	}
	requireCode(t, sendJSON(t, e.app, e.token("outsider"), fiber.MethodPost, "/v1/uploads", startBody(media.PurposeNewsFile, "a.pdf", 100)),
		fiber.StatusForbidden, "purpose_forbidden")
	wantStatus(t, "a News file through core", e.uploadAs("leader", media.PurposeNewsFile, "a.pdf", pdfFile(100)), 400, "purpose_requires_direct_upload")

	off := newNewsEnv(t, news.ModeOff)
	for _, who := range []string{"leader", "yk", "admin"} {
		wantStatus(t, who+" while off", off.uploadAs(who, media.PurposeNewsImage, "a.jpg", photo), 403, "purpose_forbidden")
	}
}

// A News image is re-encoded: what reaches the CDN keeps no EXIF, no GPS;
// a PDF or an SVG is no News image, a ZIP or a DOCX no News file (415).
func TestNewsImageIsStoredWithoutItsMetadataHTTP(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	m := e.image("leader")
	for _, address := range []string{m.URL, m.Sizes["page"].URL, m.Sizes["card"].URL} {
		key := strings.TrimPrefix(address, newsCDN+"/")
		stored, err := e.r2.Read(context.Background(), key)
		if err != nil {
			t.Fatalf("%s: %v", address, err)
		}
		if bytes.Contains(stored, []byte("GPS-")) || bytes.Contains(stored, []byte("Exif")) {
			t.Fatalf("%s keeps the photo's metadata", address)
		}
	}
	if m.Sizes["page"].URL == "" || m.Sizes["card"].URL == "" {
		t.Fatalf("sizes %v", m.Sizes)
	}
	wantStatus(t, "a PDF as an image", e.uploadAs("leader", media.PurposeNewsImage, "a.pdf", pdfFile(500)), 415, "")
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"></svg>`)
	wantStatus(t, "an SVG as an image", e.uploadAs("leader", media.PurposeNewsImage, "a.svg", svg), 415, "")
	for name, data := range map[string][]byte{"veri.zip": zipFile(t, 2000), "belge.docx": zipFile(t, 2000)} {
		if got := e.file("leader", name, data); got.status != fiber.StatusUnsupportedMediaType {
			t.Errorf("%s as a News file: status %d body %v", name, got.status, got.body)
		}
	}
}

// What a version may name (docs/news-workflow.md "Media"): the writer's
// own News images and files, or Media another version of the same News
// links; never another person's, another purpose's, or a file the scan
// rejected. The database links exactly what the version names, and the
// Media are attached.
func TestNewsVersionMediaHTTP(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	ctx := context.Background()
	cover, photo, shown := e.image("leader"), e.image("leader"), e.image("leader")
	webPhoto := e.image("webLeader")
	eventCover := e.uploadAs("leader", media.PurposeEventCover, "a.jpg", newsPhoto(t))
	wantStatus(t, "an Event cover", eventCover, 201, "")
	var event uploadedMedia
	_ = json.Unmarshal(eventCover.body, &event)

	body := `<p>Metin</p><img src="` + shown.Sizes["page"].URL + `" alt="Sahne"><img src="` + webPhoto.Sizes["page"].URL + `" alt="x">`
	id, created := e.mustCreate("leader", newsAirlab, `{"kind":"haber","title":"Hack","cover":{"mediaId":"`+cover.ID+`","alt":"Takım"},
		"gallery":[{"mediaId":"`+photo.ID+`"}],"bodyImages":["`+shown.ID+`"],"body":`+jsonString(body)+`,
		"seo":{"ogImageMediaId":"`+cover.ID+`"}}`)
	draft := draftOf(t, created)
	if draft["body"] != `<p>Metin</p><img src="`+shown.Sizes["page"].URL+`" alt="Sahne">` {
		t.Errorf("body %v", draft["body"])
	}
	warned := map[string]float64{}
	for _, w := range newsDoc(t, created)["warnings"].([]any) {
		warned[w.(map[string]any)["code"].(string)] = w.(map[string]any)["count"].(float64)
	}
	if warned[news.WarnBodyImagesRemoved] != 1 || warned[news.WarnAltMissing] != 1 {
		t.Errorf("warnings %v", warned)
	}
	rows := func() map[string]string {
		t.Helper()
		r, err := e.pool.Query(ctx, `SELECT m.role, m.media_id::text, md.status FROM news_version_media m
			JOIN news_versions v ON v.id = m.version_id JOIN media md ON md.id = m.media_id WHERE v.news_id = $1`, id)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		out := map[string]string{}
		for r.Next() {
			var role, mediaID, status string
			if err := r.Scan(&role, &mediaID, &status); err != nil {
				t.Fatal(err)
			}
			out[role+":"+mediaID] = status
		}
		return out
	}
	want := map[string]string{"cover:" + cover.ID: "attached", "gallery:" + photo.ID: "attached", "body:" + shown.ID: "attached",
		"og:" + cover.ID: "attached"}
	if got := rows(); len(got) != len(want) {
		t.Fatalf("links %v, want %v", got, want)
	} else {
		for k, v := range want {
			if got[k] != v {
				t.Errorf("link %s: %q, want %q", k, got[k], v)
			}
		}
	}

	etag := created.etag
	step := func(name, as, patch string, status int, code string) newsResponse {
		t.Helper()
		got := e.patch(as, id, etag, patch)
		wantStatus(t, name, got.rawResponse, status, code)
		if got.etag != "" {
			etag = got.etag
		}
		return got
	}
	// Another Leader's photo, an Event's cover, a Media that is none: the
	// same refusal, which tells nothing of whose it is.
	step("another person's photo", "leader", `{"gallery":[{"mediaId":"`+webPhoto.ID+`","alt":"x"}]}`, 422, news.CodeMediaInvalid)
	step("another person's photo in the body", "leader", `{"bodyImages":["`+webPhoto.ID+`"]}`, 422, news.CodeMediaInvalid)
	step("an Event cover", "leader", `{"cover":{"mediaId":"`+event.ID+`","alt":"x"}}`, 422, news.CodeMediaInvalid)
	step("no Media", "leader", `{"seo":{"ogImageMediaId":"`+uuid.NewString()+`"}}`, 422, news.CodeMediaInvalid)
	step("an image as a file", "leader", `{"attachments":[{"mediaId":"`+photo.ID+`","label":"x"}]}`, 422, news.CodeMediaInvalid)

	// Dropping a photo from the draft unlinks it; the body image stays
	// while the body shows it.
	got := step("the Leader drops the gallery", "leader", `{"gallery":[]}`, 200, "")
	if d := draftOf(t, got); len(d["bodyImages"].([]any)) != 1 || !strings.Contains(d["body"].(string), shown.Sizes["page"].URL) {
		t.Errorf("the body image after the gallery's edit: %v %v", d["bodyImages"], d["body"])
	}
	// Taking the image off the list takes it out of the body too.
	got = step("the Leader drops the body image", "leader", `{"bodyImages":[]}`, 200, "")
	if d := draftOf(t, got); len(d["bodyImages"].([]any)) != 0 || strings.Contains(d["body"].(string), "<img") {
		t.Errorf("the body after its image went: %v %v", d["bodyImages"], d["body"])
	}
	if got := rows(); got["gallery:"+photo.ID] != "" || got["body:"+shown.ID] != "" {
		t.Errorf("the dropped photo is still linked: %v", got)
	}
	var photoStatus string
	if err := e.pool.QueryRow(ctx, `SELECT status FROM media WHERE id = $1`, photo.ID).Scan(&photoStatus); err != nil || photoStatus != "detached" {
		t.Errorf("the dropped photo: %s %v", photoStatus, err)
	}

	// Files: the writer's own PDF, scanned; until clean it is named with a
	// warning and has no address; a rejected one is refused.
	clean := e.file("leader", "rapor.pdf", pdfFile(3000))
	infected := e.file("leader", "virus.pdf", append(pdfFile(1000), clamd.EICAR()...))
	if clean.status != 201 || infected.status != 201 {
		t.Fatalf("files: %v %v", clean, infected)
	}
	cleanID, infectedID := clean.body["id"].(string), infected.body["id"].(string)
	got = step("a file being scanned", "leader", `{"attachments":[{"mediaId":"`+cleanID+`","label":"Rapor"}]}`, 200, "")
	if !strings.Contains(string(got.body), news.WarnFileScanning) {
		t.Errorf("no scanning warning: %s", got.body)
	}
	if report, err := e.scans.Pass(ctx, func(err error) { t.Error(err) }); err != nil || report.Clean != 1 || report.Rejected != 1 {
		t.Fatalf("scan %+v %v", report, err)
	}
	step("a rejected file", "leader", `{"attachments":[{"mediaId":"`+infectedID+`","label":"Ek"}]}`, 422, news.CodeMediaRejected)
	got = step("a clean file", "leader", `{"attachments":[{"mediaId":"`+cleanID+`","label":"Rapor"}]}`, 200, "")
	if strings.Contains(string(got.body), news.WarnFileScanning) {
		t.Errorf("a clean file still warned: %s", got.body)
	}
	var fileStatus string
	if err := e.pool.QueryRow(ctx, `SELECT status FROM media WHERE id = $1`, cleanID).Scan(&fileStatus); err != nil || fileStatus != "attached" {
		t.Errorf("the clean file: %s %v", fileStatus, err)
	}
	// Another Leader's file is no one else's to name.
	other := e.file("webLeader", "baska.pdf", pdfFile(1000))
	step("another person's file", "leader", `{"attachments":[{"mediaId":"`+other.body["id"].(string)+`","label":"x"}]}`, 422,
		news.CodeMediaInvalid)
}

// A member's draft names the member's own photo; the Team's Leader, who
// edits it, may keep it (another version of the News links it) but may not
// name the member's other uploads; the member may not name the Leader's.
// A News of another Team cannot borrow either (IDOR).
func TestNewsMediaAcrossWritersHTTP(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	wantStatus(t, "setting", e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"members"}`).rawResponse, 200, "")
	mine, spare := e.image("member"), e.image("member")
	leaders := e.image("leader")
	id, created := e.mustCreate("member", newsAirlab, `{"kind":"haber","title":"Üyenin haberi","cover":{"mediaId":"`+mine.ID+`","alt":"Ekip"}}`)
	etag := created.etag
	keep := e.patch("leader", id, etag, `{"title":"Düzeltildi","gallery":[{"mediaId":"`+leaders.ID+`","alt":"Sahne"}]}`)
	wantStatus(t, "the Leader keeps the member's cover and adds their own photo", keep.rawResponse, 200, "")
	etag = keep.etag
	wantStatus(t, "the Leader names the member's other upload",
		e.patch("leader", id, etag, `{"gallery":[{"mediaId":"`+spare.ID+`","alt":"x"}]}`).rawResponse, 422, news.CodeMediaInvalid)
	// The member, back on their draft, keeps the Leader's photo the
	// version links, and names their own spare.
	back := e.patch("member", id, etag, `{"gallery":[{"mediaId":"`+leaders.ID+`","alt":"Sahne"},{"mediaId":"`+spare.ID+`","alt":"Salon"}]}`)
	wantStatus(t, "the member keeps the linked photo", back.rawResponse, 200, "")

	// Another Team's News cannot name the member's or the Leader's Media,
	// though one of them is linked elsewhere.
	_, r := e.mustCreate("webLeader", "/UYELER/ARGE/WEBLAB", `{"kind":"haber","title":"Başka"}`)
	other := newsDoc(t, r)["id"].(string)
	for _, m := range []uploadedMedia{mine, leaders} {
		wantStatus(t, "another Team's News", e.patch("webLeader", other, r.etag, `{"cover":{"mediaId":"`+m.ID+`","alt":"x"}}`).rawResponse,
			422, news.CodeMediaInvalid)
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
