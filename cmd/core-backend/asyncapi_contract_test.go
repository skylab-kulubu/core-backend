package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/account"
	"github.com/skylab-kulubu/core-backend/internal/coreevents"
	"github.com/skylab-kulubu/core-backend/internal/formsfeed"
	"github.com/skylab-kulubu/core-backend/internal/keycloakevents"
	"github.com/skylab-kulubu/skykit-go/events"
)

// asyncAPIDocument is the part of an AsyncAPI document these tests read: the
// channels' addresses and messages (inline or references to components), and
// each message's content type and examples.
type asyncAPIDocument struct {
	DefaultContentType string `json:"defaultContentType"`
	Channels           map[string]struct {
		Address  string                     `json:"address"`
		Messages map[string]json.RawMessage `json:"messages"`
	} `json:"channels"`
	Components struct {
		Messages map[string]json.RawMessage `json:"messages"`
	} `json:"components"`
}

type asyncAPIMessage struct {
	Ref         string `json:"$ref"`
	ContentType string `json:"contentType"`
	Examples    []struct {
		Name    string            `json:"name"`
		Headers map[string]string `json:"headers"`
		Payload json.RawMessage   `json:"payload"`
	} `json:"examples"`
}

// asyncAPIExample is one example as the broker would hand it over.
type asyncAPIExample struct {
	label   string
	address string
	message events.Message
}

// asyncAPIExamples reads every example of the document at file, with the
// address of the channel it is on (a message referenced from components is
// read through the reference).
func asyncAPIExamples(t *testing.T, file string) []asyncAPIExample {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var doc asyncAPIDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	var out []asyncAPIExample
	for name, channel := range doc.Channels {
		for key, value := range channel.Messages {
			var m asyncAPIMessage
			if err := json.Unmarshal(value, &m); err != nil {
				t.Fatalf("%s %s %s: %v", file, name, key, err)
			}
			if m.Ref != "" {
				target, ok := doc.Components.Messages[strings.TrimPrefix(m.Ref, "#/components/messages/")]
				if !strings.HasPrefix(m.Ref, "#/components/messages/") || !ok {
					t.Fatalf("%s %s: %s is not in components", file, name, m.Ref)
				}
				m = asyncAPIMessage{}
				if err := json.Unmarshal(target, &m); err != nil {
					t.Fatal(err)
				}
			}
			contentType := m.ContentType
			if contentType == "" {
				contentType = doc.DefaultContentType
			}
			for _, example := range m.Examples {
				headers := map[string]any{}
				for k, v := range example.Headers {
					headers[k] = v
				}
				out = append(out, asyncAPIExample{
					label:   filepath.Base(file) + " " + channel.Address + " " + example.Name,
					address: channel.Address,
					message: events.Message{Body: example.Payload, ContentType: contentType, Headers: headers},
				})
			}
		}
	}
	return out
}

// Every example of core's own asyncapi.json (ADR-0071)
// on a queue core consumes goes through that queue's decoder, as the broker
// would hand it over, and through the queue's reading of it: the catalog says
// what core reads, and core reads it. CI checks the examples against the
// document's schemas and the CloudEvents rule (scripts/asyncapi).
func TestAsyncAPIExamplesAreWhatCoreReads(t *testing.T) {
	seen := map[string]int{}
	for _, ex := range asyncAPIExamples(t, "../../asyncapi.json") {
		switch ex.address {
		case "core.keycloak":
			readKeycloakExample(t, ex.label, ex.message)
		case formsfeed.Queue:
			readFormsExample(t, ex.label, ex.message)
		case account.ErasureReplyQueue:
			readErasureReplyExample(t, ex.label, ex.message)
		default:
			// The DLQs, core.retry and its wait queues hold copies of the same
			// messages.
			continue
		}
		seen[ex.address]++
	}
	if seen["core.keycloak"] == 0 || seen[formsfeed.Queue] == 0 || seen[account.ErasureReplyQueue] != 2 {
		t.Fatalf("examples read: %v", seen)
	}
}

// The consumer-driven side of the catalog: every example of every producer
// core consumes (contracts/: copies of the producers' documents, pinned to a
// ref and checked against it in CI by scripts/asyncapi/upstream.cjs) goes
// through the decoder of the queue it lands on and is read without the
// legacy marking. e-skylab's tools/asyncapi/contracts.cjs checks the same
// examples against core's receive schemas.
func TestProducerExamplesAreReadByCore(t *testing.T) {
	raw, err := os.ReadFile("../../contracts/producers.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Producers []struct {
			File  string `json:"file"`
			Queue string `json:"queue"`
		} `json:"producers"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Producers) == 0 {
		t.Fatal("no producer")
	}
	for _, p := range manifest.Producers {
		examples := asyncAPIExamples(t, filepath.Join("../../contracts", p.File))
		if len(examples) == 0 {
			t.Fatalf("%s: no example", p.File)
		}
		for _, ex := range examples {
			switch p.Queue {
			case "core.keycloak":
				readKeycloakExample(t, ex.label, ex.message)
			case formsfeed.Queue:
				readFormsExample(t, ex.label, ex.message)
			case account.ErasureReplyQueue:
				readErasureReplyExample(t, ex.label, ex.message)
			default:
				t.Fatalf("%s: a queue this test does not know: %s", p.File, p.Queue)
			}
		}
	}
}

func readKeycloakExample(t *testing.T, label string, m events.Message) {
	t.Helper()
	e, err := keycloakevents.Decode(m)
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	if e.Legacy || !strings.HasPrefix(e.Type, keycloakevents.TypePrefix) || !strings.HasPrefix(e.Source, "https://") {
		t.Fatalf("%s: read as %+v", label, e)
	}
	if _, err := keycloakevents.Of(e); err != nil {
		t.Fatalf("%s: %v", label, err)
	}
}

// readErasureReplyExample hands the example over with its type's routing key,
// as the service publishes it.
func readErasureReplyExample(t *testing.T, label string, m events.Message) {
	t.Helper()
	e, err := events.DecodeCloudEvent(m)
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	m.RoutingKey = strings.TrimPrefix(e.Type, coreevents.TypePrefix)
	if _, err := account.DecodeErasureReply(m); err != nil {
		t.Fatalf("%s: %v", label, err)
	}
}

func readFormsExample(t *testing.T, label string, m events.Message) {
	t.Helper()
	e, err := formsfeed.Decode(m)
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	if e.Legacy || e.Source != formsfeed.Source {
		t.Fatalf("%s: read as %+v", label, e)
	}
	if v, ok := e.SchemaVersion(); !ok || v != formsfeed.SchemaVersion {
		t.Fatalf("%s: schema version %d %v", label, v, ok)
	}
	switch e.Type {
	case formsfeed.TypeResponseCreated, formsfeed.TypeResponseStatusChanged:
		if _, err := formsfeed.DecodeResponse(e.Data); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
	case formsfeed.TypeFormUpdated:
		if _, err := formsfeed.DecodeFormState(e.Data); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
	default:
		t.Fatalf("%s: type %q is not one core reads", label, e.Type)
	}
}
