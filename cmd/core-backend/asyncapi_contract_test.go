package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/events"
	"github.com/skylab-kulubu/core-backend/internal/formsfeed"
)

// asyncAPIDocument is the part of asyncapi.json this test reads: each
// channel's address and its messages' content type and examples.
type asyncAPIDocument struct {
	Channels map[string]struct {
		Address  string                     `json:"address"`
		Messages map[string]json.RawMessage `json:"messages"`
	} `json:"channels"`
	Components struct {
		Messages map[string]asyncAPIMessage `json:"messages"`
	} `json:"components"`
}

type asyncAPIMessage struct {
	ContentType string `json:"contentType"`
	Examples    []struct {
		Name    string            `json:"name"`
		Headers map[string]string `json:"headers"`
		Payload json.RawMessage   `json:"payload"`
	} `json:"examples"`
}

// Every example of asyncapi.json (ADR-0071, 2026-12-04 addendum) goes
// through the decoder of the queue it is on, as the broker would hand it over
// (the AMQP content-type, the headers, the body), and through the queue's
// reading of it: the catalog says what core reads, and core reads it. CI
// checks the examples against the document's schemas and the CloudEvents rule
// (scripts/asyncapi).
func TestAsyncAPIExamplesAreWhatCoreReads(t *testing.T) {
	raw, err := os.ReadFile("../../asyncapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc asyncAPIDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	read := 0
	for name, channel := range doc.Channels {
		if strings.HasSuffix(channel.Address, ".dlq") {
			continue
		}
		for _, ref := range channel.Messages {
			var r struct {
				Ref string `json:"$ref"`
			}
			if err := json.Unmarshal(ref, &r); err != nil || !strings.HasPrefix(r.Ref, "#/components/messages/") {
				t.Fatalf("%s: a message that is not a reference to components: %s", name, ref)
			}
			message, ok := doc.Components.Messages[strings.TrimPrefix(r.Ref, "#/components/messages/")]
			if !ok {
				t.Fatalf("%s: %s is not in components", name, r.Ref)
			}
			for _, example := range message.Examples {
				label := channel.Address + " " + example.Name
				headers := map[string]any{}
				for k, v := range example.Headers {
					headers[k] = v
				}
				m := events.Message{Body: example.Payload, ContentType: message.ContentType, Headers: headers}
				switch channel.Address {
				case "core.keycloak":
					readKeycloakExample(t, label, m)
				case formsfeed.Queue:
					readFormsExample(t, label, m)
				default:
					t.Fatalf("%s: a queue this test does not know", label)
				}
				read++
			}
		}
	}
	if read == 0 {
		t.Fatal("no example read")
	}
}

func readKeycloakExample(t *testing.T, label string, m events.Message) {
	t.Helper()
	e, err := events.DecodeKeycloak(m)
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	if !strings.HasPrefix(e.Type, events.KeycloakTypePrefix) || !strings.HasPrefix(e.Source, "https://") {
		t.Fatalf("%s: read as %+v", label, e)
	}
	if _, err := events.KeycloakOf(e); err != nil {
		t.Fatalf("%s: %v", label, err)
	}
}

func readFormsExample(t *testing.T, label string, m events.Message) {
	t.Helper()
	e, err := events.DecodeCloudEvent(m)
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	if e.Source != formsfeed.Source {
		t.Fatalf("%s: source %q", label, e.Source)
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
