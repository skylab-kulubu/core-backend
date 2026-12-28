package authz

import "testing"

// A file of predictions or an answer key: a signed-in person while they are
// taken, nobody while they are not; never a service account or a product's
// client.
func TestCompetitionPredictionUpload(t *testing.T) {
	file := Resource{Type: TypeMedia, MediaOwner: ProductCore, MediaUploader: MediaUploaderCompetitionMetric}
	policy := DefaultPolicy()
	policy.CompetitionSubmissions = true
	for _, p := range []Principal{{ID: "person"}, {ID: "admin", Groups: []string{"/ADMIN"}}} {
		if NewAuthorizer(policy).Allow(p, file, Upload) {
			t.Errorf("%s uploads with the feature off", p.ID)
		}
	}
	policy.CompetitionMetric = true
	az := NewAuthorizer(policy)
	if !MediaUploaderCompetitionMetric.Known() || !az.Allow(Principal{ID: "person"}, file, Upload) {
		t.Fatal("a person may not upload")
	}
	for name, p := range map[string]Principal{
		"no sign-in": {}, "a service account": {ID: "svc", ServiceAccount: true}, "a product": {ID: "forms", Product: ProductForms},
	} {
		if az.Allow(p, file, Upload) {
			t.Errorf("%s uploads", name)
		}
	}
}
