package memberstate_test

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/coreevents"
	"github.com/skylab-kulubu/core-backend/internal/memberstate"
)

// The producer's side of the catalog (ADR-0071): every
// example core's asyncapi.json gives for core.events is what core's own code
// writes for that event (coreevents.Envelope with memberstate.Data, or
// coreevents.ErasureRequested for the erasure event), and
// every type core publishes has its message. CI checks the examples against
// the schemas and the CloudEvents rule (scripts/asyncapi).
func TestAsyncAPIExamplesAreWhatCorePublishes(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../asyncapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Channels map[string]struct {
			Messages map[string]struct {
				Ref string `json:"$ref"`
			} `json:"messages"`
		} `json:"channels"`
		Components struct {
			Messages map[string]struct {
				Title    string `json:"title"`
				Examples []struct {
					Payload json.RawMessage `json:"payload"`
				} `json:"examples"`
			} `json:"messages"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	channel, ok := doc.Channels["coreEvents"]
	if !ok {
		t.Fatal("no core.events channel")
	}
	var covered []string
	for _, ref := range channel.Messages {
		m, ok := doc.Components.Messages[strings.TrimPrefix(ref.Ref, "#/components/messages/")]
		if !ok || len(m.Examples) == 0 {
			t.Fatalf("%s: no message or no example", ref.Ref)
		}
		for _, ex := range m.Examples {
			var in struct {
				ID   uuid.UUID       `json:"id"`
				Type string          `json:"type"`
				Time time.Time       `json:"time"`
				Data json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(ex.Payload, &in); err != nil {
				t.Fatal(err)
			}
			key := strings.TrimPrefix(in.Type, coreevents.TypePrefix)
			var data any
			if key == coreevents.TypeErasureRequested {
				var requested coreevents.ErasureRequested
				err = json.Unmarshal(in.Data, &requested)
				data = requested
			} else {
				var member memberstate.Data
				err = json.Unmarshal(in.Data, &member)
				data = member
			}
			if err != nil {
				t.Fatal(err)
			}
			body, err := coreevents.Envelope(in.ID, coreevents.Event{Type: key, Time: in.Time, Data: data})
			if err != nil {
				t.Fatal(err)
			}
			var want, got any
			if err := json.Unmarshal(ex.Payload, &want); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(want, got) {
				t.Fatalf("%s: the catalog's example\n%s\ncore writes\n%s", m.Title, ex.Payload, body)
			}
			covered = append(covered, key)
		}
	}
	slices.Sort(covered)
	want := slices.Clone(coreevents.Types)
	slices.Sort(want)
	if !slices.Equal(slices.Compact(covered), want) {
		t.Fatalf("the catalog covers %v, core publishes %v", covered, want)
	}
}
