package authz

import "testing"

// The News purposes' upload rule (docs/news-workflow.md "Media"): a person
// the News service says writes News now (Resource.NewsAuthor), never a
// service account or a product's client, never anyone without that answer,
// whatever Groups they are in (YK and ADMIN too: the News service answers
// for news:manage). Nobody without a sign-in.
func TestNewsAuthorUpload(t *testing.T) {
	t.Parallel()
	auth := NewAuthorizer(DefaultPolicy())
	author := Resource{Type: TypeMedia, MediaUploader: MediaUploaderNewsAuthor, NewsAuthor: true}
	none := Resource{Type: TypeMedia, MediaUploader: MediaUploaderNewsAuthor}
	if !MediaUploaderNewsAuthor.Known() {
		t.Fatal("news_author is not a rule the catalogue may name")
	}
	if !auth.Allow(Principal{ID: "person"}, author, Upload) {
		t.Error("a News author may not upload")
	}
	for name, p := range map[string]Principal{
		"a person":   {ID: "person"},
		"YK":         {ID: "yk", Groups: []string{"/UYELER/YK"}},
		"ADMIN":      {ID: "admin", Groups: []string{"/ADMIN"}},
		"DK":         {ID: "dk", Groups: []string{"/UYELER/DK"}},
		"a Leader":   {ID: "leader", Groups: []string{"/UYELER/ARGE/AIRLAB/LIDERLER"}},
		"no sign-in": {},
	} {
		if auth.Allow(p, none, Upload) {
			t.Errorf("%s uploads without the News service's answer", name)
		}
	}
	for name, p := range map[string]Principal{
		"a service account": {ID: "svc", ServiceAccount: true},
		"a product":         {ID: "forms", Product: ProductForms},
		"no sign-in":        {},
	} {
		if auth.Allow(p, author, Upload) {
			t.Errorf("%s uploads a News Media", name)
		}
	}
	for _, rule := range []MediaUploader{MediaUploaderEventEditor, MediaUploaderServiceOnly, MediaUploaderTeamWorkspace} {
		if auth.Allow(Principal{ID: "person"}, Resource{Type: TypeMedia, MediaUploader: rule, NewsAuthor: true}, Upload) {
			t.Errorf("writing News opened %s", rule)
		}
	}
}
