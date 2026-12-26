package authz

import "testing"

// A Competition submission's file: a signed-in person while Entrants hand in
// files, nobody while they do not; never a service account or a product's
// client.
func TestCompetitionSubmissionUpload(t *testing.T) {
	file := Resource{Type: TypeMedia, MediaOwner: ProductCore, MediaUploader: MediaUploaderCompetitionSubmitter}
	policy := DefaultPolicy()
	for _, p := range []Principal{{ID: "person"}, {ID: "admin", Groups: []string{"/ADMIN"}}} {
		if NewAuthorizer(policy).Allow(p, file, Upload) {
			t.Errorf("%s uploads with the feature off", p.ID)
		}
	}
	policy.CompetitionSubmissions = true
	az := NewAuthorizer(policy)
	if !MediaUploaderCompetitionSubmitter.Known() || !az.Allow(Principal{ID: "person"}, file, Upload) {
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
