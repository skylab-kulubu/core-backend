package media_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// Files of predictions and answer keys are the only CSV there is: private,
// core's own, and nothing else is accepted for them.
func TestCatalogue_OnlyPredictionsAndTheirKeysAreCSV(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(purposeEntries){
		"an Answer file that is CSV": func(p purposeEntries) {
			p["answer_file"]["types"] = append(p["answer_file"]["types"].([]any), "text/csv")
		},
		"a prediction that is a ZIP too": func(p purposeEntries) {
			p["competition_prediction"]["types"] = []any{"text/csv", "application/zip"}
			p["competition_prediction"]["scan"] = true
		},
		"a key that is no CSV": func(p purposeEntries) {
			p["competition_answer_key"]["types"] = []any{"application/pdf"}
		},
		"a public key": func(p purposeEntries) {
			p["competition_answer_key"]["visibility"], p["competition_answer_key"]["encrypted"] = "public", false
		},
		"a prediction its uploader attaches": func(p purposeEntries) { p["competition_prediction"]["attach"] = "caller" },
	} {
		if _, err := media.ParseCatalogue(reviewedCatalogueWith(t, change)); err == nil {
			t.Errorf("%s is in the catalogue", name)
		}
	}
}

// Off (COMPETITION_METRIC), both purposes are as unknown as before they
// existed. On, a CSV is stored encrypted, whatever type it was called, and
// nobody reads it back through the Media routes, an admin neither; what is no
// text is refused.
func TestService_PredictionUploads(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	person, admin := authz.Principal{ID: uuid.NewString()}, authz.Principal{ID: uuid.NewString(), Groups: []string{"/ADMIN"}}
	setUp := func(on bool) (media.Service, *screenshotEnv) {
		e := newScreenshotEnv()
		e.policy.CompetitionMetric, e.options.CompetitionMetric = on, on
		return e.service(), e
	}
	file := media.UploadedFile{Name: "tahmin.csv", ContentType: "application/vnd.ms-excel", Data: []byte("id,etiket\n1,kedi\n2,köpek\n")}
	for _, purpose := range []string{media.PurposeCompetitionPrediction, media.PurposeCompetitionAnswerKey} {
		off, _ := setUp(false)
		if _, err := off.UploadForPurpose(ctx, person, purpose, file); !errors.Is(err, media.ErrPurposeUnknown) {
			t.Errorf("%s while off: %v", purpose, err)
		}
		svc, e := setUp(true)
		got, err := svc.UploadForPurpose(ctx, person, purpose, file)
		if err != nil {
			t.Fatal(err)
		}
		if got.Type != "text/csv" || got.Visibility != media.VisibilityPrivate || got.URL != "" || got.Status != media.StatusPending || got.UploadedBy.String() != person.ID {
			t.Errorf("%s: %+v", purpose, got)
		}
		if stored, ok := e.private.Get(got.Key); !ok || bytes.Contains(stored, []byte("kedi")) {
			t.Errorf("%s: in the private bucket %v, readable there %v", purpose, ok, ok)
		}
		if _, ok := e.public.Get(got.Key); ok {
			t.Errorf("%s reached the public bucket", purpose)
		}
		_, get := svc.Get(ctx, admin, got.ID)
		_, link := svc.IssueReadLink(ctx, admin, got.ID, media.ReadLinkRequest{})
		for name, err := range map[string]error{"get": get, "link": link, "delete": svc.Delete(ctx, admin, got.ID)} {
			if !errors.Is(err, media.ErrNotFound) {
				t.Errorf("%s: an admin's %s: %v", purpose, name, err)
			}
		}
		if rows, err := svc.List(ctx, admin); err != nil || len(rows) != 0 {
			t.Errorf("%s: the admin list has %+v, %v", purpose, rows, err)
		}
		for name, data := range map[string][]byte{"a ZIP": []byte("PK\x03\x04\xff\xfe"), "a NUL": []byte("id,x\n1,\x00\n"), "Latin-5": []byte("id,\xfe\n1,a\n"), "a PDF": pdfFile()} {
			if _, err := svc.UploadForPurpose(ctx, person, purpose, media.UploadedFile{Name: "x.csv", ContentType: "text/csv", Data: data}); !errors.Is(err, media.ErrTypeNotAllowed) {
				t.Errorf("%s as %s: %v", name, purpose, err)
			}
		}
	}
}
