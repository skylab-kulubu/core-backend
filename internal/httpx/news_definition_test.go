package httpx_test

import (
	"encoding/json"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/testinscribed"
)

// The fake inscribed takes the fields of the definition the tests against
// the real one import, no more and no fewer.
func TestFakeInscribedHasTheDefinitionsFields(t *testing.T) {
	t.Parallel()
	var definition struct {
		Fields []struct {
			Name string `json:"name"`
		} `json:"fields"`
	}
	if err := json.Unmarshal(testinscribed.Definition(t, "news"), &definition); err != nil {
		t.Fatal(err)
	}
	for _, f := range definition.Fields {
		if !newsV3Fields[f.Name] {
			t.Errorf("the fake does not take %s", f.Name)
		}
	}
	if len(definition.Fields) != len(newsV3Fields) {
		t.Errorf("the definition has %d fields, the fake %d", len(definition.Fields), len(newsV3Fields))
	}
}
