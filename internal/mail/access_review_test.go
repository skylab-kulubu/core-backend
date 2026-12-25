package mail

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"
)

// Every variable of the template is there, whatever the notice; a mail that
// lacks what it needs is refused before it is sent.
func TestAccessReview(t *testing.T) {
	person := uuid.New()
	var body []byte
	var key string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		key = r.Header.Get("Idempotency-Key")
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), HTTP: srv.Client()}
	if !sky.AccessReviewConfigured() || (*SkyNotify)(nil).AccessReviewConfigured() || (&SkyNotify{URLMissing: true}).AccessReviewConfigured() {
		t.Fatal("configured")
	}
	all := []string{"ClosesAt", "Items", "KeptCount", "NotAppliedCount", "Notice", "PendingCount", "RemovedCount", "ReviewUrl", "TeamCount"}
	opened := AccessReview{Person: person, Notice: "opened", ClosesAt: "30.06.2027", AccessReviewCounts: AccessReviewCounts{Pending: 2, Teams: 1}}
	summary := AccessReview{Person: person, Notice: "summary", ClosesAt: "30.06.2027", URL: "https://panel.example.test/access-reviews",
		AccessReviewCounts: AccessReviewCounts{Kept: 1, Items: []AccessReviewLine{{Name: "WEBLAB", Kept: 1, PendingTwice: true}}}}
	for want, m := range map[string]AccessReview{
		`[]`: opened, `[{"Name":"WEBLAB","Kept":1,"Removed":0,"Pending":0,"NotApplied":0,"PendingTwice":true}]`: summary,
	} {
		if err := sky.AccessReview(t.Context(), "k1", m); err != nil || key != "k1" {
			t.Fatal(err)
		}
		var got struct {
			Type       string
			Recipients []map[string]any
			Variables  map[string]json.RawMessage
		}
		if err := json.Unmarshal(body, &got); err != nil || got.Type != AccessReviewType || len(got.Recipients) != 1 || got.Recipients[0]["sub"] != person.String() {
			t.Fatalf("%v: %s", err, body)
		}
		if names := slices.Sorted(maps.Keys(got.Variables)); !slices.Equal(names, all) || string(got.Variables["Items"]) != want {
			t.Fatalf("variables %s", body)
		}
	}
	body = nil
	for name, m := range map[string]AccessReview{"nobody": {Notice: "opened", ClosesAt: "30.06.2027"}, "no notice": {Person: person, ClosesAt: "30.06.2027"},
		"no day": {Person: person, Notice: "opened"}} {
		var refused *SendError
		if err := sky.AccessReview(t.Context(), "k1", m); !errors.As(err, &refused) || !refused.Permanent() || body != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
