package authz

import (
	"testing"

	"github.com/google/uuid"
)

func TestProblemReportImageUpload(t *testing.T) {
	id := uuid.New()
	person := Principal{ID: id.String()}
	image := Resource{Type: TypeMedia, MediaOwner: ProductCore, MediaUploader: MediaUploaderProblemReporter, ProblemReporterID: id}
	policy := DefaultPolicy()
	if NewAuthorizer(policy).Allow(person, image, Upload) {
		t.Fatal("feature off")
	}
	policy.ProblemReportImages = true
	az := NewAuthorizer(policy)
	if !az.Allow(person, image, Upload) {
		t.Fatal("verified reporter refused")
	}
	for name, p := range map[string]Principal{
		"anonymous":       {},
		"service account": {ID: person.ID, ServiceAccount: true},
		"product":         {ID: person.ID, Product: ProductForms},
		"other person":    {ID: uuid.NewString()},
	} {
		if az.Allow(p, image, Upload) {
			t.Errorf("%s allowed", name)
		}
	}
	image.MediaOwner = ProductForms
	if az.Allow(person, image, Upload) {
		t.Error("rule applied outside core")
	}
	image.MediaOwner = ProductCore
	image.ProblemReporterID = uuid.Nil
	person.Groups = []string{"/ADMIN"}
	if az.Allow(person, image, Upload) {
		t.Error("admin without a fresh identity check allowed")
	}
}
